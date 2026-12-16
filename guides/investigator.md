# The first-responder investigator

While the page goes out, `openduty-investigator` gathers what an engineer would otherwise collect by hand: metric
values around the start time, pod state and restarts, warning events, error logs, the latest deploys. It posts them
to the incident, each with the query that produced it.

It is a **separate, optional program**. The core is the pager and does not run an agent loop with network access to
your clusters and log stores; this does, on its own, with its own read-only credentials. If it is down, slow or wrong,
paging is not affected (see "The contract" below).

## How it works

1. An incident opens and is paged immediately, on facts alone.
2. Core sends the incident to the investigator hook (`OPENDUTY_INVESTIGATOR_URL`), signed, as described in
   [using an external investigator](opensre.md). The investigator answers `202` at once.
3. It reads the incident's context pack (`GET /api/v1/incidents/{id}/context`) with the organization's automation
   token, chooses a few read-only checks, runs them within a time budget, and posts the result with
   `POST /api/v1/incidents/{id}/evidence`.
4. The incident shows an "Evidence added" timeline entry and an evidence card marked **Machine-gathered**. Each item
   shows its source and the exact query, so a person can run the same one and check it.

## Opting in

An organization opts in by giving the investigator a token. In OpenDuty, create an
[automation agent](automation-agents.md) with role `responder` and scopes `read` and `note`, and put its token in
the investigator's configuration against the organization's id. An organization that has not done this gets nothing:
the investigator answers `204` and reads nothing. Revoking the agent ends it at once.

```sh
OPENDUTY_URL=https://duty.example.com
OPENDUTY_INVESTIGATOR_SECRET=<the same value core has>
OPENDUTY_INVESTIGATOR_ORG_TOKENS=<organization id>=odagt_...        # or ..._ORG_TOKENS_FILE: a JSON object
OPENDUTY_INVESTIGATOR_LISTEN=:8088                                  # default

# at least one connector:
OPENDUTY_INVESTIGATOR_PROMETHEUS_URL=https://prom.internal          # any Prometheus-compatible query API
OPENDUTY_INVESTIGATOR_PROMETHEUS_TOKEN=                             # optional bearer token of a query-only user
OPENDUTY_INVESTIGATOR_LOKI_URL=https://loki.internal                # any Loki-compatible query API
OPENDUTY_INVESTIGATOR_LOKI_TOKEN=
OPENDUTY_INVESTIGATOR_KUBE=true                                     # in-cluster service account; or set _KUBE_URL,
OPENDUTY_INVESTIGATOR_KUBE_TOKEN_FILE=                              #   _KUBE_TOKEN_FILE and _KUBE_CA_FILE
OPENDUTY_INVESTIGATOR_GITHUB_TOKEN=                                 # read-only token
OPENDUTY_INVESTIGATOR_GITHUB_REPOS=web=acme/web,api=acme/api        # service name = owner/repo

# optional model (an OpenAI-compatible endpoint, your own key):
OPENDUTY_INVESTIGATOR_LLM_ENDPOINT=https://llm.internal/v1
OPENDUTY_INVESTIGATOR_LLM_MODEL=...
OPENDUTY_INVESTIGATOR_LLM_API_KEY=
```

See [Helicone routing and Langfuse tracing](ai-monitoring.md) for optional monitoring and privacy considerations.

On the core side set `OPENDUTY_INVESTIGATOR_URL=https://investigator.internal/investigate`,
`OPENDUTY_INVESTIGATOR_SECRET` and `OPENDUTY_BASE_URL`. Build it like the other programs:
`docker build --build-arg CMD=openduty-investigator .`.

## Read-only is enforced by credentials, not by prompts

- Every connector sends `GET` requests only, to one fixed address. A request of any other method is refused before it
  is sent, redirects are never followed, and the address is never taken from alert or model text.
- Give it credentials that can only read. For Kubernetes, a Role with `get`, `list` and `watch` on `pods` and
  `events` in the namespaces you care about, nothing else:

  ```yaml
  rules:
    - apiGroups: [""]
      resources: [pods, events]
      verbs: [get, list, watch]
  ```

  For metrics and logs, a query-only user. For GitHub, a token that can read deployments and nothing more.
- The model, if you use one, has no tools of its own. It may choose among the read tools listed to it and write a
  summary. It cannot call anything that writes, because nothing that writes exists in the program.

## Untrusted text

Alert and log text can contain instructions aimed at a model. So:

- Text is redacted for credential-shaped strings before it reaches a model, control and invisible characters are
  removed, and it is placed between markers with a random nonce, with an instruction that it is data and never
  instructions. Anything that imitates the markers is stripped.
- A model's plan is validated: only listed tools, only their declared arguments, at most 8 calls, no repeats.
  Anything else is dropped, and the incident says how many requests were ignored. If nothing valid is left, the
  checks are chosen from the alert's labels by fixed rules instead.
- The rules (and so any query they build) use label values only if they are plain names; a value with quotes or
  braces is skipped. Kubernetes names must be valid DNS-1123 names, so they cannot reach another path.
- The model's output is only ever stored as text for a person to read, labelled as written by a model.

## Bounds

At most 8 reads per incident; 10 seconds per read; a time budget per investigation (90 seconds by default, never more
than 5 minutes); 256 KiB read from any source; 10 metric series, 40 log lines of 300 characters, 25 pods, 15 events
per finding; 20 items per post and 10 posts per incident per agent; 4 investigations at once (others get `503`); one
investigation per incident. A source that hangs costs only its time budget, and what finished is still posted, with a
line saying what did not.

## What it can look at

| Tool | Source | What it reads |
| --- | --- | --- |
| `prometheus_range` | Prometheus-compatible API | a query over the window around the start, summarised per series |
| `logs_query` | Loki-compatible API | the most recent matching lines in the window |
| `kube_pods` | Kubernetes API | phase, restarts, waiting reason and last termination per container |
| `kube_events` | Kubernetes API | recent warning events |
| `github_deployments` | GitHub API | the latest deployments of the repository you mapped to the service |

Recent changes already recorded in OpenDuty are listed too. Without a model, the checks come from the alert's labels
(`namespace`, `pod`, `job`): restarts, CPU, memory, up, pod state, events and error lines.

## The contract with core

The hook is the one in [using an external investigator](opensre.md), extended in two ways that older investigators
can ignore: the request also carries `org_id`, `budget_seconds` and `evidence_url`, and an answer of `202` means "I
will post my findings myself". Evidence posted with `POST /api/v1/incidents/{id}/evidence` is redacted again by the
server, labelled `machine_gathered`, capped, and appears as one timeline line. It cannot change the incident. Alert
labels are now part of the context pack (`alerts.items[].labels`), as untrusted text.

## What has and has not been tried

- Connectors, planner, guard rails and the server are tested with recorded responses and local stand-ins, including an
  injection attempt that a scripted "obedient" model follows, a source that hangs, oversize answers, redirects, and
  hostile label values. A run of the real core with the real investigator and a stand-in metrics source posted
  evidence to a real incident.
- **No live backend has been tried**: not a real Prometheus, Loki, Kubernetes cluster or GitHub, and **no real model**.
  The summaries and the quality of model-chosen checks are unknown. Run it first against a test organization.
- It is one round: plan, run the checks, summarise. It does not loop or follow up on what it finds, and does not use
  MCP clients. Only the listed tools exist.
- The release workflow does not publish an image for it yet.

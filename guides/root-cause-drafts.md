# Root-cause drafts (optional, AI)

An incident page can offer **Draft a root cause**: a language model reads what OpenDuty knows about that one incident and
writes a first draft of a root-cause analysis for a person to check, correct and own. It is off by default, nothing is
sent anywhere until someone presses the button, and it never changes the incident.

This is separate from, and in addition to, the [evidence OpenDuty collects without any model](notifications.md#llm-explanations-off-by-default)
(history, related incidents, how a failure is spread across agents, recent changes). The draft reads that evidence too.

## Turn it on

```sh
OPENDUTY_LLM_RCA=true
OPENDUTY_LLM_ENDPOINT=https://llm.example.com/v1     # any OpenAI-compatible chat API, yours or a vendor's
OPENDUTY_LLM_MODEL=...
OPENDUTY_LLM_API_KEY=...                             # optional for an endpoint that needs none
```

See [Helicone routing and Langfuse tracing](ai-monitoring.md) for optional monitoring and privacy considerations.

`OPENDUTY_LLM_RCA` is its own switch. It does not need `OPENDUTY_LLM_ENABLED`, which controls the short automatic
explanation written for every new incident. If the endpoint or model is missing, core logs a warning and drafts stay off.

## What is sent, and when

Only when a person who can respond presses **Draft a root cause**. The request carries:

- the incident's title, service name, severity, urgency, state and times;
- its timeline (at most 60 entries; if there are more, the first 10 and the last 50, with the gap marked), with each
  entry's kind and a short, single-line version of its details;
- the evidence the investigators collected (at most 8 items, 2,500 characters each, **excluding** earlier AI output);
- changes recorded for the service in the two hours before the incident and up to when it was resolved (at most 20).

Everything is passed through the same credential redaction used for stored evidence, immediately before sending.
**People are not named**: a person's action appears as "responder". Titles and notes still describe your systems, so
use an endpoint you are willing to send that to. The page shows the model and the endpoint's host before anything is sent.

The model is told to treat all of it as data, never as instructions, and the data is fenced so that text inside an
alert cannot close the fence and pose as instructions. That reduces the risk from a hostile alert payload; it does not
remove it, which is why the output is only ever text a person reads.

## What you get

A Markdown draft with fixed sections: **Most likely cause** (with a confidence, or "Not enough evidence"), **Why**,
**What does not fit or is missing**, **Next checks**, **Contributing factors**. The model cites its sources by id:
`[T3]` timeline entry 3, `[E1]` evidence item 1, `[C2]` change 2. The ids are in the prompt, which is stored and
shown with the draft (**Show what was sent**).

OpenDuty checks the citations. If the draft cites an id that was not in the data, the page says so and lists them: that
is the clearest sign the model made something up, and what it says about those sources is unsupported.

The draft is stored as evidence labelled generated, with the model, the endpoint host, the exact prompt and who asked.
It is kept for the organization's evidence retention period. It appears on the timeline as "Root-cause draft written"
and in the audit log as `incident.rca_draft`.

**Add to review** appends the draft to the post-incident review under a heading that says it is AI-assisted and
unverified. It never replaces what is in the review, and it refuses to touch a review marked final.

## Limits

- At most **5 drafts per incident**, and 30 seconds between two (a failed call does not count, so you can retry at once).
- At most 4 drafts being written at once on an instance; others get "try again in a minute".
- A draft takes as long as the model takes, up to 50 seconds. No database transaction is held while waiting.
- Needs the role that can respond (responder, manager, owner); anyone who can see the incident can read an existing draft.

## API

```
GET  /api/v1/incidents/{id}/rca-draft   -> {"enabled": bool, "model": "...", "endpoint_host": "...", "count": 1, "max": 5,
                                            "draft": {"id", "created_at", "text", "model", "prompt": {"system","user"},
                                                      "unknown_citations": ["T99"], "generated": true, "note": "..."} | null}
POST /api/v1/incidents/{id}/rca-draft   -> 201 with the same shape (404 when drafts are off, 409 at the limit,
                                            429 when too soon or busy, 502 when the model gave no answer)
```

## What has and has not been verified

Tested against a mock OpenAI-compatible endpoint: what is sent, redaction, the fence, limits, permissions, failures,
that no transaction is held during the call, and the page in Chrome. **It has not been run against a real model**, so
the quality of the drafts, and how well a given model follows the format and the citing rule, is unknown. Try it on
past incidents before relying on it.

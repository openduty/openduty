# Public reporter provisioning

From this directory, use Python 3.9+ with only the standard library.

```sh
python3 -B -m unittest -v
python3 provision.py
```

The default plan is offline. All 20 candidates start skipped. No approvals ship here.

## Operator review

1. Create a dedicated, empty OpenDuty organization. Record its UUID as
   `OPENDUTY_PUBLIC_REPORTER_ORG_ID` for both the operator and the core API. Create a
   reporter-only escalation policy with at least one step. Review who will be
   notified by incidents. Reserve the global page slug `openduty-public-reporter`.
2. Enrol exactly three self-managed agents in this org. Give each the string
   label `public_reporter=true` and a distinct `region` label. Verify physical
   placement and independent public egress against provider inventory. Restrict
   egress to public destinations. Labels alone cannot prove geography. Keep one
   active agent per region and freeze enrolment during provisioning. Core counts
   agents, so extra selected agents would invalidate the regional quorum.
3. Review each exact candidate URL for anonymous GET by `OpenDuty-Agent/1`,
   public redistribution, the site's current robots.txt and applicable terms.
   Require explicit permission under both policies for three regions at this
   cadence. Skip any denial, ambiguity, login, challenge, redirect, or endpoint
   that isn't a public homepage or public health page. Never bypass restrictions.
   The script makes no policy requests. Record reviewer, date and evidence
   privately and maintain a complete local JSON approval file. This example
   grants no permission.

```json
{
  "github": {
    "url": "https://github.com/",
    "robots_allowed": false,
    "tos_allowed": false
  }
}
```

Only set both flags to JSON `true` after review. Missing entries, mismatched
URLs and non-boolean grants are skipped. Unknown slugs and duplicate keys abort.
Inspect the offline selection with `python3 provision.py --approvals approvals.json`.

## Live operation after approval only

Set `OPENDUTY_REPORTER_HOST` to the trusted core HTTPS hostname (optional port,
no scheme or path), `OPENDUTY_REPORTER_POLICY_ID` to the policy UUID, and
`OPENDUTY_SESSION` to a short-lived manager session from a secret store.
Keep the session and approval file out of Git. The script pins X-OpenDuty-Org
and checks /api/v1/me. Service creation mints an ingest token which is discarded.

**Applying starts external probes immediately and publishes publicly.**
Run one operator at a time. Substitute the three verified region labels.

```sh
python3 provision.py --approvals approvals.json --verified-regions "$REGION1" "$REGION2" "$REGION3" --apply
```

Each approved service gets one HTTPS GET check with redirects off, a 10 s
timeout, and failure and recovery quorums of two agents. The 150 s interval
allows for scheduler jitter of ±10% (135–165 s per agent in steady state).
Avoid rapid agent restarts because the initial offset is random. Verify three
assignments and fresh results per check, then verify the public components.
Monitor agent placement and permissions continuously.

REST writes commit separately. New pages publish last. Components added to an
already published page appear immediately. On interruption inspect active
checks and rerun with the full approvals. Matching records are reused. The
checks list exposes confirmation quorum only, so audit recovery quorum separately
if adopting existing checks. Resolve conflicts manually. No run prunes resources
or re-enables disabled checks.

On permission loss or region drift, immediately disable affected checks with
`PATCH /api/v1/checks/{id}` and `{"enabled":false}`. Remove their components
with `DELETE /api/v1/status-pages/{id}/components/{service_id}` or unpublish
the page with `POST /api/v1/status-pages/{id}/publish` and `{"published":false}`.
Removing approvals alone does not stop existing probes. An empty selection
does nothing. A partial selection with leftover services blocks further writes.

## Publication scope

Use the existing tenant scope for `OPENDUTY_PUBLIC_REPORTER_ORG_ID` and join
on matching `org_id` throughout. No migration is required.

- `service.slug` is the stable service key (including `x`), with `service.name`
  for display. The exact slug/name/host catalog is `SERVICES` in provision.py.
- `check_def.service_id = service.id`, `name = public-<slug>`, `kind = http`,
  `agent_selector_json = {"public_reporter":"true"}`. States are `unknown`,
  `up`, `partial`, `down`. Each check measures reachability of its listed URL.
  A vendor status homepage responding does not establish API health.
- Provision `status_page.slug = openduty-public-reporter`, `published = true`
  and `audience = public`. Join `status_page_component.page_id = status_page.id`
  and `status_page_component.service_id = service.id`. The component key is
  opaque. The page renders incident state and can show operational before
  any samples arrive. The API includes all published public components in the dedicated org,
  excluding archived services. Missing, disabled or stale checks show unknown.
  Agent display names are public. Use city names and omit internal hostnames.

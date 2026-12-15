# Apply YAML configuration

Use the server binary with the runtime database URL (`OPENDUTY_DATABASE_URL`)
and organization UUID (`--org` or `OPENDUTY_ORG_ID`). Apply the database
migrations first. Both commands use the same tenant transaction. The dry run
prints the planned operations and rolls back.

```sh
openduty apply -f monitoring.yaml --org "$ORG_ID" --dry-run
openduty apply -f monitoring.yaml --org "$ORG_ID"
```

Replace the user UUID with a member of your organization. If you already have
a service, you can omit the policies and services and reference its slug directly.

```yaml
escalation_policies:
  - name: Primary
    steps:
      - target_kind: user
        target_id: 00000000-0000-0000-0000-000000000001
        delay_seconds: 0

services:
  - slug: checkout
    name: Checkout
    policy: Primary
    auto_resolve: true

checks:
  - name: Checkout readiness
    service: checkout
    kind: http
    target: https://shop.example.org/ready
    interval_seconds: 30
    timeout_seconds: 5
    config: {expect_status: [200]}
  - name: Checkout worker
    service: checkout
    kind: docker
    target: worker-1
    agent_selector: {host: jobs1}
  - name: Echo service
    service: checkout
    kind: udp
    target: echo.internal:7
    config: {payload: ping, expect: ping}
  - name: Order broker
    service: checkout
    kind: mqtt
    target: broker.internal:8883
    config: {tls: true}
```

Docker needs one matching [agent with socket access](agents.md). Remove
checks you don't need before applying this example.

## What changes on reapply

* Policy names, service slugs and check names identify resources within the
  organization. Matching resources are updated in place, including those
  created in the UI. A new identity creates another resource. Omitting one
  never deletes it. A failure rolls back the file.
* A policy replaces its ordered steps and `repeat_count` (default 0).
  Use existing user, schedule or automation agent IDs. The last step must
  reach a person or schedule. Open incidents use the new steps on escalation.
* A service sets its name, policy, `auto_resolve` (default true) and
  `runbook_url` (default empty). Archived services are refused. Existing
  tokens are untouched. For a new service, issue a token separately with
  `POST /api/v1/services/{id}/tokens` if it needs to accept alerts.
* Checks replace target, config, agent selector, timing and quorum settings.
  Omitted options use creation defaults, including an empty selector (all
  eligible agents). An existing check keeps its enabled state and, unless
  specified, its `confirm_quorum`. Other supported fields include
  `confirm_window_seconds`, `recovery_quorum` and `recovery_window_seconds`.
  Use a new name to change service or kind.
* Use a single YAML document. Only built-in self-hosted probes without
  credentials are supported. Manage hosted, custom, external and
  credential-bearing checks separately. Keep secrets out of the file.

## Page several responders together

In **Services → New policy**, open **Also page at this step**. Select extra people or schedules. The equivalent YAML for a step that alerts the primary schedule and a second responder together is shown below. Substitute the IDs of your schedule and member.

```yaml
escalation_policies:
  - name: Primary
    repeat_count: 1
    steps:
      - delay_seconds: 0
        target_kind: schedule
        target_id: 00000000-0000-0000-0000-000000000001
        additional_targets:
          - target_kind: user
            target_id: 00000000-0000-0000-0000-000000000002
```

The same `additional_targets` array works on the policy POST and PUT endpoints. A step takes up to 32 distinct targets in total. Automation agents must run alone and a human or schedule step must follow. Omit the array for a single target. Replacing a policy also replaces the entire set of targets.

All schedules resolve at the same instant. An uncovered schedule records a gap and the other targets still receive their pages. Each distinct responder follows their own notification rules once per step per round, even if several targets resolved to them. Acknowledging or resolving cancels pending pages. A send already in progress may still arrive.

Apply migration 0067 and upgrade every timer, watchdog, API and configuration client before enabling multiple targets. Older workers only understand the first destination. The watchdog uses the immediate contact methods of all reachable responders on the first usable human step.

### Round-robin groups

With migration 0070 and upgraded timer workers, set `routing: round_robin`
beside `additional_targets` in the example above, or select **Round robin**
when creating a policy. The default `all` keeps simultaneous delivery.
Grafana OnCall's `notify_person_next_each_time` imports as round robin.

Each committed execution with eligible responders, including a repeat, advances one shared
counter. After resolving schedules and removing duplicates and users without a
notification plan, the worker selects the counter modulo the eligible group
size in declaration order. With stable membership each responder gets one turn
per cycle. Changes in coverage can change the next person. Replacing the policy
resets the counter. Retrying a delivery does not advance it. During a database
outage the watchdog still notifies all reachable fallback responders.

### Slack channel destinations

After migration 0086, upgrade core, timer, watchdog and notify together. Set
the same OPENDUTY_SIGNING_SECRET on core and notify. Managers register a
Slack incoming webhook with POST /api/v1/escalation-channels using a JSON
object with `name` and `url`. GET lists IDs and names. DELETE /api/v1/escalation-channels/{id}
revokes a destination after removing its policy references. Webhook URLs are
encrypted and omitted from listings, exports and queue entries.

Choose Slack channel in the policy editor, or use `target_kind: channel` and
the returned UUID as `target_id` in JSON or YAML. Channels can run alone
before a human step or alongside people and schedules in `all` mode.
They never take a round-robin turn or count as a final human or watchdog
fallback. The watchdog uses immediate human contacts only.

Each distinct channel ID queues one immediate Slack post per step per round
with urgency, title and a link requiring sign-in. There are no responder
action tokens. Channel delivery never waits for a human page or blocks the
next step. Normal incident retries and cancellation apply. A post in flight
can arrive after cancellation, and a retry after an uncertain response can
deliver twice. Register each webhook once. Separate IDs are separate deliveries.

## Manage service ingest tokens

Managers can open **Services → Tokens** to create a separate labeled token for
each integration. Copy the secret when it appears, including when creating a
service in the UI. The active list shows creation time and the last authentication
recorded at most once every five minutes. A dash means no use has been recorded.

For uninterrupted rotation, create a replacement, switch the integration, then
revoke its old token. **Revoke existing tokens** immediately invalidates every
other token for that service. The API lists active metadata with
`GET /api/v1/services/{id}/tokens` and revokes one token with
`DELETE /api/v1/services/{id}/tokens/{token_id}`.

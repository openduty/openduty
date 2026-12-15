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

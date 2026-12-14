# Managing OpenDuty with Terraform

The provider `terraform-provider-openduty` manages three things:

| Resource | What it is |
| --- | --- |
| `openduty_escalation_policy` | Who is paged, in which order, with what delay |
| `openduty_service` | Something that raises alerts and is paged for |
| `openduty_http_check` | A basic HTTP check on a service |

It is a separate Go module in `terraform-provider-openduty/`. It speaks the REST API only: it links no server code
and needs no database access. People, schedules, integrations and the other check kinds are not managed by it; pass
a user's or schedule's id into a step. It is not published to a registry yet, so build it and point Terraform at the
binary:

```sh
cd terraform-provider-openduty && go build -o terraform-provider-openduty .
```

```hcl
# ~/.terraformrc
provider_installation {
  dev_overrides { "openduty/openduty" = "/path/to/terraform-provider-openduty" }
  direct {}
}
```

## Configuration and credentials

```hcl
terraform {
  required_providers { openduty = { source = "openduty/openduty" } }
}

provider "openduty" {}   # everything below can come from the environment
```

| Setting | Environment | Notes |
| --- | --- | --- |
| `endpoint` | `OPENDUTY_URL` | `https://duty.example.com`. Plain `http` is accepted only for localhost, so a credential is never sent in the clear across a network |
| `token` | `OPENDUTY_TOKEN` | a session token, sensitive |
| `email`, `password` | `OPENDUTY_EMAIL`, `OPENDUTY_PASSWORD` | used when no token is given; the provider signs in once per run |
| `organization_id` | `OPENDUTY_ORG` | only when the account belongs to several organizations |

Keep credentials in the environment or a secret store, never in `.tf` files, and do not set `password` from a
variable whose value is in a committed `.tfvars` file. Credentials are marked sensitive, so plans and logs do not
print them, and the provider never writes a request body, header or token to its output. Error messages carry the
server's own text, never the address or the credentials you sent.

**Permissions.** The account needs the administrator role: creating, changing and deleting these objects are
management actions, and reading them is allowed to any member. Use a dedicated account for Terraform. Automation
agent tokens (`odagt_…`) cannot be used: they are deliberately kept away from management routes. An account with
two-factor sign-in cannot be used with `email`/`password`, because a provider cannot answer the second step; use a
dedicated account without it, or a `token`.

## Example

```hcl
variable "oncall_user_id" { type = string }

resource "openduty_escalation_policy" "web" {
  name         = "web"
  repeat_count = 2
  steps {
    target_kind = "user"
    target_id   = var.oncall_user_id
  }
  steps {
    delay_seconds = 600
    target_kind   = "schedule"
    target_id     = "11111111-2222-4333-8444-555555555555"
  }
}

resource "openduty_service" "web" {
  name                 = "Web"
  slug                 = "web"
  escalation_policy_id = openduty_escalation_policy.web.id
  runbook_url          = "https://runbooks.example.com/web"
}

resource "openduty_http_check" "web" {
  service_id       = openduty_service.web.id
  name             = "Web home page"
  target           = "https://www.example.com/"
  interval_seconds = 60
  keyword          = "Sign in"
}

output "ingest_token" {
  value     = openduty_service.web.ingest_token
  sensitive = true
}
```

## Import

Each resource imports by its id (the id is in the address bar of its page and in the API):

```sh
terraform import openduty_escalation_policy.web <id>
terraform import openduty_service.web <id>
terraform import openduty_http_check.web <id>
```

## What forces a replacement, and what does not

| Change | Effect |
| --- | --- |
| policy name, repeat count, steps | in place (the server replaces the steps together) |
| service name, escalation policy, auto-resolve, runbook link | in place |
| service `slug` | **replaces** the service |
| check name, interval, timeout, method, keyword, enabled | in place |
| check `target` or `service_id` | **replaces** the check |

## Limitations to know about

- **History blocks deletion.** A service that has incidents or alerts is kept, and so is a policy that a service or
  an incident used, because incidents keep the policy they were paged with. `terraform destroy` then reports the
  server's reason. Archive the service in OpenDuty and run `terraform state rm`, or leave it.
- **The ingest token is shown once.** It is stored in the Terraform state, which therefore needs the same protection
  as the token itself. An imported service has none; rotate it in OpenDuty if you need it in Terraform.
- **A changed policy reaches open incidents** when they next escalate; pages already sent are not recalled.
- **Checks keep credentials out of Terraform.** `openduty_http_check` has no header, password or token settings, so
  none can reach the state. Checks that need credentials, and other kinds (TCP, DNS, TLS, journeys, hosted
  locations, quorum), are created in the interface or the API; if you import one that is not an HTTP check, the
  provider refuses. Credentials already set on a managed check are left alone by updates.
- **Drift.** `terraform plan` shows a hand edit of any attribute above and puts it back on apply; an object deleted
  by hand is created again. Settings the provider does not manage are neither read nor changed.
- **Names are unique.** A name another policy, service or check already has is refused by the server.

## Acceptance tests

`terraform-provider-openduty/scripts/acceptance.sh` builds the server from the checkout, creates a throwaway
database on a Postgres you point it at (see the comments in the script), starts the server on a free port with a
generated administrator password, runs the tests with a real `terraform`, then drops the database and stops the
server. They cover create, an empty second plan, import of each resource, drift of two attributes and its repair,
in-place updates, a replacement-forcing change, objects deleted by hand, the server's refusal reaching the plan, a
wrong password, and teardown. Around all of it they keep an unrelated policy, service and check, and verify they are
unchanged at the end. The `terraform-provider` job in CI runs them on every push.

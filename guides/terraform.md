# Managing OpenDuty with Terraform

The provider `terraform-provider-openduty` manages three things:

| Resource | What it is |
| --- | --- |
| `openduty_escalation_policy` | Who is paged, in which order, with what delay |
| `openduty_service` | Something that raises alerts and is paged for |
| `openduty_http_check` | A basic HTTP check on a service |

The [Terraform provider](https://github.com/openduty/terraform-provider-openduty)
has its own repository and release cycle. It uses the REST API of an existing
OpenDuty server. The minimum compatible server release is **v0.1.0**. Pin the Linux agent to the same tag.

Follow the [installation and configuration guide](https://github.com/openduty/terraform-provider-openduty#local-installation)
for development builds, credentials, examples and import instructions. The
provider address remains `openduty/openduty`.

## Install an agent on Linux

The [agent module](https://github.com/openduty/terraform-provider-openduty/tree/main/modules/agent)
installs a verified agent binary on an existing systemd host over SSH. It uses
a single-use enrolment token and requires Terraform 1.10 or later. See the
[agent guide](agents.md) for labels, TLS and revocation.

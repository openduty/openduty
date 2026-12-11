# Hosted locations

A hosted location is a shared agent run by whoever operates your OpenDuty. It checks your **public** sites
and servers from outside your network, so you don't have to run an agent just to answer "is my website up
from the internet?". Your own agents (inside your network, seeing only your data) work exactly as before.

## For users

1. **Agents → Hosted locations**: turn on the locations you want (up to 5).
2. When you create a check, choose **Run from**: one location, or all the ones you turned on.

Or with the API:

```sh
curl -X PUT https://duty.example.com/api/v1/hosted/locations/eu-west \
  -H "Authorization: Bearer $TOKEN" -d '{"enabled":true}'

curl -X POST https://duty.example.com/api/v1/checks -H "Authorization: Bearer $TOKEN" \
  -d '{"service_id":"…","name":"site","kind":"http","target":"https://example.com",
       "agent_selector":{"hosted_location":"eu-west"}}'
```

`{"hosted":"true"}` selects every location you turned on; `{"hosted_location":"<slug>"}` selects one.

### Verify your domain first

Shared agents only check domains you have shown you control. On **Agents → Domains** add the domain, publish
the TXT record shown (name `_openduty-verify.<domain>`, value `openduty-verify=<token>`), and press **Verify**.
A verified domain covers its subdomains, so verifying `example.com` covers `www.example.com`. IP addresses
can't be verified, so hosted checks use domain names. Checks on your own agents are not affected.

```sh
curl -X POST https://duty.example.com/api/v1/hosted/domains -H "Authorization: Bearer $TOKEN" -d '{"domain":"example.com"}'
# publish the TXT record from the answer, then:
curl -X POST https://duty.example.com/api/v1/hosted/domains/example.com/verify -H "Authorization: Bearer $TOKEN"
```

A domain that hosted checks use can't be removed until they are deleted. Up to 20 domains per organization.
Verification is checked when a check is created and the domain is not re-checked afterwards.

### What hosted locations will and won't do

- **Public addresses only.** Loopback, private ranges, link-local (including cloud metadata addresses),
  carrier-grade NAT and other reserved ranges are refused. This is enforced at connection time on the address
  actually dialled, so DNS tricks and redirects to internal addresses are refused too. For private targets, use
  your own agent.
- **Kinds.** `host` (machine usage) and `libp2p` can't run from hosted locations, and neither can DNS checks
  with custom resolvers.
- **Limits.** At most once a minute per check, 25 hosted checks per organization, 5 locations per organization.
- **Isolation.** Each organization gets its own agent identity at the location. It only receives that
  organization's checks, and results are stored under that organization alone. Turning a location off revokes
  that identity and the location deletes its state for you. Customers can't give their own agents the
  `hosted` or `hosted_location` labels.
- If you turn a location off, checks that use it stop, and the response says how many were using it.

## For operators

Each location is one `openduty-agent` process in hosted mode. Core knows the locations by slug, display name
and the **SHA-256 of a token** (the token itself never goes in core's configuration):

```sh
TOKEN=$(openssl rand -hex 32)
echo -n "$TOKEN" | shasum -a 256          # the hash goes into core's configuration

# core
OPENDUTY_HOSTED_LOCATIONS='eu-west|Frankfurt|<sha256 of its token>;us-east|Virginia|<sha256>'

# the agent at that location
OPENDUTY_HOSTED_API=https://duty.example.com OPENDUTY_HOSTED_TOKEN=$TOKEN OPENDUTY_HOSTED_LOCATION=eu-west \
  openduty-agent --server duty.example.com:9090 --state-dir /var/lib/openduty-hosted
```

Slugs are 2–24 characters of `a-z`, `0-9`, `-`. A bad value stops core from starting.

### Adding a location without a restart

Put the locations in a file instead and point core at it:

```sh
OPENDUTY_HOSTED_LOCATIONS_FILE=/etc/openduty/locations     # used instead of OPENDUTY_HOSTED_LOCATIONS
```

```
# slug|Display name|sha256 of the token      (one per line; lines starting with # are comments)
eu-west|Frankfurt|<sha256>
us-east|Virginia|<sha256>
```

Core looks at the file every 5 seconds and picks up a change on its own: a new location appears in every
organization's list, and a removed one stops being offered and its token stops working. A file that does not
parse is ignored and logged (`hosted locations file not reloaded`), and the previous list stays in force. The
file must be valid when core starts. In Kubernetes, mount it from a ConfigMap or Secret (those update in
place; allow a minute for the mount to refresh).

### Limits per organization

| Setting | Default | What it caps |
| --- | --- | --- |
| `OPENDUTY_HOSTED_MAX_LOCATIONS` | 5 | locations one organization can turn on |
| `OPENDUTY_HOSTED_MAX_CHECKS` | 25 | checks one organization can run from hosted locations |
| `OPENDUTY_HOSTED_MAX_DOMAINS` | 20 | verified domains one organization can hold |

Each is a whole number from 1 to 1000; anything else stops core from starting, so a typo cannot lift a cap by
accident. Raising them is a capacity decision: a check that runs from N locations produces N results per
interval (see [check capacity](check-capacity.md)), so locations × checks × organizations is what your database
and agents have to carry. The minimum interval for hosted checks stays at 60 seconds.

Domain verification is on by default. An operator who trusts all users (a private install) can turn it off
with `OPENDUTY_HOSTED_VERIFY_DOMAINS=false`; the address filter stays on either way.

How it works: every 30 seconds the location asks core which organizations turned it on, and for each new one
requests a single-use enrolment and enrols as an ordinary agent of that organization (name `hosted-<slug>`,
labels `hosted=true`, `hosted_location=<slug>`). One state directory per organization sits under `--state-dir`.
The location's token can do two things only: list its tenants and request their enrolments. Nothing a
location is told lets it do more than run those organizations' checks.

Run the location's host with outbound access only; it needs no inbound ports. Treat it as running other
people's target URLs: keep it in a network that has no route to anything internal, as a second line behind
the address filter.

## Not covered yet

- Per-plan quotas: the limits are the same for every organization on the instance.
- Domains are not re-verified over time: a domain that is later sold keeps working for existing checks.

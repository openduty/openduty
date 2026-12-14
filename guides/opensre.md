# Using OpenSRE alongside OpenDuty

[OpenSRE](https://www.opensre.com/) is an open-source (Apache-2.0) SRE agent that
investigates alerts. OpenDuty does not bundle it and does not let any model
decide who gets paged. The two connect through one small, one-way contract:

1. An incident opens and is **paged immediately** on facts alone.
2. Shortly after, OpenDuty POSTs a redacted summary of the incident to your
   investigator URL, signed with a shared secret.
3. The investigator answers `{ "summary": "...", "details": { ... } }`.
4. OpenDuty stores that as redacted evidence and adds the summary to the
   timeline and to later pages. It never executes anything the response
   contains and the response cannot change incident state.

If the investigator is down, slow or wrong, nothing about paging changes.

## Configure

```sh
OPENDUTY_INVESTIGATOR_URL=https://sre-agent.internal.example/investigate
OPENDUTY_INVESTIGATOR_SECRET=<random string>
OPENDUTY_INVESTIGATOR_LABEL=opensre          # evidence is recorded as "external:opensre"
```

## The contract

Request: `POST <URL>` with JSON `{incident: {id, title, service, source, state, urgency, triggered_at}, prior_evidence: [{investigator, body}]}`.
Headers: `X-OpenDuty-Timestamp` (unix seconds) and
`X-OpenDuty-Signature: sha256=<hex HMAC-SHA256(secret, timestamp + "." + body)>`.
Verify the signature and reject old timestamps.

Response: HTTP 200 with `{summary, details?}` (`summary` is cut to 500 chars;
the whole response is capped at 64 KB). HTTP 204 means "nothing to add".

## Things to decide before you connect it

- **Data leaves your network.** OpenDuty redacts credential-shaped strings
  before sending, but titles and prior evidence still describe your systems.
  Host the investigator yourself if that matters.
- **Telemetry.** Check the investigator's own telemetry settings; OpenDuty
  itself sends none.
- **Remediation.** Some agents can act on systems. Keep that behind its own
  approvals; OpenDuty's side of the contract is read-only by design.
- This integration is specified and tested against a mock investigator. It has
  not been run against a live OpenSRE deployment.
- A reference investigator that fits this contract and posts its findings later is described in [the first-responder investigator](investigator.md).

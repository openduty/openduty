# Threshold approval and decentralized incident distribution

**Decision at `413a00f` — defer both.** Keep the [single-issuer feed](signed-incidents.md)
and existing delivery paths. [#167](https://github.com/openduty/openduty/issues/167)
is an evaluation after deployment. This document grants no approval to enable a mode.

## Evidence and missing operator input

- [#163](https://github.com/openduty/openduty/issues/163) requires reviewed public
  content and durable retries. [Publication](../internal/api/broadcast.go)
  takes one publisher's attestation and stores one signature. Reusing the event ID
  with another key conflicts, even for identical bytes.
- [#166](https://github.com/openduty/openduty/issues/166) requires opt-in consumption,
  verification before routing and persistent replay protection. Treat this as a
  prerequisite contract. Consumer deployment and behavior remain unverified here.
- The three issue bodies and their comment threads provide no deployment report,
  operator request for split authority, measured delivery failure or paging budget.
  Implementation and fixture coverage alone cannot establish demand.

After deployment, record a dated, consented, redacted reference for each report,
the operator role, affected workflow, workaround and observed impact. For approval,
ask who must independently authorize openings, updates and resolutions, who must
verify that approval, and how long on-call staff can wait with one approver absent.
For delivery, measure missed or late events after retries and catch-up, distinguish
origin failure from subscriber outages, and record acceptable lag, retention and
audience. Reopen each decision separately when a documented failure or governance
requirement survives the simpler option below.

## Approval options for review

For internal separation of duties, evaluate a private approval log before the
existing signing transaction. It preserves v1 clients and hides reviewer identities.
Subscribers still trust the issuer and a compromised signing service can bypass it.
If subscribers need proof, evaluate a separately versioned set of independent
signatures. It exposes membership and increases verification work. A threshold
key could hide participants behind one signature but requires share provisioning,
recovery and rotation. A v1 verifier cannot infer who participated.

Candidate rules for independent approvals, with **2 of 3 illustrative only**:

1. Independently pin a versioned roster, threshold and principal-to-key bindings.
   Require distinct custodians. Two keys under the same server secret offer no
   protection against compromise of that server.
2. Bind every vote to a distinct approval purpose, policy version and exact
   canonical payload hash, including issuer, network, event, expiry and predecessor.
   Count each eligible principal once across aliases, rotations and schemes.
   Never combine revisions or count ordinary v1 signatures as approval votes.
3. Recheck authorization, quorum, freshness and stream head atomically at commit.
   Invalidate pending votes on policy change. If quorum is unavailable, hold
   publication and escalate privately. Never lower the threshold on timeout.
   Two competing 2-of-3 sets can share one dishonest voter. Quorum alone cannot
   serialize the stream.
4. Follow [key lifecycle rules](signed-incidents.md#organization-signing-keys).
   Retired keys serve authenticated history only. Remove revoked votes even
   from backdated history, retain revocations across refreshes and recompute
   quorum under the event's authenticated policy. Hold live actions on stale
   trust, lost quorum or broken ancestry. Flag affected prior actions for
   reconciliation without replaying or automatically undoing pages. Review
   who can replace a roster and how to recover trust after compromise.

## Distribution options for review

First measure HTTPS polling plus webhook retries. A separately hosted read-only
mirror could serve already published envelopes during origin downtime. It cannot
create new updates or guarantee current revocations. Peer distribution could
reduce dependence on one host but adds discovery, abuse controls and partition
recovery. Peers can observe subscriptions and correlate organization IDs, timing
and signer identities. Copies may outlive deletion or revocation. Require explicit
consent to redistribution and review retention, traffic limits and metadata exposure.
Only reviewed public envelopes qualify. Exclude private hooks, secrets and notes.

Treat every path as untrusted. Preserve exact envelope bytes and independently
refresh trust. A relay, content hash or transport HMAC supplies no issuer authority.
For each opted-in tenant, enforce pinned issuer, network, key and scheme before
routing. Share durable issuer/event deduplication across paths within that tenant.
Atomically advance the incident chain and record routing intent once. Buffer gaps
within bounds, fetch and authenticate missing history, and suppress expired actions.
Quarantine conflicting histories for reconciliation. Never pick a fork by relay
count. Resolution is terminal. Imported events must never trigger republication
or reach another tenant. A relay cursor cannot replace signed sequence checks.

## Test evidence and release gate

Run `go test ./internal/broadcast` offline with the disposable
[opening](../internal/broadcast/testdata/opened.json), [EIP-712](eip712.md)
and [ADR-36](adr36.md) vectors. `TestOneKeyAcrossSchemes` shows why two valid
signatures can represent one key. These tests cover v1 primitives only.

Before enabling **either** new mode, require a reviewed design covering the
threat model, trust recovery, privacy, availability targets, version negotiation,
downgrade rejection and rollback. Require reviewed, reproducible executable
vectors with exact bytes, pinned trust snapshots, clock, initial state and expected
durable effects, checked by independent implementations. Include these cases for
the relevant mode in addition to the v1 suite.

| Candidate input | Required outcome |
|---|---|
| A and B approve the same fresh opening under one 2-of-3 policy | One publication in either vote order |
| A twice, A with an alias, or A and B on different summaries or policy versions | No quorum |
| A and B pending, B revoked before commit, or trust refresh unavailable | Hold even with an earlier signed timestamp |
| A, B and C in history, B revoked, then C revoked | Two votes remain after the first revocation, flag lost quorum after the second |
| Same valid event via two paths concurrently and again after restart | One routing intent per authorized tenant, zero onward publications |
| Resolution arrives before opening, then expired opening arrives | Authenticate history without paging the opening, apply fresh resolution only in order |
| Conflicting successors, wrong network, unpinned issuer, altered bytes or post-resolution update | No further automatic action on that input |
| Required approval proof stripped to v1 or unknown version offered | Reject without fallback |

# Celestia and Cosmos Hub monitoring

Apply migration 0100 and install protocol 11 agents. Celestia retains its kind minimum of 8. Core 11 accepts agent protocols 9 through 11. In **Checks → New check**, select a service with a paging policy. Create separate checks for signing and sync so an incident identifies which failed. Use only public consensus addresses. No signing key is needed.

## Validator signing

Choose `celestia_validator` and enter the consensus address from the validator's RPC `/status` field `result.validator_info.address` (40 hex digits) or its `celestiavalcons` address. For Cosmos Hub (cosmoshub-4), choose `cosmos_validator` and use consensus hex or `cosmosvalcons`. A staking operator address won't work.

The agent reads canonical commits through the height just before the reference tip. In each location's history, S means signed the block, M means absent, N means voted nil and I means outside the active set. The agent trusts the RPC's commit data. It does not independently verify cryptographic signatures.

- Five consecutive absences fail the check by default. Change `missed_blocks` to a value from 1 to 20. Leaving the active set also fails. Recovery from either requires three consecutive block signatures.
- Once 100 active heights are available, fewer than `min_signed_percent` signatures (default 95) also fails. A nil vote interrupts the absence streak but does not count as a block signature.
- Configure REST for jail period, tombstone and slashing counter checks. Set `missed_window_limit` to fail at that many slashing window misses.

Each agent keeps its own history in memory. On startup or after a gap over 40 heights it samples the latest three heights or the configured absence threshold, whichever is larger. Short outages that recover between polls can go unpaged. Use a short interval on your own agents for earlier detection.

## Consensus node sync

Choose `celestia_node` and supply an HTTP(S) RPC origin such as `http://127.0.0.1:26657`. For a private node, select your own agent with labels matching its network location. Loopback refers to the agent's network namespace. Keep private RPCs private.

The check fails if the node reports catching up, lags by at least `max_lag` blocks (default 15), or has a head at least `max_age_seconds` old (default 60). Set `min_peers` only if the node exposes `/net_info`.

## Interpreting failures

An unavailable, catching-up or stale reference produces an observation error. The location shows the error, and the sample contributes neither a failure nor a recovery vote or uptime measurement. The last valid vote ages out under the usual quorum windows. A missing validator requires a complete active set at the commit height and counts as a failure. Normal check confirmation and service escalation rules apply.

Celestia defaults to https://public-endpoint.celestia-mainnet.quiknode.pro for RPC and, when a slashing threshold is set, REST. Set `OPENDUTY_CELESTIA_RPC` and `OPENDUTY_CELESTIA_REST` on each agent to use independent providers. Multiple regions sharing one endpoint can all fail together. Use a different reference from the node being monitored. Signing needs JSON-RPC batch support and historical validator sets.

For Cosmos Hub set `OPENDUTY_COSMOS_RPC` and optionally `OPENDUTY_COSMOS_REST`. Cosmos Hub has no default provider. Each chain's RPC variable takes one HTTP(S) origin or a comma-separated list in priority order. Put independent providers first in different locations. Attempts share the check timeout. A bad status, stale tip, wrong chain, or unusable commit batch advances to the next origin. A confirmed validator failure ends the search. REST takes one origin per chain and must serve Cosmos SDK node_info and slashing signing_infos. A configured REST failure makes the observation unavailable.

## One-off website lookup

Set the same environment variables on the API server. Send an unauthenticated GET to the following path. The server uses public addresses only, rejects caller-supplied providers, and creates no check, assignment or incident. The limit is 60 requests per minute per server with an eight-second deadline.

```http
GET /api/v1/public/validator?chain=celestia&address=A6AE5A4868BE44FF6BBA721467406E75F641C698
```

Use exactly one `chain` (celestia or cosmoshub-4) and one `address` in the formats above. An illustrative 200 response follows.

```json
{"ok":true,"error":"","detail":{"chain":"celestia","network_height":501,"height":500,"window_size":5,"votes":"SMSSS","signed":4,"last_signed":500,"missed":0,"missed_blocks":1,"jailed":null}}
```

The lookup samples up to five recent commits. `missed` counts consecutive absences and `missed_blocks` counts all absences in the sample. With REST, `window_missed` reports the separate chain counter and `jailed` indicates a future jailed_until or tombstone. Null means unknown. This does not query staking status.

- 200 includes observed failures with `ok=false` and an error. `detail.missing=true` means outside the active set.
- 503 means observation unavailable with `detail.observation_error=true`. A stale or syncing final reference sets `detail.stale=true`. `reference_failures` counts unsuccessful attempts, including before successful failover.
- 400 means invalid input and 429 means rate limited. Both return an error string in `error`.

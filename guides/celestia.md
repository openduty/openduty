# Celestia mainnet monitoring

Upgrade core through migration 0092 and install protocol 8 agents. In **Checks → New check**, select a service with a paging policy. Create separate checks for signing and sync so an incident identifies which failed. Use only public consensus addresses. No signing key is needed.

## Validator signing

Choose `celestia_validator` and enter the consensus address from the validator's RPC `/status` field `result.validator_info.address` (40 hex digits) or its `celestiavalcons` address. A staking operator address won't work.

The agent reads canonical commits through the height just before the reference tip. In each location's history, S means signed the block, M means absent, N means voted nil and I means outside the active set. The agent trusts the RPC's commit data. It does not independently verify cryptographic signatures.

- Five consecutive absences fail the check by default. Change `missed_blocks` to a value from 1 to 20. Leaving the active set also fails. Recovery from either requires three consecutive block signatures.
- Once 100 active heights are available, fewer than `min_signed_percent` signatures (default 95) also fails. A nil vote interrupts the absence streak but does not count as a block signature.
- Set `missed_window_limit` to check the chain's slashing counter, jail period and tombstone flag when participation is otherwise healthy. This requires a Cosmos REST endpoint.

Each agent keeps its own history in memory. On startup or after a gap over 40 heights it samples the latest three heights or the configured absence threshold, whichever is larger. Short outages that recover between polls can go unpaged. Use a short interval on your own agents for earlier detection.

## Consensus node sync

Choose `celestia_node` and supply an HTTP(S) RPC origin such as `http://127.0.0.1:26657`. For a private node, select your own agent with labels matching its network location. Loopback refers to the agent's network namespace. Keep private RPCs private.

The check fails if the node reports catching up, lags by at least `max_lag` blocks (default 15), or has a head at least `max_age_seconds` old (default 60). Set `min_peers` only if the node exposes `/net_info`.

## Interpreting failures

Both checks fail if the reference is unavailable, catching up or stale. Inspect the error and per-location heights before attributing an outage to the validator. Normal check confirmation and service escalation rules apply.

Agents default to https://public-endpoint.celestia-mainnet.quiknode.pro for both RPC and REST. Set `OPENDUTY_CELESTIA_RPC` and `OPENDUTY_CELESTIA_REST` on each agent to use independent providers. Multiple regions sharing one endpoint can all fail together. Use a different reference from the node being monitored. Signing needs JSON-RPC batch support and historical validator sets.

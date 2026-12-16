# Off-chain incident signatures with Cosmos ADR-36

Use a dedicated raw 32-byte big-endian secp256k1 private scalar in [1, n−1],
where n is the curve order. Never use a validator or funded wallet key.
These functions perform no chain submission or delivery.

## Sign bytes

`SignADR36` runs `PublicationBytes` on the [v1 announcement](signed-incidents.md).
Encode those exact bytes as standard padded Base64 (DATA). Substitute DATA
and the lowercase Bech32 account address (ADDRESS) into this compact UTF-8
[Amino sign document](https://github.com/cosmos/cosmos-sdk/blob/main/docs/architecture/adr-036-arbitrary-signature.md)
in the order shown, without a trailing newline.

```json
{"account_number":"0","chain_id":"","fee":{"amount":[],"gas":"0"},"memo":"","msgs":[{"type":"sign/MsgSignData","value":{"data":"DATA","signer":"ADDRESS"}}],"sequence":"0"}
```

Hash once with SHA-256 and sign with secp256k1 ECDSA. The signature is
64 bytes, big-endian r followed by s, each padded to 32 bytes. Require
1 ≤ r < n and 1 ≤ s ≤ floor(n/2). Omit DER and recovery headers.
The empty chain ID is fixed. The signed payload binds the issuer and full
network identifier, including either `cosmos:` or `eip155:`.

## Verification

Pin the expected issuer, network and authorized signer independently.
`CosmosAddress` encodes RIPEMD-160(SHA-256(compressed public key)) with
original Bech32. Require a valid 33-byte compressed point. This profile
accepts prefixes matching `^[a-z][a-z0-9]{0,50}$` to fit the 90-character
address limit. The prefix identifies the signer format independently of
the incident network.

Use `Parse` on received bytes. `VerifyADR36` reconstructs the exact address
from its prefix and the supplied public key, then checks the signature over
the canonical announcement without applying current disclosure or time
rules. For live events call `CheckNext` and atomically persist accepted IDs
and sequence as described in the v1 guide.

Run `go test ./internal/broadcast` against the [CosmJS vector](../internal/broadcast/testdata/adr36.json).
The [generator](../internal/broadcast/testdata/adr36.cjs) uses a public
test scalar of 32 repeated 0x01 bytes and the v1 opening fixture.

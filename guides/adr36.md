# OpenDuty ADR-36 v1

Use a dedicated incident key. Never sign with a consensus or treasury key.
Derive a Bech32 account address using RIPEMD-160 of SHA-256 of the compressed
secp256k1 public key. Configure a lowercase prefix of 1–51 ASCII letters or
digits starting with a letter. Pin both the prefix and public key.

Use the following compact, sorted Amino JSON with no trailing newline.
Replace DATA with standard padded base64 of the exact
[canonical announcement](signed-incidents.md). Replace ADDRESS with the
derived lowercase address.

```json
{"account_number":"0","chain_id":"","fee":{"amount":[],"gas":"0"},"memo":"","msgs":[{"type":"sign/MsgSignData","value":{"data":"DATA","signer":"ADDRESS"}}],"sequence":"0"}
```

Hash these UTF-8 bytes once with SHA-256. Sign the digest directly and
concatenate 32-byte big-endian r and low s. The empty chain ID is required.
The payload binds the issuer and network for both network families.

The [fixture](../internal/broadcast/testdata/adr36.json) uses
[opened.json](../internal/broadcast/testdata/opened.json), prefix `cosmos`
and disposable private scalar 1. It was generated with JSON.stringify,
ethers 6.15 sha256 and SigningKey.sign, dropping the recovery byte.
Run `go test ./internal/broadcast -run TestADR36`. Check issuer, network,
pins, revocation and live history separately.

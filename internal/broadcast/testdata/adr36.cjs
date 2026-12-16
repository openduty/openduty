// Run with @cosmjs/amino 0.34.0 and redirect stdout to adr36.json.
const { readFileSync } = require("node:fs");
const { Secp256k1Wallet, makeSignDoc, serializeSignDoc } = require("@cosmjs/amino");

(async () => {
  const wallet = await Secp256k1Wallet.fromKey(Buffer.alloc(32, 1));
  const [{ address }] = await wallet.getAccounts();
  const data = readFileSync(__dirname + "/opened.json").toString("base64");
  const msg = { type: "sign/MsgSignData", value: { signer: address, data } };
  const doc = makeSignDoc([msg], { gas: "0", amount: [] }, "", "", 0, 0);
  const { signature } = await wallet.signAmino(address, doc);
  console.log(JSON.stringify({
    address,
    publicKey: signature.pub_key.value,
    signature: signature.signature,
    signBytes: Buffer.from(serializeSignDoc(doc)).toString(),
  }, null, 2));
})();

package check

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"

	"github.com/cosmos/btcutil/bech32"
)

func CelestiaAddress(target string) (string, string, error) {
	return ValidatorAddress("celestia_validator", target)
}

func ValidatorAddress(kind, target string) (string, string, error) {
	hrp := "celestiavalcons"
	if kind == "cosmos_validator" {
		hrp = "cosmosvalcons"
	} else if kind != "celestia_validator" {
		return "", "", fmt.Errorf("unsupported validator network")
	}
	if len(target) > 90 {
		return "", "", fmt.Errorf("consensus address too long")
	}
	b, err := hex.DecodeString(target)
	if err != nil {
		var prefix string
		prefix, b, err = bech32.DecodeToBase256(target)
		if prefix != hrp {
			b = nil
		}
	}
	if err != nil || len(b) != 20 {
		return "", "", fmt.Errorf("use a 40-digit consensus hex address or %s address", hrp)
	}
	addr, err := bech32.EncodeFromBase256(hrp, b)
	return strings.ToUpper(hex.EncodeToString(b)), addr, err
}

func CelestiaNode(target string) error {
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.Path != "" && u.Path != "/" {
		return fmt.Errorf("use a consensus node HTTP(S) RPC origin without credentials, path or query")
	}
	return nil
}

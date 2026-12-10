package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/openduty/openduty/internal/relay"
)

// runPushRegister implements `openduty push register`: create (or reuse) this
// instance's signing key and register it with a push relay.
func runPushRegister(args []string) int {
	fs := flag.NewFlagSet("push register", flag.ContinueOnError)
	url := fs.String("relay", "", "relay base URL")
	keyFile := fs.String("key-file", "openduty-push.key", "path of the instance's Ed25519 key (created, mode 0600, if absent)")
	instance := fs.String("instance-id", "", "opaque instance id (default: random)")
	org := fs.String("org-id", "", "organisation id this instance represents")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *url == "" || *org == "" {
		fmt.Fprintln(os.Stderr, "usage: openduty push register --relay URL --org-id UUID [--key-file PATH] [--instance-id ID]")
		return 2
	}
	key, err := relay.LoadOrCreateKey(*keyFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	id := *instance
	if id == "" {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		id = "od-" + hex.EncodeToString(b)
	}
	c := &relay.Client{BaseURL: *url, InstanceID: id, Key: key}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := c.Register(ctx, *org); err != nil {
		fmt.Fprintln(os.Stderr, "registration failed:", err)
		return 1
	}
	fmt.Printf("registered. Add to the environment of openduty and openduty-notify:\n  OPENDUTY_PUSH_RELAY_URL=%s\n  OPENDUTY_PUSH_INSTANCE_ID=%s\n  OPENDUTY_PUSH_KEY_FILE=%s\n", *url, id, *keyFile)
	fmt.Println("public key:", fmt.Sprintf("%x", key.Public().(ed25519.PublicKey)))
	return 0
}

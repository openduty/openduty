package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/openduty/openduty/internal/webpush"
)

// runWebPush implements `openduty webpush keygen`: it makes the VAPID key that identifies this
// instance to browsers' push services.
func runWebPush(args []string) int {
	if len(args) == 0 || args[0] != "keygen" {
		fmt.Fprintln(os.Stderr, "usage: openduty webpush keygen [--out PATH]")
		return 2
	}
	fs := flag.NewFlagSet("webpush keygen", flag.ContinueOnError)
	out := fs.String("out", "openduty-webpush.pem", "where to write the private key (mode 0600; an existing file is never overwritten)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	pemKey, err := webpush.GenerateKey()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// O_EXCL: replacing a key would silently orphan every browser subscribed with the old one.
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if _, err := f.Write(pemKey); err != nil {
		_ = f.Close()
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := f.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	key, _ := webpush.ParseKey(pemKey)
	c := &webpush.Config{Key: key}
	fmt.Printf("Wrote %s (keep it secret and back it up).\n\nSet on openduty and openduty-notify:\n  OPENDUTY_WEBPUSH_KEY_FILE=%s\n  OPENDUTY_WEBPUSH_SUBJECT=mailto:you@example.com   (or an https URL where the push services can reach you)\n\nApplication server key (public, browsers use it): %s\n", *out, *out, c.PublicKey())
	return 0
}

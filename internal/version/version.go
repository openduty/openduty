// Package version holds the single version shared by all three artifacts.
package version

// Version is overridden at build time via -ldflags "-X .../internal/version.Version=...".
var Version = "0.0.0-dev"

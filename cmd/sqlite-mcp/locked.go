//go:build locked

package main

// locked builds read one config, which only root can change. Every signed
// build is locked: see .goreleaser.yaml.
const locked = true

//go:build !linux

package main

import "io"

// discardTyped has nothing to do outside Linux, where the installer image's
// consoles are.
func discardTyped(io.Reader) {}

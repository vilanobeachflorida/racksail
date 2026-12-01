//go:build !linux && !darwin

package main

import (
	"context"
	"fmt"
	"runtime"
	"time"
)

// sampleMemory has no way to read a process's memory on this system.
func sampleMemory(context.Context, int, time.Duration) (sample, error) {
	return sample{}, fmt.Errorf("the harness can't measure a process's memory on %s; run it on Linux or macOS", runtime.GOOS)
}

package main

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"time"
)

// sampleMemory reads the physical footprint of process pid at the end of
// window. macOS counts memory its own way, pages of the executable it had
// to relocate and compressed memory among it, so the footprint is reported
// but not held to a budget set for Linux servers.
func sampleMemory(ctx context.Context, pid int, window time.Duration) (sample, error) {
	if err := sleep(ctx, window); err != nil {
		return sample{}, err
	}
	out, err := exec.CommandContext(ctx, "vmmap", "--summary", strconv.Itoa(pid)).Output()
	if err != nil {
		return sample{}, fmt.Errorf("vmmap --summary %d: %w", pid, err)
	}
	n, err := footprint(string(out))
	if err != nil {
		return sample{}, err
	}
	return sample{
		Bytes: n, Method: "physical footprint",
		Why: "the budget is for Linux, where Racksail's servers run, and macOS counts memory differently",
	}, nil
}

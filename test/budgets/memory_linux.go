package main

import (
	"context"
	"fmt"
	"os"
	"time"
)

// sampleMemory measures the working set of process pid over window:
// clearing its pages' referenced bits starts the window, so of the files it
// maps only what it touches while idle counts.
func sampleMemory(ctx context.Context, pid int, window time.Duration) (sample, error) {
	dir := fmt.Sprintf("/proc/%d", pid)
	referenced := os.WriteFile(dir+"/clear_refs", []byte("1"), 0) == nil
	if err := sleep(ctx, window); err != nil {
		return sample{}, err
	}
	f, err := os.Open(dir + "/smaps")
	if err != nil {
		return sample{}, err
	}
	defer f.Close()
	n, err := workingSet(f, referenced)
	if err != nil {
		return sample{}, err
	}
	s := sample{
		Bytes:    n,
		Method:   fmt.Sprintf("working set: anonymous memory and the file pages touched over %s", window),
		Enforced: true,
	}
	if !referenced {
		s.Method = "resident memory, every page of it, as the referenced bits couldn't be cleared"
	}
	return s, nil
}

package hugepages

import (
	"syscall"
	"testing"
)

// prGetTHPDisable is prctl's PR_GET_THP_DISABLE.
const prGetTHPDisable = 42

func TestHugePagesAreOff(t *testing.T) {
	off, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prGetTHPDisable, 0, 0)
	if errno != 0 {
		t.Skipf("the kernel doesn't say whether transparent huge pages are on: %v", errno)
	}
	if off != 1 {
		t.Error("transparent huge pages are still on for the process")
	}
}

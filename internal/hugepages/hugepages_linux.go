package hugepages

import "syscall"

// prSetTHPDisable is prctl's PR_SET_THP_DISABLE, which turns transparent
// huge pages off for the process and every process it starts.
const prSetTHPDisable = 41

func init() {
	// The package imports nothing but syscall, so Go sets it up before the
	// packages that build most of what a process keeps at start-up, whose
	// memory would otherwise come in huge pages already. A kernel without
	// transparent huge pages has none to turn off, so an error is no matter.
	syscall.RawSyscall(syscall.SYS_PRCTL, prSetTHPDisable, 1, 0)
}

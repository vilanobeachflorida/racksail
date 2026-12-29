//go:build linux

package shellhost

import "golang.org/x/sys/unix"

// guardProcess makes the process non-dumpable. Join runs as the account's
// user outside the account's sandbox, beside the programs the account runs
// as that same user: while it is dumpable, any of them may write its memory
// through /proc/<pid>/mem and run code outside the sandbox. A process that
// isn't dumpable is traced and read by root alone.
func guardProcess() error {
	return unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0)
}

// guarded reports whether the process is kept from the account's programs.
func guarded() (bool, error) {
	v, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	return v == 0, err
}

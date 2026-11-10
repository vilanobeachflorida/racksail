//go:build !linux

package shellhost

// Accounts' shells and their sandboxes are Linux's alone; elsewhere join
// only runs in development, with no account's programs beside it.
func guardProcess() error { return nil }

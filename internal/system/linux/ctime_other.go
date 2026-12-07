//go:build !linux

package linux

import (
	"io/fs"
	"time"
)

// changeTime is only needed on Linux; elsewhere the adapters are only built
// for their tests, which read a file's ctime through the views Beneath
// returns.
func changeTime(fs.FileInfo) time.Time { return time.Time{} }

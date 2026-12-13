//go:build linux

package linux

import (
	"io/fs"
	"syscall"
	"time"
)

// changeTime is when a file last changed in any way, as stat reports its
// ctime.
func changeTime(fi fs.FileInfo) time.Time {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}
	}
	return time.Unix(st.Ctim.Unix()).UTC()
}

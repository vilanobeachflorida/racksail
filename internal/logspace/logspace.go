// Package logspace keeps logs that strangers make grow from filling the
// disk they are on, such as the access logs of websites, and from pushing
// everything else out of the system's journal.
package logspace

import (
	"cmp"
	"container/heap"
	"slices"

	"golang.org/x/sys/unix"
)

// Logs may take a twentieth of their disk, up to most, while another
// twentieth of it, up to spared, is free. However full the disk is, they
// may take Least.
const (
	Least  = 256 << 20
	share  = 20
	most   = 16 << 30
	spared = 4 << 30
)

// Room is how much the logs under a directory may take, given what they
// take now.
func Room(dir string, used int64) int64 {
	var disk unix.Statfs_t
	if err := unix.Statfs(dir, &disk); err != nil {
		return Least
	}
	block := int64(disk.Bsize)
	return room(int64(disk.Blocks)*block, int64(disk.Bavail)*block, used)
}

// room is Room for a disk of a size, with so much of it free. What the
// logs write or remove themselves doesn't change it: it takes from used
// what it gives to free.
func room(size, free, used int64) int64 {
	left := used + free - min(size/share, spared)
	return max(min(size/share, most, left), Least)
}

// File is one of the files of a log.
type File struct {
	// Log is what the file is part of, such as one site's log.
	Log  string
	Name string
	Size int64
}

// Excess picks the files to remove so the others take at most so many
// bytes: again and again the oldest file of whichever log is the largest,
// so whoever floods one log costs that log its past, and the others
// nothing until it is as small as they are. files has each log's files in
// the order they were written in.
func Excess(files []File, bytes int64) []File {
	logs := map[string]*log{}
	var used int64
	for _, f := range files {
		l := logs[f.Log]
		if l == nil {
			l = &log{name: f.Log}
			logs[f.Log] = l
		}
		l.files = append(l.files, f)
		l.size += f.Size
		used += f.Size
	}
	if used <= bytes {
		return nil
	}
	h := make(largest, 0, len(logs))
	for _, l := range logs {
		h = append(h, l)
	}
	heap.Init(&h)
	var out []File
	for used > bytes && len(h) > 0 {
		l := h[0]
		f := l.files[0]
		l.files = l.files[1:]
		l.size -= f.Size
		used -= f.Size
		out = append(out, f)
		if len(l.files) == 0 {
			heap.Pop(&h)
		} else {
			heap.Fix(&h, 0)
		}
	}
	return out
}

// log is a log's files that are left, and what they take.
type log struct {
	name  string
	files []File
	size  int64
}

// largest is a heap of logs, the one that takes the most first.
type largest []*log

func (h largest) Len() int { return len(h) }
func (h largest) Less(i, j int) bool {
	return cmp.Or(cmp.Compare(h[j].size, h[i].size), cmp.Compare(h[i].name, h[j].name)) < 0
}
func (h largest) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *largest) Push(x any)   { *h = append(*h, x.(*log)) }
func (h *largest) Pop() any {
	old := *h
	last := old[len(old)-1]
	*h = slices.Delete(old, len(old)-1, len(old))
	return last
}

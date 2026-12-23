package linux

import (
	"bytes"
	"errors"
	"strings"

	"golang.org/x/sys/unix"
)

// attr is an extended attribute of a file or directory.
type attr struct {
	name  string
	value []byte
}

// copied reports whether a copy keeps an extended attribute: those that
// whoever owns a file sets, and its access lists. The others say what root
// or the kernel holds of the file itself, such as what a program may do,
// which a copy has no part in.
func copied(name string) bool {
	return strings.HasPrefix(name, "user.") || name == "system.posix_acl_access" || name == "system.posix_acl_default"
}

// attrsOf reads the extended attributes of an open file or directory that a
// copy keeps, none where the filesystem has none.
func attrsOf(fd int) ([]attr, error) {
	names, err := sized(func(buf []byte) (int, error) { return unix.Flistxattr(fd, buf) })
	if errors.Is(err, unix.ENOTSUP) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []attr
	for name := range bytes.SplitSeq(names, []byte{0}) {
		if !copied(string(name)) {
			continue
		}
		value, err := sized(func(buf []byte) (int, error) { return unix.Fgetxattr(fd, string(name), buf) })
		if errors.Is(err, noAttr) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, attr{name: string(name), value: value})
	}
	return out, nil
}

// sized calls read for how much there is to read and then with room for it,
// again when there came to be more in between.
func sized(read func([]byte) (int, error)) ([]byte, error) {
	for {
		n, err := read(nil)
		if err != nil || n == 0 {
			return nil, err
		}
		buf := make([]byte, n)
		if n, err = read(buf); err == nil {
			return buf[:n], nil
		} else if !errors.Is(err, unix.ERANGE) {
			return nil, err
		}
	}
}

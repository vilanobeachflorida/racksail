package linux

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A copy keeps the access lists of what it is a copy of, and a file that
// moves loses what let its program do more than whoever runs it may.
func TestCopiesKeepAccessLists(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	host := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	for _, p := range []string{"/srv/back/dir/tool", "/srv/back/moved", "/srv/share/dir/tool"} {
		write(t, root, p, p)
	}
	// user::rwx, user:4242:r--, group::r--, mask::r--, other::---
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, e := range []struct {
		tag, perm uint16
		id        uint32
	}{{1, 7, 0xffffffff}, {2, 4, 4242}, {4, 4, 0xffffffff}, {16, 4, 0xffffffff}, {32, 0, 0xffffffff}} {
		acl = binary.LittleEndian.AppendUint16(acl, e.tag)
		acl = binary.LittleEndian.AppendUint16(acl, e.perm)
		acl = binary.LittleEndian.AppendUint32(acl, e.id)
	}
	for p, names := range map[string][]string{
		"/srv/back/dir/tool": {"system.posix_acl_access"}, "/srv/back/dir": {"system.posix_acl_access", "system.posix_acl_default"},
	} {
		for _, name := range names {
			if err := unix.Setxattr(host(p), name, acl, 0); errors.Is(err, unix.ENOTSUP) {
				t.Skip("the tests' files have no access lists")
			} else if err != nil {
				t.Fatal(err)
			}
		}
	}
	from, err := b.Files.OpenTree(ctx, "/srv/back")
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := b.Files.OpenTree(ctx, "/srv/share")
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	for _, name := range []string{"dir", "dir/tool"} {
		if err := to.(system.TreeAttrs).CopyAttrs(from, name, name); err != nil {
			t.Fatal(err)
		}
	}
	for p, name := range map[string]string{"/srv/share/dir/tool": "system.posix_acl_access", "/srv/share/dir": "system.posix_acl_default"} {
		buf := make([]byte, 256)
		if n, err := unix.Getxattr(host(p), name, buf); err != nil || string(buf[:n]) != string(acl) {
			t.Errorf("%s has %s %x (%v), not %x", p, name, buf[:max(n, 0)], err, acl)
		}
	}
	if fi, err := os.Stat(host("/srv/share/dir/tool")); err != nil || fi.Mode().Perm() != 0o740 {
		t.Errorf("the copy's mode is %v (%v)", fi.Mode(), err)
	}

	// cap_net_raw+ep, which only root gives a file.
	capable := make([]byte, 20)
	binary.LittleEndian.PutUint32(capable, 0x02000001)
	binary.LittleEndian.PutUint32(capable[4:], 1<<13)
	if err := unix.Setxattr(host("/srv/back/moved"), "security.capability", capable, 0); errors.Is(err, unix.EPERM) || errors.Is(err, unix.ENOTSUP) {
		t.Skip("the tests can't give a file capabilities")
	} else if err != nil {
		t.Fatal(err)
	}
	if err := to.(system.TreeMoves).MoveFrom(from, "moved", "moved", 0o755, system.Owner{User: "tester", Group: "testers"}); err != nil {
		t.Fatal(err)
	}
	if n, err := unix.Getxattr(host("/srv/share/moved"), "security.capability", nil); !errors.Is(err, unix.ENODATA) {
		t.Errorf("the file kept its capabilities: %d bytes (%v)", n, err)
	}
}

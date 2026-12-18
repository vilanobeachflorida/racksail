package shares

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// fieldAt reports whether err marks the field at path with def.
func fieldAt(err error, def *i18n.Def, path string) bool {
	if err == nil {
		return false
	}
	for _, f := range i18n.From(err).Fields {
		if f.Code == def.Code && f.Path == path {
			return true
		}
	}
	return false
}

// The folder a share is made of where it is is named by its whole path,
// on a pool the share names, without what smb.conf, the WebDAV server's
// configuration or /etc/exports would read as something else; its files
// keep their owners, and it has no quota.
func TestExistingFolderChecks(t *testing.T) {
	pool := store.NewID("pool")
	good := ShareSpec{Name: "Movies", Pool: pool, Existing: "/mnt/racksail/media/Movies", OpenFiles: true, ReadOnly: true, Protocols: Protocols{SMB: true}}
	if fields := checkShare(good); len(fields) != 0 {
		t.Fatalf("a folder shared where it is: %+v", fields)
	}
	for _, c := range []struct {
		name   string
		change func(*ShareSpec)
		field  string
		reason string
	}{
		{"no pool", func(s *ShareSpec) { s.Pool = "" }, "spec.existing", "pool"},
		{"files given to the shares' group", func(s *ShareSpec) { s.OpenFiles = false }, "spec.existing", "openFiles"},
		{"a relative path", func(s *ShareSpec) { s.Existing = "media/Movies" }, "spec.existing", "whole path"},
		{"a path with ..", func(s *ShareSpec) { s.Existing = "/mnt/racksail/media/../etc" }, "spec.existing", "whole path"},
		{"a path that ends with a slash", func(s *ShareSpec) { s.Existing = "/mnt/racksail/media/Movies/" }, "spec.existing", "whole path"},
		{"outside the data disks", func(s *ShareSpec) { s.Existing = "/etc/racksail" }, "spec.existing", "whole path"},
		{"not UTF-8", func(s *ShareSpec) { s.Existing = "/mnt/racksail/media/Mov\xffies" }, "spec.existing", "UTF-8"},
		{"a name the panel couldn't show", func(s *ShareSpec) { s.Existing = "/mnt/racksail/media/Caf\ufffd" }, "spec.existing", "UTF-8"},
		{"a line break", func(s *ShareSpec) { s.Existing = "/mnt/racksail/media/Mov\nies" }, "spec.existing", "control character"},
		{"a percent sign", func(s *ShareSpec) { s.Existing = "/mnt/racksail/media/100% Films" }, "spec.existing", "rename it"},
		{"a backslash", func(s *ShareSpec) { s.Existing = `/mnt/racksail/media/A\B` }, "spec.existing", "rename it"},
		{"a double quote", func(s *ShareSpec) { s.Existing = `/mnt/racksail/media/"Films"` }, "spec.existing", "rename it"},
		{"a name that ends with a space", func(s *ShareSpec) { s.Existing = "/mnt/racksail/media/Movies " }, "spec.existing", "ends with a space"},
		{"a quota", func(s *ShareSpec) { s.QuotaBytes = 1 << 30 }, "spec.quotaBytes", "no quota"},
	} {
		s := good
		c.change(&s)
		fields := checkShare(s)
		if len(fields) != 1 || fields[0].Path != c.field || !strings.Contains(fields[0].Message, c.reason) {
			t.Errorf("%s: %+v", c.name, fields)
		}
	}
	// Spaces inside a name, and any language's letters, are a folder's
	// like any other.
	s := good
	s.Existing = "/mnt/racksail/media/Films de l'été"
	if fields := checkShare(s); len(fields) != 0 {
		t.Errorf("a folder with spaces and accents: %+v", fields)
	}
}

// A folder of a pool becomes a share where it is: the folder is the
// share's volume as it is, with nothing about it changed, and in a pool
// that is read-only the share is read-only too until the pool is writable.
func TestShareFolderInPlace(t *testing.T) {
	ctx := context.Background()
	array := capabilities.StoragePool{ID: store.NewID("pool"), Name: "array", Type: "parity", Mount: "/mnt/racksail/array",
		SizeBytes: 1 << 40, FreeBytes: 1 << 40, Healthy: true, ReadOnly: true}
	tank := capabilities.StoragePool{ID: store.NewID("pool"), Name: "tank", Type: "btrfs", Mount: "/mnt/racksail/tank",
		SizeBytes: 1 << 40, FreeBytes: 1 << 40, Default: true, Snapshots: true, Quotas: true, Healthy: true}
	te := newEnv(t, array, tank)
	server := store.ServerScope()
	movies := ShareSpec{Name: "Movies", Pool: array.ID, Existing: "/mnt/racksail/array/Movies", OpenFiles: true, ReadOnly: true,
		Protocols: Protocols{SMB: true}}

	for _, c := range []struct {
		name   string
		change func(*ShareSpec)
		want   *i18n.Def
		field  string
	}{
		{"writable in a read-only pool", func(s *ShareSpec) { s.ReadOnly = false }, ErrStaysReadOnly, "spec.readOnly"},
		{"a folder of another pool", func(s *ShareSpec) { s.Existing = "/mnt/racksail/tank/Movies" }, i18n.ErrBadValue, "spec.existing"},
		{"the pool itself", func(s *ShareSpec) { s.Existing = "/mnt/racksail/array" }, i18n.ErrBadValue, "spec.existing"},
		{"where the pool keeps volumes", func(s *ShareSpec) { s.Existing = "/mnt/racksail/array/shares" }, i18n.ErrBadValue, "spec.existing"},
		{"a hidden folder", func(s *ShareSpec) { s.Existing = "/mnt/racksail/array/.racksail" }, i18n.ErrBadValue, "spec.existing"},
		{"snapshots", func(s *ShareSpec) { s.Snapshots = Snapshots{Enabled: true} }, ErrSnapshotsInPlace, ""},
	} {
		s := movies
		c.change(&s)
		err := te.refused(t, create(t, Share.Name(), "", server, s, nil))
		if c.field == "" && !c.want.Is(err) || c.field != "" && !fieldAt(err, c.want, c.field) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// A share of a folder that isn't there yet would need a new volume.
	err := te.refused(t, create(t, Share.Name(), "", server, ShareSpec{Name: "New", Pool: array.ID, ReadOnly: true, Protocols: Protocols{SMB: true}}, nil))
	if !ErrPoolReadOnly.Is(err) {
		t.Errorf("a new share in a read-only pool: %v", err)
	}

	id := store.NewID("share")
	te.apply(t, "Share Movies", create(t, Share.Name(), id, server, movies, nil))
	reqs := te.storage.Requests()
	if len(reqs) == 0 {
		t.Fatal("no volume was asked for")
	}
	req := reqs[len(reqs)-1]
	if req.Owner.ID != id || req.Pool != array.ID || req.Existing != movies.Existing || !req.KeepOwner || req.QuotaBytes != 0 || req.FileOwner != openFiles {
		t.Errorf("the volume asked for: %+v", req)
	}
	vols, err := te.storage.Volumes(ctx, te.Store, id)
	if err != nil || len(vols) != 1 || vols[0].Path != movies.Existing || vols[0].Snapshots != "" {
		t.Fatalf("the share's volume: %+v, %v", vols, err)
	}

	// The folder is one share's, never two, nor that of a share of a folder
	// inside it.
	for _, dir := range []string{movies.Existing, movies.Existing + "/2020", "/mnt/racksail/array"} {
		s := movies
		s.Name, s.Existing = "Films", dir
		if err := te.refused(t, create(t, Share.Name(), "", server, s, nil)); !fieldAt(err, i18n.ErrBadValue, "spec.existing") {
			t.Errorf("another share of %s: %v", dir, err)
		}
	}

	// While its pool is read-only the share stays read-only, and changes
	// otherwise; the folder it is made of stays the same.
	s := te.share(t, id)
	spec := s.Spec
	spec.ReadOnly = false
	if err := te.refused(t, change(t, Share.Name(), id, spec, nil)); !fieldAt(err, ErrStaysReadOnly, "spec.readOnly") {
		t.Errorf("a share of a read-only pool made writable: %v", err)
	}
	spec = s.Spec
	spec.Existing = "/mnt/racksail/array/Films"
	if err := te.refused(t, change(t, Share.Name(), id, spec, nil)); !fieldAt(err, i18n.ErrImmutable, "spec.existing") {
		t.Errorf("the share's folder changed: %v", err)
	}
	spec = s.Spec
	spec.Description = "Films from the old server"
	te.apply(t, "Describe Movies", change(t, Share.Name(), id, spec, nil))
	if got := te.share(t, id); got.Spec.Description != spec.Description || !got.Spec.ReadOnly {
		t.Errorf("the share described: %+v", got.Spec)
	}

	// An account's shares are never made of folders where they are.
	acct := te.Account(t)
	err = te.refused(t, create(t, Share.Name(), "", acct, ShareSpec{Name: "Shop", Pool: tank.ID, Existing: "/mnt/racksail/tank/Shop",
		OpenFiles: true, Protocols: Protocols{SMB: true}}, nil))
	if !fieldAt(err, i18n.ErrBadValue, "spec.existing") {
		t.Errorf("an account's share of a folder: %v", err)
	}

	// In a writable pool the share can be writable from the start.
	music := store.NewID("share")
	te.apply(t, "Share Music", create(t, Share.Name(), music, server, ShareSpec{Name: "Music", Pool: tank.ID, Existing: "/mnt/racksail/tank/Music",
		OpenFiles: true, Protocols: Protocols{SMB: true}}, nil))
	if vols, err := te.storage.Volumes(ctx, te.Store, music); err != nil || len(vols) != 1 || vols[0].Path != "/mnt/racksail/tank/Music" {
		t.Errorf("the volume of a share in a writable pool: %+v, %v", vols, err)
	}
}

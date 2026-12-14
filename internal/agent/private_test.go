package agent

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The directories these tests keep private, as a module keeps the keys a
// service of the server made and reads from there: one in the settings
// and one in a subvolume.
const (
	privateHolder = system.ConfigDir + "/private-daemon"
	privateKeys   = privateHolder + "/keys"
	privateVolume = "/srv/racksail/private-volume"
	privateData   = privateVolume + "/keys"
)

func init() {
	KeepPrivate(privateKeys)
	KeepPrivate(privateData)
}

// No operation reads, replaces, removes or links what a private directory
// holds, or takes a directory that holds one, and the directories on the
// way to it stay root's; what keeps and puts back the server's data still
// reaches it.
func TestPrivateDirectoriesKeepOperationsOut(t *testing.T) {
	if err := Err(); err != nil {
		t.Fatal(err)
	}
	key := privateKeys + "/wg0.key"
	racksail := system.Owner{User: "racksail", Group: "racksail"}
	refused := map[string]Input{
		"reading the key":                ReadFileInput{Path: key},
		"asking about the key":           PathInput{Path: key},
		"listing the directory":          PathInput{Path: privateKeys},
		"downloading the key":            downloadInput{Path: key},
		"replacing the key":              WriteFileInput{Path: key, Content: []byte("panel's\n"), Mode: 0o640},
		"uploading a key":                UploadInput{Path: key, Mode: 0o640},
		"a file named as the directory":  WriteFileInput{Path: privateKeys, Mode: 0o644},
		"a file in place of a holder":    WriteFileInput{Path: privateHolder, Mode: 0o644},
		"a directory inside":             EnsureDirInput{Path: privateKeys + "/peers", Mode: 0o750},
		"the directory, opened up":       EnsureDirInput{Path: privateKeys, Mode: 0o755},
		"the panel owning a holder":      EnsureDirInput{Path: privateHolder, Mode: 0o755, Owner: racksail},
		"a holder others may write":      EnsureDirInput{Path: privateHolder, Mode: 0o1777},
		"removing the key":               RemovePathInput{Path: key},
		"removing the directory":         RemovePathInput{Path: privateKeys, Recursive: true},
		"removing a holder with it":      RemovePathInput{Path: privateHolder, Recursive: true},
		"a link to the key":              EnsureSymlinkInput{Path: system.ConfigDir + "/key", Target: key},
		"a link in place of the key":     EnsureSymlinkInput{Path: key, Target: "/srv/racksail/key"},
		"a link in place of a holder":    EnsureSymlinkInput{Path: privateHolder, Target: "/srv/racksail/elsewhere"},
		"packing the directory":          CreateArchiveInput{Root: privateKeys, Source: ".", Dest: "keys.tar", Format: system.FormatTar, Mode: 0o600},
		"packing what holds it":          CreateArchiveInput{Root: privateHolder, Source: ".", Dest: "daemon.tar", Format: system.FormatTar, Mode: 0o600},
		"unpacking over it":              ExtractArchiveInput{Root: privateHolder, Archive: "keys.tar", Dest: ".", Format: system.FormatTar, Merge: true},
		"a snapshot of what holds it":    SnapshotInput{Source: privateVolume, Dest: "/srv/racksail/copy"},
		"a snapshot inside it":           SnapshotInput{Source: "/srv/racksail/accounts/blog", Dest: privateData + "/blog"},
		"receiving a stream into it":     receiveInput{Dir: privateData},
		"keeping a machine's backup":     KeepBackupInput{From: key, To: system.VirtDir + "/imports/key.qcow2"},
		"a send stream saved over a key": SaveSnapshotInput{Snapshot: SnapshotDir + "/chg_01/srv-racksail-abdff825", Dest: key},
	}
	for name, in := range refused {
		if err := in.Validate(); err == nil {
			t.Errorf("%s was accepted: %+v", name, in)
		}
	}
	allowed := map[string]Input{
		"root's holder":              EnsureDirInput{Path: privateHolder, Mode: 0o755},
		"a file beside the keys":     WriteFileInput{Path: privateHolder + "/daemon.conf", Mode: 0o644},
		"reading beside them":        ReadFileInput{Path: privateHolder + "/daemon.conf"},
		"listing a holder":           PathInput{Path: privateHolder},
		"a directory named alike":    EnsureDirInput{Path: privateKeys + "-old", Mode: 0o755, Owner: racksail},
		"removing a file beside":     RemovePathInput{Path: privateHolder + "/daemon.conf"},
		"packing a sibling":          CreateArchiveInput{Root: privateKeys + "-old", Source: ".", Dest: "old.tar", Format: system.FormatTar, Mode: 0o600},
		"a snapshot of another one":  SnapshotInput{Source: "/srv/racksail/accounts/blog", Dest: "/srv/racksail/copy"},
		"a link beside the holder":   EnsureSymlinkInput{Path: system.ConfigDir + "/daemon", Target: "private-daemon/daemon.conf"},
		"reading the server's files": ReadFileInput{Path: system.ConfigDir + "/racksail.yaml"},
	}
	for name, in := range allowed {
		if err := in.Validate(); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}

	for _, p := range []string{key, privateKeys} {
		if CheckRead(p) == nil {
			t.Errorf("CheckRead(%s) passed", p)
		}
		if err := CheckReadPrivate(p); err != nil {
			t.Errorf("a backup reading %s: %v", p, err)
		}
		if err := CheckWritePrivate(p); err != nil {
			t.Errorf("a restore putting %s back: %v", p, err)
		}
	}
	for _, p := range []string{key, privateKeys, privateHolder, privateVolume} {
		if CheckWrite(p) == nil {
			t.Errorf("CheckWrite(%s) passed", p)
		}
	}
	// Private directories are all the two let through.
	for _, p := range []string{"/etc/shadow", system.AgentStateDir + "/x", SystemSnapshotDir + "/chg_01/root-8a5edab2"} {
		if CheckReadPrivate(p) == nil || CheckWritePrivate(p) == nil {
			t.Errorf("%s passed for backups", p)
		}
	}
	if CheckWritePrivate(guardedRelease+"/1.0/tool") == nil {
		t.Error("a restore may put a program where root runs it from")
	}
}

// What of a tree is private is the tree itself inside a private directory,
// and otherwise the private directories it holds.
func TestPrivateParts(t *testing.T) {
	key := privateKeys + "/wg0.key"
	for p, want := range map[string][]string{
		key:                     {key},
		privateKeys:             {privateKeys},
		privateHolder:           {privateKeys},
		system.ConfigDir:        {privateKeys},
		"/":                     {privateKeys, privateData},
		privateHolder + "/conf": nil,
		privateKeys + "-old":    nil,
	} {
		if got := PrivateParts(p); !slices.Equal(got, want) {
			t.Errorf("PrivateParts(%s) = %v, want %v", p, got, want)
		}
		if reaches := len(want) > 0; ReachesPrivate(p) != reaches {
			t.Errorf("ReachesPrivate(%s) = %v", p, !reaches)
		}
	}
	if !IsPrivate(key) || !IsPrivate(privateKeys) || IsPrivate(privateHolder) {
		t.Error("IsPrivate tells the keys and what holds them apart wrongly")
	}
}

// Over the agent's own socket the key stays as it is, and a snapshot of a
// subvolume holding it goes where only the agent reaches.
func TestPrivateDirectoriesOverTheSocket(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	mkdirs(t, files, "/etc", system.ConfigDir, privateHolder, privateKeys)
	key := privateKeys + "/wg0.key"
	if err := files.WriteFile(ctx, key, []byte("server's\n"), 0o640, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile.Call(ctx, c, ReadFileInput{Path: key}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("reading the key: %v", err)
	}
	if err := c.Download(ctx, key, io.Discard); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("downloading the key: %v", err)
	}
	if _, err := WriteFile.Call(ctx, c, WriteFileInput{Path: key, Content: []byte("panel's\n"), Mode: 0o640}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("replacing the key: %v", err)
	}
	if err := c.Upload(ctx, UploadInput{Path: key, Mode: 0o640}, strings.NewReader("panel's\n")); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("uploading a key: %v", err)
	}
	if _, err := EnsureDir.Call(ctx, c, EnsureDirInput{Path: privateHolder, Mode: 0o777}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("opening up the directory holding the keys: %v", err)
	}
	if got, _ := files.ReadFile(ctx, key, 1<<10); string(got) != "server's\n" {
		t.Errorf("the key now says %q", got)
	}

	if err := m.Backend().Btrfs.CreateSubvolume(ctx, privateVolume); err != nil {
		t.Fatal(err)
	}
	mkdirs(t, files, privateData)
	res, err := SnapshotPaths.Call(ctx, c, SnapshotPathsInput{Label: "chg_01private", Paths: []string{privateData + "/wg0.key"}}, CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Snapshots) != 1 || res.Snapshots[0].Source != privateVolume || !strings.HasPrefix(res.Snapshots[0].Path, SystemSnapshotDir+"/") {
		t.Errorf("the snapshot of a subvolume holding keys = %+v", res.Snapshots)
	}
	if _, err := CreateSnapshot.Call(ctx, c, SnapshotInput{Source: privateVolume, Dest: "/srv/racksail/copy", ReadOnly: true}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("snapshotting the subvolume holding keys where the panel reads: %v", err)
	}
}

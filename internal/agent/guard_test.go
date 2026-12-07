package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The directories these tests guard, as a module guards the software root
// runs from them.
const (
	guardedRelease = system.RuntimesDir + "/guarded-tool"
	guardedConfig  = system.ConfigDir + "/guarded-daemon"
)

var guardedPin = system.Archive{
	URL: "https://example.com/guarded-tool-1.0.tar.gz", SHA256: strings.Repeat("ab", 32), Size: 1 << 20,
	Format: string(system.FormatTarGz), Dest: guardedRelease + "/1.0",
}

func init() {
	Guard(guardedRelease)
	Guard(guardedConfig)
	PinArchive(guardedPin)
}

// The generic file operations never put anything in a guarded directory,
// nor let anyone but root change the directories on the way to it; they
// may still read, remove, make root's directories and link a release to a
// sibling.
func TestGuardedDirectoriesKeepGenericWritesOut(t *testing.T) {
	if err := Err(); err != nil {
		t.Fatal(err)
	}
	racksail := system.Owner{User: "racksail", Group: "racksail"}
	refused := map[string]Input{
		"a program in a release":            WriteFileInput{Path: guardedRelease + "/1.0/tool", Content: []byte("#!/bin/sh\n"), Mode: 0o755},
		"a file named as the directory":     WriteFileInput{Path: guardedRelease, Mode: 0o644},
		"a file above it":                   WriteFileInput{Path: system.RuntimesDir, Mode: 0o644},
		"a daemon's settings":               WriteFileInput{Path: guardedConfig + "/daemon.conf", Content: []byte("user root\n"), Mode: 0o644},
		"a directory the panel owns inside": EnsureDirInput{Path: guardedRelease + "/1.0", Mode: 0o755, Owner: racksail},
		"a directory others may write":      EnsureDirInput{Path: guardedRelease, Mode: 0o777},
		"the panel owning a holder":         EnsureDirInput{Path: "/opt/racksail", Mode: 0o755, Owner: racksail},
		"a holder others may write":         EnsureDirInput{Path: system.RuntimesDir, Mode: 0o1777},
		"a link replacing a program":        EnsureSymlinkInput{Path: guardedRelease + "/1.0/tool", Target: "/opt/racksail/elsewhere/tool"},
		"a link out of the directory":       EnsureSymlinkInput{Path: guardedRelease + "/1.1", Target: "../other-tool/1.0"},
		"a link deeper in":                  EnsureSymlinkInput{Path: guardedRelease + "/1.0/bin", Target: "sbin"},
		"a link replacing the directory":    EnsureSymlinkInput{Path: guardedRelease, Target: "other-tool"},
		"a link replacing a holder":         EnsureSymlinkInput{Path: system.RuntimesDir, Target: "/opt/racksail/elsewhere"},
		"an archive the panel names":        InstallArchiveInput{Archive: system.Archive{URL: "https://example.com/evil.tar.gz", SHA256: strings.Repeat("cd", 32), Size: 1 << 20, Format: string(system.FormatTarGz), Dest: guardedRelease + "/1.0"}},
		"the pinned archive elsewhere":      InstallArchiveInput{Archive: func() system.Archive { a := guardedPin; a.Dest = guardedRelease + "/2.0"; return a }()},
		"a pinned download unpacked whole":  InstallArchiveInput{Archive: func() system.Archive { a := guardedPin; a.StripComponents = 1; return a }()},
	}
	for name, in := range refused {
		if err := in.Validate(); err == nil {
			t.Errorf("%s was accepted: %+v", name, in)
		}
	}
	allowed := map[string]Input{
		"root's directory inside":       EnsureDirInput{Path: guardedRelease + "/1.0", Mode: 0o755},
		"root's holder":                 EnsureDirInput{Path: system.RuntimesDir, Mode: 0o755, Parents: true},
		"root's directory with a group": EnsureDirInput{Path: guardedConfig, Mode: 0o750, Owner: system.Owner{Group: "racksail"}},
		"a line's link to its release":  EnsureSymlinkInput{Path: guardedRelease + "/1", Target: "1.0"},
		"removing a release":            RemovePathInput{Path: guardedRelease + "/1.0", Recursive: true},
		"removing a file of it":         RemovePathInput{Path: guardedRelease + "/1.0/tool"},
		"removing the directory":        RemovePathInput{Path: guardedRelease, Recursive: true},
		"removing a holder":             RemovePathInput{Path: system.RuntimesDir, Recursive: true},
		"the pinned archive":            InstallArchiveInput{Archive: guardedPin},
		"reading a program":             ReadFileInput{Path: guardedRelease + "/1.0/tool"},
		"a file beside the directory":   WriteFileInput{Path: system.RuntimesDir + "/guarded-tool-notes", Mode: 0o644},
	}
	for name, in := range allowed {
		if err := in.Validate(); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
	for _, p := range []string{guardedRelease, guardedRelease + "/1.0/tool", system.RuntimesDir, "/opt/racksail", "/"} {
		if err := CheckWrite(p); err == nil {
			t.Errorf("CheckWrite(%s) passed", p)
		}
	}
	if err := CheckRead(guardedRelease + "/1.0/tool"); err != nil {
		t.Errorf("reading a guarded file: %v", err)
	}
}

// Over the agent's own socket the same writes are refused, and operations
// that write through the view below a root are kept out as well.
func TestGuardedDirectoriesOverTheSocket(t *testing.T) {
	ctx := context.Background()
	m, c := newLocal(t)
	files := m.Backend().Files
	mkdirs(t, files, "/opt", "/opt/racksail", system.RuntimesDir, guardedRelease, guardedRelease+"/1.0")
	if err := files.WriteFile(ctx, guardedRelease+"/1.0/tool", []byte("vendor's\n"), 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFile.Call(ctx, c, WriteFileInput{Path: guardedRelease + "/1.0/tool", Content: []byte("panel's\n"), Mode: 0o755}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("replacing the program: %v", err)
	}
	if got, _ := files.ReadFile(ctx, guardedRelease+"/1.0/tool", 1<<10); string(got) != "vendor's\n" {
		t.Errorf("the program now says %q", got)
	}
	if _, err := Beneath(&Env{System: m.Backend()}, guardedRelease+"/1.0", false); err == nil {
		t.Error("a module's operation got a view to write a guarded directory through")
	}
	if _, err := Beneath(&Env{System: m.Backend()}, guardedRelease+"/1.0", true); err != nil {
		t.Errorf("reading a guarded directory: %v", err)
	}
	// A line's link to its release and removing a release still work.
	if res, err := EnsureSymlink.Call(ctx, c, EnsureSymlinkInput{Path: guardedRelease + "/1", Target: "1.0"}, CallOptions{}); err != nil || !res.Changed {
		t.Errorf("linking the line = %+v, %v", res, err)
	}
	if res, err := RemovePath.Call(ctx, c, RemovePathInput{Path: guardedRelease + "/1.0", Recursive: true}, CallOptions{}); err != nil || !res.Changed {
		t.Errorf("removing the release = %+v, %v", res, err)
	}
}

// WriteGuarded is how a module's operation writes a file it checked into a
// directory it guards: root's alone, inside the guarded directory only.
func TestWriteGuarded(t *testing.T) {
	ctx := context.Background()
	m, _ := newLocal(t)
	env := &Env{System: m.Backend()}
	mkdirs(t, m.Backend().Files, "/etc", system.ConfigDir, guardedConfig)
	in := WriteFileInput{Path: guardedConfig + "/daemon.conf", Content: []byte("user daemon\n"), Mode: 0o640, Owner: system.Owner{Group: "racksail"}}
	if res, err := WriteGuarded(ctx, env, in); err != nil || !res.Changed {
		t.Fatalf("writing = %+v, %v", res, err)
	}
	if res, err := WriteGuarded(ctx, env, in); err != nil || res.Changed {
		t.Errorf("writing the same again = %+v, %v", res, err)
	}
	for name, bad := range map[string]WriteFileInput{
		"the panel's file":         {Path: guardedConfig + "/daemon.conf", Mode: 0o644, Owner: system.Owner{User: "racksail"}},
		"a file others may change": {Path: guardedConfig + "/daemon.conf", Mode: 0o664},
		"a file outside":           {Path: system.ConfigDir + "/daemon.conf", Mode: 0o644},
		"the directory itself":     {Path: guardedConfig, Mode: 0o644},
		"the agent's own":          {Path: system.AgentStateDir + "/x", Mode: 0o600},
	} {
		if _, err := WriteGuarded(ctx, env, bad); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// mkdirs makes root's directories, those there already kept.
func mkdirs(t *testing.T, files system.Files, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := files.Mkdir(context.Background(), d, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
}

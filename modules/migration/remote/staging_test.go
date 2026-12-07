package remote

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// meanwhile is files on which another call makes a directory right after
// this one looked for it, as copies running side by side do.
type meanwhile struct {
	system.Files
	dirs map[string]bool
}

func (m meanwhile) Stat(ctx context.Context, p string) (system.FileInfo, error) {
	if !m.dirs[p] {
		return m.Files.Stat(ctx, p)
	}
	delete(m.dirs, p)
	if err := m.Files.Mkdir(ctx, p, 0o700, system.Owner{User: User}); err != nil {
		return system.FileInfo{}, err
	}
	return system.FileInfo{}, fmt.Errorf("stat %s: %w", p, system.ErrNotFound)
}

// A directory above a copy that a call beside it made between looking and
// making it is as good as one this call made, rather than an account a
// scan leaves out; something there that isn't a directory still isn't.
func TestStagingParentsMadeMeanwhile(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	t.Cleanup(func() { _ = m.Close() })
	if _, err := agent.EnsureUser.Call(ctx, agent.NewLocal(m.Backend(), nil), agent.EnsureUserInput{
		Name: User, System: true, Home: "/nonexistent", Locked: true,
	}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	files := m.Backend().Files
	for _, dir := range []string{"/srv", "/srv/racksail", StagingRoot} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !exists(err) {
			t.Fatal(err)
		}
	}
	staging := StagingRoot + "/mig_01h455vb4pex5vsknk084sn02q"
	race := meanwhile{Files: files, dirs: map[string]bool{staging: true, staging + "/.cpanel": true}}
	dest := staging + "/.cpanel/acme.tar.gz"
	if err := stagingParents(ctx, race, dest); err != nil {
		t.Fatalf("directories made meanwhile: %v", err)
	}
	if info, err := files.Stat(ctx, path.Dir(dest)); err != nil || !info.IsDir() {
		t.Fatalf("the copy's directory = %+v, %v", info, err)
	}

	if err := files.WriteFile(ctx, staging+"/plain", nil, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := stagingParents(ctx, files, staging+"/plain/acme.tar.gz"); err == nil || errors.Is(err, system.ErrExists) {
		t.Errorf("a file above the copy: %v", err)
	}
	if err := files.Symlink(ctx, "/root", staging+"/linked"); err != nil {
		t.Fatal(err)
	}
	if err := stagingParents(ctx, files, staging+"/linked/acme.tar.gz"); err == nil {
		t.Error("a link above the copy was taken for a directory")
	}
}

// racedFiles is a staging directory where another copy makes each
// directory just before this one does.
type racedFiles struct {
	system.Files
	file bool
}

func (r racedFiles) Mkdir(ctx context.Context, p string, perm fs.FileMode, owner system.Owner) error {
	if r.file {
		if err := r.Files.WriteFile(ctx, p, nil, 0o600, owner); err != nil {
			return err
		}
	} else if err := r.Files.Mkdir(ctx, p, perm, owner); err != nil {
		return err
	}
	return fmt.Errorf("mkdir %s: %w", p, system.ErrExists)
}

// Copies run at the same time, such as those of several accounts'
// settings, and one makes the staging directory another is about to:
// the other goes on in it, unless what was made isn't a directory.
func TestStagingParentsMadeByAnotherCopy(t *testing.T) {
	ctx := context.Background()
	m := sim.New(sim.Options{})
	t.Cleanup(func() { _ = m.Close() })
	files := m.Backend().Files
	for _, dir := range []string{"/srv", "/srv/racksail", StagingRoot} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if err := m.Backend().Users.CreateUser(ctx, system.User{Name: User, System: true}); err != nil {
		t.Fatal(err)
	}
	dest := StagingRoot + "/mig_01h455vb4pex5vsknk084sn02q/acme/settings.tar.gz"
	if err := stagingParents(ctx, racedFiles{Files: files.Beneath(StagingRoot)}, dest); err != nil {
		t.Fatalf("a directory another copy made: %v", err)
	}
	if info, err := files.Stat(ctx, StagingRoot+"/mig_01h455vb4pex5vsknk084sn02q/acme"); err != nil || !info.IsDir() {
		t.Errorf("the directory is %+v, %v", info, err)
	}
	if err := stagingParents(ctx, racedFiles{Files: files.Beneath(StagingRoot), file: true}, StagingRoot+"/mig_01h455vb4pex5vsknk084sn02r/acme/x"); err == nil {
		t.Error("a file made in its place was taken for a directory")
	}
}

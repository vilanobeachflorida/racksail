package remote

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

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

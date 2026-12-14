package remote_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// An answer that fills what is kept of it fails rather than coming back
// cut short, and one that fits comes back whole.
func TestOutputUpTo(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.158", fixtures.Generic(), nil)
	s := env.Dial(t, src, store.ID("mig_01h455vb4pex5vsknk084sn02q"))
	out, err := s.OutputUpTo(ctx, remote.MaxOutput, "/usr/bin/cat", "/etc/hostname")
	if err != nil || string(out) != "web1.example.org\n" {
		t.Fatalf("the whole answer = %q, %v", out, err)
	}
	if out, err := s.OutputUpTo(ctx, 8, "/usr/bin/cat", "/etc/hostname"); !errors.Is(err, remote.ErrOutputCut) {
		t.Errorf("an answer past the limit = %q, %v", out, err)
	}
	if _, err := s.OutputUpTo(ctx, remote.MaxOutput+1, "/usr/bin/cat", "/etc/hostname"); err == nil {
		t.Error("more output than a read keeps was asked for")
	}
	var exit *remote.ExitError
	if _, err := s.OutputUpTo(ctx, 0, "/usr/bin/cat", "/etc/missing"); !errors.As(err, &exit) {
		t.Errorf("a command that failed = %v", err)
	}
}

// What a command prints past what is kept of it by default fails rather
// than coming back cut short, as with OutputUpTo.
func TestOutputCutShort(t *testing.T) {
	ctx := context.Background()
	files := remote.MemFS{}
	err := fs.WalkDir(fixtures.Generic(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files[p], err = fs.ReadFile(fixtures.Generic(), p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	files["files/srv/big.txt"] = bytes.Repeat([]byte("racksail\n"), 1<<20)
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.166", files, nil)
	s := env.Dial(t, src, store.NewID("mig"))
	if out, err := s.Output(ctx, "/usr/bin/cat", "/srv/big.txt"); !errors.Is(err, remote.ErrOutputCut) {
		t.Errorf("an answer past what is kept = %d bytes, %v", len(out), err)
	}
	if out, err := s.Output(ctx, "/usr/bin/cat", "/etc/hostname"); err != nil || string(out) != "web1.example.org\n" {
		t.Errorf("a whole answer = %q, %v", out, err)
	}
}

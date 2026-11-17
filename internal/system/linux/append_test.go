package linux

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// AppendFrom adds to the end of a file it creates with its mode and owner,
// keeps what a failing reader gave, and never writes through a symbolic
// link or into what isn't a regular file.
func TestAppendFrom(t *testing.T) {
	ctx := context.Background()
	b, _, _, root := newTestBackend(t, nil)
	app, ok := b.Files.(system.Appender)
	if !ok {
		t.Fatal("the files don't append")
	}
	me := system.Owner{User: "tester", Group: "testers"}
	if err := b.Files.Mkdir(ctx, "/srv", 0o755, me); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, p))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	if n, err := app.AppendFrom(ctx, "/srv/model.gguf", strings.NewReader("first"), 0o640, me); n != 5 || err != nil {
		t.Fatalf("creating = %d, %v", n, err)
	}
	if info, err := b.Files.Stat(ctx, "/srv/model.gguf"); err != nil || info.Perm() != 0o640 || info.UID != os.Getuid() {
		t.Errorf("the new file = %+v, %v", info, err)
	}
	if n, err := app.AppendFrom(ctx, "/srv/model.gguf", strings.NewReader("-second"), 0o600, me); n != 7 || err != nil {
		t.Fatalf("appending = %d, %v", n, err)
	}
	if got := read("srv/model.gguf"); got != "first-second" {
		t.Errorf("after appending = %q", got)
	}
	if info, _ := b.Files.Stat(ctx, "/srv/model.gguf"); info.Perm() != 0o640 {
		t.Errorf("appending changed the mode to %v", info.Perm())
	}

	// What came before the reader failed stays, as a download resumes from it.
	broken := io.MultiReader(strings.NewReader("+part"), iotest.ErrReader(errors.New("connection reset")))
	if n, err := app.AppendFrom(ctx, "/srv/model.gguf", broken, 0o640, me); n != 5 || err == nil {
		t.Errorf("a failing reader = %d, %v", n, err)
	}
	if got := read("srv/model.gguf"); got != "first-second+part" {
		t.Errorf("after a failing reader = %q", got)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if n, err := app.AppendFrom(canceled, "/srv/model.gguf", strings.NewReader("more"), 0o640, me); n != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled append = %d, %v", n, err)
	}

	// A final symbolic link is refused, and what it points at untouched.
	if err := os.WriteFile(filepath.Join(root, "srv", "shadow"), []byte("root:x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := b.Files.Symlink(ctx, "/srv/shadow", "/srv/link"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.AppendFrom(ctx, "/srv/link", strings.NewReader("evil"), 0o600, me); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("appending through a symbolic link = %v", err)
	}
	if got := read("srv/shadow"); got != "root:x" {
		t.Errorf("the link's target = %q", got)
	}
	if _, err := app.AppendFrom(ctx, "/srv", strings.NewReader("x"), 0o600, me); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("appending to a directory = %v", err)
	}
	if _, err := app.AppendFrom(ctx, "/srv/../etc/passwd", strings.NewReader("x"), 0o600, me); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("an unclean path = %v", err)
	}
	if _, err := app.AppendFrom(ctx, "/srv/other", strings.NewReader("x"), 0o600, system.Owner{User: "ghost"}); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("an unknown owner = %v", err)
	}
}

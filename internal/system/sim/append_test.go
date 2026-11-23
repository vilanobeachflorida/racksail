package sim

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The simulated disk appends as a real one does: it creates the file with
// its mode and owner, adds to its end, keeps what a failing reader gave,
// and refuses links and what isn't a regular file.
func TestAppendFrom(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	app, ok := b.Files.(system.Appender)
	if !ok {
		t.Fatal("the simulated files don't append")
	}
	owner := system.Owner{User: "racksail", Group: "racksail"}
	if err := b.Files.Mkdir(ctx, "/var/lib/racksail/ai", 0o750, owner); err != nil {
		t.Fatal(err)
	}
	p := "/var/lib/racksail/ai/model.gguf"
	if n, err := app.AppendFrom(ctx, p, strings.NewReader("first"), 0o640, owner); n != 5 || err != nil {
		t.Fatalf("creating = %d, %v", n, err)
	}
	if info, err := b.Files.Stat(ctx, p); err != nil || info.Perm() != 0o640 || info.Owner != "racksail" {
		t.Errorf("the new file = %+v, %v", info, err)
	}
	if n, err := app.AppendFrom(ctx, p, strings.NewReader("-second"), 0o600, system.Owner{}); n != 7 || err != nil {
		t.Fatalf("appending = %d, %v", n, err)
	}
	broken := io.MultiReader(strings.NewReader("+part"), iotest.ErrReader(errors.New("connection reset")))
	if n, err := app.AppendFrom(ctx, p, broken, 0o640, owner); n != 5 || err == nil {
		t.Errorf("a failing reader = %d, %v", n, err)
	}
	data, err := b.Files.ReadFile(ctx, p, 0)
	if err != nil || string(data) != "first-second+part" {
		t.Errorf("the file = %q, %v", data, err)
	}
	if info, _ := b.Files.Stat(ctx, p); info.Perm() != 0o640 || info.Owner != "racksail" {
		t.Errorf("appending changed the file to %+v", info)
	}

	if err := b.Files.Symlink(ctx, p, "/var/lib/racksail/ai/link"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.AppendFrom(ctx, "/var/lib/racksail/ai/link", strings.NewReader("x"), 0o640, owner); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("appending through a link = %v", err)
	}
	if _, err := app.AppendFrom(ctx, "/var/lib/racksail/ai", strings.NewReader("x"), 0o640, owner); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("appending to a directory = %v", err)
	}
	if _, err := app.AppendFrom(ctx, "/nope/model.gguf", strings.NewReader("x"), 0o640, owner); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a missing directory = %v", err)
	}
	if _, err := app.AppendFrom(ctx, "relative", strings.NewReader("x"), 0o640, owner); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a relative path = %v", err)
	}
	if data, _ := b.Files.ReadFile(ctx, p, 0); string(data) != "first-second+part" {
		t.Errorf("a refused append changed the file to %q", data)
	}
	// A failure FailNext asks for adds nothing.
	m.FailNext("files.append", p, errors.New("disk full"))
	if n, err := app.AppendFrom(ctx, p, strings.NewReader("more"), 0o640, owner); n != 0 || err == nil {
		t.Errorf("a failed append = %d, %v", n, err)
	}
	if data, _ := b.Files.ReadFile(ctx, p, 0); string(data) != "first-second+part" {
		t.Errorf("a failed append changed the file to %q", data)
	}
	appends := 0
	for _, c := range m.Calls() {
		if c.Area == "files" && c.Op == "append" && c.Target == p {
			appends++
		}
	}
	if appends < 4 {
		t.Errorf("%d appends were recorded", appends)
	}
}

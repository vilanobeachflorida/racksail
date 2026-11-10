package sim

import (
	"archive/tar"
	"context"
	"io"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An archive packs the names it is told to first ahead of everything else,
// so a reader finds them without reading through the rest.
func TestPackFirst(t *testing.T) {
	ctx := context.Background()
	f := New(Options{}).Backend().Files
	f.Mkdir(ctx, "/srv/racksail/accounts/blog", 0o750, system.Owner{})
	f.Mkdir(ctx, "/srv/racksail/accounts/blog/out", 0o700, system.Owner{})
	f.Mkdir(ctx, "/srv/racksail/accounts/blog/out/data", 0o700, system.Owner{})
	for name, body := range map[string]string{
		"out/data/a.tar": "a", "out/data/b.tar": "b", "out/manifest.json": "{}", "out/secrets.json.age": "s", "out/zz.txt": "z",
	} {
		if err := f.WriteFile(ctx, "/srv/racksail/accounts/blog/"+name, []byte(body), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	tr, err := f.OpenTree(ctx, "/srv/racksail/accounts/blog")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	if _, err := system.Pack(ctx, tr, system.PackSpec{
		Source: "out", Dest: "out.tar.zst", Format: system.FormatTarZst, First: []string{"manifest.json", "secrets.json.age"},
	}); err != nil {
		t.Fatal(err)
	}
	r, err := tr.Open("out.tar.zst")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	dr, err := system.Decompress(system.FormatTarZst, r)
	if err != nil {
		t.Fatal(err)
	}
	defer dr.Close()
	var names []string
	rd := tar.NewReader(dr)
	for {
		h, err := rd.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	want := []string{"manifest.json", "secrets.json.age", "data/", "data/a.tar", "data/b.tar", "zz.txt"}
	if len(names) != len(want) {
		t.Fatalf("packed %q, want %q", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("packed %q, want %q", names, want)
		}
	}
	if _, err := system.Decompress(system.FormatZip, r); err == nil {
		t.Error("a zip archive read as a tar")
	}
}

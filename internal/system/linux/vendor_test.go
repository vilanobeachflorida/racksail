package linux

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// What an archive unpacked becomes readable by everyone, with its
// directories and programs usable by everyone, and a link is left alone
// rather than followed.
func TestReadableByAll(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, perm := range map[string]fs.FileMode{"src/scanner.c": 0o600, "src/configure": 0o700, "outside": 0o600} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(name), perm); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, perm); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../outside", filepath.Join(dir, "src", "link")); err != nil {
		t.Fatal(err)
	}
	if err := readableByAll(filepath.Join(dir, "src")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]fs.FileMode{"src": 0o755, "src/scanner.c": 0o644, "src/configure": 0o755, "outside": 0o600} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s is %v, want %v", name, got, want)
		}
	}
}

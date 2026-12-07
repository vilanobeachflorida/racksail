package security

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("%s differs from its golden file; run go test -update to see how:\n%s", name, got)
	}
}

func TestRenderClamd(t *testing.T) {
	golden(t, "clamd.conf", renderClamd(clamConfig(defaultSettings(), false)))
	s := defaultSettings()
	s.MaxFileMB = 2048
	golden(t, "clamd-large.conf", renderClamd(clamConfig(s, false)))
}

func TestRenderFreshclam(t *testing.T) {
	s := defaultSettings()
	s.SignatureChecks = 24
	golden(t, "freshclam.conf", renderFreshclam(clamConfig(s, false)))
}

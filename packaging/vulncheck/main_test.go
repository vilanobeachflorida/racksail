package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// govulncheck's output, cut down to what the check reads: an advisory the
// code calls that an alias sets aside, one it calls that nothing sets
// aside, and one in a package it only imports.
const output = `{"config": {"protocol_version": "v1.0.0", "scanner_name": "govulncheck"}}
{"progress": {"message": "Scanning your code and 12 packages across 3 dependent modules for known vulnerabilities..."}}
{"osv": {"id": "GO-2026-0001", "aliases": ["GHSA-aaaa-bbbb-cccc"], "summary": "Panic parsing tokens in example.com/jwt"}}
{"osv": {"id": "GO-2026-0002", "summary": "Path traversal in example.com/archive"}}
{"osv": {"id": "GO-2026-0003", "summary": "Weak keys in example.com/keys"}}
{"finding": {"osv": "GO-2026-0001", "trace": [
  {"module": "example.com/jwt", "version": "v1.0.0", "package": "example.com/jwt", "function": "Parse"},
  {"module": "github.com/vilanobeachflorida/racksail", "package": "github.com/vilanobeachflorida/racksail/internal/auth", "function": "Check", "receiver": "*verifier", "position": {"filename": "internal/auth/verify.go", "line": 40}}]}}
{"finding": {"osv": "GO-2026-0002", "fixed_version": "v1.4.2", "trace": [
  {"module": "example.com/archive", "version": "v1.4.1", "package": "example.com/archive/tar", "function": "Extract"},
  {"module": "example.com/archive", "version": "v1.4.1", "package": "example.com/archive", "function": "Open"},
  {"module": "github.com/vilanobeachflorida/racksail", "package": "github.com/vilanobeachflorida/racksail/modules/backups", "function": "restore", "position": {"filename": "modules/backups/restore.go", "line": 12}}]}}
{"finding": {"osv": "GO-2026-0003", "trace": [{"module": "example.com/keys", "version": "v0.3.0", "package": "example.com/keys"}]}}
`

var aside = []Ignore{{
	ID:             "GHSA-aaaa-bbbb-cccc",
	EffectiveUntil: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC),
	Reason:         "Racksail only parses tokens it signed itself.",
}}

func TestCheck(t *testing.T) {
	got, err := check(strings.NewReader(output), aside, time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("advisories = %+v, want the two the code calls", got)
	}
	if a := got[0]; a.ID != "GO-2026-0001" || a.Ignore == nil || a.Lapsed ||
		a.Trace != "internal/auth/verify.go:40: auth.verifier.Check calls jwt.Parse" {
		t.Errorf("set aside = %+v", a)
	}
	if a := got[1]; a.ID != "GO-2026-0002" || a.Ignore != nil || a.In != "example.com/archive@v1.4.1" ||
		a.Fixed != "example.com/archive@v1.4.2" || a.Summary != "Path traversal in example.com/archive" ||
		a.Trace != "modules/backups/restore.go:12: backups.restore calls archive.Open, which eventually calls tar.Extract" {
		t.Errorf("not set aside = %+v", a)
	}
	var out bytes.Buffer
	if n := report(&out, ".", "osv-scanner.toml", got); n != 1 {
		t.Errorf("report counted %d to look at, want 1:\n%s", n, &out)
	}
	if s := out.String(); strings.Contains(s, "GO-2026-0001:") || !strings.Contains(s, "GO-2026-0002: Path traversal") ||
		!strings.Contains(s, "1 advisories affect code it calls, besides 1 that osv-scanner.toml sets aside") {
		t.Errorf("report:\n%s", s)
	}
}

// An entry stops setting its advisory aside on its date, as osv-scanner's
// do.
func TestCheckAfterTheDate(t *testing.T) {
	got, err := check(strings.NewReader(output), aside, time.Date(2027, 3, 1, 0, 0, 1, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if !got[0].Lapsed {
		t.Errorf("%+v isn't lapsed", got[0])
	}
	var out bytes.Buffer
	if n := report(&out, ".", "osv-scanner.toml", got); n != 2 || !strings.Contains(out.String(), "set it aside until 2027-03-01, which has come") {
		t.Errorf("report counted %d:\n%s", n, &out)
	}
}

// Output that isn't govulncheck's, or that stops before it scanned, fails
// rather than passing for a clean scan.
func TestCheckNeedsAScan(t *testing.T) {
	for _, in := range []string{"", `{"progress": {"message": "x"}}`, `{"config": {}} {"finding": `} {
		if _, err := check(strings.NewReader(in), nil, time.Now()); err == nil {
			t.Errorf("check(%q) passed", in)
		}
	}
}

func TestVersion(t *testing.T) {
	if got := version("stdlib", "v1.27.2"); got != "Go 1.27.2" {
		t.Errorf("standard library = %q", got)
	}
	if got := version("example.com/jwt", "v1.0.0"); got != "example.com/jwt@v1.0.0" {
		t.Errorf("module = %q", got)
	}
}

// Every advisory the repository sets aside says why and when to look at it
// again.
func TestRepositoryIgnores(t *testing.T) {
	ignores, err := readIgnores("../osv-scanner.toml")
	if err != nil {
		t.Fatal(err)
	}
	if len(ignores) == 0 {
		t.Error("osv-scanner.toml sets nothing aside")
	}
}

func TestIgnoresNeedAReasonAndADate(t *testing.T) {
	advisory := []string{`id = "GO-2026-0001"`, `effectiveUntil = 2027-03-01`, `reason = "It doesn't apply."`}
	pkg := []string{`name = "left-pad"`, `version = "1.3.0"`, `ecosystem = "npm"`, `effectiveUntil = 2027-03-01`, `reason = "It never runs."`}
	read := func(table string, lines []string) error {
		file := filepath.Join(t.TempDir(), "osv-scanner.toml")
		if err := os.WriteFile(file, []byte(table+"\n"+strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := readIgnores(file)
		return err
	}
	for table, lines := range map[string][]string{"[[IgnoredVulns]]": advisory, "[[PackageOverrides]]": pkg} {
		if err := read(table, lines); err != nil {
			t.Errorf("%s with everything it needs: %v", table, err)
		}
		for i, line := range lines {
			if err := read(table, slices.Delete(slices.Clone(lines), i, i+1)); err == nil {
				t.Errorf("readIgnores accepted a %s entry without %s", table, line)
			}
		}
	}
}

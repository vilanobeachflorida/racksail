package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// The maintainer scripts pass ShellCheck as dpkg runs them, with /bin/sh.
// make ci-lint checks them in CI; this checks them wherever ShellCheck is
// installed, as soon as a template changes.
func TestScriptsPassShellCheck(t *testing.T) {
	shellcheck, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("ShellCheck isn't installed; make ci-lint runs it in CI")
	}
	p, err := Render(Binary)
	if err != nil {
		t.Fatal(err)
	}
	scripts, err := p.Scripts()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var files []string
	for name, data := range scripts {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, data, 0o755); err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	slices.Sort(files)
	if out, err := exec.Command(shellcheck, append([]string{"--shell=sh"}, files...)...).CombinedOutput(); err != nil {
		t.Errorf("ShellCheck: %v\n%s", err, out)
	}
}

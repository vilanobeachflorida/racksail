package builder

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The build scripts pass ShellCheck as builds run them, with /bin/sh:
// those the golden files keep, which make ci-lint checks in CI, and every
// popular build's on both architectures, with one extension, many or none
// to check. This checks them wherever ShellCheck is installed, as soon as
// a renderer changes.
func TestBuildScriptsPassShellCheck(t *testing.T) {
	shellcheck, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("ShellCheck isn't installed; make ci-lint runs it on the golden scripts in CI")
	}
	dir := t.TempDir()
	var files []string
	write := func(name string, p BuildPlan) {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(RenderScript(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	for _, b := range renderedBuilds {
		write(b.file, b.plan(t))
	}
	for i, c := range PopularRecipes() {
		for _, arch := range []string{AMD64, ARM64} {
			p, err := planBuild(c, arch)
			if err != nil {
				t.Fatalf("%s: %v", c.Title(), err)
			}
			write(fmt.Sprintf("popular-%02d-%s-%s-%s.sh", i, c.Runtime, c.Version, arch), p)
		}
	}
	plain := renderedBuild{"php-plain.sh", RecipeSpec{Runtime: PHP, Version: "8.4"}, AMD64}
	write(plain.file, plain.plan(t))
	if out, err := exec.Command(shellcheck, append([]string{"--shell=sh"}, files...)...).CombinedOutput(); err != nil {
		t.Errorf("ShellCheck: %v\n%s", err, out)
	}
}

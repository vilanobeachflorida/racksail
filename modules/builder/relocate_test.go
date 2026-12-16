package builder

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// stepOf cuts one step out of a rendered build script: its lines from the
// step's line up to the next step.
func stepOf(t *testing.T, script, title string) string {
	t.Helper()
	start := strings.Index(script, "step '"+title+"'\n")
	if start < 0 {
		t.Fatalf("the script has no step %q", title)
	}
	rest := script[start+len("step '"+title+"'\n"):]
	if end := strings.Index(rest, "\nstep "); end >= 0 {
		rest = rest[:end+1]
	}
	return rest
}

// runStep runs a step of a build script with sh, as the build would, with
// the prefix and work directory given and the commands in bin first on the
// PATH.
func runStep(t *testing.T, step, prefix, work, bin string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-eu", "-c", step)
	cmd.Env = append(os.Environ(), "PREFIX="+prefix, "WORK="+work, "PATH="+bin+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A PHP build's commands find the bundle from wherever they are run, so a
// bundle copied or mounted at another path runs PHP with its own php.ini,
// conf.d and extensions, as a site's sandbox mounts it.
func TestPHPBundlesRunFromAnyDirectory(t *testing.T) {
	if _, err := exec.LookPath("readlink"); err != nil {
		t.Skip("no readlink")
	}
	c := content(RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "opcache"}}})
	p, err := planBuild(c, AMD64)
	if err != nil {
		t.Fatal(err)
	}
	script := RenderScript(p)
	dir := t.TempDir()
	built, work, bin := filepath.Join(dir, "built"), filepath.Join(dir, "work"), filepath.Join(dir, "bin")
	// What make install leaves: PHP's programs, which say where they run
	// from and what PHP would be told, and a script that isn't one.
	report := "#!/bin/sh\necho \"$0|$PHPRC|$PHP_INI_SCAN_DIR|$RACKSAIL_PHP_ROOT|$*\"\n"
	writeExecutable(t, filepath.Join(built, "bin", "php"), report)
	writeExecutable(t, filepath.Join(built, "sbin", "php-fpm"), report)
	writeExecutable(t, filepath.Join(built, "bin", "phpize"), "#!/bin/sh\n")
	// The build root's file says which are programs.
	writeExecutable(t, filepath.Join(bin, "file"), "#!/bin/sh\ncase \"$2\" in */phpize) echo 'POSIX shell script' ;; *) echo 'ELF 64-bit LSB pie executable' ;; esac\n")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	runStep(t, stepOf(t, script, "Making PHP run from wherever the bundle is"), built, work, bin)
	if data, _ := os.ReadFile(filepath.Join(built, "bin", "phpize")); string(data) != "#!/bin/sh\n" {
		t.Errorf("phpize was wrapped: %q", data)
	}

	moved := filepath.Join(dir, "elsewhere", "builds", "x")
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(built, moved); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(moved)
	if err != nil {
		t.Fatal(err)
	}
	for _, prog := range []string{"bin/php", "sbin/php-fpm"} {
		out, err := exec.Command(filepath.Join(moved, prog), "-c", "site.ini", "a b").Output()
		if err != nil {
			t.Fatalf("%s: %v", prog, err)
		}
		name := filepath.Base(prog)
		want := filepath.Join(real, "libexec", name) + "|" + real + "/etc|" + real + "/etc/conf.d|" + real + "|-c site.ini a b\n"
		if string(out) != want {
			t.Errorf("%s ran\n%s\nnot\n%s", prog, out, want)
		}
	}
}

// What runs a PHP build may name more directories of ini files after an empty
// one, which stands for the bundle's: they are read after it, also by the PHP
// that one starts. Anything else the variable holds names another PHP's
// files, and PHP before 7.0 gets the bundle's alone.
func TestPHPBundlesReadMoreIniFiles(t *testing.T) {
	if _, err := exec.LookPath("readlink"); err != nil {
		t.Skip("no readlink")
	}
	for _, version := range []string{"8.4", "7.0", "5.6", "5.4"} {
		p, err := planBuild(content(RecipeSpec{Runtime: PHP, Version: version}), AMD64)
		if err != nil {
			t.Fatal(err)
		}
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		built, work, bin := filepath.Join(dir, "built"), filepath.Join(dir, "work"), filepath.Join(dir, "bin")
		// PHP runs itself once more when it is asked to, as Composer does.
		writeExecutable(t, filepath.Join(built, "bin", "php"), "#!/bin/sh\necho \"$PHP_INI_SCAN_DIR\"\n[ $# = 0 ] || \"$1\"\n")
		writeExecutable(t, filepath.Join(bin, "file"), "#!/bin/sh\necho 'ELF 64-bit LSB pie executable'\n")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		runStep(t, stepOf(t, RenderScript(p), "Making PHP run from wherever the bundle is"), built, work, bin)
		own := filepath.Join(built, "etc", "conf.d")
		more := compareVersions(version, "7.0") >= 0
		for set, want := range map[string]string{
			"-":         own,
			"":          own,
			":/x":       own + ":/x",
			":/x:/y":    own + ":/x:/y",
			"/etc/php":  own,
			"/etc/p:/x": own,
		} {
			if !more {
				want = own
			}
			php := filepath.Join(built, "bin", "php")
			cmd := exec.Command(php, php)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			if set != "-" {
				cmd.Env = append(cmd.Env, "PHP_INI_SCAN_DIR="+set)
			}
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != want+"\n"+want+"\n" {
				t.Errorf("PHP %s with PHP_INI_SCAN_DIR=%s reads %q, %v, not %q twice", version, set, out, err, want)
			}
		}
	}
}

// A PHP build's ini files name its extensions through the variable its
// commands set to the bundle's directory, written as it is for PHP to
// expand, and load the Zend ones by their full path through it.
func TestPHPFindsItsExtensionsThroughTheBundle(t *testing.T) {
	c := content(RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "opcache"}, {Name: "redis"}}})
	p, err := planBuild(c, AMD64)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	built, work := filepath.Join(dir, "built"), filepath.Join(dir, "work")
	writeExecutable(t, filepath.Join(built, "bin", "php-config"), "#!/bin/sh\necho \""+built+"/lib/php/extensions/no-debug-non-zts-20240924\"\n")
	for _, d := range []string{work, filepath.Join(built, "etc", "conf.d")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runStep(t, stepOf(t, RenderScript(p), "Writing the ini files"), built, work, "/nonexistent")
	ini, err := os.ReadFile(filepath.Join(built, "etc", "conf.d", "10-extensions.ini"))
	if err != nil {
		t.Fatal(err)
	}
	want := `; The extensions this build loads, from wherever the bundle is.
extension_dir = "${RACKSAIL_PHP_ROOT}/lib/php/extensions/no-debug-non-zts-20240924"
zend_extension = "${RACKSAIL_PHP_ROOT}/lib/php/extensions/no-debug-non-zts-20240924/opcache.so"
extension = redis.so
`
	if string(ini) != want {
		t.Errorf("10-extensions.ini is\n%s\nnot\n%s", ini, want)
	}
}

// Python's scripts run the python beside them wherever the bundle is.
func TestPythonScriptsRunFromAnyDirectory(t *testing.T) {
	if _, err := exec.LookPath("readlink"); err != nil {
		t.Skip("no readlink")
	}
	c := content(RecipeSpec{Runtime: Python, Version: "3.13"})
	p, err := planBuild(c, AMD64)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	built, work := filepath.Join(dir, "built"), filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	// The interpreter here only says what it was asked to run.
	writeExecutable(t, filepath.Join(built, "bin", "python3.13"), "#!/bin/sh\necho \"$0 $*\"\n")
	writeExecutable(t, filepath.Join(built, "bin", "pip3"), "#!"+built+"/bin/python3.13\nimport pip\n")
	runStep(t, stepOf(t, RenderScript(p), "Making the scripts run from wherever the bundle is"), built, work, "/nonexistent")
	data, err := os.ReadFile(filepath.Join(built, "bin", "pip3"))
	if err != nil || !strings.HasPrefix(string(data), "#!/bin/sh\n'''exec' ") || !strings.HasSuffix(string(data), "' '''\nimport pip\n") {
		t.Fatalf("pip3 is now %q, %v", data, err)
	}
	moved := filepath.Join(dir, "elsewhere")
	if err := os.Rename(built, moved); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(moved)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(filepath.Join(moved, "bin", "pip3"), "install", "x").Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(real, "bin", "python3.13") + " " + filepath.Join(moved, "bin", "pip3") + " install x\n"; string(out) != want {
		t.Errorf("pip3 ran %q, not %q", out, want)
	}
}

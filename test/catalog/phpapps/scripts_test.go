package phpapps

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// The simulated server records the commands a deploy runs without running
// them, so these tests run what the recipes' commands hand to PHP: the
// scripts must parse, and the installers that take passwords must get
// them without the passwords showing on any command line, which every
// account on a server can read while a process runs.

// siteCommands are the commands of a recipe's sites: their builds, hooks
// and scheduled jobs, with the site's secret variable names.
type siteCommands struct {
	commands []string
	secrets  []string
}

func commandsOf(t *testing.T, r *recipes.Recipe) []siteCommands {
	t.Helper()
	var out []siteCommands
	for _, res := range r.Resources {
		if res.Kind != web.Site.Name() {
			continue
		}
		raw, err := json.Marshal(res.Spec)
		if err != nil {
			t.Fatal(err)
		}
		var spec struct {
			Build struct {
				Commands []string `json:"commands"`
			} `json:"build"`
			Hooks struct {
				Before []string `json:"before"`
				After  []string `json:"after"`
			} `json:"hooks"`
			Schedules []struct {
				Command string `json:"command"`
			} `json:"schedules"`
			SecretNames []string `json:"secretNames"`
		}
		if err := json.Unmarshal(raw, &spec); err != nil {
			t.Fatal(err)
		}
		sc := siteCommands{commands: slices.Concat(spec.Build.Commands, spec.Hooks.Before, spec.Hooks.After)}
		for _, j := range spec.Schedules {
			sc.commands = append(sc.commands, j.Command)
		}
		// The site's database password reaches it as DB_PASSWORD.
		sc.secrets = append([]string{"DB_PASSWORD"}, spec.SecretNames...)
		out = append(out, sc)
	}
	return out
}

func readRecipe(t *testing.T, id string) *recipes.Recipe {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(appsDir, id, "recipe.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := recipes.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// words splits a command as the web module does: single quotes keep
// everything, double quotes and backslashes work as in a shell.
func words(t *testing.T, s string) []string {
	t.Helper()
	var (
		out     []string
		cur     strings.Builder
		inWord  bool
		quote   rune
		escaped bool
	)
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			switch r {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				cur.WriteRune(r)
			}
		case r == '\\':
			escaped, inWord = true, true
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 || escaped {
		t.Fatalf("unclosed quote in %q", s)
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out
}

var inputRef = regexp.MustCompile(`\$\{inputs\.([A-Za-z0-9_]+)\}`)

// phpCode is the PHP a command hands to PHP: the script of php -r, and
// the code and --exec of wp eval, with the recipe's inputs filled in.
func phpCode(t *testing.T, r *recipes.Recipe, cmd string) []string {
	t.Helper()
	w := words(t, inputRef.ReplaceAllStringFunc(cmd, func(m string) string {
		if v, ok := r.Tests.Inputs[inputRef.FindStringSubmatch(m)[1]].(string); ok {
			return v
		}
		return "x"
	}))
	switch {
	case len(w) >= 3 && w[0] == "php" && w[1] == "-r":
		return []string{w[2]}
	case len(w) >= 2 && w[0] == "wp" && w[1] == "eval":
		var code []string
		for _, a := range w[2:] {
			if v, ok := strings.CutPrefix(a, "--exec="); ok {
				code = append(code, v)
			} else if !strings.HasPrefix(a, "--") {
				code = append(code, a)
			}
		}
		return code
	}
	return nil
}

// TestScriptsParse checks that every PHP script the recipes run parses.
func TestScriptsParse(t *testing.T) {
	php := needPHP(t)
	dir := t.TempDir()
	for _, a := range apps {
		r := readRecipe(t, a.id)
		n := 0
		for _, sc := range commandsOf(t, r) {
			for _, cmd := range sc.commands {
				for _, code := range phpCode(t, r, cmd) {
					n++
					f := filepath.Join(dir, fmt.Sprintf("%s-%d.php", a.id, n))
					if err := os.WriteFile(f, []byte("<?php "+code), 0o600); err != nil {
						t.Fatal(err)
					}
					if out, err := exec.Command(php, "-l", f).CombinedOutput(); err != nil {
						t.Errorf("%s: a script doesn't parse: %s\n%s", a.id, out, code)
					}
				}
			}
		}
	}
}

// Installers that take passwords run inside a PHP process of their own,
// whose arguments $runWith builds from the environment there.
var (
	runDef     = regexp.MustCompile(`\$run = function .*?exit\(1\); \};`)
	runWithDef = regexp.MustCompile(`\$runWith = function .*?\]\); \};`)
	runWithUse = regexp.MustCompile(`\$runWith\(\[.*?\]\);`)
	toolOf     = regexp.MustCompile(`^\$runWith\(\["([^"]+)"`)
)

// stub stands in for an installer: it records the arguments it was given
// and the command line of its process.
const stub = `<?php
$cmdline = is_readable("/proc/self/cmdline") ? str_replace("\0", " ", file_get_contents("/proc/self/cmdline"))
    : shell_exec("ps -ww -o command= -p " . getmypid());
file_put_contents(getenv("STUB_OUT"), json_encode(["argv" => $_SERVER["argv"], "cmdline" => $cmdline]));
`

// TestInstallersKeepPasswordsOffCommandLines runs each installer call of
// the recipes against a stand-in installer, which must get every password
// it is given while none of them shows on its command line.
func TestInstallersKeepPasswordsOffCommandLines(t *testing.T) {
	php := needPHP(t)
	calls := 0
	for _, a := range apps {
		r := readRecipe(t, a.id)
		for _, sc := range commandsOf(t, r) {
			for _, cmd := range sc.commands {
				for _, code := range phpCode(t, r, cmd) {
					uses := runWithUse.FindAllString(code, -1)
					if len(uses) == 0 {
						continue
					}
					run, runWith := runDef.FindString(code), runWithDef.FindString(code)
					if run == "" || runWith == "" {
						t.Fatalf("%s: a script calls $runWith without defining it and $run", a.id)
					}
					for _, use := range uses {
						calls++
						checkInstaller(t, php, a.id, sc.secrets, run+"\n"+runWith+"\n"+use)
					}
				}
			}
		}
	}
	if calls == 0 {
		t.Fatal("no recipe runs an installer through $runWith")
	}
}

func checkInstaller(t *testing.T, php, id string, secrets []string, call string) {
	t.Helper()
	values := map[string]string{}
	for i, name := range secrets {
		values[name] = fmt.Sprintf("secret-%d-of-%s", i, id)
	}
	tool, argv, cmdline := runInstaller(t, php, id, call, values)
	if len(argv) == 0 || argv[0] != tool || !strings.Contains(cmdline, "getenv") {
		t.Errorf("%s: %s ran with %q from %q", id, tool, argv, cmdline)
	}
	given := 0
	for name, v := range values {
		if strings.Contains(cmdline, v) {
			t.Errorf("%s: %s's command line shows %s", id, tool, name)
		}
		if slices.ContainsFunc(argv, func(a string) bool { return strings.HasSuffix(a, "="+v) }) {
			given++
		}
	}
	if given == 0 {
		t.Errorf("%s: %s got none of the site's passwords: %q", id, tool, argv)
	}
}

// runInstaller runs an installer call against the stand-in, in a site's
// environment holding env, and returns the installer it names, the
// arguments the stand-in got and its process's command line.
func runInstaller(t *testing.T, php, id, call string, env map[string]string) (tool string, argv []string, cmdline string) {
	t.Helper()
	dir := t.TempDir()
	named := toolOf.FindStringSubmatch(strings.TrimSpace(call[strings.LastIndex(call, "$runWith(["):]))
	if named == nil {
		t.Fatalf("%s: no installer named in %s", id, call)
	}
	tool = named[1]
	stubPath := filepath.Join(dir, "release", tool)
	if err := os.MkdirAll(filepath.Dir(stubPath), 0o700); err != nil {
		t.Fatal(err)
	}
	// Upstream's command-line tools start with a #! line, which PHP skips
	// in a file it is asked to include too.
	if err := os.WriteFile(stubPath, []byte("#!/usr/bin/env php\n"+stub), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "call.php")
	// What the call reads from the rest of its script is left undefined.
	if err := os.WriteFile(script, []byte("<?php error_reporting(E_ALL & ~E_WARNING);\n"+call), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.json")
	c := exec.Command(php, script)
	c.Dir = filepath.Join(dir, "release")
	c.Env = append(os.Environ(), "STUB_OUT="+out)
	for name, v := range env {
		c.Env = append(c.Env, name+"="+v)
	}
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%s: running %s failed: %v\n%s", id, tool, err, b)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("%s: %s didn't run inside the process $runWith started: %v", id, tool, err)
	}
	var got struct {
		Argv    []string `json:"argv"`
		Cmdline string   `json:"cmdline"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return tool, got.Argv, got.Cmdline
}

// TestSecretsStayOffCommandLines catches a password glued onto an option
// of a command, the way an installer's options take it, in scripts PHP
// alone can't check.
func TestSecretsStayOffCommandLines(t *testing.T) {
	for _, a := range apps {
		r := readRecipe(t, a.id)
		for _, sc := range commandsOf(t, r) {
			glued := regexp.MustCompile(`="\s*\.\s*getenv\(\\?"(` + strings.Join(sc.secrets, "|") + `)\\?"\)`)
			for _, cmd := range sc.commands {
				for _, m := range glued.FindAllStringSubmatch(cmd, -1) {
					t.Errorf("%s: a command puts %s on an option, where it would show on a command line", a.id, m[1])
				}
			}
		}
	}
}

// TestComposerLines holds the Symfony packages a build requires by name to
// the release line of the skeleton the recipe deploys, since Composer
// would otherwise install the newest line the PHP version allows.
func TestComposerLines(t *testing.T) {
	for _, a := range apps {
		r := readRecipe(t, a.id)
		parts := strings.SplitN(r.Version, ".", 3)
		line := strings.Join(parts[:min(2, len(parts))], ".") + ".*"
		for _, sc := range commandsOf(t, r) {
			for _, cmd := range sc.commands {
				w := words(t, cmd)
				if len(w) < 2 || w[0] != "composer" || w[1] != "require" {
					continue
				}
				for _, pkg := range w[2:] {
					name, constraint, _ := strings.Cut(pkg, ":")
					if a.id == "symfony" && strings.HasPrefix(name, "symfony/") && constraint != line {
						t.Errorf("%s: the build requires %s on %q, not on the line %s of version %s", a.id, name, constraint, line, r.Version)
					}
				}
			}
		}
	}
}

// needPHP finds PHP, which the recipes' scripts need, or skips.
func needPHP(t *testing.T) string {
	t.Helper()
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("PHP isn't installed")
	}
	return php
}

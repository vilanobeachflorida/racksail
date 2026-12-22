// Command vulncheck runs govulncheck on each of the repository's Go modules
// and fails when their code calls the vulnerable code of an advisory that
// osv-scanner's configuration doesn't set aside. govulncheck can't be told
// that an advisory doesn't apply, and osv-scanner's configuration already
// lists each advisory that doesn't affect Racksail with its reason and the
// date it lapses on, so one review covers both scanners.
//
//	go run ./packaging/vulncheck -govulncheck golang.org/x/vuln/cmd/govulncheck@v1.8.0 \
//		-config packaging/osv-scanner.toml . sdk/go addons
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

func main() {
	govulncheck := flag.String("govulncheck", "", "the govulncheck command to run, as a package at a version")
	config := flag.String("config", "packaging/osv-scanner.toml", "osv-scanner's configuration, whose ignored advisories apply here too")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "usage: vulncheck -govulncheck golang.org/x/vuln/cmd/govulncheck@version [-config file] dir...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *govulncheck == "" || flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(context.Background(), *govulncheck, *config, flag.Args(), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, govulncheck, config string, dirs []string, stdout io.Writer) error {
	ignores, err := readIgnores(config)
	if err != nil {
		return err
	}
	today := time.Now().UTC()
	affected := 0
	for _, dir := range dirs {
		out, err := scan(ctx, govulncheck, dir)
		if err != nil {
			return err
		}
		advisories, err := check(bytes.NewReader(out), ignores, today)
		if err != nil {
			return fmt.Errorf("govulncheck in %s: %w", dir, err)
		}
		affected += report(stdout, dir, config, advisories)
	}
	if affected > 0 {
		return fmt.Errorf("%d advisories affect code Racksail calls: update what they're in, or review each one and set it aside in %s with the reason and a date", affected, config)
	}
	return nil
}

// scan runs govulncheck on the module in dir and returns what it writes.
// With -format json it exits successfully whatever it finds.
func scan(ctx context.Context, govulncheck, dir string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", "run", govulncheck, "-format", "json", "./...")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("govulncheck in %s: %w\n%s", dir, err, stderr.String())
	}
	return out, nil
}

// Ignore is an advisory osv-scanner's configuration sets aside.
type Ignore struct {
	ID             string    `toml:"id"`
	EffectiveUntil time.Time `toml:"effectiveUntil"`
	Reason         string    `toml:"reason"`
}

// appliesOn reports whether the entry still sets its advisory aside on a
// day. As in osv-scanner, it stops at the start of its effectiveUntil date.
func (ig Ignore) appliesOn(day time.Time) bool {
	y, m, d := ig.EffectiveUntil.Date()
	return day.Before(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
}

// readIgnores reads the advisories a configuration sets aside, each of
// which has to say why and when it lapses. So does each package it sets
// aside whole, which only osv-scanner goes by, and at one version: govulncheck
// knows by itself whether a module's code is called.
func readIgnores(file string) ([]Ignore, error) {
	var c struct {
		IgnoredVulns     []Ignore `toml:"IgnoredVulns"`
		PackageOverrides []struct {
			Name           string    `toml:"name"`
			Version        string    `toml:"version"`
			Ecosystem      string    `toml:"ecosystem"`
			EffectiveUntil time.Time `toml:"effectiveUntil"`
			Reason         string    `toml:"reason"`
		} `toml:"PackageOverrides"`
	}
	if _, err := toml.DecodeFile(file, &c); err != nil {
		return nil, err
	}
	for _, ig := range c.IgnoredVulns {
		if ig.ID == "" || ig.EffectiveUntil.IsZero() || strings.TrimSpace(ig.Reason) == "" {
			return nil, fmt.Errorf("%s: each ignored advisory needs an id, a reason and an effectiveUntil date, and %q doesn't have them all", file, ig.ID)
		}
	}
	for _, p := range c.PackageOverrides {
		if p.Name == "" || p.Version == "" || p.Ecosystem == "" || p.EffectiveUntil.IsZero() || strings.TrimSpace(p.Reason) == "" {
			return nil, fmt.Errorf("%s: each package set aside needs a name, a version, an ecosystem, a reason and an effectiveUntil date, and %q doesn't have them all", file, p.Name)
		}
	}
	return c.IgnoredVulns, nil
}

// Advisory is an advisory whose vulnerable code a module's code calls.
type Advisory struct {
	ID      string
	Summary string
	// In is the module with the vulnerable code, at the version used, and
	// Fixed the version that fixes it, if one does.
	In    string
	Fixed string
	// Trace is an example of how the code reaches the vulnerable code.
	Trace string
	// Ignore is the entry that sets the advisory aside, if one names it or
	// one of its aliases, and Lapsed says that entry's date has passed.
	Ignore *Ignore
	Lapsed bool
}

// message is one of the objects govulncheck -format json writes.
type message struct {
	Config *json.RawMessage `json:"config"`
	OSV    *struct {
		ID      string   `json:"id"`
		Aliases []string `json:"aliases"`
		Summary string   `json:"summary"`
	} `json:"osv"`
	Finding *struct {
		OSV          string  `json:"osv"`
		FixedVersion string  `json:"fixed_version"`
		Trace        []frame `json:"trace"`
	} `json:"finding"`
}

// frame is a step of a finding's trace, which runs from the vulnerable
// function to the code that leads to it.
type frame struct {
	Module   string `json:"module"`
	Version  string `json:"version"`
	Package  string `json:"package"`
	Function string `json:"function"`
	Receiver string `json:"receiver"`
	Position *struct {
		Filename string `json:"filename"`
		Line     int    `json:"line"`
	} `json:"position"`
}

// check reads govulncheck's JSON and returns, by ID, the advisories whose
// vulnerable code is called. One found only in a package the code imports,
// or a module it requires, isn't called and isn't returned.
func check(r io.Reader, ignores []Ignore, day time.Time) ([]Advisory, error) {
	dec := json.NewDecoder(r)
	configured := false
	aliases := map[string][]string{}
	summaries := map[string]string{}
	called := map[string]*Advisory{}
	for {
		var m message
		err := dec.Decode(&m)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading its output: %w", err)
		}
		switch {
		case m.Config != nil:
			configured = true
		case m.OSV != nil:
			aliases[m.OSV.ID] = m.OSV.Aliases
			summaries[m.OSV.ID] = m.OSV.Summary
		case m.Finding != nil:
			f := m.Finding
			if len(f.Trace) == 0 || f.Trace[0].Function == "" || called[f.OSV] != nil {
				continue
			}
			v := f.Trace[0]
			a := &Advisory{ID: f.OSV, In: version(v.Module, v.Version), Trace: trace(f.Trace)}
			if f.FixedVersion != "" {
				a.Fixed = version(v.Module, f.FixedVersion)
			}
			called[f.OSV] = a
		}
	}
	if !configured {
		return nil, errors.New("its output has no configuration, so it didn't scan")
	}
	out := make([]Advisory, 0, len(called))
	for id, a := range called {
		a.Summary = summaries[id]
		names := append([]string{id}, aliases[id]...)
		for i := range ignores {
			if slices.Contains(names, ignores[i].ID) {
				a.Ignore = &ignores[i]
				a.Lapsed = !ignores[i].appliesOn(day)
				break
			}
		}
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// version names a module at a version, or the Go release for the standard
// library.
func version(module, v string) string {
	if module == "stdlib" || module == "toolchain" {
		return "Go " + strings.TrimPrefix(v, "v")
	}
	return module + "@" + v
}

// trace says how the code reaches the vulnerable function, the trace's
// first frame, from its own call, the last.
func trace(frames []frame) string {
	n := len(frames)
	if n == 1 {
		return name(frames[0])
	}
	s := name(frames[n-1]) + " calls " + name(frames[n-2])
	if n > 2 {
		s += ", which eventually calls " + name(frames[0])
	}
	if p := frames[n-1].Position; p != nil {
		s = fmt.Sprintf("%s:%d: %s", p.Filename, p.Line, s)
	}
	return s
}

func name(f frame) string {
	s := path.Base(f.Package) + "."
	if r := strings.TrimPrefix(f.Receiver, "*"); r != "" {
		s += r + "."
	}
	return s + f.Function
}

// report writes what govulncheck found in dir and returns how many
// advisories need someone to look at them.
func report(w io.Writer, dir, config string, advisories []Advisory) int {
	affected, aside := 0, 0
	for _, a := range advisories {
		if a.Ignore != nil && !a.Lapsed {
			aside++
			continue
		}
		affected++
		fmt.Fprintf(w, "%s: %s\n    in %s, ", a.ID, a.Summary, a.In)
		if a.Fixed != "" {
			fmt.Fprintf(w, "fixed in %s\n", a.Fixed)
		} else {
			fmt.Fprintln(w, "which no release fixes yet")
		}
		fmt.Fprintf(w, "    %s\n", a.Trace)
		if a.Lapsed {
			fmt.Fprintf(w, "    %s set it aside until %s, which has come\n", config, a.Ignore.EffectiveUntil.Format(time.DateOnly))
		}
	}
	fmt.Fprintf(w, "govulncheck in %s: %d advisories affect code it calls", dir, affected)
	if aside > 0 {
		fmt.Fprintf(w, ", besides %d that %s sets aside", aside, config)
	}
	fmt.Fprintln(w)
	return affected
}

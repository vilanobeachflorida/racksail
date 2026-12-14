package architecture

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	// protocolOnlyGrows finds a clause that has the agent protocol only ever
	// adding operations, or never dropping one.
	protocolOnlyGrows = regexp.MustCompile(`(?i)\bagent(?:'s)? protocol\b[^.;:]*\b(?:only (?:ever )?(?:adds|gains|grows)|never (?:drops|removes|loses))\b`)
	// withinAMajorVersion finds a clause that bounds what it says to one of
	// the protocol's major versions, within which that holds.
	withinAMajorVersion = regexp.MustCompile(`(?i)\b(?:within|inside|in) (?:a|one|the same|each|any) major version\b`)
	// clauseEnd ends a clause.
	clauseEnd = regexp.MustCompile(`[.;:]`)
)

// onlyGrows returns where a text has the agent protocol only ever adding
// operations, or never dropping one, other than within a major version, or
// "" when it doesn't.
func onlyGrows(text string) string {
	for _, clause := range clauseEnd.Split(text, -1) {
		if m := protocolOnlyGrows.FindString(clause); m != "" && !withinAMajorVersion.MatchString(clause) {
			return m
		}
	}
	return ""
}

func TestOnlyGrows(t *testing.T) {
	for _, s := range []string{
		"a server one minor release behind the panel keeps working meanwhile, since the agent protocol only ever adds operations, though accounts move only to servers on the panel's release",
		"The agent's protocol only gains operations.",
		"the agent protocol never drops an operation, so its major version stays the same",
	} {
		if onlyGrows(s) == "" {
			t.Errorf("%q isn't found", s)
		}
	}
	for _, s := range []string{
		"an operation its own release dropped, which raises the agent protocol's major version for earlier panels' sake, is one it no longer calls",
		"Within a major version, the agent protocol only adds operations and optional fields.",
		"The add-on protocol only adds fields",
		"The agent protocol is versioned. Releases are only ever added to the tables",
	} {
		if m := onlyGrows(s); m != "" {
			t.Errorf("%q is found in %q", m, s)
		}
	}
}

// constDoc returns the doc comment of a constant a Go file declares, on
// one line.
func constDoc(t *testing.T, file, name string) string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			for _, n := range v.Names {
				if n.Name != name {
					continue
				}
				doc := v.Doc
				if doc == nil {
					doc = g.Doc
				}
				return strings.Join(strings.Fields(doc.Text()), " ")
			}
		}
	}
	t.Fatalf("%s declares no constant %s", file, name)
	return ""
}

// goComments returns the comments of the Go files git tracks that keep
// says to look at, by where each starts: a run of comment lines as one line
// of text. Files under testdata are left out, and so are this package's,
// which name what its tests look for.
func goComments(t *testing.T, keep func(file string) bool) map[string]string {
	t.Helper()
	here := packageDir(t) + "/"
	out := map[string]string{}
	for _, f := range trackedFiles(t) {
		if path.Ext(f) != ".go" || strings.Contains("/"+f, "/testdata/") || strings.HasPrefix(f, here) || !keep(f) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(repoRoot, f))
		if errors.Is(err, fs.ErrNotExist) {
			// Deleted, though not yet in git's index.
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		var run []string
		start := 0
		flush := func() {
			if len(run) > 0 {
				out[fmt.Sprintf("%s:%d", f, start)] = strings.Join(run, " ")
				run = nil
			}
		}
		for i, line := range strings.Split(string(data), "\n") {
			text, ok := strings.CutPrefix(strings.TrimSpace(line), "//")
			if !ok {
				flush()
				continue
			}
			if len(run) == 0 {
				start = i + 1
			}
			run = append(run, strings.TrimSpace(text))
		}
		flush()
	}
	return out
}

// TestAgentProtocolVersionRuleIsTheSameEverywhere holds what these
// documents, the site's pages and the code's comments say of the agent
// protocol's versions to agent.ProtocolVersion's rule, under which its
// major version changes when an operation is gone: the agent's page says
// so, and nothing has the protocol only ever adding operations. The
// cluster's version-skew policy still rested on that after twelve
// operations had gone and the protocol had gone to 3.0.0.
func TestAgentProtocolVersionRuleIsTheSameEverywhere(t *testing.T) {
	const gone = "an operation is gone"
	rule := constDoc(t, filepath.Join(repoRoot, "internal", "agent", "server.go"), "ProtocolVersion")
	if !strings.Contains(rule, gone) {
		t.Fatalf("agent.ProtocolVersion doesn't say its major version changes when %s, the rule this test holds the documents to: %q", gone, rule)
	}
	page := sitePages + "architecture/agent.md"
	said := false
	for _, b := range blocks(readDoc(t, page)) {
		said = said || strings.Contains(b, "major version") && strings.Contains(b, gone)
	}
	if !said {
		t.Errorf("%s doesn't say the agent protocol's major version changes when %s, as agent.ProtocolVersion does", page, gone)
	}
	for _, doc := range documents(t) {
		for _, b := range blocks(readDoc(t, doc)) {
			if m := onlyGrows(b); m != "" {
				t.Errorf("%s says %q, though the agent protocol drops operations, raising its major version", doc, m)
			}
		}
	}
	for where, comment := range goComments(t, func(string) bool { return true }) {
		if m := onlyGrows(comment); m != "" {
			t.Errorf("%s says %q, though the agent protocol drops operations, raising its major version", where, m)
		}
	}
}

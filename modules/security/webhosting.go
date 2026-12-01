package security

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What the module knows of web hosting is all here: the names of its
// sites' actions, the fields of their settings, status and inputs it
// reads, the steps of its plans that bring files into a site's release or
// make one live, where those releases are, and which release a site's
// settings make live. Web hosting provides no capability that says what a
// change of a site puts live, and the deploy checks have to read it before
// anything runs; webhosting_test.go holds these names to web hosting's own
// types and operations, and the release the checks read to the one web
// hosting itself then makes live, so a change there fails this module's
// tests rather than leaving the checks reading the wrong release or
// nothing.

// siteDir is the folder of a site within its account's files, releaseDir
// that of one of its releases, and siteFilesDir that of a site whose files
// are edited in place.
func siteDir(site string) string { return path.Join("sites", site) }

func releaseDir(site, release string) string { return path.Join(siteDir(site), "releases", release) }

func siteFilesDir(site string) string { return path.Join(siteDir(site), "files") }

// liveDir is the folder of a site's live files: its live release, or its
// files when they're edited in place; "" before a release is live.
func liveDir(site siteSpec, st siteStatus) string {
	if site.direct() {
		return siteFilesDir(site.Name)
	}
	if st.Release == "" {
		return ""
	}
	return releaseDir(site.Name, st.Release)
}

// rollbackInput is web.site's rollback input.
type rollbackInput struct {
	Release string `json:"release"`
}

// siteKind is web hosting's sites' kind.
const siteKind = "web.site"

// The web.site operations and actions that put files live, which the
// module checks.
const (
	actionDeploy   = "deploy"
	actionPush     = "push"
	actionRefresh  = "refresh"
	actionRollback = "rollback"
	opCreate       = "create"
	opUpdate       = "update"
)

// The steps of web hosting's plans that bring files into a release or
// make one live, by the operation they run.
const (
	opCopyTree       = "web.CopyTree"
	opExtractArchive = "ExtractArchive"
	opSwitchRelease  = "web.SwitchRelease"
)

// siteSpec is the part of a web.site's settings the module reads.
type siteSpec struct {
	Name    string `json:"name"`
	Release string `json:"release"`
	Source  struct {
		Type    string `json:"type"`
		Archive *struct {
			SHA256 string `json:"sha256"`
		} `json:"archive"`
	} `json:"source"`
	Staging *struct {
		Of store.ID `json:"of"`
	} `json:"staging"`
}

// direct reports whether the site's files are edited in place, without
// releases.
func (s siteSpec) direct() bool { return s.Source.Type == "" || s.Source.Type == "direct" }

// archiveSum is the checksum of the app's release the site deploys or
// starts from, or "".
func (s siteSpec) archiveSum() string {
	if s.Source.Archive == nil {
		return ""
	}
	return s.Source.Archive.SHA256
}

// siteRelease is the part of a site's release the module reads.
type siteRelease struct {
	ID     string `json:"id"`
	Ready  bool   `json:"ready"`
	Source string `json:"source"`
	Ref    string `json:"ref"`
}

// siteStatus is the part of a web.site's status the module reads.
type siteStatus struct {
	Release  string        `json:"release"`
	Releases []siteRelease `json:"releases"`
}

// ready reports whether the site has a complete release with this ID.
func (st siteStatus) ready(id string) bool {
	return id != "" && slices.ContainsFunc(st.Releases, func(r siteRelease) bool { return r.ID == id && r.Ready })
}

// builtFrom is the newest complete release built from an app's release, as
// web hosting picks for a site that runs its app's release.
func (st siteStatus) builtFrom(sum string) string {
	best := ""
	for _, r := range st.Releases {
		if sum != "" && r.Ready && r.Source == "archive" && r.Ref == sum && releaseNumber(r.ID) > releaseNumber(best) {
			best = r.ID
		}
	}
	return best
}

// liveFor is the release web hosting makes live for a site's settings: the
// one they hold it at, or the newest built from its app's release; "" when
// they leave it to a deploy.
func (st siteStatus) liveFor(spec siteSpec) string {
	if spec.direct() {
		return ""
	}
	if spec.Release != "" {
		return spec.Release
	}
	if spec.Source.Type == "archive" {
		return st.builtFrom(spec.archiveSum())
	}
	return ""
}

// followed is an update of a site's settings as web hosting plans it: one
// that names an app's release the site never built lets go of the release
// the settings hold it at, so the site deploys the new one rather than
// stay where a deploy or a rollback left it.
func (st siteStatus) followed(before, after siteSpec) siteSpec {
	sum := after.archiveSum()
	if after.Source.Type != "archive" || sum == "" || after.Release == "" || before.archiveSum() == sum || st.builtFrom(sum) != "" {
		return after
	}
	after.Release = ""
	return after
}

// deployInput is the part of web.site's deploy input the module reads.
type deployInput struct {
	Rebuild bool `json:"rebuild"`
}

// copyTreeStep, extractStep and switchStep are the parts of those steps'
// inputs the module reads.
type copyTreeStep struct {
	Account string `json:"account"`
	From    string `json:"from"`
}

type extractStep struct {
	Root    string `json:"root"`
	Archive string `json:"archive"`
	Format  string `json:"format"`
}

type switchStep struct {
	Site struct {
		Account string `json:"account"`
		Name    string `json:"name"`
		Sub     string `json:"sub"`
	} `json:"site"`
	Release string `json:"release"`
}

// releaseTargets reads what a plan's steps copy, unpack or make live in a
// site's files: the folder a copy reads, the archive an upload unpacks, or
// a complete release the site keeps that a switch makes live when it isn't
// live now. A release the plan itself builds, here or on the site a push
// goes to, is read through the step that fills it. Steps of another
// account, or that read from outside its files, are left out; web
// hosting's own checks refuse them. A step whose files the check can't
// read, such as an archive in a format it doesn't read, fails it with why,
// as the check fails closed rather than let them go live unread.
func releaseTargets(slug string, steps []agent.Step, site string, st siteStatus) ([]releaseTarget, error) {
	root := system.AccountDir(slug) + "/"
	var out []releaseTarget
	for _, s := range steps {
		if s.Op != opSwitchRelease && s.Op != opCopyTree && s.Op != opExtractArchive {
			continue
		}
		unreadable := fmt.Errorf("the step that brings them, %s, couldn't be read", s.Op)
		raw, err := json.Marshal(s.Input)
		if err != nil {
			return nil, unreadable
		}
		var t releaseTarget
		switch s.Op {
		case opSwitchRelease:
			var in switchStep
			if json.Unmarshal(raw, &in) != nil {
				return nil, unreadable
			}
			if in.Site.Account != slug || in.Site.Name != site || in.Site.Sub != "" || in.Release == st.Release || !st.ready(in.Release) {
				continue
			}
			t.input, t.kept = ScanReleaseInput{Account: slug, Path: releaseDir(in.Site.Name, in.Release), Format: "dir"}, in.Release
		case opCopyTree:
			var in copyTreeStep
			if json.Unmarshal(raw, &in) != nil {
				return nil, unreadable
			}
			rel, ok := strings.CutPrefix(in.From, root)
			if in.Account != slug || !ok {
				continue
			}
			t.input = ScanReleaseInput{Account: slug, Path: rel, Format: "dir"}
		case opExtractArchive:
			var in extractStep
			if json.Unmarshal(raw, &in) != nil {
				return nil, unreadable
			}
			rel, ok := strings.CutPrefix(path.Join(in.Root, in.Archive), root)
			if !ok {
				continue
			}
			t.input, t.archive = ScanReleaseInput{Account: slug, Path: rel, Format: in.Format}, true
		}
		if err := t.input.Validate(); err != nil {
			switch {
			case !slices.Contains(releaseFormats, t.input.Format):
				return nil, fmt.Errorf("they are a %s archive, and the check reads zip, tar and tar.gz archives", t.input.Format)
			case checkRelative("path", t.input.Path) != nil:
				return nil, fmt.Errorf("%s isn't a clean path within the account's files", t.input.Path)
			}
			return nil, fmt.Errorf("the check can't read them: %w", err)
		}
		out = append(out, t)
	}
	return out, nil
}

// siteFolder is the account a site belongs to and the site's folder within
// the account's files, for listing what was found there.
func (m *Module) siteFolder(ctx context.Context, id store.ID) (store.ID, string, bool) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return "", "", false
	}
	r, err := svc.Store.Get(ctx, id)
	if err != nil || r.Kind != siteKind || r.Scope.Level != store.ScopeAccount {
		return "", "", false
	}
	var spec siteSpec
	if json.Unmarshal(r.Spec, &spec) != nil || spec.Name == "" {
		return "", "", false
	}
	return r.Scope.ID, siteDir(spec.Name), true
}

// siteOf reads a site's settings from a change's spec, or from the store.
func (m *Module) siteOf(ctx context.Context, id store.ID, spec json.RawMessage) (siteSpec, bool) {
	var s siteSpec
	if len(spec) == 0 {
		svc := m.services()
		if svc == nil || svc.Store == nil {
			return siteSpec{}, false
		}
		r, err := svc.Store.Get(ctx, id)
		if err != nil || r.Kind != siteKind {
			return siteSpec{}, false
		}
		spec = r.Spec
	}
	if json.Unmarshal(spec, &s) != nil || s.Name == "" {
		return siteSpec{}, false
	}
	return s, true
}

// siteState reads a site's settings and status from the store.
func (m *Module) siteState(ctx context.Context, id store.ID) (siteSpec, siteStatus, bool) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return siteSpec{}, siteStatus{}, false
	}
	r, err := svc.Store.Get(ctx, id)
	if err != nil || r.Kind != siteKind {
		return siteSpec{}, siteStatus{}, false
	}
	var spec siteSpec
	var st siteStatus
	if json.Unmarshal(r.Spec, &spec) != nil || spec.Name == "" {
		return siteSpec{}, siteStatus{}, false
	}
	if len(r.Status) > 0 && json.Unmarshal(r.Status, &st) != nil {
		return siteSpec{}, siteStatus{}, false
	}
	return spec, st, true
}

// releaseNumber reads a release's number from its ID, such as 12 from r12.
func releaseNumber(id string) int {
	n := 0
	if len(id) < 2 || id[0] != 'r' {
		return 0
	}
	for _, c := range id[1:] {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

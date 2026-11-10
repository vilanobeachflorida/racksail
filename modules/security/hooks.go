package security

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// deployCheckDeadline bounds the check of a deploy, within what validate
// hooks may take.
const deployCheckDeadline = 9 * time.Second

// siteSpec is the part of a web.site's settings the module reads.
type siteSpec struct {
	Name   string `json:"name"`
	Source struct {
		Type string `json:"type"`
	} `json:"source"`
}

// siteStatus is the part of a web.site's status the module reads.
type siteStatus struct {
	Release string `json:"release"`
}

// deployInput is the part of web.site's deploy input the module reads.
type deployInput struct {
	Upload  string   `json:"upload"`
	From    store.ID `json:"from"`
	Rebuild bool     `json:"rebuild"`
}

// Hooks implements modules.HookProvider. A validate hook refuses deploys
// of sites whose files hold a known web shell: an uploaded archive or the
// files of the site they are copied from are read before anything goes
// live. A release fetched from Git can only be read once it is checked
// out, so an observe hook scans it as soon as it is live and reports what
// it finds.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	// Web hosting is used, not needed: without its sites there is nothing
	// to check.
	if svc == nil || svc.Kinds == nil {
		return nil
	}
	if _, ok := svc.Kinds.Get("web.site"); !ok {
		return nil
	}
	return []hooks.Registration{
		{
			Point: hooks.KindPoint("web.site", "deploy", changeset.StageValidate), Kind: hooks.Validate, Owner: "module:security",
			Label: "Web-shell check of deploys", Security: true, Failure: hooks.Block, Deadline: deployCheckDeadline + time.Second,
			OnValidate: m.checkDeploy,
		},
		{
			Point: hooks.KindPoint("web.site", "deploy", changeset.StageApplied), Kind: hooks.Observe, Owner: "module:security",
			Label: "Scan of new releases", OnObserve: m.deployed,
		},
	}
}

// checkDeploy is the validate hook on web.site's deploy. It refuses only
// what it is sure of: a critical or high rule matching. When it can't
// read the files, as when the agent is away, the deploy goes ahead, since
// the next scan reads them anyway.
func (m *Module) checkDeploy(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil || svc.Agent == nil || svc.Store == nil || c.Change == nil {
		return nil
	}
	if !m.settingsOf(ctx).BlockDeploys {
		return nil
	}
	var in deployInput
	if len(c.Change.Input) > 0 {
		if err := json.Unmarshal(c.Change.Input, &in); err != nil {
			return nil
		}
	}
	if in.Rebuild || c.Change.Scope.Level != store.ScopeAccount {
		return nil
	}
	site, ok := m.siteOf(ctx, c.Change.ID, c.Change.After)
	if !ok {
		return nil
	}
	slug, err := slugOf(ctx, svc.Store, c.Change.Scope.ID)
	if err != nil {
		return nil
	}
	var target ScanReleaseInput
	switch {
	case in.Upload != "":
		format := ""
		switch {
		case strings.HasSuffix(in.Upload, ".zip"):
			format = "zip"
		case strings.HasSuffix(in.Upload, ".tar.gz"):
			format = "tar.gz"
		default:
			return nil
		}
		target = ScanReleaseInput{Account: slug, Path: path.Join("sites", site.Name, ".racksail", "uploads", in.Upload), Format: format}
	case in.From != "":
		from, ok := m.siteOf(ctx, in.From, nil)
		if !ok {
			return nil
		}
		dir := "current"
		if from.Source.Type == "direct" || from.Source.Type == "" {
			dir = "files"
		}
		target = ScanReleaseInput{Account: slug, Path: path.Join("sites", from.Name, dir), Format: "dir"}
	default:
		return nil
	}
	if target.Validate() != nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, deployCheckDeadline)
	defer cancel()
	out, err := ScanRelease.Call(cctx, svc.Agent, target, agent.CallOptions{Owner: c.Change.ID})
	if err != nil {
		m.log().Warn("checking a deploy for web shells", "site", c.Change.ID, "error", err)
		return nil
	}
	for _, f := range out.Matches {
		if !f.Severity.blocks() || m.cleared(ctx, c.Change.Scope.ID, path.Join(target.Path, f.Path)) {
			continue
		}
		m.counts.add("deploys_refused", 1)
		m.publish(ctx, events.Event{
			Type: EventDeployRefused, Severity: events.SeverityWarning, Subject: c.Change.ID, Kind: "web.site", Scope: c.Change.Scope,
			Message: fmt.Sprintf("Refused the deploy of %s: %s matches %s", site.Name, f.Path, f.Title),
		}, DeployRefusal{Site: c.Change.ID, File: f.Path, Rule: f.Rule, Title: f.Title})
		return ErrWebShell.New("file", f.Path, "rule", f.Title)
	}
	return nil
}

// cleared reports whether someone marked a file as safe: its finding is
// ignored, or resolved since it was found.
func (m *Module) cleared(ctx context.Context, acct store.ID, p string) bool {
	row, err := m.records().get(ctx, recFinding, findingID(acct, p))
	if err != nil {
		return false
	}
	var f Finding
	return json.Unmarshal(row.Doc, &f) == nil && (f.State == StateIgnored || f.State == StateResolved)
}

// siteOf reads a site's settings from a change's spec, or from the store.
func (m *Module) siteOf(ctx context.Context, id store.ID, spec json.RawMessage) (siteSpec, bool) {
	var s siteSpec
	if len(spec) == 0 {
		svc := m.services()
		r, err := svc.Store.Get(ctx, id)
		if err != nil || r.Kind != "web.site" {
			return siteSpec{}, false
		}
		spec = r.Spec
	}
	if json.Unmarshal(spec, &s) != nil || s.Name == "" {
		return siteSpec{}, false
	}
	return s, true
}

// deployed is the observe hook after web.site's deploy: the new live
// release is scanned with every scan that reads the account's files and
// scans uploads.
func (m *Module) deployed(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Store == nil || c.ChangeSet == nil {
		return
	}
	for _, i := range c.Changes {
		if i < 0 || i >= len(c.ChangeSet.Changes) {
			continue
		}
		ch := c.ChangeSet.Changes[i]
		if ch.Scope.Level != store.ScopeAccount {
			continue
		}
		r, err := svc.Store.Get(ctx, ch.ID)
		if err != nil {
			continue
		}
		var spec siteSpec
		var st siteStatus
		if json.Unmarshal(r.Spec, &spec) != nil || json.Unmarshal(r.Status, &st) != nil || spec.Name == "" || st.Release == "" {
			continue
		}
		m.scanNew(ctx, ch.Scope.ID, []string{path.Join("sites", spec.Name, "releases", st.Release)}, "deploy")
	}
}

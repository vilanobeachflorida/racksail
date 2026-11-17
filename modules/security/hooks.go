package security

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// deployCheckDeadline bounds the check of a deploy, within what validate
// hooks may take.
const deployCheckDeadline = 9 * time.Second

// The web.site actions that put files live, which the module checks.
const (
	actionDeploy  = "deploy"
	actionPush    = "push"
	actionRefresh = "refresh"
)

// The steps of web hosting's plans that bring files into a release, by the
// operation they run.
const (
	opCopyTree       = "web.CopyTree"
	opExtractArchive = "ExtractArchive"
)

// siteSpec is the part of a web.site's settings the module reads.
type siteSpec struct {
	Name    string `json:"name"`
	Release string `json:"release"`
	Source  struct {
		Type string `json:"type"`
	} `json:"source"`
	Staging *struct {
		Of store.ID `json:"of"`
	} `json:"staging"`
}

// direct reports whether the site's files are edited in place, without
// releases.
func (s siteSpec) direct() bool { return s.Source.Type == "" || s.Source.Type == "direct" }

// siteStatus is the part of a web.site's status the module reads.
type siteStatus struct {
	Release  string `json:"release"`
	Releases []struct {
		ID    string `json:"id"`
		Ready bool   `json:"ready"`
	} `json:"releases"`
}

// deployInput is the part of web.site's deploy input the module reads.
type deployInput struct {
	Rebuild bool `json:"rebuild"`
}

// copyTreeStep and extractStep are the parts of those steps' inputs the
// module reads.
type copyTreeStep struct {
	Account string `json:"account"`
	From    string `json:"from"`
}

type extractStep struct {
	Root    string `json:"root"`
	Archive string `json:"archive"`
	Format  string `json:"format"`
}

// Hooks implements modules.HookProvider. Validate hooks refuse deploys,
// pushes and refreshes of sites that would put a known web shell live:
// they read what the plan's steps copy or unpack before anything runs. A
// release fetched from Git or from an archive's address can only be read
// once it is fetched, and a build can add files, so observe hooks check
// each new live release too and roll it back when it holds a shell.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	regs := []hooks.Registration{{
		Point: hooks.KindPoint(account.Kind.Name(), "delete", changeset.StageApplied), Kind: hooks.Observe, Owner: "module:security",
		Label: "Forget a deleted account's findings and quarantined files", OnObserve: m.accountDeleted,
	}}
	// Web hosting is used, not needed: without its sites there is nothing
	// to check.
	if svc == nil || svc.Kinds == nil {
		return regs
	}
	if _, ok := svc.Kinds.Get("web.site"); !ok {
		return regs
	}
	for _, action := range []string{actionDeploy, actionPush, actionRefresh} {
		regs = append(regs,
			hooks.Registration{
				Point: hooks.KindPoint("web.site", action, changeset.StageValidate), Kind: hooks.Validate, Owner: "module:security",
				Label: "Web-shell check of a site's " + action, Security: true, Failure: hooks.Block, Deadline: deployCheckDeadline + time.Second,
				OnValidate: m.checkDeploy,
			},
			hooks.Registration{
				Point: hooks.KindPoint("web.site", action, changeset.StageApplied), Kind: hooks.Observe, Owner: "module:security",
				Label: "Web-shell check of a site's new live files", OnObserve: m.deployed,
			},
		)
	}
	return regs
}

// accountDeleted is the observe hook once an account is deleted: what the
// module kept of it goes too. The work runs as a job, since deleting
// quarantined files can take longer than a hook may.
func (m *Module) accountDeleted(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Jobs == nil || c.ChangeSet == nil {
		return
	}
	if err := m.handleJobs(svc); err != nil {
		m.log().Warn("forgetting a deleted account", "error", err)
		return
	}
	for _, i := range c.Changes {
		if i < 0 || i >= len(c.ChangeSet.Changes) {
			continue
		}
		ch := c.ChangeSet.Changes[i]
		if _, err := svc.Jobs.Enqueue(ctx, jobForget, forgetArgs{Account: ch.ID}, jobs.Options{
			Title: "Forget a deleted account's findings and quarantined files", Actor: auth.System("security"), Scope: store.ServerScope(),
		}); err != nil {
			m.log().Warn("forgetting a deleted account", "account", ch.ID, "error", err)
		}
	}
}

// releaseTarget is what one step of a plan brings into a release.
type releaseTarget struct {
	input ScanReleaseInput
	// archive is set for an upload, whose files are entries of it.
	archive bool
}

// releaseTargets reads what a plan's steps copy or unpack into a site's
// files: the folder a copy reads, or the archive an upload unpacks. Steps
// of another account, or that read from outside its files, are left out;
// web hosting's own checks refuse them.
func releaseTargets(slug string, steps []agent.Step) []releaseTarget {
	root := system.AccountDir(slug) + "/"
	var out []releaseTarget
	for _, s := range steps {
		raw, err := json.Marshal(s.Input)
		if err != nil {
			continue
		}
		var t releaseTarget
		switch s.Op {
		case opCopyTree:
			var in copyTreeStep
			if json.Unmarshal(raw, &in) != nil || in.Account != slug {
				continue
			}
			rel, ok := strings.CutPrefix(in.From, root)
			if !ok {
				continue
			}
			t.input = ScanReleaseInput{Account: slug, Path: rel, Format: "dir"}
		case opExtractArchive:
			var in extractStep
			if json.Unmarshal(raw, &in) != nil {
				continue
			}
			rel, ok := strings.CutPrefix(path.Join(in.Root, in.Archive), root)
			if !ok {
				continue
			}
			t.input, t.archive = ScanReleaseInput{Account: slug, Path: rel, Format: in.Format}, true
		default:
			continue
		}
		if t.input.Validate() == nil {
			out = append(out, t)
		}
	}
	return out
}

// checkDeploy is the validate hook on what puts a site's files live. It
// refuses only what it is sure of: a critical or high rule matching a file
// nobody marked as safe. Each refusal becomes a finding, which can be
// marked as safe when the rule is wrong about it. When it can't read
// everything in time, as when the agent is away or the release is huge, the
// change goes ahead, and the check of the new live release reads it.
func (m *Module) checkDeploy(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil || svc.Agent == nil || svc.Store == nil || c.Change == nil {
		return nil
	}
	if !m.settingsOf(ctx).BlockDeploys || c.Change.Scope.Level != store.ScopeAccount {
		return nil
	}
	if c.Change.Action == actionDeploy {
		var in deployInput
		if len(c.Change.Input) > 0 && json.Unmarshal(c.Change.Input, &in) == nil && in.Rebuild {
			// A rebuild copies the live release, which was checked when it
			// went live.
			return nil
		}
	}
	acct := c.Change.Scope.ID
	slug, err := slugOf(ctx, svc.Store, acct)
	if err != nil {
		return nil
	}
	targets := releaseTargets(slug, c.Change.Steps)
	if len(targets) == 0 {
		return nil
	}
	site, _ := m.siteOf(ctx, c.Change.ID, c.Change.After)
	cctx, cancel := context.WithTimeout(ctx, deployCheckDeadline)
	defer cancel()
	dryRun := c.ChangeSet != nil && c.ChangeSet.DryRun
	for _, t := range targets {
		out, err := ScanRelease.Call(cctx, svc.Agent, t.input, agent.CallOptions{Owner: c.Change.ID})
		if err != nil {
			m.log().Warn("checking a site's new files for web shells", "site", c.Change.ID, "path", t.input.Path, "error", err)
			continue
		}
		dir := t.input.Path
		if out.Dir != "" {
			dir = out.Dir
		}
		for _, match := range out.Matches {
			if !match.Severity.blocks() || m.markedSafe(ctx, acct, match.SHA256) {
				continue
			}
			f := Finding{
				Account: acct, Scope: store.AccountScope(acct), Path: path.Join(dir, match.Path), Engine: "rules", Rule: match.Rule,
				Title: match.Title, Severity: match.Severity, Line: match.Line, SHA256: match.SHA256, Size: match.Size, By: "deploy check",
			}
			shown := f.Path
			if t.archive {
				f.Path, f.Entry = t.input.Path, match.Path
				shown = match.Path
			}
			if !dryRun {
				m.refused(ctx, f, c.Change.ID, site.Name, c.Change.Action, false)
			}
			return ErrWebShell.New("file", shown, "rule", f.Title)
		}
	}
	return nil
}

// refused records what stopped a site's new files from going live, or took
// them down again: a finding of the file, unless one is open already, and
// an event that says so.
func (m *Module) refused(ctx context.Context, f Finding, site store.ID, name, action string, rolledBack bool) {
	now := m.clock()
	f.ID = f.key()
	f.State, f.FirstSeen, f.LastSeen = StateOpen, now, now
	created := true
	if row, err := m.records().get(ctx, recFinding, f.ID); err == nil {
		var old Finding
		if json.Unmarshal(row.Doc, &old) == nil {
			f.FirstSeen, f.Scan = old.FirstSeen, old.Scan
			created = old.State != StateOpen
		}
	}
	if err := m.putFinding(ctx, f); err != nil {
		m.log().Warn("keeping what a deploy check found", "site", site, "error", err)
	}
	shown := f.Path
	if f.Entry != "" {
		shown = f.Entry
	}
	if created {
		m.publish(ctx, events.Event{
			Type: EventFindingCreated, Severity: severityOf(f.Severity), Subject: site, Kind: "web.site", Scope: f.Scope,
			Message: fmt.Sprintf("Found %s in %s", f.Title, shown),
		}, f)
		m.counts.add("found", 1)
	}
	m.counts.add("deploys_refused", 1)
	msg := fmt.Sprintf("Refused the %s of %s: %s matches %s", action, name, shown, f.Title)
	if rolledBack {
		msg = fmt.Sprintf("Rolled back the %s of %s: %s matches %s", action, name, shown, f.Title)
	}
	m.publish(ctx, events.Event{
		Type: EventDeployRefused, Severity: events.SeverityWarning, Subject: site, Kind: "web.site", Scope: f.Scope, Message: msg,
	}, DeployRefusal{Site: site, File: shown, Rule: f.Rule, Title: f.Title, Finding: f.ID, RolledBack: rolledBack})
}

// markedSafe reports whether someone marked a file with these contents as
// safe in the account: they ignored a finding of the same SHA-256. Only
// contents count, so a file changed since, or another file at a path
// marked safe, is checked again.
func (m *Module) markedSafe(ctx context.Context, acct store.ID, sum string) bool {
	if sum == "" {
		return false
	}
	rows, err := m.records().list(ctx, recordQuery{Kind: recFinding, Accounts: []string{string(acct)}, States: []string{StateIgnored}})
	if err != nil {
		return false
	}
	for _, f := range decodeRows[Finding](rows) {
		if f.SHA256 == sum {
			return true
		}
	}
	return false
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

// deployed is the observe hook once a site's new files are live. Each
// site that received files gets its live files checked by a job, which
// rolls a release holding a web shell back; and every scan that scans
// uploads and reads the account's files scans the new release.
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
		target, previous := ch.ID, ""
		switch ch.Action {
		case actionDeploy:
			if before, ok := m.siteOf(ctx, ch.ID, ch.Before); ok {
				previous = before.Release
			}
		case actionPush:
			// A push puts the staging site's files live on its production
			// site.
			staging, ok := m.siteOf(ctx, ch.ID, nil)
			if !ok || staging.Staging == nil {
				continue
			}
			target = staging.Staging.Of
		}
		site, st, ok := m.siteState(ctx, target)
		if !ok {
			continue
		}
		dir := path.Join("sites", site.Name, "files")
		if !site.direct() {
			if st.Release == "" {
				continue
			}
			dir = path.Join("sites", site.Name, "releases", st.Release)
		}
		if m.settingsOf(ctx).BlockDeploys {
			m.enqueueReleaseCheck(ctx, releaseArgs{Site: target, Account: ch.Scope.ID, Release: st.Release, Previous: previous, Action: ch.Action})
		}
		m.scanNew(ctx, ch.Scope.ID, []string{dir}, "deploy")
	}
}

// siteState reads a site's settings and status from the store.
func (m *Module) siteState(ctx context.Context, id store.ID) (siteSpec, siteStatus, bool) {
	svc := m.services()
	if svc == nil || svc.Store == nil {
		return siteSpec{}, siteStatus{}, false
	}
	r, err := svc.Store.Get(ctx, id)
	if err != nil || r.Kind != "web.site" {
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

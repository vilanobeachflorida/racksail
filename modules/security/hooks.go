package security

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// deployCheckDeadline bounds the check of a deploy, within what validate
// hooks may take.
var deployCheckDeadline = 9 * time.Second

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

// Hooks implements modules.HookProvider. Validate hooks refuse what would
// put a known web shell live on a site: deploys, pushes and refreshes,
// whose plans' steps say what they copy or unpack, and rollbacks and
// changes of settings that make a release kept on the server live again,
// as undoing a rollback does. They read those files before anything runs.
// A release fetched from Git or from an app's address only exists once it
// is fetched, as when a site is made from a catalog's app or upgraded to
// its new release, and a build can add files, so observe hooks check each
// new live release too and roll it back when it holds a shell.
func (m *Module) Hooks(svc *modules.Services) []hooks.Registration {
	m.use(svc)
	regs := []hooks.Registration{{
		Point: hooks.KindPoint(account.Kind.Name(), "delete", changeset.StageApplied), Kind: hooks.Observe, Owner: "module:security",
		Label: "Forget a deleted account's findings and quarantined files", OnObserve: m.accountDeleted,
	}, {
		Point: hooks.KindPoint(modules.Kind.Name(), "update", changeset.StageApplied), Kind: hooks.Observe, Owner: "module:security",
		Label: "Have ClamAV follow the security module's settings", OnObserve: m.settingsApplied,
	}}
	// Web hosting is used, not needed: without its sites there is nothing
	// to check.
	if svc == nil || svc.Kinds == nil {
		return regs
	}
	if _, ok := svc.Kinds.Get("web.site"); !ok {
		return regs
	}
	for _, op := range []string{actionDeploy, actionPush, actionRefresh, actionRollback, opUpdate} {
		regs = append(regs, hooks.Registration{
			Point: hooks.KindPoint("web.site", op, changeset.StageValidate), Kind: hooks.Validate, Owner: "module:security",
			Label: "Web-shell check of a site's " + op, Security: true, Failure: hooks.Block, Deadline: deployCheckDeadline + time.Second,
			OnValidate: m.checkDeploy,
		})
	}
	for _, op := range []string{actionDeploy, actionPush, actionRefresh, opCreate, opUpdate} {
		regs = append(regs, hooks.Registration{
			Point: hooks.KindPoint("web.site", op, changeset.StageApplied), Kind: hooks.Observe, Owner: "module:security",
			Label: "Web-shell check of a site's new live files", OnObserve: m.deployed,
		})
	}
	return regs
}

// settingsApplied is the observe hook once the module's settings change:
// a malware scan is reconciled again, which writes ClamAV's files from
// them and restarts the services that read them. One is enough, since
// each writes the same files.
func (m *Module) settingsApplied(ctx context.Context, c *hooks.Context) {
	svc := m.services()
	if svc == nil || svc.Modules == nil || svc.Store == nil || c.ChangeSet == nil {
		return
	}
	id, ok := svc.Modules.Resource("security")
	if !ok || !slices.ContainsFunc(c.Changes, func(i int) bool {
		return i >= 0 && i < len(c.ChangeSet.Changes) && c.ChangeSet.Changes[i].ID == id
	}) {
		return
	}
	err := eachScan(ctx, svc.Store, func(s *store.Object[ScanSpec, ScanStatus]) bool {
		if !s.Spec.Malware {
			return true
		}
		svc.Modules.Enqueue(s.ID, "the security module's settings changed")
		return false
	})
	if err != nil {
		m.log().Warn("following the module's settings", "error", err)
	}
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

// releaseTarget is what a change brings into a site's live files.
type releaseTarget struct {
	input ScanReleaseInput
	// archive is set for an upload, whose files are entries of it.
	archive bool
	// kept names a release kept on the server that goes live again, whose
	// findings are known already.
	kept string
}

// releaseTargets reads what a plan's steps copy, unpack or make live in a
// site's files: the folder a copy reads, the archive an upload unpacks, or
// a complete release the site keeps that a switch makes live when it isn't
// live now. A release the plan itself builds, here or on the site a push
// goes to, is read through the step that fills it. Steps of another
// account, or that read from outside its files, are left out; web
// hosting's own checks refuse them.
func releaseTargets(slug string, steps []agent.Step, site string, st siteStatus) []releaseTarget {
	root := system.AccountDir(slug) + "/"
	var out []releaseTarget
	for _, s := range steps {
		raw, err := json.Marshal(s.Input)
		if err != nil {
			continue
		}
		var t releaseTarget
		switch s.Op {
		case opSwitchRelease:
			var in switchStep
			if json.Unmarshal(raw, &in) != nil || in.Site.Account != slug || in.Site.Name != site || in.Site.Sub != "" ||
				in.Release == st.Release || !st.ready(in.Release) {
				continue
			}
			t.input, t.kept = ScanReleaseInput{Account: slug, Path: path.Join("sites", in.Site.Name, "releases", in.Release), Format: "dir"}, in.Release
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
// refuses what holds a file a critical or high rule matches that nobody
// marked as safe, and each refusal becomes a finding, which can be marked
// as safe when the rule is wrong about it. It is a security policy that
// fails closed: when it can't read everything in time, as when the agent
// is away or the files are more than one check reads, the change is
// refused too, saying why.
func (m *Module) checkDeploy(ctx context.Context, c *hooks.Context) error {
	svc := m.services()
	if svc == nil || svc.Agent == nil || svc.Store == nil || c.Change == nil {
		return nil
	}
	if !m.settingsOf(ctx).BlockDeploys || c.Change.Scope.Level != store.ScopeAccount {
		return nil
	}
	if c.Change.Op == changeset.OpAction && c.Change.Action == actionRollback && ownRollback(c.ChangeSet) {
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
	site, st, _ := m.siteState(ctx, c.Change.ID)
	targets := []releaseTarget{}
	acct := c.Change.Scope.ID
	slug, err := slugOf(ctx, svc.Store, acct)
	if err != nil {
		return err
	}
	if c.Change.Op == changeset.OpUpdate {
		// A change of settings is planned after validate hooks run, so what
		// it makes live is worked out from the settings as web hosting does:
		// a release kept on the server that isn't live now.
		var after siteSpec
		if json.Unmarshal(c.Change.After, &after) != nil || after.Name == "" {
			return nil
		}
		site = after
		if next := st.liveFor(after); next != "" && next != st.Release && st.ready(next) {
			targets = append(targets, releaseTarget{
				input: ScanReleaseInput{Account: slug, Path: path.Join("sites", after.Name, "releases", next), Format: "dir"}, kept: next,
			})
		}
	} else {
		targets = releaseTargets(slug, c.Change.Steps, site.Name, st)
		if after, ok := m.siteOf(ctx, c.Change.ID, c.Change.After); ok {
			site = after
		}
	}
	if len(targets) == 0 {
		return nil
	}
	dryRun := c.ChangeSet != nil && c.ChangeSet.DryRun
	// A release that went live before and was found to hold a shell, as
	// one the module rolled back, is refused at once.
	for _, t := range targets {
		if t.kept == "" {
			continue
		}
		if f, ok := m.openFindingUnder(ctx, acct, t.input.Path); ok {
			return ErrWebShell.New("file", f.Path, "rule", f.Title)
		}
	}
	cctx, cancel := context.WithTimeout(ctx, deployCheckDeadline)
	defer cancel()
	for _, t := range targets {
		out, err := ScanRelease.Call(cctx, svc.Agent, t.input, agent.CallOptions{Owner: c.Change.ID})
		if err != nil {
			if t.kept != "" && notFound(err) {
				// The release is gone, so the switch can't make it live.
				continue
			}
			m.log().Warn("checking a site's new files for web shells", "site", c.Change.ID, "path", t.input.Path, "error", err)
			if cctx.Err() != nil && ctx.Err() == nil {
				return ErrCheckSlow.New("site", site.Name, "seconds", strconv.Itoa(int(deployCheckDeadline/time.Second)))
			}
			return ErrUnchecked.New("site", site.Name, "reason", i18n.From(err).Message)
		}
		if out.Truncated {
			return ErrTooLarge.New("site", site.Name, "files", strconv.Itoa(maxReleaseFiles))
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
				m.refused(ctx, f, c.Change.ID, site.Name, changeName(c.Change), outcomeRefused)
			}
			return ErrWebShell.New("file", shown, "rule", f.Title)
		}
	}
	if !dryRun {
		// A kept release read in full here isn't read again once live.
		for _, t := range targets {
			if t.kept != "" {
				m.firstCheck(checkKey("", c.Change.ID, t.kept))
			}
		}
	}
	return nil
}

// changeName is what a change of a site does, as its refusal names it:
// the action, or update for a change of settings.
func changeName(c *changeset.ResourceChange) string {
	if c.Op == changeset.OpAction {
		return c.Action
	}
	return string(c.Op)
}

// openFindingUnder finds an open finding of a file the rules matched below
// a folder of an account's files that nobody marked as safe.
func (m *Module) openFindingUnder(ctx context.Context, acct store.ID, dir string) (Finding, bool) {
	q := recordQuery{Kind: recFinding, Accounts: []string{string(acct)}, States: []string{StateOpen}, Folder: dir + "/", Limit: 500}
	for {
		rows, err := m.records().list(ctx, q)
		if err != nil {
			return Finding{}, false
		}
		for _, f := range decodeRows[Finding](rows) {
			if f.Entry == "" && f.Severity.blocks() {
				return f, true
			}
		}
		if len(rows) < q.Limit {
			return Finding{}, false
		}
		last := rows[len(rows)-1]
		q.Before, q.BeforeID = last.At, last.ID
	}
}

// outcome is what came of a site's new files holding a web shell.
type outcome int

const (
	// outcomeRefused: they didn't go live.
	outcomeRefused outcome = iota
	// outcomeRolledBack: they went live and the site went back to the
	// release before.
	outcomeRolledBack
	// outcomeLive: they went live and stay, on a site with nothing to go
	// back to.
	outcomeLive
)

// refused records what stopped a site's new files from going live, took
// them down again or found them live: a finding of the file, unless one is
// open already, and an event that says so.
func (m *Module) refused(ctx context.Context, f Finding, site store.ID, name, action string, how outcome) {
	now := m.clock()
	f.ID = f.key()
	f.State, f.FirstSeen, f.LastSeen, f.Changed = StateOpen, now, now, now
	created := true
	if row, err := m.records().get(ctx, recFinding, f.ID); err == nil {
		var old Finding
		if json.Unmarshal(row.Doc, &old) == nil {
			f.FirstSeen, f.Scan = old.FirstSeen, old.Scan
			created = old.State != StateOpen
			if !created {
				f.Changed = old.Changed
			}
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
	severity := events.SeverityWarning
	msg := fmt.Sprintf("Refused the %s of %s: %s matches %s", action, name, shown, f.Title)
	switch how {
	case outcomeRolledBack:
		msg = fmt.Sprintf("Rolled back the %s of %s: %s matches %s", action, name, shown, f.Title)
	case outcomeLive:
		severity = severityOf(f.Severity)
		msg = fmt.Sprintf("The new files of %s are live and nothing can be gone back to: %s matches %s", name, shown, f.Title)
	}
	if how != outcomeLive {
		m.counts.add("deploys_refused", 1)
	}
	m.publish(ctx, events.Event{
		Type: EventDeployRefused, Severity: severity, Subject: site, Kind: "web.site", Scope: f.Scope, Message: msg,
	}, DeployRefusal{Site: site, File: shown, Rule: f.Rule, Title: f.Title, Finding: f.ID, RolledBack: how == outcomeRolledBack, Live: how == outcomeLive})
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

// deployed is the observe hook once a site's new files may be live: after
// a deploy, push or refresh, and after a site is made or its settings
// change, as when a catalog's app is set up or upgraded. Each site whose
// live files changed gets them checked by a job, which rolls a release
// holding a web shell back; and every scan that scans uploads and reads
// the account's files scans them.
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
		var before siteSpec
		if len(ch.Before) > 0 {
			_ = json.Unmarshal(ch.Before, &before)
		}
		switch {
		case ch.Op == changeset.OpAction && ch.Action == actionPush:
			// A push puts the staging site's files live on its production
			// site.
			staging, ok := m.siteOf(ctx, ch.ID, nil)
			if !ok || staging.Staging == nil {
				continue
			}
			target = staging.Staging.Of
		case ch.Op == changeset.OpAction && (ch.Action == actionDeploy || ch.Action == actionRefresh):
			previous = before.Release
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
		switch ch.Op {
		case changeset.OpCreate:
			// A new site's files only come from its app's release, or from
			// the site it is staging of.
			if site.archiveSum() == "" && site.Staging == nil {
				continue
			}
		case changeset.OpUpdate:
			if site.direct() {
				// A site edited in place is filled from its app's release
				// once, when its settings first name one.
				if site.archiveSum() == "" || site.archiveSum() == before.archiveSum() {
					continue
				}
			} else {
				previous = st.liveFor(before)
				if st.Release == previous {
					continue
				}
			}
		}
		if !m.firstCheck(checkKey(c.ChangeSet.ID, target, st.Release)) {
			continue
		}
		if m.settingsOf(ctx).BlockDeploys {
			m.enqueueReleaseCheck(ctx, releaseArgs{Site: target, Account: ch.Scope.ID, Release: st.Release, Previous: previous, Action: changeName(&ch)})
		}
		m.scanNew(ctx, ch.Scope.ID, []string{dir}, "deploy")
	}
}

// firstCheck reports whether the check named by key wasn't started in the
// last hour, and notes it.
func (m *Module) firstCheck(key string) bool {
	now := m.clock()
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, at := range m.checking {
		if now.Sub(at) > time.Hour {
			delete(m.checking, k)
		}
	}
	if _, ok := m.checking[key]; ok {
		return false
	}
	if m.checking == nil {
		m.checking = map[string]time.Time{}
	}
	m.checking[key] = now
	return true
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

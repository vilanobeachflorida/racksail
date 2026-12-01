package security

import (
	"context"
	"path"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// plannedFor is how long after a release check was planned the module
// looks for what it refused, and remembers that the release was read
// before it went live: longer than a plan that builds a release takes.
const plannedFor = 6 * time.Hour

// maxTakes bounds the calls one collection makes on a server; what is left
// waits for the next.
const maxTakes = 20

// plannedCheck is a release check the module planned lately: the server
// it runs on and when.
type plannedCheck struct {
	server store.ID
	at     time.Time
}

// releaseChecks implements capabilities.ReleaseCheckRequests: the check of
// a release a plan of web hosting builds, as a step the plan runs before it
// marks the release complete.
type releaseChecks struct{ m *Module }

// Before implements capabilities.ReleaseCheckRequests. While deploys are
// blocked, it answers a step that reads the release in full on the server
// it is on, given the contents marked as safe in the account. The step
// fails the plan when the release holds a known web shell, and keeps what
// it found for the module to take.
func (rc releaseChecks) Before(ctx context.Context, rd store.Reader, req capabilities.ReleaseCheckRequest) ([]agent.Step, error) {
	m := rc.m
	if rd == nil {
		svc := m.services()
		if svc == nil || svc.Store == nil {
			return nil, nil
		}
		rd = svc.Store
	}
	if !settingsFrom(ctx, rd).BlockDeploys {
		return nil, nil
	}
	slug, err := slugOf(ctx, rd, req.Account)
	if err != nil {
		return nil, err
	}
	safe, err := m.safeSums(ctx, req.Account)
	if err != nil {
		return nil, err
	}
	in := CheckReleaseInput{
		Account: slug, Path: req.Dir, Release: req.Release, Resource: req.Resource, AccountID: req.Account, Name: req.Name, Safe: safe,
	}
	if err := in.Validate(); err != nil {
		return nil, ErrUncheckable.Wrap(err, "site", req.Name)
	}
	m.planCheck(req.Resource, req.Release, siteServer(ctx, rd, req.Resource, "", req.Account))
	return []agent.Step{CheckRelease.Titled("Check release "+req.Release+" for web shells", in)}, nil
}

// safeSums are the contents marked as safe in an account, in order, as a
// check of a release is given them; the newest when there are more than a
// check takes.
func (m *Module) safeSums(ctx context.Context, acct store.ID) ([]string, error) {
	rows, err := m.records().list(ctx, recordQuery{Kind: recFinding, Accounts: []string{string(acct)}, States: []string{StateIgnored}})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, f := range decodeRows[Finding](rows) {
		if f.SHA256 == "" || seen[f.SHA256] || !shaPattern.MatchString(f.SHA256) {
			continue
		}
		seen[f.SHA256] = true
		out = append(out, f.SHA256)
		if len(out) == maxSafeSums {
			break
		}
	}
	slices.Sort(out)
	return out, nil
}

// planCheck notes a release check planned for a resource's release, on
// the server it runs on, so what it refuses is collected from there and
// the release isn't read again once live.
func (m *Module) planCheck(resource store.ID, release string, server store.ID) {
	now := m.clock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.planned == nil {
		m.planned = map[store.ID]plannedCheck{}
	}
	if m.staged == nil {
		m.staged = map[string]time.Time{}
	}
	m.planned[resource] = plannedCheck{server: server, at: now}
	m.staged[checkKey("", resource, release)] = now
}

// checkedBefore reports whether a release was given a check before it
// went live, which read it in full then.
func (m *Module) checkedBefore(site store.ID, release string) bool {
	if release == "" {
		return false
	}
	now := m.clock()
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.staged[checkKey("", site, release)]
	return ok && now.Sub(at) < plannedFor
}

// refusalServers are the servers to take what checks refused from: those
// checks were planned on lately, pruning the rest, or every server of the
// cluster when all is set, as when the panel starts.
func (m *Module) refusalServers(ctx context.Context, all bool) []store.ID {
	now := m.clock()
	seen := map[store.ID]bool{}
	m.mu.Lock()
	for id, p := range m.planned {
		if now.Sub(p.at) >= plannedFor {
			delete(m.planned, id)
			continue
		}
		seen[p.server] = true
	}
	for key, at := range m.staged {
		if now.Sub(at) >= plannedFor {
			delete(m.staged, key)
		}
	}
	m.mu.Unlock()
	if all {
		seen[""] = true
		svc := m.services()
		if svc != nil {
			if cluster, err := capabilities.Servers.Get(svc.Capabilities); err == nil {
				if list, err := cluster.Servers(ctx, svc.Store); err == nil {
					for _, s := range list {
						seen[s.ID] = true
					}
				}
			}
		}
	}
	out := make([]store.ID, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// collectRefusals takes what checks of releases refused on the servers
// given and records it.
func (m *Module) collectRefusals(ctx context.Context, servers []store.ID) {
	m.collecting.Lock()
	defer m.collecting.Unlock()
	for _, server := range servers {
		if err := m.takeRefusals(ctx, server); err != nil {
			m.log().Warn("taking what release checks refused", "server", server, "error", err)
		}
	}
}

// takeRefusals takes what checks of releases refused on a server, a batch
// at a time, deleting each batch once it is recorded.
func (m *Module) takeRefusals(ctx context.Context, server store.ID) error {
	svc := m.services()
	if svc == nil || svc.Agent == nil || svc.Store == nil {
		return nil
	}
	client, err := agentOn(ctx, svc, server)
	if err != nil {
		return err
	}
	var done []string
	for i := 0; ; i++ {
		out, err := TakeRefusals.Call(ctx, client, TakeRefusalsInput{Done: done}, agent.CallOptions{})
		if err != nil {
			return err
		}
		done = nil
		if len(out.Refusals) == 0 || i == maxTakes {
			return nil
		}
		for _, r := range out.Refusals {
			m.recordRefusal(ctx, r)
			done = append(done, r.Key)
		}
	}
}

// refusedPlanned handles the failure of a change or reconcile: when it is
// of a resource whose release check was planned, what the check refused is
// taken from its server at once, so its findings can be marked as safe
// right after the failure says what it found.
func (m *Module) refusedPlanned(ctx context.Context, e events.Event) {
	if e.Subject == "" {
		return
	}
	m.mu.Lock()
	p, ok := m.planned[e.Subject]
	m.mu.Unlock()
	if ok {
		m.collectRefusals(ctx, []store.ID{p.server})
	}
}

// recordRefusal records what a check refused: a finding of every file it
// names, and the event that says the release didn't go live. A plan tried
// again with the same release, as a reconcile is, is refused for the same
// files each time and said once.
func (m *Module) recordRefusal(ctx context.Context, r Refusal) {
	if !r.AccountID.Valid() || len(r.Matches) == 0 {
		return
	}
	kind := ""
	if svc := m.services(); svc != nil && svc.Store != nil {
		if res, err := svc.Store.Get(ctx, r.Resource); err == nil {
			kind = res.Kind
		}
	}
	findings := make([]Finding, 0, len(r.Matches))
	for _, match := range r.Matches {
		findings = append(findings, Finding{
			Account: r.AccountID, Scope: store.AccountScope(r.AccountID), Path: path.Join(r.Dir, match.Path), Engine: "rules",
			Rule: match.Rule, Title: match.Title, Severity: match.Severity, Line: match.Line, SHA256: match.SHA256, Size: match.Size,
			By: "deploy check",
		})
	}
	for _, f := range findings[1:] {
		m.refusedQuietly(ctx, f)
	}
	if !m.firstCheck("refused/" + r.Key + "/" + r.Release + "/" + r.Matches[0].SHA256) {
		m.refusedQuietly(ctx, findings[0])
		return
	}
	m.refused(ctx, findings[0], refusal{resource: r.Resource, kind: kind, name: r.Name, what: "release " + r.Release + " of " + r.Name, release: r.Release}, outcomeRefused)
}

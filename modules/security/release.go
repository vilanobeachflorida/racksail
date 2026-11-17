package security

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// releaseCheckTimeout bounds the check of a live release, which unlike the
// check before a deploy has no hook's deadline to keep.
const releaseCheckTimeout = 20 * time.Minute

// releaseArgs is what the check of a site's new live files is given.
type releaseArgs struct {
	Site    store.ID `json:"site"`
	Account store.ID `json:"account"`
	// Release is the release that went live, empty for a site edited in
	// place; Previous is the one live before, which a release holding a
	// shell is rolled back to.
	Release  string `json:"release,omitempty"`
	Previous string `json:"previous,omitempty"`
	Action   string `json:"action"`
}

// ReleaseCheck is what the check of a site's new live files found.
type ReleaseCheck struct {
	Site     store.ID    `json:"site" doc:"The site"`
	Release  string      `json:"release,omitempty" doc:"The release checked; empty for a site edited in place"`
	Files    int         `json:"files" doc:"How many files the rules read"`
	Matches  []FileMatch `json:"matches" doc:"What a critical or high rule matched that nobody marked as safe"`
	Rollback store.ID    `json:"rollback,omitempty" doc:"The change set that rolls the release back, when one was asked for"`
}

// enqueueReleaseCheck starts the check of a site's new live files.
func (m *Module) enqueueReleaseCheck(ctx context.Context, args releaseArgs) {
	svc := m.services()
	if svc == nil || svc.Jobs == nil {
		return
	}
	if err := m.handleJobs(svc); err != nil {
		m.log().Warn("checking a site's new files", "site", args.Site, "error", err)
		return
	}
	title := "Check the new files of a site for web shells"
	if args.Release != "" {
		title = "Check release " + args.Release + " for web shells"
	}
	if _, err := svc.Jobs.Enqueue(ctx, jobRelease, args, jobs.Options{
		Title: title, Actor: auth.System("security"), Scope: store.AccountScope(args.Account), Resource: args.Site,
	}); err != nil {
		m.log().Warn("checking a site's new files", "site", args.Site, "error", err)
	}
}

// runReleaseCheck reads a site's live files with the web-shell rules once
// they went live. Each critical or high match nobody marked as safe is a
// finding; while deploys are blocked, a release that holds one and is
// still live is rolled back to the one before it. A site edited in place
// has no release to go back to, so what is found there is only reported.
func (m *Module) runReleaseCheck(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args releaseArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil {
		return nil, i18n.ErrUnavailable.New("what", "Security scanning")
	}
	site, st, ok := m.siteState(ctx, args.Site)
	out := ReleaseCheck{Site: args.Site, Release: args.Release, Matches: []FileMatch{}}
	if !ok || (!site.direct() && st.Release != args.Release) {
		// The site is gone, or another release went live since.
		r.Log(slog.LevelInfo, "the release isn't live any more")
		return out, nil
	}
	slug, err := slugOf(ctx, svc.Store, args.Account)
	if err != nil {
		return nil, err
	}
	dir := path.Join("sites", site.Name, "files")
	if !site.direct() {
		dir = path.Join("sites", site.Name, "releases", args.Release)
	}
	cctx, cancel := context.WithTimeout(ctx, releaseCheckTimeout)
	defer cancel()
	res, err := ScanRelease.Call(cctx, svc.Agent, ScanReleaseInput{Account: slug, Path: dir, Format: "dir"}, agent.CallOptions{Owner: args.Site})
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}
	out.Files = res.Files
	if res.Truncated {
		r.Log(slog.LevelWarn, "the release is larger than one check reads; the files past its bounds are left to scans", "files", res.Files)
	}
	var first *Finding
	for _, match := range res.Matches {
		if !match.Severity.blocks() || m.markedSafe(ctx, args.Account, match.SHA256) {
			continue
		}
		out.Matches = append(out.Matches, match)
		r.Log(slog.LevelWarn, "found "+match.Title, "path", path.Join(dir, match.Path), "rule", match.Rule)
		if first == nil {
			first = &Finding{
				Account: args.Account, Scope: store.AccountScope(args.Account), Path: path.Join(dir, match.Path), Engine: "rules",
				Rule: match.Rule, Title: match.Title, Severity: match.Severity, Line: match.Line, SHA256: match.SHA256, Size: match.Size,
				By: "deploy check",
			}
		} else {
			m.refusedQuietly(ctx, Finding{
				Account: args.Account, Scope: store.AccountScope(args.Account), Path: path.Join(dir, match.Path), Engine: "rules",
				Rule: match.Rule, Title: match.Title, Severity: match.Severity, Line: match.Line, SHA256: match.SHA256, Size: match.Size,
				By: "deploy check",
			})
		}
	}
	if first == nil {
		return out, nil
	}
	rolledBack := false
	if !site.direct() && m.settingsOf(ctx).BlockDeploys {
		if id, err := m.rollBack(ctx, args, site, *first); err != nil {
			r.Log(slog.LevelWarn, "couldn't roll the release back", "error", err)
		} else if id != "" {
			out.Rollback, rolledBack = id, true
		}
	}
	m.refused(ctx, *first, args.Site, site.Name, args.Action, rolledBack)
	return out, nil
}

// refusedQuietly keeps the finding of another file of a release that was
// refused, which the refusal's own event doesn't name.
func (m *Module) refusedQuietly(ctx context.Context, f Finding) {
	now := m.clock()
	f.ID = f.key()
	f.State, f.FirstSeen, f.LastSeen = StateOpen, now, now
	if row, err := m.records().get(ctx, recFinding, f.ID); err == nil {
		var old Finding
		if json.Unmarshal(row.Doc, &old) == nil {
			f.FirstSeen, f.Scan = old.FirstSeen, old.Scan
		}
	}
	if err := m.putFinding(ctx, f); err != nil {
		m.log().Warn("keeping what a deploy check found", "path", f.Path, "error", err)
	}
}

// rollBack asks web hosting to make the release before a refused one live
// again, as the module itself. Without a ready release to go back to,
// nothing is asked and the finding alone tells people.
func (m *Module) rollBack(ctx context.Context, args releaseArgs, site siteSpec, f Finding) (store.ID, error) {
	svc := m.services()
	if svc == nil || svc.Pipeline == nil {
		return "", i18n.ErrUnavailable.New("what", "The change pipeline")
	}
	_, st, ok := m.siteState(ctx, args.Site)
	if !ok || st.Release != args.Release {
		return "", nil
	}
	previous := ""
	for _, rel := range st.Releases {
		if rel.ID == args.Previous && rel.Ready && rel.ID != args.Release {
			previous = rel.ID
		}
	}
	if previous == "" {
		// The release before the deploy is gone; web hosting picks the
		// newest ready one before the live release, if there is one.
		for _, rel := range st.Releases {
			if rel.Ready && rel.ID != args.Release && releaseNumber(rel.ID) < releaseNumber(args.Release) && releaseNumber(rel.ID) > releaseNumber(previous) {
				previous = rel.ID
			}
		}
	}
	if previous == "" {
		return "", nil
	}
	input, err := json.Marshal(map[string]string{"release": previous})
	if err != nil {
		return "", err
	}
	cs, err := svc.Pipeline.Submit(ctx, changeset.Request{
		Actor: auth.System("security"),
		Title: fmt.Sprintf("Roll %s back to %s: %s matches %s", site.Name, previous, f.Path, f.Title),
		Changes: []changeset.Change{{
			Op: changeset.OpAction, Kind: "web.site", ID: args.Site, Action: "rollback", Input: input,
		}},
	})
	if err != nil {
		return "", err
	}
	return cs.ID, nil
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

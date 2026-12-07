package security

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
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
	Files    int         `json:"files" doc:"How many files that hold PHP the rules read"`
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
// they went live, in parts when they are more than one call reads, where
// web hosting says they are. Each critical or high match nobody marked as
// safe is a finding; while deploys are blocked, a release that holds one
// and is still live is rolled back to the one before it. A site edited in
// place, or one with nothing to go back to, keeps its files, and what is
// found there is only reported. A check that can't finish fails, so the
// failed job tells people.
func (m *Module) runReleaseCheck(ctx context.Context, job *jobs.Job, raw json.RawMessage, r jobs.Reporter) (any, error) {
	var args releaseArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil {
		return nil, i18n.ErrUnavailable.New("what", "Security scanning")
	}
	sites := m.siteReleases()
	if sites == nil {
		return nil, i18n.ErrUnavailable.New("what", "Web hosting")
	}
	files, ok, err := sites.Files(ctx, svc.Store, args.Site)
	if err != nil {
		return nil, err
	}
	out := ReleaseCheck{Site: args.Site, Release: args.Release, Matches: []FileMatch{}}
	if !ok || files.Live == "" || (!files.InPlace && files.Release != args.Release) {
		// The site is gone, or another release went live since.
		r.Log(slog.LevelInfo, "the release isn't live any more")
		return out, nil
	}
	slug, err := slugOf(ctx, svc.Store, args.Account)
	if err != nil {
		return nil, err
	}
	dir := files.Live
	// The files are on the server the site runs on.
	client, err := agentOn(ctx, svc, siteServer(ctx, svc.Store, args.Site, "", args.Account))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}
	cctx, cancel := context.WithTimeout(ctx, releaseCheckTimeout)
	defer cancel()
	in := ScanReleaseInput{Account: slug, Path: dir, Format: "dir"}
	var findings []Finding
	for {
		res, err := ScanRelease.Call(cctx, client, in, agent.CallOptions{Owner: args.Site})
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", dir, err)
		}
		read := dir
		if res.Dir != "" {
			read = res.Dir
		}
		out.Files += res.Files
		for _, match := range res.Matches {
			if !match.Severity.blocks() || m.markedSafe(ctx, args.Account, match.SHA256) {
				continue
			}
			out.Matches = append(out.Matches, match)
			r.Log(slog.LevelWarn, "found "+match.Title, "path", path.Join(read, match.Path), "rule", match.Rule)
			findings = append(findings, Finding{
				Account: args.Account, Scope: store.AccountScope(args.Account), Path: path.Join(read, match.Path), Engine: "rules",
				Rule: match.Rule, Title: match.Title, Severity: match.Severity, Line: match.Line, SHA256: match.SHA256, Size: match.Size,
				By: "deploy check",
			})
		}
		if !res.Truncated || res.Next <= in.From {
			break
		}
		in.From = res.Next
		r.Progress(int64(out.Files), 0, fmt.Sprintf("read %d files", out.Files))
	}
	if len(findings) == 0 {
		return out, nil
	}
	told := refusal{resource: args.Site, kind: siteKind, name: files.Name, what: "the " + args.Action + " of " + files.Name}
	how := outcomeLive
	if !files.InPlace && m.settingsOf(ctx).BlockDeploys {
		id, err := m.rollBack(ctx, sites, args, findings[0])
		switch {
		case err != nil:
			// The release stays live; the finding and the failed job say so.
			for _, f := range findings {
				m.refusedQuietly(ctx, f)
			}
			m.refused(ctx, findings[0], told, outcomeLive)
			return out, fmt.Errorf("rolling %s back: %w", files.Name, err)
		case id != "":
			out.Rollback, how = id, outcomeRolledBack
		}
	}
	for _, f := range findings[1:] {
		m.refusedQuietly(ctx, f)
	}
	m.refused(ctx, findings[0], told, how)
	return out, nil
}

// refusedQuietly keeps the finding of another file of a release that was
// refused, which the refusal's own event doesn't name.
func (m *Module) refusedQuietly(ctx context.Context, f Finding) {
	now := m.clock()
	f.ID = f.key()
	f.State, f.FirstSeen, f.LastSeen, f.Changed = StateOpen, now, now, now
	if row, err := m.records().get(ctx, recFinding, f.ID); err == nil {
		var old Finding
		if json.Unmarshal(row.Doc, &old) == nil {
			f.FirstSeen, f.Scan = old.FirstSeen, old.Scan
			if old.State == StateOpen {
				f.Changed = old.Changed
			}
		}
	}
	if err := m.putFinding(ctx, f); err != nil {
		m.log().Warn("keeping what a deploy check found", "path", f.Path, "error", err)
	}
}

// rollBack asks web hosting to make the release before a refused one live
// again, as the module itself: the one live before, or else the newest
// ready one older than it, passing over any that holds a finding of a web
// shell. Without such a release, nothing is asked and the finding alone
// tells people.
func (m *Module) rollBack(ctx context.Context, sites capabilities.SiteReleaseReader, args releaseArgs, f Finding) (store.ID, error) {
	svc := m.services()
	if svc == nil || svc.Pipeline == nil {
		return "", i18n.ErrUnavailable.New("what", "The change pipeline")
	}
	files, ok, err := sites.Files(ctx, svc.Store, args.Site)
	if err != nil {
		return "", err
	}
	if !ok || files.Release != args.Release {
		return "", nil
	}
	previous := m.rollbackTarget(ctx, args, files)
	if previous == "" {
		return "", nil
	}
	cs, err := svc.Pipeline.Submit(ctx, changeset.Request{
		Actor:   auth.System("security"),
		Title:   fmt.Sprintf("Roll %s back to %s: %s matches %s", files.Name, previous, f.Path, f.Title),
		Changes: []changeset.Change{sites.Rollback(args.Site, previous)},
	})
	if err != nil {
		return "", err
	}
	// The release gone back to holds no known shell, so the module doesn't
	// check it again as it goes live.
	m.firstCheck(checkKey("", args.Site, previous))
	return cs.ID, nil
}

// rollbackTarget picks the release a refused one is rolled back to among
// those the site keeps, which web hosting lists newest first.
func (m *Module) rollbackTarget(ctx context.Context, args releaseArgs, files capabilities.SiteFiles) string {
	clean := func(r capabilities.SiteRelease) bool {
		if r.ID == "" || r.ID == args.Release || !r.Ready {
			return false
		}
		_, shell := m.openFindingUnder(ctx, args.Account, r.Dir)
		return !shell
	}
	if i := slices.IndexFunc(files.Releases, func(r capabilities.SiteRelease) bool { return r.ID == args.Previous }); i >= 0 && clean(files.Releases[i]) {
		return args.Previous
	}
	older := false
	for _, r := range files.Releases {
		if r.ID == args.Release {
			older = true
			continue
		}
		if older && clean(r) {
			return r.ID
		}
	}
	return ""
}

// ownRollback reports whether a change set is the module's own rollback of
// a release found to hold a web shell, which goes back to a release that
// was live before and is let through unchecked, so a slow check can't
// keep a shell live.
func ownRollback(cs *changeset.ChangeSet) bool {
	return cs != nil && cs.Actor != nil && cs.Actor.Type == auth.ActorSystem && cs.Actor.Name == "security"
}

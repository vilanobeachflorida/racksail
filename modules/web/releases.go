package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// siteReleases implements capabilities.SiteReleaseReader: where sites'
// files are and what changes of sites put live, as this module plans and
// keeps them, for checks of a site's new files.
type siteReleases struct{ m *Module }

// releaseFor is the release a site's settings make live: the one they
// hold it at, or the newest built from the app's release a site that runs
// one names; "" when they leave it to a deploy, and for a site edited in
// place. The reconcile switches to it.
func releaseFor(spec SiteSpec, releases []Release) string {
	switch {
	case spec.Source.Type == SourceDirect || spec.Source.Type == "":
		return ""
	case spec.Release != "":
		return spec.Release
	case spec.Source.Type == SourceArchive && spec.Source.Archive != nil:
		return releaseOf(releases, spec.Source.Archive.SHA256)
	}
	return ""
}

// readyRelease reports whether a site keeps a complete release with this
// ID.
func readyRelease(releases []Release, id string) bool {
	return id != "" && slices.ContainsFunc(releases, func(r Release) bool { return r.ID == id && r.Ready })
}

// siteFolder is where a site's files are within its account's files: the
// folder its status says it keeps them in, or the one it is given.
func siteFolder(slug string, s *store.Object[SiteSpec, SiteStatus]) string {
	root := system.AccountDir(slug) + "/"
	if rel, ok := strings.CutPrefix(s.Status.Dir, root); ok && rel != "" {
		return rel
	}
	return strings.TrimPrefix(siteDirOf(slug, s.Spec.Name), root)
}

// site reads a site and its account's short name; false for what isn't a
// site, and for one that is gone.
func (sr siteReleases) site(ctx context.Context, rd store.Reader, id store.ID) (*store.Object[SiteSpec, SiteStatus], string, bool, error) {
	r, err := rd.Get(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, "", false, nil
	case err != nil:
		return nil, "", false, err
	case r.Kind != Site.Name() || r.Deleted() || r.Scope.Level != store.ScopeAccount:
		return nil, "", false, nil
	}
	s, err := Site.Decode(r)
	if err != nil {
		return nil, "", false, err
	}
	slug, err := accountSlug(ctx, rd, s.Scope.ID)
	if err != nil {
		return nil, "", false, err
	}
	return s, slug, true, nil
}

// Files implements capabilities.SiteReleaseReader.
func (sr siteReleases) Files(ctx context.Context, rd store.Reader, id store.ID) (capabilities.SiteFiles, bool, error) {
	s, slug, ok, err := sr.site(ctx, rd, id)
	if !ok || err != nil {
		return capabilities.SiteFiles{}, false, err
	}
	dir := siteFolder(slug, s)
	out := capabilities.SiteFiles{Site: s.ID, Account: s.Scope.ID, Name: s.Spec.Name, Dir: dir}
	if s.Spec.Source.Type == SourceDirect || s.Spec.Source.Type == "" {
		out.InPlace, out.Live = true, path.Join(dir, "files")
		return out, true, nil
	}
	out.Release = s.Status.Release
	if out.Release != "" {
		out.Live = releaseDir(dir, out.Release)
	}
	for _, r := range s.Status.Releases {
		out.Releases = append(out.Releases, capabilities.SiteRelease{ID: r.ID, Dir: releaseDir(dir, r.ID), Ready: r.Ready})
	}
	return out, true, nil
}

// Live implements capabilities.SiteReleaseReader: what a deploy, push,
// refresh or rollback copies, unpacks or makes live, as its steps say, and
// the kept release a change of settings makes live.
func (sr siteReleases) Live(ctx context.Context, rd store.Reader, c *changeset.ResourceChange) (capabilities.LiveChange, error) {
	if c == nil || c.Kind != Site.Name() {
		return capabilities.LiveChange{}, nil
	}
	s, slug, ok, err := sr.site(ctx, rd, c.ID)
	if !ok || err != nil {
		return capabilities.LiveChange{}, err
	}
	dir := siteFolder(slug, s)
	kept := func(release string) capabilities.LiveFiles {
		return capabilities.LiveFiles{Path: releaseDir(dir, release), Format: "dir", Release: release}
	}
	switch c.Op {
	case changeset.OpUpdate:
		// The change is planned after validate hooks run, so the release
		// it makes live is the one its settings do once this module's own
		// plan hook has followed a new release of the app.
		var after SiteSpec
		if err := json.Unmarshal(c.After, &after); err != nil || after.Name == "" {
			return capabilities.LiveChange{}, nil
		}
		after, _ = followNewRelease(ctx, rd, *c, after)
		next := releaseFor(after, s.Status.Releases)
		if next == "" || next == s.Status.Release || !readyRelease(s.Status.Releases, next) {
			return capabilities.LiveChange{}, nil
		}
		return capabilities.LiveChange{Site: s.ID, Files: []capabilities.LiveFiles{kept(next)}}, nil
	case changeset.OpAction:
	default:
		return capabilities.LiveChange{}, nil
	}
	out := capabilities.LiveChange{Site: s.ID}
	switch c.Action {
	case actionDeploy:
		var in DeployInput
		if err := decodeInput(c.Input, &in); err != nil {
			return capabilities.LiveChange{}, fmt.Errorf("the deploy's input couldn't be read: %w", err)
		}
		if in.Rebuild {
			// A rebuild copies the live release, whose files went live
			// before; what its build adds is checked before it goes live.
			return out, nil
		}
	case actionPush:
		if s.Spec.Staging == nil {
			return capabilities.LiveChange{}, nil
		}
		out.Site = s.Spec.Staging.Of
	case actionRefresh, actionRollback:
	default:
		return capabilities.LiveChange{}, nil
	}
	root := system.AccountDir(slug) + "/"
	for _, step := range c.Steps {
		files, ok, err := liveFilesOf(step, slug, root, s, kept)
		if err != nil {
			return capabilities.LiveChange{}, err
		}
		if ok {
			out.Files = append(out.Files, files)
		}
	}
	return out, nil
}

// liveFilesOf is what one step of a plan of the site brings into its live
// files, read before it runs: the folder a copy reads, the archive an
// upload unpacks, or a complete release the site keeps that a switch makes
// live when it isn't live now. A release the plan builds itself is read
// through the step that fills it. Steps of another account, or that read
// from outside its files, bring nothing, since this module's own checks
// refuse them.
func liveFilesOf(step agent.Step, slug, root string, s *store.Object[SiteSpec, SiteStatus], kept func(string) capabilities.LiveFiles) (capabilities.LiveFiles, bool, error) {
	decode := func(v any) error {
		raw, err := json.Marshal(step.Input)
		if err == nil {
			err = json.Unmarshal(raw, v)
		}
		if err != nil {
			return fmt.Errorf("the step that brings them, %s, couldn't be read: %w", step.Op, err)
		}
		return nil
	}
	switch step.Op {
	case SwitchRelease.Name():
		var in SwitchInput
		if err := decode(&in); err != nil {
			return capabilities.LiveFiles{}, false, err
		}
		if in.Site.Account != slug || in.Site.Name != s.Spec.Name || in.Site.Sub != "" || in.Release == s.Status.Release || !readyRelease(s.Status.Releases, in.Release) {
			return capabilities.LiveFiles{}, false, nil
		}
		return kept(in.Release), true, nil
	case CopyTree.Name():
		var in CopyTreeInput
		if err := decode(&in); err != nil {
			return capabilities.LiveFiles{}, false, err
		}
		rel, ok := strings.CutPrefix(in.From, root)
		if in.Account != slug || !ok {
			return capabilities.LiveFiles{}, false, nil
		}
		return capabilities.LiveFiles{Path: rel, Format: "dir"}, true, nil
	case agent.ExtractArchive.Name():
		var in agent.ExtractArchiveInput
		if err := decode(&in); err != nil {
			return capabilities.LiveFiles{}, false, err
		}
		rel, ok := strings.CutPrefix(path.Join(in.Root, in.Archive), root)
		if !ok {
			return capabilities.LiveFiles{}, false, nil
		}
		return capabilities.LiveFiles{Path: rel, Format: string(in.Format)}, true, nil
	}
	return capabilities.LiveFiles{}, false, nil
}

// WentLive implements capabilities.SiteReleaseReader: what a deploy, push
// or refresh put live, and what making a site or changing its settings
// did, as when a catalog's app is set up or upgraded.
func (sr siteReleases) WentLive(ctx context.Context, rd store.Reader, c *changeset.ResourceChange) (capabilities.WentLive, bool, error) {
	if c == nil || c.Kind != Site.Name() {
		return capabilities.WentLive{}, false, nil
	}
	target, previous := c.ID, ""
	var before SiteSpec
	if len(c.Before) > 0 {
		_ = json.Unmarshal(c.Before, &before)
	}
	switch {
	case c.Op == changeset.OpAction && c.Action == actionPush:
		// A push puts the staging site's files live on its production
		// site.
		staging, _, ok, err := sr.site(ctx, rd, c.ID)
		if !ok || err != nil || staging.Spec.Staging == nil {
			return capabilities.WentLive{}, false, err
		}
		target = staging.Spec.Staging.Of
	case c.Op == changeset.OpAction && (c.Action == actionDeploy || c.Action == actionRefresh):
		previous = before.Release
	case c.Op == changeset.OpAction:
		return capabilities.WentLive{}, false, nil
	}
	s, _, ok, err := sr.site(ctx, rd, target)
	if !ok || err != nil {
		return capabilities.WentLive{}, false, err
	}
	direct := s.Spec.Source.Type == SourceDirect || s.Spec.Source.Type == ""
	if !direct && s.Status.Release == "" {
		return capabilities.WentLive{}, false, nil
	}
	sum := func(spec SiteSpec) string {
		if spec.Source.Archive == nil {
			return ""
		}
		return spec.Source.Archive.SHA256
	}
	switch c.Op {
	case changeset.OpCreate:
		// A new site's files only come from its app's release, or from the
		// site it is staging of.
		if sum(s.Spec) == "" && s.Spec.Staging == nil {
			return capabilities.WentLive{}, false, nil
		}
	case changeset.OpUpdate:
		if direct {
			// A site edited in place is filled from its app's release once,
			// when its settings first name one.
			if sum(s.Spec) == "" || sum(s.Spec) == sum(before) {
				return capabilities.WentLive{}, false, nil
			}
			break
		}
		previous = releaseFor(before, s.Status.Releases)
		if s.Status.Release == previous {
			return capabilities.WentLive{}, false, nil
		}
	case changeset.OpDelete:
		return capabilities.WentLive{}, false, nil
	}
	if direct {
		previous = ""
	}
	return capabilities.WentLive{Site: s.ID, Previous: previous}, true, nil
}

// Rollback implements capabilities.SiteReleaseReader.
func (sr siteReleases) Rollback(site store.ID, release string) changeset.Change {
	return changeset.Change{Op: changeset.OpAction, Kind: Site.Name(), ID: site, Action: actionRollback, Input: mustJSON(RollbackInput{Release: release})}
}

// releaseChecks are the steps that check a release a plan builds before
// it is marked complete, from the module that checks releases, or none
// while no module does or it is off.
func (m *Module) releaseChecks(ctx context.Context, rd store.Reader, req capabilities.ReleaseCheckRequest) ([]agent.Step, error) {
	checks, err := capabilities.ReleaseChecks.Get(m.caps())
	if err != nil {
		return nil, nil
	}
	return checks.Before(ctx, rd, req)
}

// accountRelative is a path of an account's files relative to them.
func accountRelative(slug, p string) string {
	return strings.TrimPrefix(p, system.AccountDir(slug)+"/")
}

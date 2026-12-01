package security

import (
	"context"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What the module knows of web hosting itself is the kind of its sites
// and the actions whose hooks check what goes live, the hook points its
// sites offer. Where a site's files are, which releases it keeps and what
// a change puts live, it asks web hosting through web.releases
// (capabilities.SiteReleases), and it gives web hosting the steps that
// read the releases its plans build before they go live through
// security.release-checks (capabilities.ReleaseChecks).

// siteKind is web hosting's sites' kind.
const siteKind = "web.site"

// The changes of web hosting's sites whose hooks check what goes live.
const (
	actionDeploy   = "deploy"
	actionPush     = "push"
	actionRefresh  = "refresh"
	actionRollback = "rollback"
	opCreate       = "create"
	opUpdate       = "update"
)

// siteReleases is web hosting's web.releases, nil while web hosting is
// off.
func (m *Module) siteReleases() capabilities.SiteReleaseReader {
	sr, err := capabilities.SiteReleases.Get(m.caps())
	if err != nil {
		return nil
	}
	return sr
}

// siteFolder is the account a site belongs to and the folder web hosting
// keeps its files in within the account's files, for listing what was
// found there.
func (m *Module) siteFolder(ctx context.Context, id store.ID) (store.ID, string, bool) {
	svc := m.services()
	sites := m.siteReleases()
	if svc == nil || svc.Store == nil || sites == nil {
		return "", "", false
	}
	files, ok, err := sites.Files(ctx, svc.Store, id)
	if err != nil || !ok || files.Dir == "" {
		return "", "", false
	}
	return files.Account, files.Dir, true
}

// releaseTarget is what a change brings into a site's live files, as the
// check reads it.
type releaseTarget struct {
	input ScanReleaseInput
	// archive is set for an upload, whose files are entries of it.
	archive bool
	// kept names a release kept on the server that goes live again, whose
	// findings are known already.
	kept string
}

// targetsOf is what the check reads of what web hosting says a change puts
// live. Files the check can't read, such as an archive in a format it
// doesn't read, fail it, saying so, as the check fails closed rather than
// let them go live unread.
func targetsOf(slug, site string, live capabilities.LiveChange) ([]releaseTarget, error) {
	out := []releaseTarget{}
	for _, f := range live.Files {
		t := releaseTarget{input: ScanReleaseInput{Account: slug, Path: f.Path, Format: f.Format}, archive: f.Format != "dir", kept: f.Release}
		if err := t.input.Validate(); err != nil {
			if f.Format != "" && !slices.Contains(releaseFormats, f.Format) {
				return nil, ErrUnreadFormat.Wrap(err, "site", site, "format", f.Format)
			}
			return nil, ErrUncheckable.Wrap(err, "site", site)
		}
		out = append(out, t)
	}
	return out, nil
}

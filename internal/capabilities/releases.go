package capabilities

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// SiteReleases is web.releases: where a site's files are and what a change
// of a site puts live, as web hosting plans and keeps them. The web module
// provides it; security scanning uses it to read a site's new files before
// they go live and to roll back a release found to hold a web shell, so it
// reads none of web hosting's settings, plans or folders itself.
var SiteReleases = Define[SiteReleaseReader](Info{
	Name: "web.releases", Title: "Site releases",
	Description: "Says where a site's files are, which releases it keeps and what a change of a site puts live, so its new files can be checked first.",
})

// SiteReleaseReader answers where sites' files are and what changes of
// them put live.
type SiteReleaseReader interface {
	// Files says where a site's files are and which releases it keeps, as
	// its status last said. It answers false for what isn't a site, and
	// for a site that is gone.
	Files(ctx context.Context, rd store.Reader, id store.ID) (SiteFiles, bool, error)
	// Live says what a change of a site puts live that is there to read
	// before it runs, for a validate hook: the folders its steps copy and
	// the archives they unpack, and a release the site keeps that goes
	// live again, as a rollback makes one. A change of settings is planned
	// after validate hooks run, so the release it makes live is worked out
	// from the settings as web hosting plans them. What a change builds
	// while it runs, from Git or from an app's address, isn't there before
	// it runs; the plan has it checked before it goes live, with the steps
	// ReleaseChecks answers. The answer is empty for a change that puts
	// nothing live, and an error when what it puts live can't be told.
	Live(ctx context.Context, rd store.Reader, c *changeset.ResourceChange) (LiveChange, error)
	// WentLive says what an applied change of a site put live: the site
	// whose live files changed and the release live before. It answers
	// false for a change that left the live files as they were.
	WentLive(ctx context.Context, rd store.Reader, c *changeset.ResourceChange) (WentLive, bool, error)
	// Rollback is the change that makes a release a site keeps live again.
	Rollback(site store.ID, release string) changeset.Change
}

// SiteFiles is where a site's files are, by paths within its account's
// files, as its status last said.
type SiteFiles struct {
	Site    store.ID `json:"site" doc:"The site"`
	Account store.ID `json:"account" doc:"The account the site belongs to"`
	Name    string   `json:"name" doc:"The site's name" example:"blog"`
	// Dir is the site's folder, which holds its releases or its files.
	Dir string `json:"dir" doc:"The site's folder within the account's files" example:"sites/blog"`
	// Live is the folder of the files it serves: its live release's, or
	// its files' when they are edited in place; empty before a release is
	// live.
	Live string `json:"live,omitempty" doc:"The folder of the files the site serves, within the account's files" example:"sites/blog/releases/r4"`
	// InPlace says its files are edited in place, without releases.
	InPlace bool `json:"inPlace,omitempty" doc:"Whether the site's files are edited in place, without releases"`
	// Release is its live release; empty for a site edited in place.
	Release string `json:"release,omitempty" doc:"The live release" example:"r4"`
	// Releases are those it keeps, newest first.
	Releases []SiteRelease `json:"releases,omitempty" doc:"The releases the site keeps, newest first"`
}

// SiteRelease is a release a site keeps.
type SiteRelease struct {
	ID  string `json:"id" doc:"The release" example:"r4"`
	Dir string `json:"dir" doc:"Its folder within the account's files" example:"sites/blog/releases/r4"`
	// Ready says it is complete, so it may go live.
	Ready bool `json:"ready,omitempty" doc:"Whether the release is complete, so it may go live"`
}

// LiveChange is what a change of a site puts live that is there to read
// before it runs.
type LiveChange struct {
	// Site is the site whose live files the change replaces: its own, or
	// the production site a push goes to. It is empty when the change puts
	// nothing live.
	Site  store.ID    `json:"site,omitempty" doc:"The site whose live files the change replaces"`
	Files []LiveFiles `json:"files,omitempty" doc:"What the change puts live that is there to read before it runs"`
}

// LiveFiles is a folder or an archive of the site's account's files a
// change puts live, or a release the site keeps.
type LiveFiles struct {
	// Path is within the account's files.
	Path string `json:"path" doc:"The folder or the archive, within the account's files" example:"sites/blog/.racksail/uploads/u0000000000000001.zip"`
	// Format is dir for a folder, or the archive's format.
	Format string `json:"format" doc:"dir for a folder, or the archive's format, such as zip or tar.gz" example:"zip"`
	// Release names a release the site keeps that goes live again, whose
	// files may have been read already; empty for new files.
	Release string `json:"release,omitempty" doc:"The release the site keeps that goes live again, for one"`
}

// WentLive is what an applied change of a site put live.
type WentLive struct {
	// Site is the site whose live files changed: the change's own, or the
	// production site a push went to.
	Site store.ID `json:"site" doc:"The site whose live files changed"`
	// Previous is the release live before the change, which a release
	// found to hold a web shell goes back to; empty when there was none,
	// and for a site edited in place.
	Previous string `json:"previous,omitempty" doc:"The release live before the change"`
}

// ReleaseChecks is security.release-checks: the check of a release a plan
// builds, from Git, from an app's address or from another site's files,
// before it goes live. The security module provides it; web hosting puts
// the steps it answers before each release its plans build is marked
// complete, in its actions and its reconciles alike, so a release holding
// a known web shell is never made live.
var ReleaseChecks = Define[ReleaseCheckRequests](Info{
	Name: "security.release-checks", Title: "Release checks",
	Description: "Checks a release a plan builds for known web shells before it goes live, with steps the plan runs before it marks the release complete.",
})

// ReleaseCheckRequests checks the releases plans build before they go live.
type ReleaseCheckRequests interface {
	// Before returns the agent steps that read a release once its plan
	// built it, which the consumer puts before the step that marks the
	// release complete: they stop the plan when the release holds a known
	// web shell nobody marked as safe, and the provider keeps what they
	// found. It answers no steps while it doesn't check releases, as while
	// blocking deploys is off.
	Before(ctx context.Context, rd store.Reader, req ReleaseCheckRequest) ([]agent.Step, error)
}

// ReleaseCheckRequest names a release a plan builds.
type ReleaseCheckRequest struct {
	// Resource is the site, or the preview of one, whose release it is.
	Resource store.ID
	// Name names it in what a refusal says, such as the site's name.
	Name string
	// Account is the account whose files hold the release.
	Account store.ID
	// Dir is the release's folder within the account's files, such as
	// sites/blog/releases/r4.
	Dir string
	// Release is its ID, such as r4.
	Release string
}

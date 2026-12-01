package capabilitiestest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// SiteReleases is a fake of web.releases, whose sites and answers a test
// sets: Files answers the sites added with Add, and Live and WentLive what
// was set for the change's resource with SetLive and SetWentLive.
type SiteReleases struct {
	// Err, when set, is what every call answers.
	Err error

	mu    sync.Mutex
	sites map[store.ID]capabilities.SiteFiles
	live  map[store.ID]capabilities.LiveChange
	went  map[store.ID]capabilities.WentLive
}

var _ capabilities.SiteReleaseReader = (*SiteReleases)(nil)

// NewSiteReleases returns a fake without sites.
func NewSiteReleases() *SiteReleases {
	return &SiteReleases{
		sites: map[store.ID]capabilities.SiteFiles{},
		live:  map[store.ID]capabilities.LiveChange{},
		went:  map[store.ID]capabilities.WentLive{},
	}
}

// Add keeps a site as Files answers it, replacing what was kept of it.
func (s *SiteReleases) Add(site capabilities.SiteFiles) {
	s.mu.Lock()
	defer s.mu.Unlock()
	site.Releases = slices.Clone(site.Releases)
	s.sites[site.Site] = site
}

// Remove forgets a site, as when it is deleted.
func (s *SiteReleases) Remove(id store.ID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sites, id)
}

// SetLive sets what Live answers for the changes of a resource.
func (s *SiteReleases) SetLive(id store.ID, live capabilities.LiveChange) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.live[id] = live
}

// SetWentLive sets what WentLive answers for the applied changes of a
// resource; it answers false for those of the others.
func (s *SiteReleases) SetWentLive(id store.ID, went capabilities.WentLive) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.went[id] = went
}

// Files implements capabilities.SiteReleaseReader.
func (s *SiteReleases) Files(_ context.Context, _ store.Reader, id store.ID) (capabilities.SiteFiles, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return capabilities.SiteFiles{}, false, s.Err
	}
	site, ok := s.sites[id]
	site.Releases = slices.Clone(site.Releases)
	return site, ok, nil
}

// Live implements capabilities.SiteReleaseReader.
func (s *SiteReleases) Live(_ context.Context, _ store.Reader, c *changeset.ResourceChange) (capabilities.LiveChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return capabilities.LiveChange{}, s.Err
	}
	if c == nil {
		return capabilities.LiveChange{}, errors.New("there is no change to tell about")
	}
	live := s.live[c.ID]
	live.Files = slices.Clone(live.Files)
	return live, nil
}

// WentLive implements capabilities.SiteReleaseReader.
func (s *SiteReleases) WentLive(_ context.Context, _ store.Reader, c *changeset.ResourceChange) (capabilities.WentLive, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return capabilities.WentLive{}, false, s.Err
	}
	if c == nil {
		return capabilities.WentLive{}, false, errors.New("there is no change to tell about")
	}
	went, ok := s.went[c.ID]
	return went, ok, nil
}

// Rollback implements capabilities.SiteReleaseReader with a rollback
// action of the site, as web hosting's sites take one.
func (s *SiteReleases) Rollback(site store.ID, release string) changeset.Change {
	input, _ := json.Marshal(map[string]string{"release": release})
	return changeset.Change{Op: changeset.OpAction, Kind: "web.site", ID: site, Action: "rollback", Input: input}
}

// ReleaseChecks is a fake of security.release-checks. Before answers with
// the steps Steps returns, none without it, and lists what it was asked.
type ReleaseChecks struct {
	// Err, when set, is what every call answers.
	Err error
	// Steps returns the steps Before answers with.
	Steps func(req capabilities.ReleaseCheckRequest) []agent.Step

	mu       sync.Mutex
	requests []capabilities.ReleaseCheckRequest
}

var _ capabilities.ReleaseCheckRequests = (*ReleaseChecks)(nil)

// NewReleaseChecks returns a fake that answers no steps.
func NewReleaseChecks() *ReleaseChecks { return &ReleaseChecks{} }

// Requests lists what Before was asked, in order.
func (r *ReleaseChecks) Requests() []capabilities.ReleaseCheckRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}

// Before implements capabilities.ReleaseCheckRequests.
func (r *ReleaseChecks) Before(_ context.Context, _ store.Reader, req capabilities.ReleaseCheckRequest) ([]agent.Step, error) {
	if r.Err != nil {
		return nil, r.Err
	}
	if req.Resource == "" || req.Account == "" || req.Dir == "" || req.Release == "" {
		return nil, errors.New("a release check needs the release's resource, account, folder and ID")
	}
	r.mu.Lock()
	r.requests = append(r.requests, req)
	r.mu.Unlock()
	if r.Steps == nil {
		return nil, nil
	}
	return r.Steps(req), nil
}

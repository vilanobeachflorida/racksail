package web

import (
	"context"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// inboxItems are what sites need people for: a runtime past its end of
// life, domains that don't point here yet, and a release that didn't
// build.
func (m *Module) inboxItems(ctx context.Context, svc *modules.Services) ([]inbox.Item, error) {
	var out []inbox.Item
	now := time.Now().UTC()
	err := eachSite(ctx, svc.Store, store.Query{}, func(s *store.Object[SiteSpec, SiteStatus]) {
		meta := s.Meta
		open := []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the site", Target: string(s.ID)}}
		title := siteTitle(s.Spec)
		if s.Status.Legacy && s.Status.Runtime != nil {
			out = append(out, inbox.Item{
				ID: "web.legacy." + string(s.ID), Category: inbox.CategoryResource, Severity: events.SeverityWarning,
				Code:    "web.legacy_runtime",
				Params:  map[string]string{"site": title, "runtime": s.Status.Runtime.Name, "version": s.Status.Runtime.Version, "eol": s.Status.Runtime.EOL},
				Title:   title + " runs on " + s.Status.Runtime.Name + " " + s.Status.Runtime.Version + ", past its end of life",
				Message: "It gets no security fixes any more, so the site runs in the strictest sandbox with the firewall blocking attacks. Move it to a supported version.",
				Time:    now, Subject: s.ID, Kind: Site.Name(), Scope: s.Scope, Actions: open,
				Version: s.Status.Runtime.Version, Access: inbox.Access{Resource: &meta},
			})
		}
		var waiting []string
		for _, d := range s.Status.Domains {
			if !d.Verified && !d.Pointing {
				waiting = append(waiting, d.Name)
			}
		}
		if len(waiting) > 0 && s.Spec.Suspended == nil && time.Since(s.CreatedAt) > time.Hour {
			out = append(out, inbox.Item{
				ID: "web.dns." + string(s.ID), Category: inbox.CategoryResource, Severity: events.SeverityInfo,
				Code:    "web.domains_waiting",
				Params:  map[string]string{"site": title, "domains": strings.Join(waiting, ", ")},
				Title:   strings.Join(waiting, ", ") + " doesn't point to this server yet",
				Message: "Make the DNS records the site's Domains tab lists where the domain's DNS is hosted. Until then visitors don't reach the site there.",
				Time:    now, Subject: s.ID, Kind: Site.Name(), Scope: s.Scope, Actions: open,
				Version: strings.Join(waiting, ","), Access: inbox.Access{Resource: &meta},
			})
		}
		for _, r := range s.Status.Releases {
			if !r.Ready && !r.Live && r.ID == newestRelease(s.Status.Releases) && r.ID != s.Status.Release {
				out = append(out, inbox.Item{
					ID: "web.build." + string(s.ID), Category: inbox.CategoryResource, Severity: events.SeverityError,
					Code:    "web.build_failed",
					Params:  map[string]string{"site": title, "release": r.ID},
					Title:   "Release " + r.ID + " of " + title + " didn't build",
					Message: "The live release stays as it was. Its deploy log says what went wrong.",
					Time:    r.CreatedAt, Subject: s.ID, Kind: Site.Name(), Scope: s.Scope, Actions: open,
					Version: r.ID, Access: inbox.Access{Resource: &meta},
				})
			}
		}
	})
	return out, err
}

// newestRelease is the ID of a site's newest release.
func newestRelease(rs []Release) string {
	best := ""
	for _, r := range rs {
		if releaseNumber(r.ID) > releaseNumber(best) {
			best = r.ID
		}
	}
	return best
}

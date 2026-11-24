package web

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A site's overview follows what the site uses over Server-Sent Events: a
// measurement every few seconds while someone looks, so the screen never
// polls. Like a log stream it lasts a few minutes and the browser opens it
// again.

// usageEvery is how often a followed site is measured.
const usageEvery = 5 * time.Second

// usageEvent names the usage stream's one event.
const usageEvent = "usage"

type usageStreamInput struct {
	ID store.ID `path:"id" doc:"The site's ID"`
}

// registerUsageStream adds following what a site uses.
func (m *Module) registerUsageStream(a huma.API, base string) {
	op := huma.Operation{OperationID: "streamWebSiteUsage", Method: http.MethodGet, Path: base + "/sites/{id}/usage/stream", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Follow what a site uses",
		Description: "Sends what a site's processes use, its files' space and its requests every few seconds, as Server-Sent Events. The stream ends after a few minutes; reconnect to carry on.",
		Responses: map[string]*huma.Response{"200": streamResponse[SiteUsage](a, usageEvent, "WebSiteUsage",
			"A stream of Server-Sent Events, one measurement per event", "What the site uses")}}
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "follow-usage", Permission: permSiteRead, Risk: store.RiskRead, Stream: true})
	huma.Register(a, op, func(ctx context.Context, in *usageStreamInput) (*huma.StreamResponse, error) {
		svc := m.svc()
		site, err := m.loadSite(ctx, svc, in.ID, permSiteRead)
		if err != nil {
			return nil, err
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			w := startStream(hc)
			ctx, stop := api.Following(hc.Context())
			defer stop()
			ctx, cancel := context.WithTimeout(ctx, streamLife)
			defer cancel()
			if w.comment("connected") != nil {
				return
			}
			ticker := time.NewTicker(usageEvery)
			defer ticker.Stop()
			for {
				// The site is read again each time, for its disk use and
				// units as its reconciles find them.
				if current, err := Site.Get(ctx, svc.Store, site.ID); err == nil {
					site = current
				}
				if u, err := m.siteUsage(ctx, svc, site); err == nil {
					if w.send(usageEvent, strconv.FormatInt(u.At.UnixMilli(), 10), u) != nil {
						return
					}
				} else if w.comment("not measured") != nil {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}}, nil
	})
}

type accountUsageInput struct {
	Account store.ID `query:"account" required:"true" doc:"The account whose sites to measure"`
}

// AccountUsage is what an account's sites use, side by side, within what
// the account may use.
type AccountUsage struct {
	At time.Time `json:"at" doc:"When it was measured"`
	// The account's slice holds every process of the account: its sites'
	// and anything else it runs.
	MemoryBytes int64         `json:"memoryBytes" doc:"The memory all of the account's processes use now"`
	CPUTime     time.Duration `json:"cpuTime" doc:"The CPU time all of them used since they started, in nanoseconds"`
	Tasks       int           `json:"tasks" doc:"How many processes and threads the account runs"`
	MemoryMax   int64         `json:"memoryMax,omitempty" doc:"The memory the account may use; no limit when left out"`
	CPUPercent  int           `json:"cpuPercent,omitempty" doc:"The CPU time the account may use, as a percentage of one CPU; no limit when left out"`
	Sites       []SiteUsageOf `json:"sites" doc:"The account's sites, by name"`
}

// SiteUsageOf is one site's part of its account's usage.
type SiteUsageOf struct {
	Site   store.ID  `json:"site" doc:"The site's ID"`
	Name   string    `json:"name" doc:"The site's short name"`
	Domain string    `json:"domain,omitempty" doc:"Its main domain"`
	Usage  SiteUsage `json:"usage" doc:"What it uses"`
}

type accountUsageOutput struct{ Body AccountUsage }

// registerAccountUsage adds measuring an account's sites.
func (m *Module) registerAccountUsage(a huma.API, base string) {
	op := huma.Operation{OperationID: "getWebAccountUsage", Method: http.MethodGet, Path: base + "/usage", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Measure an account's sites",
		Description: "Returns what each of an account's sites uses now, next to what the account's processes use together and the account's limits."}
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "account-usage", Permission: permSiteRead, Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *accountUsageInput) (*accountUsageOutput, error) {
		svc := m.svc()
		acct, err := account.Kind.Get(ctx, svc.Store, in.Account)
		if err != nil {
			return nil, err
		}
		// An account the caller can't see isn't there for them.
		if err := api.AuthorizeRead(ctx, svc.Authorizer, acct.Meta); err != nil {
			return nil, err
		}
		scope := store.AccountScope(acct.ID)
		if err := api.Authorize(ctx, svc.Authorizer, auth.Permission(permSiteRead), auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		out := AccountUsage{At: time.Now().UTC(), MemoryMax: acct.Spec.Limits.MemoryMax, CPUPercent: acct.Spec.Limits.CPU, Sites: []SiteUsageOf{}}
		var sites []*store.Object[SiteSpec, SiteStatus]
		if err := eachSite(ctx, svc.Store, store.Query{Scope: &scope}, func(s *store.Object[SiteSpec, SiteStatus]) { sites = append(sites, s) }); err != nil {
			return nil, err
		}
		slices.SortFunc(sites, func(x, y *store.Object[SiteSpec, SiteStatus]) int { return strings.Compare(x.Spec.Name, y.Spec.Name) })
		usage, err := m.sitesUsage(ctx, svc, sites)
		if err != nil {
			return nil, err
		}
		for i, s := range sites {
			row := SiteUsageOf{Site: s.ID, Name: s.Spec.Name, Usage: usage[i]}
			if len(s.Spec.Domains) > 0 {
				row.Domain = s.Spec.Domains[0].Name
			}
			out.Sites = append(out.Sites, row)
		}
		slice := system.AccountSlice(acct.Spec.Slug)
		client, err := m.agentOf(ctx, svc, acct.Server)
		if err != nil {
			return nil, err
		}
		res, err := agent.GetMetrics.Call(ctx, client, agent.MetricsInput{Units: []string{slice}}, agent.CallOptions{Owner: acct.ID})
		if err != nil {
			return nil, err
		}
		for _, um := range res.Units {
			if um.Unit == slice {
				out.MemoryBytes, out.CPUTime, out.Tasks = um.MemoryBytes, um.CPUUsage, um.Tasks
			}
		}
		return &accountUsageOutput{Body: out}, nil
	})
}

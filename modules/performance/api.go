package performance

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var tags = []string{"Performance"}

type defaultsOutput struct {
	Body Defaults
}

type suggestionsInput struct {
	Target   store.ID `query:"target" doc:"Only the suggestions for this site or database server"`
	Account  store.ID `query:"account" doc:"Only the suggestions for the sites and servers of this account"`
	Kind     string   `query:"kind" enum:"web.site,databases.server" doc:"Only the suggestions for sites, or for database servers"`
	Severity string   `query:"severity" enum:"high,medium,low,info" doc:"Only the suggestions of this severity"`
}

type suggestionsOutput struct {
	Body struct {
		Suggestions []Suggestion `json:"suggestions" doc:"What the rules suggest now, the most pressing first"`
	}
}

type targetInput struct {
	ID    store.ID `path:"id" doc:"The site's or database server's ID"`
	Hours int      `query:"hours" minimum:"0" maximum:"336" doc:"How many hours of measurements to return; 24 when left out"`
}

// Point is one round's measurements of a target.
type Point struct {
	At     time.Time          `json:"at" doc:"When the target was measured"`
	Values map[string]float64 `json:"values" doc:"What was measured, by metric"`
}

// TargetPerformance is how a site or a database server performs: what the
// last round found, its measurements over a while, and what is measured of
// it.
type TargetPerformance struct {
	Target   store.ID    `json:"target" doc:"The site's or database server's ID"`
	Kind     string      `json:"kind" doc:"Its kind"`
	Name     string      `json:"name" doc:"How it is called"`
	Scope    store.Scope `json:"scope" doc:"Who it belongs to"`
	Findings Findings    `json:"findings" doc:"What the latest round found of it, with the rules' suggestions"`
	// Points are its measurements, oldest first.
	Points []Point `json:"points" doc:"Its measurements over the hours asked for, oldest first"`
	// Metrics describe the measurements the points hold.
	Metrics []MetricInfo `json:"metrics" doc:"What each measurement the points hold is, its unit and which way is better"`
	Profile *store.ID    `json:"profile,omitempty" doc:"Its performance profile, when it has one"`
}

type targetOutput struct {
	Body TargetPerformance
}

type measureInput struct {
	api.KeyedParams
	ID store.ID `path:"id" doc:"The site's or database server's ID"`
}

// measureOutput answers a measurement as the API answers what it changes:
// with 200 for a dry run, and 202 once it is done.
type measureOutput struct {
	Status int
	Body   Findings
}

type applyInput struct {
	api.ChangeParams
	ID string `path:"id" maxLength:"64" doc:"The suggestion's ID"`
}

type siteChangeInput struct {
	api.ChangeParams
	ID store.ID `path:"id" doc:"The site's ID"`
}

type objectCacheInput struct {
	api.ChangeParams
	ID   store.ID `path:"id" doc:"The site's ID"`
	Body *struct {
		Engine   string `json:"engine,omitempty" enum:"valkey,memcached" doc:"The cache server's engine; valkey when left out"`
		MemoryMB int    `json:"memoryMB,omitempty" minimum:"0" maximum:"65536" doc:"The memory the cache keeps objects in, in MB; the measured default when left out"`
	}
}

type imagesInput struct {
	api.ChangeParams
	ID   store.ID `path:"id" doc:"The site's ID"`
	Body *struct {
		Paths    []string `json:"paths,omitempty" maxItems:"20" doc:"Folders of the site's files whose images are optimized; the app's uploads folder, or all of the site's files, when left out"`
		Lossy    bool     `json:"lossy,omitempty" doc:"Recompress JPEG images, which makes them much smaller and changes them slightly"`
		Quality  int      `json:"quality,omitempty" minimum:"0" maximum:"100" doc:"The JPEG quality lossy recompression and WebP copies keep; 82 when left out"`
		WebP     bool     `json:"webp,omitempty" doc:"Also write a WebP copy beside each image"`
		Schedule string   `json:"schedule,omitempty" enum:"off,daily,weekly" doc:"Optimize images added since on a schedule; off when left out"`
	}
}

type presetsInput struct {
	Account store.ID `query:"account" doc:"The account whose sites the presets are for; the server's when left out"`
}

type presetsOutput struct {
	Body struct {
		Presets []ShippedPreset `json:"presets" doc:"The app presets the module ships, which installCatalogItem installs with module performance and the preset's id"`
	}
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)
	profileRead := auth.KindPermission(Profile.Name(), "read")

	op := huma.Operation{
		OperationID: "getPerformanceDefaults", Method: http.MethodGet, Path: api.Prefix + "/performance/defaults", Tags: tags, Security: api.Protected,
		Summary: "Show the measured defaults",
		Description: "The defaults measured for this server from its memory, its processors, the sites and database servers it runs and the " +
			"memory PHP's requests were measured to use: the PHP workers and OPcache new sites get, and the memory and connections new " +
			"database servers and object caches get, with what they were worked out from.",
	}
	api.Describe(&op, api.Info{Kind: Profile.Name(), Operation: "defaults", Permission: string(profileRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*defaultsOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, profileRead, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		return &defaultsOutput{Body: m.currentDefaults(ctx)}, nil
	})

	op = huma.Operation{
		OperationID: "listPerformanceSuggestions", Method: http.MethodGet, Path: api.Prefix + "/performance/suggestions", Tags: tags, Security: api.Protected,
		Summary: "List what the rules suggest",
		Description: "The suggestions the rules make for the sites and database servers you may see, the most pressing first, each with the " +
			"measurements it rests on, what applying it is expected to do and the settings it changes. Apply one with applyPerformanceSuggestion.",
	}
	api.Describe(&op, api.Info{Kind: Profile.Name(), Operation: "suggestions", Permission: string(profileRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *suggestionsInput) (*suggestionsOutput, error) {
		targets, err := m.readableTargets(ctx, svc, in.Target, in.Account, in.Kind)
		if err != nil {
			return nil, err
		}
		out := &suggestionsOutput{}
		out.Body.Suggestions = []Suggestion{}
		data := m.store()
		for _, id := range targets {
			f, ok, err := data.Findings(ctx, id)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			for _, s := range f.Suggestions {
				if in.Severity == "" || s.Severity == in.Severity {
					out.Body.Suggestions = append(out.Body.Suggestions, s)
				}
			}
		}
		sort.SliceStable(out.Body.Suggestions, func(i, j int) bool {
			a, b := out.Body.Suggestions[i], out.Body.Suggestions[j]
			if severityRank[a.Severity] != severityRank[b.Severity] {
				return severityRank[a.Severity] < severityRank[b.Severity]
			}
			return a.FirstSeen.Before(b.FirstSeen)
		})
		return out, nil
	})

	op = huma.Operation{
		OperationID: "getPerformanceTarget", Method: http.MethodGet, Path: api.Prefix + "/performance/targets/{id}", Tags: tags, Security: api.Protected,
		Summary: "Show how a site or a database server performs",
		Description: "What the latest round found of a site or a database server, its suggestions and slowest requests, and its measurements " +
			"over the hours asked for: response times, PHP's workers, the OPcache, the page cache, buffers, connections and cache hit rates.",
	}
	api.Describe(&op, api.Info{Kind: Profile.Name(), Operation: "target", Permission: string(profileRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *targetInput) (*targetOutput, error) {
		t, err := m.readableTarget(ctx, svc, in.ID)
		if err != nil {
			return nil, err
		}
		hours := in.Hours
		if hours == 0 {
			hours = 24
		}
		res := t.res()
		data := m.store()
		f, _, err := data.Findings(ctx, res.ID)
		if err != nil {
			return nil, err
		}
		series, err := data.Series(ctx, res.ID, m.now().Add(-time.Duration(hours)*time.Hour))
		if err != nil {
			return nil, err
		}
		out := &targetOutput{Body: TargetPerformance{
			Target: res.ID, Kind: res.Kind, Name: t.name(), Scope: res.Scope, Findings: f, Points: []Point{}, Metrics: []MetricInfo{},
		}}
		seen := map[string]bool{}
		for _, s := range series {
			out.Body.Points = append(out.Body.Points, Point{At: s.At, Values: s.Values})
			for k := range s.Values {
				seen[k] = true
			}
		}
		for _, info := range Metrics() {
			if seen[info.Name] {
				out.Body.Metrics = append(out.Body.Metrics, info)
			}
		}
		if profiles, err := listIndexed(ctx, svc.Store, Profile, "target", string(res.ID)); err == nil && len(profiles) > 0 {
			id := profiles[0].ID
			out.Body.Profile = &id
		}
		return out, nil
	})

	op = huma.Operation{
		OperationID: "measurePerformanceTarget", Method: http.MethodPost, Path: api.Prefix + "/performance/targets/{id}/measure", Tags: tags, Security: api.Protected,
		Summary: "Measure a site or a database server now",
		Description: "Measures a site or a database server now rather than at the next round, runs the rules again on what it found and " +
			"answers once it is done. Measuring changes no settings; a site that sleeps isn't woken. Since measuring runs programs in the " +
			"site's PHP pool or on the database server, each is measured this way at most once a minute: asking again sooner is refused " +
			"with how many seconds to wait. A dry run checks that and answers with what the latest round found, measuring nothing.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[Findings](),
			"What the latest round found, without measuring, for a dry run",
			"What measuring it now found, with the rules' suggestions, once it is done"),
	}
	api.Describe(&op, api.Info{Kind: Profile.Name(), Operation: "measure", Permission: string(profileRead), Risk: store.RiskLow, DryRun: true})
	huma.Register(a, op, func(ctx context.Context, in *measureInput) (*measureOutput, error) {
		return api.Keyed(ctx, "measurePerformanceTarget", in.KeyedParams, func() (*measureOutput, error) {
			t, err := m.readableTarget(ctx, svc, in.ID)
			if err != nil {
				return nil, err
			}
			if !m.on() {
				return nil, i18n.ErrUnavailable.New("what", "Performance")
			}
			if wait, ok := m.measureTurn(t.res().ID, !in.DryRun); !ok {
				return nil, ErrMeasuredRecently.New("target", t.name(), "retryAfter", wait)
			}
			if !in.DryRun {
				if err := m.measureNow(ctx, t.res().ID); err != nil {
					return nil, err
				}
			}
			f, _, err := m.store().Findings(ctx, t.res().ID)
			if err != nil {
				return nil, err
			}
			status := http.StatusAccepted
			if in.DryRun {
				status = http.StatusOK
			}
			return &measureOutput{Status: status, Body: f}, nil
		})
	})

	op = huma.Operation{
		OperationID: "applyPerformanceSuggestion", Method: http.MethodPost, Path: api.Prefix + "/performance/suggestions/{id}/apply", Tags: tags, Security: api.Protected,
		Summary: "Apply a suggestion",
		Description: "Applies a suggestion as one change set: the settings it changes on its site or database server, or what it makes, such as " +
			"an object cache, and a before-and-after comparison that measures the change for its window and rolls it back on its own when it " +
			"makes things worse, unless the target's profile leaves that to you.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings; its job applies them on the server"),
	}
	api.Describe(&op, api.Info{Kind: Comparison.Name(), Operation: "apply_suggestion", Permission: string(auth.KindPermission(Comparison.Name(), "create")),
		Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *applyInput) (*api.ChangeSetOutput, error) {
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			s, err := m.findSuggestion(ctx, svc, in.ID)
			if err != nil {
				return changeset.Request{}, err
			}
			return suggestionRequest(ctx, svc.Store, s, SourceSuggestion)
		})
	})

	op = huma.Operation{
		OperationID: "turnOnPerformancePageCache", Method: http.MethodPost, Path: api.Prefix + "/performance/sites/{id}/page-cache", Tags: tags, Security: api.Protected,
		Summary: "Turn a site's page cache on",
		Description: "Turns on the edge's page cache for a site with the settings its app wants: the cookies that mark visitors who are signed " +
			"in or have a cart, who always reach the site, and the pages never cached. It is measured before and after like any change.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings; its job applies them"),
	}
	api.Describe(&op, api.Info{Kind: kindSite, Operation: "page_cache", Permission: string(auth.KindPermission(kindSite, "update")),
		Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *siteChangeInput) (*api.ChangeSetOutput, error) {
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			if _, err := m.readableSite(ctx, svc, in.ID); err != nil {
				return changeset.Request{}, err
			}
			return pageCacheRequest(ctx, svc.Store, in.ID)
		})
	})

	op = huma.Operation{
		OperationID: "addPerformanceObjectCache", Method: http.MethodPost, Path: api.Prefix + "/performance/sites/{id}/object-cache", Tags: tags, Security: api.Protected,
		Summary: "Give a site an object cache",
		Description: "Gives a site a Valkey or Memcached server of its own, which the databases module runs, reached on a socket only the " +
			"account reaches, and tells the site's app where it is. The account's plan must include the object cache. It is measured before " +
			"and after, and removing the object cache puts the site back as it was.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings; its job makes the cache server"),
	}
	api.Describe(&op, api.Info{Kind: ObjectCache.Name(), Operation: "add", Permission: string(auth.KindPermission(ObjectCache.Name(), "create")),
		Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *objectCacheInput) (*api.ChangeSetOutput, error) {
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			if _, err := m.readableSite(ctx, svc, in.ID); err != nil {
				return changeset.Request{}, err
			}
			engine, memory := "", 0
			if in.Body != nil {
				engine, memory = in.Body.Engine, in.Body.MemoryMB
			}
			return objectCacheRequest(ctx, svc.Store, in.ID, engine, memory)
		})
	})

	op = huma.Operation{
		OperationID: "optimizePerformanceImages", Method: http.MethodPost, Path: api.Prefix + "/performance/sites/{id}/images", Tags: tags, Security: api.Protected,
		Summary: "Optimize a site's images",
		Description: "Sets image optimization up for a site, or changes how it runs, and runs it now: jpegoptim and optipng make its JPEG and " +
			"PNG images smaller as the account's own user, keeping every pixel unless lossy recompression is on, and cwebp can write WebP " +
			"copies. The tools are installed the first time.",
		Responses: api.ChangeSetResponses(a, "The change set, applied to the settings; its job optimizes the images"),
	}
	api.Describe(&op, api.Info{Kind: ImageOptimization.Name(), Operation: "optimize", Permission: string(auth.KindPermission(ImageOptimization.Name(), "run")),
		Risk: store.RiskMedium, DryRun: true, Long: true})
	huma.Register(a, op, func(ctx context.Context, in *imagesInput) (*api.ChangeSetOutput, error) {
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			if _, err := m.readableSite(ctx, svc, in.ID); err != nil {
				return changeset.Request{}, err
			}
			var spec ImageOptimizationSpec
			if b := in.Body; b != nil {
				spec = ImageOptimizationSpec{Paths: b.Paths, Lossy: b.Lossy, Quality: b.Quality, WebP: b.WebP, Schedule: b.Schedule}
			}
			return imagesRequest(ctx, svc.Store, in.ID, spec)
		})
	})

	op = huma.Operation{
		OperationID: "listPerformanceAppPresets", Method: http.MethodGet, Path: api.Prefix + "/performance/app-presets", Tags: tags, Security: api.Protected,
		Summary: "List the app presets",
		Description: "The presets the module ships for WordPress, WooCommerce, Laravel and Magento, with the settings each gives a site and why. " +
			"Install one on a site with installCatalogItem, naming the module performance and the preset's id; the catalog's tuning presets " +
			"are listed with the catalog's items.",
	}
	presetRead := auth.KindPermission(Preset.Name(), "read")
	api.Describe(&op, api.Info{Kind: Preset.Name(), Operation: "shipped", Permission: string(presetRead), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *presetsInput) (*presetsOutput, error) {
		scope := store.ServerScope()
		if in.Account != "" {
			scope = store.AccountScope(in.Account)
		}
		if err := api.Authorize(ctx, svc.Authorizer, presetRead, auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		presets, err := shippedPresets()
		if err != nil {
			return nil, err
		}
		out := &presetsOutput{}
		out.Body.Presets = presets
		return out, nil
	})
}

// readableTarget reads a site or a database server the signed-in actor may
// read, and see the performance of; anything else is not found.
func (m *Module) readableTarget(ctx context.Context, svc *modules.Services, id store.ID) (target, error) {
	r, err := svc.Store.Get(ctx, id)
	if err != nil {
		return target{}, err
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, r.Meta); err != nil {
		return target{}, err
	}
	if r.Kind != kindSite && r.Kind != kindServer {
		return target{}, ErrNotTarget.New("what", string(id))
	}
	if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Profile.Name(), "read"), auth.Target{Scope: r.Scope}); err != nil {
		return target{}, err
	}
	return readTarget(ctx, svc.Store, id)
}

// readableSite reads a site the signed-in actor may read.
func (m *Module) readableSite(ctx context.Context, svc *modules.Services, id store.ID) (*site, error) {
	t, err := m.readableTarget(ctx, svc, id)
	if err != nil {
		return nil, err
	}
	if t.site == nil {
		return nil, ErrNotTarget.New("what", string(id))
	}
	return t.site, nil
}

// readableTargets lists the sites and database servers the actor may read
// and see the performance of, of one account or all of them, or the one
// named. With no grant that reaches any, the answer is the authorizer's
// refusal.
func (m *Module) readableTargets(ctx context.Context, svc *modules.Services, only, acct store.ID, kind string) ([]store.ID, error) {
	if only != "" {
		t, err := m.readableTarget(ctx, svc, only)
		if err != nil {
			return nil, err
		}
		return []store.ID{t.res().ID}, nil
	}
	// Seeing a site isn't seeing its performance, which each scope grants
	// on its own. Leaving a target out refuses nothing, so only a list left
	// with none is refused, and recorded as such.
	perm := auth.KindPermission(Profile.Name(), "read")
	actor, _ := auth.ActorFrom(ctx)
	profiles := map[store.Scope]bool{}
	mayProfile := func(scope store.Scope) bool {
		ok, seen := profiles[scope]
		if !seen {
			ok = actor != nil && svc.Authorizer != nil && svc.Authorizer.Authorize(ctx, actor, perm, auth.Target{Scope: scope}) == nil
			profiles[scope] = ok
		}
		return ok
	}
	var out []store.ID
	var refusal error
	var hidden *store.Scope
	listed := false
	for _, k := range []string{kindSite, kindServer} {
		if kind != "" && kind != k {
			continue
		}
		if _, ok := svc.Kinds.Get(k); !ok {
			continue
		}
		q := store.Query{Kind: k, Limit: store.MaxLimit}
		if acct != "" {
			scope := store.AccountScope(acct)
			q.Scope = &scope
		}
		for {
			page, err := api.List(ctx, svc.Authorizer, svc.Store, q)
			if i18n.ErrForbidden.Is(err) {
				refusal = err
				break
			}
			if err != nil {
				return nil, err
			}
			listed = true
			for _, r := range page.Items {
				switch {
				case r.Deleted():
				case !mayProfile(r.Scope):
					if hidden == nil {
						scope := r.Scope
						hidden = &scope
					}
				default:
					out = append(out, r.ID)
				}
			}
			if page.Next == "" {
				break
			}
			q.Cursor = page.Next
		}
	}
	if !listed && refusal != nil {
		return nil, refusal
	}
	if len(out) == 0 && hidden != nil {
		return nil, api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: *hidden})
	}
	return out, nil
}

// findSuggestion finds a suggestion the latest rounds made for a target
// the actor may read.
func (m *Module) findSuggestion(ctx context.Context, svc *modules.Services, id string) (Suggestion, error) {
	all, err := m.store().AllFindings(ctx)
	if err != nil {
		return Suggestion{}, err
	}
	for _, target := range sortedKeys(all) {
		i := slices.IndexFunc(all[target].Suggestions, func(s Suggestion) bool { return s.ID == id })
		if i < 0 {
			continue
		}
		if _, err := m.readableTarget(ctx, svc, target); err != nil {
			if store.ErrNotFound.Is(err) {
				break
			}
			return Suggestion{}, err
		}
		return all[target].Suggestions[i], nil
	}
	// Suggestions come and go with what is measured; one that went is as
	// one that never was, and says nothing of targets the actor can't see.
	return Suggestion{}, store.ErrNotFound.New("what", "The suggestion "+id)
}

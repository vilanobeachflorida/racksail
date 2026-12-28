package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// eachSite calls fn for every site that isn't being deleted.
func eachSite(ctx context.Context, rd store.Reader, q store.Query, fn func(*store.Object[SiteSpec, SiteStatus])) error {
	q.Kind, q.Limit = Site.Name(), store.MaxLimit
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			s, err := Site.Decode(r)
			if err != nil || s.Deleted() {
				continue
			}
			fn(s)
		}
		if page.Next == "" {
			return nil
		}
		q.Cursor = page.Next
	}
}

// monitoringTargets implements capabilities.MonitoringTargets: every site,
// preview and account Apache, with the units that run them and a check
// of each site's address.
type monitoringTargets struct{ m *Module }

// Targets implements capabilities.MonitoringTargets.
func (t monitoringTargets) Targets(ctx context.Context, rd store.Reader) ([]capabilities.MonitoringTarget, error) {
	var out []capabilities.MonitoringTarget
	apaches := map[string]capabilities.MonitoringTarget{}
	awaiting, err := capabilities.AllAwaiting(ctx, t.m.caps(), rd)
	if err != nil {
		return nil, err
	}
	err = eachSite(ctx, rd, store.Query{}, func(s *store.Object[SiteSpec, SiteStatus]) {
		target := capabilities.MonitoringTarget{Name: siteTitle(s.Spec), Resource: s.ID, Kind: Site.Name(), Scope: s.Scope}
		for _, u := range s.Status.Units {
			if strings.HasPrefix(u, "racksail-apache-") {
				base := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(u, ".socket"), "-proxy.service"), ".service")
				a := apaches[base]
				a.Name, a.Scope, a.Kind = "Apache for "+strings.TrimPrefix(base, "racksail-apache-"), s.Scope, ""
				if !slices.Contains(a.Units, u) {
					a.Units = append(a.Units, u)
				}
				apaches[base] = a
				continue
			}
			if strings.HasSuffix(u, ".service") && roleOf(baseOfDir(s.Status.Dir), u) != roleProxy {
				target.Units = append(target.Units, u)
			}
		}
		// One whose files a restore is putting back answers once they are.
		if s.Status.URL != "" && s.Spec.Suspended == nil && !awaiting[s.ID] {
			target.Checks = append(target.Checks, reconcile.HealthCheck{Name: "answers", Type: "http", Target: s.Status.URL, Expect: ""})
		}
		if s.Spec.Database != "" {
			target.DependsOn = append(target.DependsOn, s.Spec.Database)
		}
		out = append(out, target)
	})
	if err != nil {
		return nil, err
	}
	for _, base := range sortedTargetKeys(apaches) {
		out = append(out, apaches[base])
	}
	previews, _, err := Preview.List(ctx, rd, store.Query{Kind: Preview.Name(), Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	for _, p := range previews {
		if p.Deleted() {
			continue
		}
		target := capabilities.MonitoringTarget{Name: "Preview of " + p.Spec.Branch, Resource: p.ID, Kind: Preview.Name(), Scope: p.Scope, DependsOn: []store.ID{p.Spec.Site}}
		for _, u := range p.Status.Units {
			if strings.HasSuffix(u, ".service") && roleOf(baseOfDir(p.Status.Dir), u) != roleProxy {
				target.Units = append(target.Units, u)
			}
		}
		out = append(out, target)
	}
	return out, nil
}

func sortedTargetKeys(m map[string]capabilities.MonitoringTarget) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Collect implements capabilities.MonitoringTargets: how many sites are in
// each state, and the requests the edge answered for each.
func (t monitoringTargets) Collect(ctx context.Context) ([]capabilities.MetricSample, error) {
	svc := t.m.svc()
	if svc == nil || svc.Store == nil {
		return nil, nil
	}
	phases := map[string]float64{}
	if err := eachSite(ctx, svc.Store, store.Query{}, func(s *store.Object[SiteSpec, SiteStatus]) {
		phase := string(s.Status.Phase)
		if phase == "" {
			phase = string(store.PhasePending)
		}
		phases[phase]++
	}); err != nil {
		return nil, err
	}
	var out []capabilities.MetricSample
	for _, phase := range []string{"pending", "applying", "ready", "degraded", "failed", "deleting"} {
		out = append(out, capabilities.MetricSample{Name: "racksail_web_sites", Help: "Sites, by the state they are in", Labels: map[string]string{"phase": phase}, Value: phases[phase]})
	}
	// Each server's edge answers for the sites that run there; what
	// another server's edge answered is labelled with that server.
	for _, server := range edgeServers(ctx, svc) {
		router, err := t.m.edgeOf(ctx, server.ID)
		if err != nil {
			continue
		}
		reader, ok := router.(edge.ActivityReader)
		if !ok {
			continue
		}
		activity, err := reader.Activity(ctx)
		if err != nil {
			continue
		}
		for _, a := range activity {
			labels := map[string]string{"route": a.Route}
			if server.ID != "" {
				labels["server"] = server.Name
			}
			out = append(out, capabilities.MetricSample{
				Name: "racksail_web_requests_total", Help: "Requests the edge answered for a site since it started", Counter: true,
				Labels: labels, Value: float64(a.Requests), Resource: a.Owner,
			})
		}
	}
	return out, nil
}

// edgeServers are the servers whose edges serve sites: the panel's own,
// and with the Multi-server module every server joined to it.
func edgeServers(ctx context.Context, svc *modules.Services) []capabilities.ClusterServer {
	out := []capabilities.ClusterServer{{}}
	cluster, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return out
	}
	list, err := cluster.Servers(ctx, svc.Store)
	if err != nil {
		return out
	}
	for _, s := range list {
		if s.ID != "" {
			out = append(out, s)
		}
	}
	return out
}

// usageReporter implements capabilities.UsageReporter.
type usageReporter struct{}

// Meters implements capabilities.UsageReporter.
func (usageReporter) Meters() []capabilities.UsageMeter {
	return []capabilities.UsageMeter{
		{Name: "web.sites", Title: "Sites", Description: "Sites and web applications, staging sites included", Unit: capabilities.UsageCount, Kind: Site.Name()},
		{Name: "web.previews", Title: "Preview deployments", Description: "Previews of branches of sites deployed from Git", Unit: capabilities.UsageCount, Kind: Preview.Name()},
		{Name: "web.disk", Title: "Site files", Description: "The space the account's sites' files take, their releases included", Unit: capabilities.UsageBytes},
	}
}

// Usage implements capabilities.UsageReporter.
func (usageReporter) Usage(ctx context.Context, rd store.Reader, acct store.ID) ([]capabilities.UsageMeasurement, error) {
	now := time.Now().UTC()
	scope := store.AccountScope(acct)
	var sites, disk int64
	if err := eachSite(ctx, rd, store.Query{Scope: &scope}, func(s *store.Object[SiteSpec, SiteStatus]) {
		sites++
		disk += s.Status.DiskBytes
	}); err != nil {
		return nil, err
	}
	previews, _, err := Preview.List(ctx, rd, store.Query{Kind: Preview.Name(), Scope: &scope, Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	n := int64(0)
	for _, p := range previews {
		if !p.Deleted() {
			n++
		}
	}
	return []capabilities.UsageMeasurement{
		{Meter: "web.sites", Value: sites, At: now},
		{Meter: "web.previews", Value: n, At: now},
		{Meter: "web.disk", Value: disk, At: now},
	}, nil
}

// siteExclude is what of a site's directory isn't worth keeping: what is
// rebuilt or fetched again.
var siteExclude = []string{"tmp", ".home", ".racksail/repo", ".racksail/uploads", ".racksail/downloads", "previews", "releases/*.checkout"}

// archiveExclude is what of a site's directory its account's archive leaves
// out besides: the key its repository is read with, which the archive keeps
// with its secrets, and the mark that the edge of the server it was made on
// was let in.
var archiveExclude = append(slices.Clone(siteExclude), ".racksail/deploy_key", ".racksail/edge-access")

// backups say what data belongs to sites: their directory, but what is
// fetched or built again.
func (m *Module) backups() []capabilities.Backup {
	return []capabilities.Backup{{
		Kind: Site.Name(),
		Paths: func(ctx context.Context, r *store.Resource) ([]string, error) {
			s, err := Site.Decode(r)
			if err != nil {
				return nil, err
			}
			if s.Status.Dir == "" {
				return nil, nil
			}
			return []string{s.Status.Dir}, nil
		},
		Exclude:  siteExclude,
		Stop:     func(ctx context.Context, r *store.Resource) ([]agent.Step, error) { return siteControl(r, stopSteps) },
		Start:    func(ctx context.Context, r *store.Resource) ([]agent.Step, error) { return siteControl(r, startSteps) },
		Restored: m.filesBack,
		Needs: func(ctx context.Context, r *store.Resource) ([]store.ID, error) {
			s, err := Site.Decode(r)
			if err != nil || s.Spec.Database == "" {
				return nil, err
			}
			return []store.ID{s.Spec.Database}, nil
		},
		// A site's database is loaded before its files are put in place, by
		// the same restore.
		Together: true,
	}}
}

// accountArchive implements capabilities.AccountArchive for sites, their
// scheduled jobs and uploaded certificates.
type accountArchive struct{ m *Module }

var (
	_ capabilities.ArchiveItemChecker = accountArchive{}
	_ capabilities.ArchivePlanChecker = accountArchive{}
)

// Kinds implements capabilities.AccountArchive.
func (a accountArchive) Kinds() []string { return []string{Site.Name(), Certificate.Name()} }

// Types implements capabilities.AccountArchive.
func (a accountArchive) Types() []capabilities.ItemType {
	return []capabilities.ItemType{capabilities.ItemCertificate, capabilities.ItemSite, capabilities.ItemCronJob}
}

// siteItemKey is a site's key in archives.
func siteItemKey(s SiteSpec) string { return "site:" + siteTitle(s) }

// jobItemKey is the key of a site's scheduled job in archives.
func jobItemKey(site, job string) string { return "cron:" + site + ":" + job }

// itemRuntime is the runtime archives name for a stack.
func itemRuntime(s Stack) string {
	switch s {
	case StackPHP, StackApache:
		return "php"
	case StackNode, StackBun, StackDeno:
		return "node"
	case StackPython:
		return "python"
	case StackRuby:
		return "ruby"
	}
	return "static"
}

// Export implements capabilities.AccountArchive.
func (a accountArchive) Export(ctx context.Context, rd store.Reader, r *store.Resource, dir string) (capabilities.ArchiveExport, error) {
	if r.Kind == Certificate.Name() {
		return a.exportCertificate(ctx, r, dir)
	}
	s, err := Site.Decode(r)
	if err != nil {
		return capabilities.ArchiveExport{}, err
	}
	key := siteItemKey(s.Spec)
	item := capabilities.ArchiveItem{
		Type: capabilities.ItemSite, Key: key, Title: siteTitle(s.Spec), Resource: s.ID,
		Site: &capabilities.SiteItem{
			Runtime: itemRuntime(s.Spec.Stack), RuntimeVersion: s.Spec.Runtime.Version, Root: s.Spec.Root,
			Htaccess: s.Spec.Stack == StackApache,
		},
	}
	if len(s.Spec.Domains) > 0 {
		item.Site.Domain = s.Spec.Domains[0].Name
		for _, d := range s.Spec.Domains[1:] {
			item.Site.Aliases = append(item.Site.Aliases, d.Name)
		}
	}
	// Only a database of the site's own account is the site's to name.
	if s.Spec.Database != "" {
		if db, err := rd.Get(ctx, s.Spec.Database); err == nil && db.Scope == s.Scope {
			var named struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(db.Spec, &named) == nil && named.Name != "" {
				item.Site.Databases = []string{"database:" + named.Name}
			}
		}
	}
	var exp capabilities.ArchiveExport
	if s.Status.Dir != "" {
		name := archiveFileName(s.Spec.Name)
		item.Data = []capabilities.ItemData{{Name: "files", Type: capabilities.ContentFiles, Format: capabilities.FormatTar, SizeBytes: s.Status.DiskBytes}}
		exp.Contents = append(exp.Contents, capabilities.ArchiveContent{
			Type: capabilities.ContentFiles, Resource: s.ID, Item: key, Name: "files", Path: "data/web/" + name, Format: capabilities.FormatTar,
		})
		exp.Steps = append(exp.Steps, PackSite.Step(PackSiteInput{Site: SiteDir{Account: accountOfDir(s.Status.Dir), Name: s.Spec.Name}, Dest: path.Join(dir, "data", "web", name), Exclude: archiveExclude}))
	}
	exp.Items = append(exp.Items, item)
	for _, j := range s.Spec.Schedules {
		exp.Items = append(exp.Items, capabilities.ArchiveItem{
			Type: capabilities.ItemCronJob, Key: jobItemKey(s.Spec.Name, j.Name), Title: j.Name, Resource: s.ID,
			CronJob: &capabilities.CronJobItem{Schedule: j.When, Command: j.Command, Site: key},
		})
	}
	svc := a.m.svc()
	for field, ref := range map[string]string{"secrets": s.Spec.Secrets, "rules.credentials": s.Spec.Rules.Credentials, "source.git.deployKey": s.Spec.Source.Git.DeployKey, "source.git.webhookSecret": s.Spec.Source.Git.WebhookSecret} {
		if ref == "" || svc == nil || svc.Secrets == nil {
			continue
		}
		data, err := svc.Secrets.Get(ctx, secrets.Ref(ref))
		if err != nil {
			return capabilities.ArchiveExport{}, err
		}
		exp.Secrets = append(exp.Secrets, capabilities.ArchiveSecret{Item: key, Name: "spec." + field, Value: string(data)})
	}
	slices.SortFunc(exp.Secrets, func(x, y capabilities.ArchiveSecret) int { return strings.Compare(x.Name, y.Name) })
	return exp, nil
}

// archiveFileName is the name of a site's files in an archive.
func archiveFileName(site string) string { return site + ".tar.gz" }

// accountOfDir is the account a site's directory belongs to.
func accountOfDir(dir string) string {
	rest := strings.TrimPrefix(dir, system.AccountsDir+"/")
	acct, _, _ := strings.Cut(rest, "/")
	return acct
}

var nameCleaner = lazyregexp.New(`[^a-z0-9-]+`)

// siteNameFor makes a site's short name from a domain.
func siteNameFor(domain string, taken map[string]bool) string {
	base := strings.TrimPrefix(strings.ToLower(domain), "www.")
	if i := strings.IndexByte(base, '.'); i > 0 {
		base = base[:i]
	}
	base = strings.Trim(nameCleaner.ReplaceAllString(base, "-"), "-")
	if base == "" || base[0] < 'a' || base[0] > 'z' {
		base = "site-" + base
	}
	if len(base) > 28 {
		base = strings.TrimRight(base[:28], "-")
	}
	name := base
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	taken[name] = true
	return name
}

// Import implements capabilities.AccountArchive.
func (a accountArchive) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.ArchivePlan{}, err
	}
	plan := capabilities.ArchivePlan{IDs: map[string]store.ID{}}
	taken := map[string]bool{}
	if err := eachSite(ctx, rd, store.Query{Scope: &req.Scope}, func(s *store.Object[SiteSpec, SiteStatus]) { taken[s.Spec.Name] = true }); err != nil {
		return plan, err
	}
	acct, err := accountSlug(ctx, rd, req.Scope.ID)
	if err != nil {
		return plan, err
	}
	certNames, err := certificateNamesTaken(ctx, rd, req.Scope)
	if err != nil {
		return plan, err
	}
	held, err := a.jobsHeldBack(ctx, rd, req.Scope)
	if err != nil {
		return plan, err
	}
	jobs := map[string][]importJob{}
	for _, it := range req.Items {
		if it.Type == capabilities.ItemCronJob && it.CronJob.Site != "" && !fromArchivedSite(it, req) {
			words := it.CronJob
			jobs[words.Site] = append(jobs[words.Site], importJob{key: it.Key, Schedule: Schedule{Name: jobName(it.Key, len(jobs[words.Site])), When: words.Schedule, Command: words.Command}})
		}
	}
	skipJobs := func(site, reason string) {
		for _, j := range jobs[site] {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: j.key, Reason: reason})
		}
		delete(jobs, site)
	}
	for _, it := range req.Items {
		switch it.Type {
		case capabilities.ItemCronJob:
			switch {
			case fromArchivedSite(it, req):
				// It comes with its site's settings, when that comes over.
				if plan.IDs[it.CronJob.Site] == "" && req.IDs[it.CronJob.Site] == "" {
					plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: errJobSiteLeft.Error()})
				}
			case it.CronJob.Site == "":
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: errJobWithoutSite.Error()})
			}
			continue
		case capabilities.ItemCertificate:
			change, err := a.importCertificate(ctx, it, req, certNames)
			if err != nil {
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: err.Error()})
				continue
			}
			plan.Changes = append(plan.Changes, change)
			plan.IDs[it.Key] = change.ID
			continue
		case capabilities.ItemSite:
		default:
			continue
		}
		var spec SiteSpec
		own := fromArchivedSite(it, req)
		if own {
			var kept SiteSpec
			if kept, spec, err = a.sameSite(ctx, rd, it, req, taken); err == nil && held != "" {
				// The archive lists the jobs its settings have besides.
				for _, j := range spec.Schedules {
					plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: jobItemKey(kept.Name, j.Name), Reason: held})
				}
				spec.Schedules = nil
			}
		} else {
			spec = siteSpec(it, req, taken)
		}
		if err != nil {
			plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: it.Key, Reason: err.Error()})
			skipJobs(it.Key, errJobSiteLeft.Error())
			continue
		}
		for _, j := range jobs[it.Key] {
			s, err := importedJob(j.Schedule)
			switch {
			case err != nil:
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: j.key, Reason: err.Error()})
			case held != "":
				plan.Skipped = append(plan.Skipped, capabilities.SkippedItem{Key: j.key, Reason: held})
			default:
				spec.Schedules = append(spec.Schedules, s)
			}
		}
		delete(jobs, it.Key)
		id := store.NewID("site")
		change := changeset.Change{Op: changeset.OpCreate, Kind: Site.Name(), ID: id, Scope: req.Scope, Spec: mustJSON(spec)}
		if own {
			// Reserved labels name the other server's resources, and only
			// the panel sets them.
			change.Labels = store.UnreservedLabels(req.Resources[it.Resource].Labels)
			for _, s := range req.Secrets {
				field, ok := strings.CutPrefix(s.Name, "spec.")
				if s.Item == it.Key && ok && slices.Contains([]string{"secrets", "rules.credentials", "source.git.deployKey", "source.git.webhookSecret"}, field) {
					if change.Secrets == nil {
						change.Secrets = map[string]string{}
					}
					change.Secrets[field] = s.Value
				}
			}
		}
		plan.Changes = append(plan.Changes, change)
		plan.IDs[it.Key] = id
		if d, ok := req.DataOf(it.Key, "files"); ok {
			plan.Steps = append(plan.Steps, ImportFiles.Step(ImportFilesInput{
				Site: SiteDir{Account: acct, Name: spec.Name}, From: d.Path, Unpacked: d.Unpacked, Live: !own,
			}))
		}
	}
	// The jobs of sites the import doesn't bring stay behind with them.
	for _, site := range slices.Sorted(maps.Keys(jobs)) {
		skipJobs(site, errJobSiteLeft.Error())
	}
	return plan, nil
}

// CheckItems implements capabilities.ArchiveItemChecker: the scheduled
// jobs Import would leave out, as it does, so a migration's plan says so
// before anything is imported.
func (a accountArchive) CheckItems(items []capabilities.ArchiveItem) []capabilities.SkippedItem {
	var out []capabilities.SkippedItem
	eachJob(items, func(it capabilities.ArchiveItem, err error) {
		if err != nil {
			out = append(out, capabilities.SkippedItem{Key: it.Key, Reason: err.Error()})
		}
	})
	return out
}

// PlanFeatures implements capabilities.ArchivePlanChecker: scheduled jobs,
// when any cron job comes over.
func (a accountArchive) PlanFeatures(items []capabilities.ArchiveItem) []string {
	var out []string
	eachJob(items, func(_ capabilities.ArchiveItem, err error) {
		if err == nil && out == nil {
			out = []string{capabilities.FeatureCron}
		}
	})
	return out
}

// CheckPlanItems implements capabilities.ArchivePlanChecker: the scheduled
// jobs that would come over that Import leaves out on the plan, as it
// does.
func (a accountArchive) CheckPlanItems(plan capabilities.AccountPlan, items []capabilities.ArchiveItem) []capabilities.SkippedItem {
	reason := jobsOutsidePlan(plan)
	if reason == "" {
		return nil
	}
	var out []capabilities.SkippedItem
	eachJob(items, func(it capabilities.ArchiveItem, err error) {
		if err == nil {
			out = append(out, capabilities.SkippedItem{Key: it.Key, Reason: reason})
		}
	})
	return out
}

// eachJob calls fn for each cron job of items, with why Import would leave
// it out for what it says, or nil when it comes over with its site.
func eachJob(items []capabilities.ArchiveItem, fn func(capabilities.ArchiveItem, error)) {
	sites := map[string]bool{}
	for _, it := range items {
		if it.Type == capabilities.ItemSite {
			sites[it.Key] = true
		}
	}
	for _, it := range items {
		if it.Type != capabilities.ItemCronJob || it.CronJob == nil {
			continue
		}
		var err error
		switch {
		case it.CronJob.Site == "":
			err = errJobWithoutSite
		case !sites[it.CronJob.Site]:
			err = errJobSiteLeft
		default:
			_, err = importedJob(Schedule{When: it.CronJob.Schedule, Command: it.CronJob.Command})
		}
		fn(it, err)
	}
}

// jobsHeldBack says why the plan of the account an import goes to leaves
// the cron jobs it brings out, or nothing when it doesn't: without the
// hosting module, or for an account without hosting, no plan holds them
// back.
func (a accountArchive) jobsHeldBack(ctx context.Context, rd store.Reader, scope store.Scope) (string, error) {
	if scope.Level != store.ScopeAccount {
		return "", nil
	}
	plans, err := capabilities.Plans.Get(a.m.caps())
	if err != nil {
		return "", nil
	}
	p, has, err := plans.Plan(ctx, rd, scope.ID)
	if err != nil || !has {
		return "", err
	}
	return jobsOutsidePlan(p), nil
}

// jobsOutsidePlan is why a plan leaves imported scheduled jobs out, as
// checkPlan would refuse the site that has them, or nothing when it
// doesn't: a plan without scheduled jobs, or one that keeps what the
// account's sites run in containers, or in a system container or VM.
func jobsOutsidePlan(p capabilities.AccountPlan) string {
	if !p.Has(capabilities.FeatureCron) {
		return p.NotInPlan(capabilities.FeatureCron).Message
	}
	if p.Isolation.AtLeast(capabilities.IsolationContainer) {
		return ErrPlanIsolation.New("plan", p.Name, "isolation", string(p.Isolation), "what", "schedules").Message
	}
	return ""
}

// importJob is a scheduled job an import brings, with the key of its item.
type importJob struct {
	key string
	Schedule
}

// Why an imported scheduled job stays behind.
var (
	errJobWithoutSite = errors.New("a scheduled job comes over with its site, and this one has none")
	errJobSiteLeft    = errors.New("its site doesn't come over")
	errJobShell       = errors.New("scheduled jobs run without a shell, so a command with && | ; > or < doesn't come over; put what it runs in a script and schedule that")
)

// importedJob is a scheduled job as an archive has it, made one that runs
// here: without the redirections its command ends with that throw its
// output away, which crontab lines often end with, as a job runs without a
// shell and what it prints goes to its account's journal. A job whose
// command still needs a shell, or whose schedule can't be read, doesn't
// come over.
func importedJob(s Schedule) (Schedule, error) {
	s.Command = withoutDiscards(s.Command)
	if _, err := checkCommand(s.Command); errors.Is(err, errShellOperator) {
		return s, errJobShell
	} else if err != nil {
		return s, err
	}
	if _, err := calendarEvents(s.When); err != nil {
		return s, err
	}
	return s, nil
}

// jobName names an imported scheduled job.
func jobName(key string, n int) string {
	name := strings.Trim(nameCleaner.ReplaceAllString(strings.ToLower(key[strings.LastIndexByte(key, ':')+1:]), "-"), "-")
	if name == "" || name[0] < 'a' || name[0] > 'z' || len(name) > 24 {
		name = fmt.Sprintf("job-%d", n+1)
	}
	return name
}

// fromArchivedSite reports whether an item is a site, or a job of one, whose
// settings its archive keeps, as those Racksail makes do.
func fromArchivedSite(it capabilities.ArchiveItem, req capabilities.ArchiveImport) bool {
	res, ok := req.Resources[it.Resource]
	return ok && it.Resource != "" && res.Kind == Site.Name()
}

// sameSite is a site as its archive keeps it, and as it comes back. The
// archive has its whole directory: its releases, the files they share and
// which one is live, so it goes on deploying as it did. What belongs to the
// server it was on is chosen anew, and its secrets come back beside it.
func (a accountArchive) sameSite(ctx context.Context, rd store.Reader, it capabilities.ArchiveItem, req capabilities.ArchiveImport, taken map[string]bool) (kept, spec SiteSpec, err error) {
	raw := req.Resources[it.Resource].Spec
	if err := errors.Join(json.Unmarshal(raw, &kept), json.Unmarshal(raw, &spec)); err != nil {
		return kept, spec, fmt.Errorf("the site's settings can't be read: %w", err)
	}
	for i := range spec.Domains {
		spec.Domains[i].Name = req.Domain(spec.Domains[i].Name)
	}
	if taken[spec.Name] {
		spec.Name = siteNameFor(spec.Name+".x", taken)
	}
	taken[spec.Name] = true
	spec.Port, spec.Staging = 0, nil
	spec.Secrets, spec.Rules.Credentials, spec.Source.Git.DeployKey, spec.Source.Git.WebhookSecret = "", "", "", ""
	spec.Database, err = databaseOf(ctx, rd, it, req, kept.Database)
	return kept, spec, err
}

// databaseOf is the database a site of an archive uses where it goes: the one
// that comes with it, or its own when that is still there, as for a site
// made again without it.
func databaseOf(ctx context.Context, rd store.Reader, it capabilities.ArchiveItem, req capabilities.ArchiveImport, was store.ID) (store.ID, error) {
	if dbs := it.Site.Databases; len(dbs) > 0 && req.IDs[dbs[0]] != "" {
		return req.IDs[dbs[0]], nil
	}
	if was == "" {
		return "", nil
	}
	db, err := rd.Get(ctx, was)
	switch {
	case store.ErrNotFound.Is(err):
		return "", nil
	case err != nil:
		return "", err
	case db.Deleted() || db.Kind != databaseKind || db.Scope != req.Scope:
		return "", nil
	}
	return was, nil
}

// siteSpec turns the item of a site a migration read into its settings.
func siteSpec(it capabilities.ArchiveItem, req capabilities.ArchiveImport, taken map[string]bool) SiteSpec {
	s := it.Site
	domain := req.Domain(s.Domain)
	spec := SiteSpec{Name: siteNameFor(cmp.Or(domain, it.Title), taken), Root: s.Root, Source: SiteSource{Type: SourceDirect}}
	if checkHost(domain) == nil {
		spec.Domains = append(spec.Domains, SiteDomain{Name: domain})
	}
	for _, alias := range s.Aliases {
		if name := req.Domain(alias); checkHost(name) == nil && name != domain {
			spec.Domains = append(spec.Domains, SiteDomain{Name: name})
		}
	}
	switch s.Runtime {
	case "php":
		spec.Stack = StackPHP
		if s.Htaccess {
			spec.Stack = StackApache
		}
	case "node":
		spec.Stack = StackNode
	case "python":
		spec.Stack = StackPython
	case "ruby":
		spec.Stack = StackRuby
	default:
		spec.Stack = StackStatic
	}
	if name := stackRuntime[spec.Stack]; name != "" {
		info, _ := runtimeInfo(name)
		if _, ok := info.line(s.RuntimeVersion); ok {
			spec.Runtime.Version = s.RuntimeVersion
		} else {
			spec.Runtime.Version = info.defaultLine().Version
		}
	}
	if dbs := s.Databases; len(dbs) > 0 {
		spec.Database = req.IDs[dbs[0]]
	}
	return spec
}

// PackSiteInput packs a site's files into an archive's directory.
type PackSiteInput struct {
	Site    SiteDir  `json:"site" doc:"The site"`
	Dest    string   `json:"dest" doc:"The archive file to write, in an archive's directory"`
	Exclude []string `json:"exclude,omitempty" doc:"What to leave out, as patterns of paths within the site's directory"`
}

// archiveRoots are where archives are made: the panel's state and the
// accounts' area, where backups and migrations stage them.
var archiveRoots = []string{system.StateDir + "/", system.AccountsDir + "/", "/srv/racksail/"}

// archiveRootOf is the archive root a path is in.
func archiveRootOf(p string) string {
	for _, r := range archiveRoots {
		if strings.HasPrefix(p, r) {
			return strings.TrimSuffix(r, "/")
		}
	}
	return path.Dir(p)
}

// Validate checks the input.
func (in PackSiteInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if path.Clean(in.Dest) != in.Dest || !slices.ContainsFunc(archiveRoots, func(r string) bool { return strings.HasPrefix(in.Dest, r) }) ||
		!strings.HasSuffix(in.Dest, ".tar.gz") || strings.HasPrefix(in.Dest, in.Site.Path()+"/") {
		return fmt.Errorf("archive %q must be a .tar.gz in an archive's directory outside the site", in.Dest)
	}
	for _, p := range in.Exclude {
		if _, err := path.Match(p, ""); err != nil || len(p) > 256 {
			return fmt.Errorf("exclude pattern %q", p)
		}
	}
	return nil
}

// PackSite packs a site's directory, without following links, into an
// archive's directory.
var PackSite = agent.Register(agent.Def[PackSiteInput, agent.ArchiveResult]{
	Name:        "web.PackSite",
	Summary:     "Pack a site's files",
	Description: "Packs a site's directory into a tar.gz in an archive's directory, keeping links as links and leaving out what is fetched or built again.",
	Effects: func(in PackSiteInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Dest}}
	},
	Run: func(ctx context.Context, env *agent.Env, in PackSiteInput) (agent.ArchiveResult, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.Dest}
		if env.Check {
			return agent.ArchiveResult{Result: agent.Changed(effect)}, nil
		}
		dir := in.Site.Path()
		tree, err := env.System.Files.OpenTree(ctx, dir)
		if err != nil {
			return agent.ArchiveResult{}, err
		}
		defer tree.Close()
		tmp := ".racksail/pack-" + shortID(store.NewID("x")) + ".tar.gz"
		stats, err := system.Pack(ctx, tree, system.PackSpec{
			Source: ".", Dest: tmp, Format: system.ArchiveFormat("tar.gz"), Exclude: append(slices.Clone(in.Exclude), ".racksail/pack-*"), Perm: 0o600,
		})
		if err != nil {
			_ = tree.Remove(tmp)
			return agent.ArchiveResult{}, err
		}
		defer tree.Remove(tmp)
		r, err := tree.Open(tmp)
		if err != nil {
			return agent.ArchiveResult{}, err
		}
		defer r.Close()
		// The view starts at the archive root, which is there already, so
		// the directories below it can be made without following a link.
		root := env.System.Files.Beneath(archiveRootOf(in.Dest))
		if err := mkdirAll(ctx, root, path.Dir(in.Dest), system.Owner{}); err != nil {
			return agent.ArchiveResult{}, err
		}
		if err := root.WriteFrom(ctx, in.Dest, r, 0o600, system.Owner{}); err != nil {
			return agent.ArchiveResult{}, err
		}
		effect.DiskBytes = stats.Bytes
		return agent.ArchiveResult{Result: agent.Changed(effect), Stats: stats}, nil
	},
})

// ImportFilesInput puts a site's files in place from an archive or a
// migration's staging.
type ImportFilesInput struct {
	Site SiteDir `json:"site" doc:"The site"`
	// From is a .tar.gz, or a directory when Unpacked.
	From     string `json:"from" doc:"The archive file, or the directory of files when unpacked"`
	Unpacked bool   `json:"unpacked,omitempty" doc:"Whether From is a directory of the files"`
	// Live puts them where a site edited in place keeps its files.
	Live bool `json:"live,omitempty" doc:"Whether they go where a site edited in place keeps its files, rather than the whole site's directory"`
}

// Validate checks the input.
func (in ImportFilesInput) Validate() error {
	if err := in.Site.Validate(); err != nil {
		return err
	}
	if path.Clean(in.From) != in.From || !slices.ContainsFunc(archiveRoots, func(r string) bool { return strings.HasPrefix(in.From, r) }) ||
		strings.HasPrefix(in.From, in.Site.Path()) {
		return fmt.Errorf("%q isn't an archive's or a migration's", in.From)
	}
	return nil
}

// ImportFiles puts imported files in a site's directory.
var ImportFiles = agent.Register(agent.Def[ImportFilesInput, agent.Result]{
	Name:    "web.ImportFiles",
	Summary: "Put a site's imported files in place",
	Description: "Unpacks a site's files from an archive, or copies them from a migration's staging, into the site's directory, " +
		"owned by its account, never following a link out of either.",
	Effects: func(in ImportFilesInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "unpack", Target: in.Site.Path(), Source: in.From}}
	},
	Run: func(ctx context.Context, env *agent.Env, in ImportFilesInput) (agent.Result, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "unpack", Target: in.Site.Path(), Source: in.From}
		if env.Check {
			return agent.Changed(effect), nil
		}
		dest := in.Site.Path()
		if in.Live {
			dest = path.Join(dest, "files")
		}
		files := env.System.Files.Beneath(path.Dir(in.Site.Path()))
		if err := mkdirAll(ctx, files, dest, in.Site.owner()); err != nil {
			return agent.Result{}, err
		}
		if in.Unpacked {
			src := env.System.Files.Beneath(path.Dir(in.From))
			if err := copyAcross(ctx, src, files, in.From, dest, in.Site.owner()); err != nil {
				return agent.Result{}, err
			}
			return agent.Changed(effect), nil
		}
		archive, err := env.System.Files.Beneath(path.Dir(in.From)).Open(ctx, in.From)
		if err != nil {
			return agent.Result{}, err
		}
		defer archive.Close()
		// The archive is copied next to where it unpacks, so unpacking
		// reads it from inside the same tree it writes to.
		tree, err := env.System.Files.OpenTree(ctx, path.Dir(dest))
		if err != nil {
			return agent.Result{}, err
		}
		defer tree.Close()
		tmp := system.TreeTempPrefix + "import-" + path.Base(dest) + ".tar.gz"
		if _, err := tree.Create(tmp, archive, 0o600, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		defer tree.Remove(tmp)
		if _, err := system.Unpack(ctx, tree, system.UnpackSpec{Archive: tmp, Dest: path.Base(dest), Format: system.FormatTarGz, Owner: in.Site.owner(), Merge: true}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})

// copyAcross copies a directory from one view to another, without
// following links.
func copyAcross(ctx context.Context, from, to system.Files, src, dst string, owner system.Owner) error {
	info, err := from.Stat(ctx, src)
	if err != nil {
		return err
	}
	switch {
	case info.IsSymlink():
		return to.Symlink(ctx, info.Target, dst)
	case info.IsDir():
		if err := to.Mkdir(ctx, dst, 0o750, owner); err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
		entries, err := from.ReadDir(ctx, src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := path.Base(e.Path)
			if err := copyAcross(ctx, from, to, path.Join(src, name), path.Join(dst, name), owner); err != nil {
				return err
			}
		}
		return nil
	case info.Mode.IsRegular():
		r, err := from.Open(ctx, src)
		if err != nil {
			return err
		}
		defer r.Close()
		return to.WriteFrom(ctx, dst, r, info.Perm(), owner)
	}
	return nil
}

// accountSlug is an account's short name.
func accountSlug(ctx context.Context, rd store.Reader, id store.ID) (string, error) {
	r, err := rd.Get(ctx, id)
	if err != nil {
		return "", err
	}
	var spec struct {
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal(r.Spec, &spec); err != nil || spec.Slug == "" {
		return "", fmt.Errorf("account %s has no short name", id)
	}
	return spec.Slug, nil
}

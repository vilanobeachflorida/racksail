package web

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The module's operations beyond the generated ones: what a site's screens
// read (its DNS, logs and usage), what sets its secrets without showing
// them, uploads, staging and the webhook Git hosts call.

const tag = "Web hosting"

// siteInput names a site.
type siteInput struct {
	ID store.ID `path:"id" doc:"The site's ID"`
}

// loadSite reads a site the caller may read, and checks the permission an
// operation on it needs.
func (m *Module) loadSite(ctx context.Context, svc *modules.Services, id store.ID, perm string) (*store.Object[SiteSpec, SiteStatus], error) {
	site, err := Site.Get(ctx, svc.Store, id)
	if err != nil {
		return nil, err
	}
	if err := api.AuthorizeRead(ctx, svc.Authorizer, site.Meta); err != nil {
		return nil, err
	}
	if perm != "" && perm != permSiteRead {
		if err := api.Authorize(ctx, svc.Authorizer, auth.Permission(perm), auth.Target{Scope: site.Scope, Object: site.ID}); err != nil {
			return nil, err
		}
	}
	return site, nil
}

// DNSRecordView is a record a site needs, with what the world's name
// servers answer for it.
type DNSRecordView struct {
	capabilities.DNSRecord
	// Hosted says this server's DNS answers for the name with the record,
	// which a zone of the site's owner here has, or leads to through a
	// CNAME or ALIAS.
	Hosted bool `json:"hosted" doc:"Whether this server's DNS answers with the record, from a zone of the site's owner: the zone has it, or a CNAME or ALIAS there leads to it"`
	// Conflicts are what keeps the record out of that zone.
	Conflicts []capabilities.DNSRecord `json:"conflicts,omitempty" doc:"The records the zone has at the name that keep this one out, such as a CNAME leading elsewhere"`
	// Found says the world's name servers answer with it.
	Found   bool     `json:"found" doc:"Whether the name servers the world uses answer with the record"`
	Answers []string `json:"answers,omitempty" doc:"What they answer for the name and type"`
	Error   string   `json:"error,omitempty" doc:"Why the name couldn't be checked"`
	Purpose string   `json:"purpose" enum:"address,verification" doc:"What the record is for: pointing the name here, or verifying the domain"`
}

// SiteDNS is what a site's domains need in DNS.
type SiteDNS struct {
	Records []DNSRecordView `json:"records" doc:"The records the site's domains need"`
	// Zones are the zones of the site's owner that serve its domains.
	Zones []string `json:"zones,omitempty" doc:"The DNS zones of the site's owner on this server that serve its domains, where records are made for you"`
	// Addresses are this server's, which the records point at.
	Addresses []string `json:"addresses" doc:"This server's addresses, which the records point at"`
}

type siteDNSOutput struct{ Body SiteDNS }

// siteDNS works out the records a site needs and checks them.
func (m *Module) siteDNS(ctx context.Context, svc *modules.Services, site *store.Object[SiteSpec, SiteStatus], check bool) (SiteDNS, error) {
	out := SiteDNS{Records: []DNSRecordView{}, Addresses: []string{}}
	owner := capabilities.Owner{ID: site.ID, Kind: Site.Name(), Scope: site.Scope}
	records := m.addressRecords(ctx, svc.Store, owner, siteNames(site.Spec))
	for _, r := range records {
		if !slices.Contains(out.Addresses, r.Value) {
			out.Addresses = append(out.Addresses, r.Value)
		}
	}
	dns, dnsErr := capabilities.DNS.Get(m.caps())
	for _, r := range records {
		view := DNSRecordView{DNSRecord: r, Purpose: "address"}
		if dnsErr == nil {
			if zone, ok := ownZone(ctx, dns, svc.Store, site, r.Name); ok {
				if !slices.Contains(out.Zones, zone.Name) {
					out.Zones = append(out.Zones, zone.Name)
				}
				var world domainChecker
				if check {
					world = m.checker
				}
				view.Hosted, view.Conflicts = inZone(ctx, dns, svc.Store, r, world)
			}
		}
		out.Records = append(out.Records, view)
	}
	for _, d := range site.Spec.Domains {
		// A zone of the site's owner here verifies the domain itself.
		if dnsErr == nil && zoneHere(ctx, dns, svc.Store, site, d.Name) {
			continue
		}
		out.Records = append(out.Records, DNSRecordView{
			DNSRecord: capabilities.DNSRecord{Name: verificationRecord(d.Name), Type: capabilities.DNSTXT, Value: verificationToken(site.ID, d.Name)},
			Purpose:   "verification",
		})
	}
	if !check {
		return out, nil
	}
	var toCheck []capabilities.DNSRecord
	for _, r := range out.Records {
		toCheck = append(toCheck, r.DNSRecord)
	}
	var results []capabilities.DNSRecordCheck
	if dnsErr == nil {
		var err error
		if results, err = dns.Check(ctx, toCheck); err != nil {
			return out, err
		}
	} else {
		results = m.checker.lookup(ctx, toCheck)
	}
	for i := range out.Records {
		for _, res := range results {
			if res.Record.Name == out.Records[i].Name && res.Record.Type == out.Records[i].Type && res.Record.Value == out.Records[i].Value {
				out.Records[i].Found, out.Records[i].Answers, out.Records[i].Error = res.Found, res.Answers, res.Error
			}
		}
	}
	return out, nil
}

// ownZone returns the zone here that serves a name when the site's records
// may go in it: one of its owner's, or any for the server's own sites.
func ownZone(ctx context.Context, dns capabilities.DNSRecords, rd store.Reader, site *store.Object[SiteSpec, SiteStatus], name string) (capabilities.DNSZone, bool) {
	zone, ok, err := dns.Zone(ctx, rd, name)
	if err != nil || !ok || (zone.Scope != site.Scope && site.Scope.Level != store.ScopeServer) {
		return capabilities.DNSZone{}, false
	}
	return zone, true
}

// inZone says whether the zones here answer for an address record's name
// with its address, and otherwise which records at the name keep it out:
// a CNAME or ALIAS can't share a name with addresses. A CNAME or ALIAS
// that leads out of the zones here leads to the address when world, the
// world's DNS, answers with it for the name it leads to.
func inZone(ctx context.Context, dns capabilities.DNSRecords, rd store.Reader, r capabilities.DNSRecord, world domainChecker) (bool, []capabilities.DNSRecord) {
	want, err := netip.ParseAddr(r.Value)
	if err != nil {
		return false, nil
	}
	var answers DomainStatus
	pointedByZone(ctx, dns, rd, r.Name, []netip.Addr{want}, &answers, world)
	if answers.Pointing {
		return true, nil
	}
	there, err := dns.Records(ctx, rd, r.Name, capabilities.DNSCNAME, capabilities.DNSALIAS)
	if err != nil {
		return false, nil
	}
	return false, there
}

// LogSource is where a site's log lines come from.
type LogSource string

// Log sources.
const (
	LogApp    LogSource = "app"
	LogPHP    LogSource = "php"
	LogAccess LogSource = "access"
	LogDeploy LogSource = "deploy"
)

// LogLine is a line of a site's logs.
type LogLine struct {
	Time    time.Time `json:"time,omitzero" doc:"When it was written, when the log says"`
	Source  LogSource `json:"source" enum:"app,php,access,deploy" doc:"Which log it is from"`
	Level   string    `json:"level,omitempty" enum:",error,warning,info,debug" doc:"How serious it is"`
	Message string    `json:"message" doc:"The line"`
	// Access is an access log entry, for the access log.
	Access *edge.AccessEntry `json:"access,omitempty" doc:"The request, for the access log"`
	// Cursor continues after this line, for the application's output.
	Cursor string `json:"cursor,omitempty" doc:"Where to continue after this line"`
}

type logsInput struct {
	ID      store.ID  `path:"id" doc:"The site's ID"`
	Source  LogSource `query:"source" enum:"app,php,access,deploy" doc:"Which log: the application's output, PHP's errors, the edge's access log or a deploy's log"`
	Release string    `query:"release" doc:"The release whose deploy log to read"`
	Lines   int       `query:"lines" minimum:"0" maximum:"2000" doc:"How many of the newest lines; 200 when left out"`
	Grep    string    `query:"grep" maxLength:"256" doc:"Keep lines that contain this text, ignoring case"`
	Since   time.Time `query:"since" doc:"Keep lines from this time on"`
}

// SiteLogs are lines of one of a site's logs.
type SiteLogs struct {
	Lines []LogLine `json:"lines" doc:"The lines, oldest first"`
}

type logsOutput struct{ Body SiteLogs }

// readLogs reads a site's logs.
func (m *Module) readLogs(ctx context.Context, svc *modules.Services, site *store.Object[SiteSpec, SiteStatus], in logsInput) ([]LogLine, error) {
	lines := in.Lines
	if lines == 0 {
		lines = 200
	}
	acct, err := accountSlug(ctx, svc.Store, site.Scope.ID)
	if err != nil {
		return nil, err
	}
	sd := SiteDir{Account: acct, Name: site.Spec.Name}
	out := []LogLine{}
	client, err := m.agentOf(ctx, svc, site.Server)
	if err != nil {
		return nil, err
	}
	switch in.Source {
	case LogPHP, LogDeploy:
		name := "php-error.log"
		if in.Source == LogDeploy {
			release := in.Release
			if release == "" {
				release = site.Status.Release
			}
			if !releasePattern.MatchString(release) {
				return out, nil
			}
			name = "deploy-" + release + ".log"
		}
		res, err := ReadLog.Call(ctx, client, ReadLogInput{Site: sd, Name: name, Lines: lines, Grep: in.Grep}, agent.CallOptions{Owner: site.ID})
		if err != nil {
			return nil, err
		}
		for _, l := range res.Lines {
			line := LogLine{Source: in.Source, Message: l}
			if in.Source == LogPHP {
				line.Time, line.Level = parsePHPLine(l)
			}
			if !in.Since.IsZero() && !line.Time.IsZero() && line.Time.Before(in.Since) {
				continue
			}
			out = append(out, line)
		}
	case LogAccess:
		router, err := m.edgeOf(ctx, site.Server)
		if err != nil {
			return nil, err
		}
		reader, ok := router.(edge.AccessLogReader)
		if !ok {
			return out, nil
		}
		entries, err := reader.AccessLog(ctx, site.ID, edge.AccessQuery{Since: in.Since, Grep: in.Grep, Limit: lines})
		if err != nil {
			return nil, err
		}
		for i := len(entries) - 1; i >= 0; i-- {
			e := entries[i]
			out = append(out, LogLine{Time: e.Time, Source: LogAccess, Message: fmt.Sprintf("%s %s %s %d", e.IP, e.Method, e.Host+e.Path, e.Status), Access: &entries[i]})
		}
	default:
		page, err := agent.ReadJournal.Call(ctx, client, agent.ReadJournalInput{Query: system.JournalQuery{
			Units: siteServiceUnits(site.Status.Units), Namespace: acct, Since: in.Since, Grep: in.Grep, Limit: lines, Newest: true,
		}}, agent.CallOptions{Owner: site.ID})
		if err != nil {
			return nil, err
		}
		for i := len(page.Entries) - 1; i >= 0; i-- {
			e := page.Entries[i]
			out = append(out, LogLine{Time: e.Time, Source: LogApp, Level: priorityLevel(e.Priority), Message: e.Message, Cursor: e.Cursor})
		}
	}
	return out, nil
}

// siteServiceUnits are the units whose output is a site's application log.
func siteServiceUnits(units []string) []string {
	var out []string
	for _, u := range units {
		if strings.HasSuffix(u, ".service") {
			out = append(out, u)
		}
	}
	return out
}

// processUnits are the services that run a site's processes: not the
// proxies that wake them, which run only once requests come, nor the
// scheduled jobs, which run when their timers fire.
func processUnits(site *store.Object[SiteSpec, SiteStatus]) []string {
	base := baseOfDir(site.Status.Dir)
	var out []string
	for _, u := range siteServiceUnits(site.Status.Units) {
		if role := roleOf(base, u); role == roleWeb || role == roleWorker {
			out = append(out, u)
		}
	}
	return out
}

// wakesOnRequest reports whether a unit that runs a site's processes stops
// when idle and starts again on the next request: an account's Apache,
// which always sleeps when idle, and the PHP of the sites it serves, which
// runs while it does, and the web processes of a site that isn't always
// on, behind their sockets. Workers run all the time.
func wakesOnRequest(site *store.Object[SiteSpec, SiteStatus], unit string) bool {
	if roleOf(baseOfDir(site.Status.Dir), unit) == roleWorker {
		return false
	}
	apache := slices.ContainsFunc(site.Status.Units, func(u string) bool {
		return strings.HasPrefix(u, "racksail-apache-") && strings.HasSuffix(u, ".socket")
	})
	if apache {
		return true
	}
	return !site.Spec.AlwaysOn && slices.Contains(site.Status.Units, strings.TrimSuffix(unit, ".service")+".socket")
}

func priorityLevel(p int) string {
	switch {
	case p <= system.PriorityError:
		return "error"
	case p == system.PriorityWarning:
		return "warning"
	case p >= system.PriorityDebug:
		return "debug"
	}
	return "info"
}

var phpLine = lazyregexp.New(`^\[(\d{2}-[A-Za-z]{3}-\d{4} \d{2}:\d{2}:\d{2}) ([A-Za-z/_+-]+)\] PHP ([A-Za-z ]+):`)

// parsePHPLine reads the time and level of a line of PHP's error log.
func parsePHPLine(l string) (time.Time, string) {
	m := phpLine.FindStringSubmatch(l)
	if m == nil {
		return time.Time{}, ""
	}
	loc, err := time.LoadLocation(m[2])
	if err != nil {
		loc = time.UTC
	}
	t, _ := time.ParseInLocation("02-Jan-2006 15:04:05", m[1], loc)
	level := "error"
	switch strings.ToLower(strings.TrimSpace(m[3])) {
	case "warning":
		level = "warning"
	case "notice", "deprecated", "strict standards":
		level = "info"
	}
	return t.UTC(), level
}

// SiteUsage is what a site uses now, within its account's limits.
type SiteUsage struct {
	At          time.Time     `json:"at" doc:"When it was measured"`
	MemoryBytes int64         `json:"memoryBytes" doc:"The memory its processes use now"`
	CPUTime     time.Duration `json:"cpuTime" doc:"The CPU time its processes used since they started, in nanoseconds"`
	Tasks       int           `json:"tasks" doc:"How many processes and threads it runs"`
	Running     int           `json:"running" doc:"How many of the units that run its processes run now"`
	Sleeping    int           `json:"sleeping" doc:"How many of the units that run its processes sleep now until the next request wakes them, as a site that isn't always on does when idle"`
	Units       int           `json:"units" doc:"How many units run its processes: its web processes and workers, not its scheduled jobs"`
	DiskBytes   int64         `json:"diskBytes" doc:"The space its files take"`
	Requests    int64         `json:"requests" doc:"Requests the edge answered for it since the edge started"`
	LastRequest time.Time     `json:"lastRequest,omitzero" doc:"When the last request came"`
	// Limits are the site's and its account's.
	MemoryLimitBytes  int64 `json:"memoryLimitBytes,omitempty" doc:"The memory the site may use, its own limit or its account's"`
	CPULimitPercent   int   `json:"cpuLimitPercent,omitempty" doc:"The CPU time the site may use, as a percentage of one CPU"`
	AccountMemoryMax  int64 `json:"accountMemoryMax,omitempty" doc:"The memory the whole account may use"`
	AccountCPUPercent int   `json:"accountCpuPercent,omitempty" doc:"The CPU time the whole account may use"`
}

type usageOutput struct{ Body SiteUsage }

// siteUsage measures a site's processes.
func (m *Module) siteUsage(ctx context.Context, svc *modules.Services, site *store.Object[SiteSpec, SiteStatus]) (SiteUsage, error) {
	all, err := m.sitesUsage(ctx, svc, []*store.Object[SiteSpec, SiteStatus]{site})
	if err != nil {
		return SiteUsage{}, err
	}
	return all[0], nil
}

// sitesUsage measures sites: their units with one call to the agent of
// each server they run on, and their requests with one read of the
// activity of each server's edge.
func (m *Module) sitesUsage(ctx context.Context, svc *modules.Services, sites []*store.Object[SiteSpec, SiteStatus]) ([]SiteUsage, error) {
	now := time.Now().UTC()
	out := make([]SiteUsage, len(sites))
	limits := map[store.ID][2]int64{}
	units := map[store.ID][]string{}
	for i, site := range sites {
		out[i] = SiteUsage{At: now, DiskBytes: site.Status.DiskBytes, MemoryLimitBytes: int64(site.Spec.Limits.MemoryMB) << 20, CPULimitPercent: site.Spec.Limits.CPUPercent}
		if _, ok := limits[site.Scope.ID]; !ok {
			if acct, err := account.Kind.Get(ctx, svc.Store, site.Scope.ID); err == nil {
				limits[site.Scope.ID] = [2]int64{acct.Spec.Limits.MemoryMax, int64(acct.Spec.Limits.CPU)}
			}
		}
		l := limits[site.Scope.ID]
		out[i].AccountMemoryMax, out[i].AccountCPUPercent = l[0], int(l[1])
		units[site.Server] = append(units[site.Server], siteServiceUnits(site.Status.Units)...)
	}
	measured := map[store.ID]map[string]system.UnitMetrics{}
	activity := map[store.ID][]edge.RouteActivity{}
	for server, list := range units {
		measured[server] = map[string]system.UnitMetrics{}
		if len(list) > 0 {
			client, err := m.agentOf(ctx, svc, server)
			if err != nil {
				return nil, err
			}
			res, err := agent.GetMetrics.Call(ctx, client, agent.MetricsInput{Units: list}, agent.CallOptions{})
			if err != nil {
				return nil, err
			}
			for _, um := range res.Units {
				measured[server][um.Unit] = um
			}
		}
		if router, err := m.edgeOf(ctx, server); err == nil {
			if reader, ok := router.(edge.ActivityReader); ok {
				activity[server], _ = reader.Activity(ctx)
			}
		}
	}
	for i, site := range sites {
		u := &out[i]
		for _, name := range siteServiceUnits(site.Status.Units) {
			um, ok := measured[site.Server][name]
			if !ok {
				continue
			}
			u.MemoryBytes += um.MemoryBytes
			u.CPUTime += um.CPUUsage
			u.Tasks += um.Tasks
		}
		for _, name := range processUnits(site) {
			u.Units++
			switch um := measured[site.Server][name]; {
			case um.Tasks > 0:
				u.Running++
			case wakesOnRequest(site, name):
				u.Sleeping++
			}
		}
		for _, a := range activity[site.Server] {
			if a.Owner == site.ID {
				u.Requests += a.Requests
				if a.LastRequest.After(u.LastRequest) {
					u.LastRequest = a.LastRequest
				}
			}
		}
	}
	return out, nil
}

// uploadPattern names uploads.
var uploadPattern = lazyregexp.New(`^u[0-9a-f]{16}\.(zip|tar\.gz)$`)

type uploadInput struct {
	api.KeyedParams
	ID      store.ID `path:"id" doc:"The site's ID"`
	RawBody []byte   `contentType:"application/zip"`
}

// Upload is an archive uploaded for a site's deploy.
type Upload struct {
	Upload string `json:"upload" doc:"The upload's name, which a deploy names" example:"u0123456789abcdef.zip"`
	Size   int64  `json:"size" doc:"Its size, in bytes"`
}

type uploadOutput struct{ Body Upload }

// maxUpload bounds an upload.
const maxUpload = 1 << 30

// keyInput names a site whose key is made.
type keyInput struct {
	api.ChangeParams
	ID store.ID `path:"id" doc:"The site's ID"`
}

// secretInput sets an encrypted variable.
type secretInput struct {
	api.ChangeParams
	ID   store.ID `path:"id" doc:"The site's ID"`
	Name string   `path:"name" doc:"The variable's name"`
	Body struct {
		Value string `json:"value" maxLength:"65536" doc:"The variable's value, which is kept encrypted and never shown again"`
	}
}

type secretDeleteInput struct {
	api.ChangeParams
	ID   store.ID `path:"id" doc:"The site's ID"`
	Name string   `path:"name" doc:"The variable's name"`
}

type passwordInput struct {
	api.ChangeParams
	ID   store.ID `path:"id" doc:"The site's ID"`
	Body struct {
		Path     string `json:"path" maxLength:"256" doc:"The protected path"`
		Username string `json:"username" maxLength:"64" doc:"Who the password is for"`
		Password string `json:"password,omitempty" minLength:"8" maxLength:"256" doc:"Their password, which is kept hashed; leave it out to take the user away"`
	}
}

type stagingInput struct {
	api.ChangeParams
	ID   store.ID `path:"id" doc:"The production site's ID"`
	Body struct {
		Name string `json:"name,omitempty" maxLength:"32" doc:"The staging site's short name; the production site's with -staging when left out"`
		// Database copies production's database into one of the staging
		// site's own.
		Database bool `json:"database,omitempty" doc:"Copy the production site's database into one of the staging site's own"`
	}
}

// WebhookInfo is how a Git host reaches a site's webhook.
type WebhookInfo struct {
	URL string `json:"url" doc:"The address the Git host sends pushes to"`
	// Secret is shown once; the Git host signs pushes with it.
	Secret    string               `json:"secret,omitempty" doc:"The secret the Git host signs pushes with, shown this once"`
	ChangeSet *changeset.ChangeSet `json:"changeSet" doc:"The change that keeps the secret"`
}

type webhookSecretOutput struct {
	Status int
	Body   WebhookInfo
}

type webhookInput struct {
	Site         store.ID `path:"site" doc:"The site the webhook is for"`
	Signature    string   `header:"X-Hub-Signature-256" doc:"GitHub's signature of the body, which Gitea and Forgejo send too"`
	GiteaSign    string   `header:"X-Gitea-Signature" doc:"Gitea's and Forgejo's signature of the body"`
	ForgejoSign  string   `header:"X-Forgejo-Signature" doc:"Forgejo's signature of the body"`
	GitLabTok    string   `header:"X-Gitlab-Token" doc:"GitLab's secret token"`
	Event        string   `header:"X-GitHub-Event" doc:"GitHub's event name, which Gitea and Forgejo send too"`
	GiteaEvent   string   `header:"X-Gitea-Event" doc:"Gitea's and Forgejo's event name"`
	ForgejoEvent string   `header:"X-Forgejo-Event" doc:"Forgejo's event name"`
	GitLabEvt    string   `header:"X-Gitlab-Event" doc:"GitLab's event name"`
	// RawBody is the push as the host sent it, which its signature is of:
	// JSON, or a form whose payload field holds the JSON, as GitHub sends
	// it unless told otherwise. Its schema is the host's, so the API takes
	// the body as it is and parsePush reads it.
	RawBody []byte `contentType:"application/json"`
	form    bool
}

// Resolve notes how the body is encoded.
func (in *webhookInput) Resolve(ctx huma.Context) []error {
	mt, _, _ := mime.ParseMediaType(ctx.Header("Content-Type"))
	in.form = mt == "application/x-www-form-urlencoded"
	return nil
}

// WebhookResult says what a push did.
type WebhookResult struct {
	Result    string   `json:"result" enum:"deployed,previewed,removed,ignored" doc:"What the push did: deployed production, deployed a preview, removed a preview, or nothing"`
	ChangeSet store.ID `json:"changeSet,omitempty" doc:"The change it made"`
	Reason    string   `json:"reason,omitempty" doc:"Why it did nothing"`
}

type webhookOutput struct {
	Status int
	Body   WebhookResult
}

// RuntimeLines are the runtimes and their lines, for choosing one.
type RuntimeLines struct {
	Runtimes []RuntimeInfo `json:"runtimes" doc:"Every runtime and tool, with its lines"`
	Stacks   []StackInfo   `json:"stacks" doc:"Every stack, with the runtime it runs on"`
}

// StackInfo is a stack.
type StackInfo struct {
	Stack   Stack  `json:"stack" doc:"The stack"`
	Runtime string `json:"runtime,omitempty" doc:"The runtime it runs on"`
}

type runtimesOutput struct{ Body RuntimeLines }

// PresetList lists the framework presets.
type PresetList struct {
	Presets []Preset `json:"presets" doc:"Every framework preset"`
}

type presetsOutput struct{ Body PresetList }

type detectOutput struct{ Body Inspection }

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	if svc != nil && svc.Store != nil {
		m.setServices(svc)
	}
	base := api.Prefix + "/web"

	op := huma.Operation{OperationID: "getWebSiteDns", Method: http.MethodGet, Path: base + "/sites/{id}/dns", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Check a site's DNS",
		Description: "Lists the records a site's domains need, those this server's DNS keeps and those to make where a domain's DNS is hosted, with what the world's name servers answer for each now. It asks outside name servers, so it is for when someone looks."}
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "dns", Permission: permSiteRead, Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *siteInput) (*siteDNSOutput, error) {
		svc := m.svc()
		site, err := m.loadSite(ctx, svc, in.ID, permSiteRead)
		if err != nil {
			return nil, err
		}
		out, err := m.siteDNS(ctx, svc, site, true)
		return &siteDNSOutput{Body: out}, err
	})

	op = huma.Operation{OperationID: "getWebSiteLogs", Method: http.MethodGet, Path: base + "/sites/{id}/logs", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Read a site's logs",
		Description: "Returns the newest lines of one of a site's logs: its application's output, PHP's errors, the edge's access log, or a deploy's build log."}
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "logs", Permission: permSiteRead, Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *logsInput) (*logsOutput, error) {
		svc := m.svc()
		site, err := m.loadSite(ctx, svc, in.ID, permSiteRead)
		if err != nil {
			return nil, err
		}
		lines, err := m.readLogs(ctx, svc, site, *in)
		out := &logsOutput{}
		out.Body.Lines = lines
		return out, err
	})

	m.registerLogStream(a, base)
	m.registerUsageStream(a, base)
	m.registerAccountUsage(a, base)

	op = huma.Operation{OperationID: "getWebSiteUsage", Method: http.MethodGet, Path: base + "/sites/{id}/usage", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Measure a site",
		Description: "Returns what a site's processes use now, its files' space and its requests, next to its own limits and its account's."}
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "usage", Permission: permSiteRead, Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *siteInput) (*usageOutput, error) {
		svc := m.svc()
		site, err := m.loadSite(ctx, svc, in.ID, permSiteRead)
		if err != nil {
			return nil, err
		}
		u, err := m.siteUsage(ctx, svc, site)
		return &usageOutput{Body: u}, err
	})

	op = huma.Operation{OperationID: "detectWebSite", Method: http.MethodGet, Path: base + "/sites/{id}/detect", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Work out a site's framework",
		Description: "Looks at a site's live files for the files frameworks are known by, and says which framework and stack they need, with their entry points."}
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "detect", Permission: permSiteRead, Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *siteInput) (*detectOutput, error) {
		svc := m.svc()
		site, err := m.loadSite(ctx, svc, in.ID, permSiteRead)
		if err != nil {
			return nil, err
		}
		acct, err := accountSlug(ctx, svc.Store, site.Scope.ID)
		if err != nil {
			return nil, err
		}
		client, err := m.agentOf(ctx, svc, site.Server)
		if err != nil {
			return nil, err
		}
		res, err := Inspect.Call(ctx, client, InspectInput{Site: SiteDir{Account: acct, Name: site.Spec.Name}}, agent.CallOptions{Owner: site.ID})
		return &detectOutput{Body: res}, err
	})

	op = huma.Operation{OperationID: "uploadWebSiteArchive", Method: http.MethodPost, Path: base + "/sites/{id}/uploads", Tags: []string{tag}, Security: api.Protected,
		Summary:      "Upload a site's files",
		Description:  "Keeps a zip archive of a site's files on the server for a deploy, which names the upload the answer gives. With dryRun=true it only checks the archive.",
		MaxBodyBytes: maxUpload}
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "upload", Permission: permDeploy, Risk: store.RiskLow})
	huma.Register(a, op, func(ctx context.Context, in *uploadInput) (*uploadOutput, error) {
		svc := m.svc()
		site, err := m.loadSite(ctx, svc, in.ID, permDeploy)
		if err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "uploadWebSiteArchive", in.KeyedParams, func() (*uploadOutput, error) {
			return m.upload(ctx, svc, site, in.RawBody, in.DryRun)
		})
	})

	op = huma.Operation{OperationID: "makeWebSiteDeployKey", Method: http.MethodPost, Path: base + "/sites/{id}/deploy-key", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Make a site's deploy key",
		Description: "Makes a new SSH key the server reads the site's repository with, keeps its private half encrypted and puts its public half in the site's settings, to add to the repository as a read-only deploy key."}
	op.Responses = api.ChangeSetResponses(a, "The change that keeps the new key")
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "deploy-key", Permission: permSiteUpdate, Risk: store.RiskLow, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *keyInput) (*api.ChangeSetOutput, error) {
		svc := m.svc()
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			site, err := m.loadSite(ctx, svc, in.ID, permSiteUpdate)
			if err != nil {
				return changeset.Request{}, err
			}
			private, public, err := newDeployKey(site.Spec.Name)
			if err != nil {
				return changeset.Request{}, err
			}
			spec := site.Spec
			spec.Source.Git.PublicKey = public
			return changeset.Request{Title: "Make a deploy key for " + site.Spec.Name, Changes: []changeset.Change{{
				Op: changeset.OpUpdate, Kind: Site.Name(), ID: site.ID, Revision: site.Revision, Spec: mustJSON(spec),
				Secrets: map[string]string{"source.git.deployKey": private},
			}}}, nil
		})
	})

	op = huma.Operation{OperationID: "makeWebSiteWebhookSecret", Method: http.MethodPost, Path: base + "/sites/{id}/webhook-secret", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Make a site's webhook secret",
		Description: "Makes a new secret Git hosts sign pushes to the site's webhook with, and answers with the webhook's address and the secret, which is shown this once."}
	op.Responses = api.ChangeResponses(a, reflect.TypeFor[WebhookInfo](), "The webhook's address and the change that would keep a new secret, for a dry run", "The webhook's address, the new secret and the change that keeps it")
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "webhook-secret", Permission: permSiteUpdate, Risk: store.RiskLow, DryRun: true})
	huma.Register(a, op, func(ctx context.Context, in *keyInput) (*webhookSecretOutput, error) {
		svc := m.svc()
		site, err := m.loadSite(ctx, svc, in.ID, permSiteUpdate)
		if err != nil {
			return nil, err
		}
		if site.Spec.Source.Type != SourceGit {
			return nil, ErrNotGit.New("site", site.Spec.Name)
		}
		secret := ""
		if !in.DryRun {
			var b [24]byte
			if _, err := rand.Read(b[:]); err != nil {
				return nil, err
			}
			secret = hex.EncodeToString(b[:])
		}
		spec := site.Spec
		res, err := api.Submit(ctx, svc.Pipeline, in.ChangeParams, changeset.Request{Title: "Make a webhook secret for " + site.Spec.Name, Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Site.Name(), ID: site.ID, Revision: site.Revision, Spec: mustJSON(spec),
			Secrets: map[string]string{"source.git.webhookSecret": secret},
		}}})
		if err != nil {
			return nil, err
		}
		return &webhookSecretOutput{Status: res.Status, Body: WebhookInfo{URL: m.webhookURL(site.ID), Secret: secret, ChangeSet: res.Body}}, nil
	})

	op = huma.Operation{OperationID: "setWebSiteSecret", Method: http.MethodPut, Path: base + "/sites/{id}/secrets/{name}", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Set an encrypted variable",
		Description: "Sets one of a site's encrypted environment variables, keeping the others. The value is kept encrypted, reaches only the site's processes and is never shown again."}
	op.Responses = api.ChangeSetResponses(a, "The change that keeps the variable")
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "set-secret", Permission: permSiteUpdate, Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *secretInput) (*api.ChangeSetOutput, error) {
		svc := m.svc()
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			return m.secretChange(ctx, svc, in.ID, in.Name, &in.Body.Value)
		})
	})

	op = huma.Operation{OperationID: "deleteWebSiteSecret", Method: http.MethodDelete, Path: base + "/sites/{id}/secrets/{name}", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Remove an encrypted variable",
		Description: "Takes one of a site's encrypted environment variables away, keeping the others."}
	op.Responses = api.ChangeSetResponses(a, "The change that removes the variable")
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "delete-secret", Permission: permSiteUpdate, Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *secretDeleteInput) (*api.ChangeSetOutput, error) {
		svc := m.svc()
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			return m.secretChange(ctx, svc, in.ID, in.Name, nil)
		})
	})

	op = huma.Operation{OperationID: "setWebSitePassword", Method: http.MethodPut, Path: base + "/sites/{id}/passwords", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Set a protected path's password",
		Description: "Sets the password of someone who may open one of a site's protected paths, adding them to it, or takes them away when no password is given. Passwords are kept hashed with bcrypt."}
	op.Responses = api.ChangeSetResponses(a, "The change that keeps the password")
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "set-password", Permission: permSiteUpdate, Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *passwordInput) (*api.ChangeSetOutput, error) {
		svc := m.svc()
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			return m.passwordChange(ctx, svc, in)
		})
	})

	op = huma.Operation{OperationID: "createWebSiteStaging", Method: http.MethodPost, Path: base + "/sites/{id}/staging", Tags: []string{tag}, Security: api.Protected,
		Summary:     "Make a staging copy of a site",
		Description: "Makes a staging site with the production site's settings and a temporary address, fills it with production's live files and, when asked, a copy of its database in a database of its own, rewriting production's address for WordPress."}
	op.Responses = api.ChangeSetResponses(a, "The change that makes the staging site")
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "staging", Permission: permSiteCreate, Risk: store.RiskLow, DryRun: true, Reversible: true, Long: true})
	huma.Register(a, op, func(ctx context.Context, in *stagingInput) (*api.ChangeSetOutput, error) {
		svc := m.svc()
		return api.SubmitFunc(ctx, svc.Pipeline, in.ChangeParams, func() (changeset.Request, error) {
			return m.stagingRequest(ctx, svc, in)
		})
	})

	op = huma.Operation{OperationID: "listWebRuntimeLines", Method: http.MethodGet, Path: base + "/runtime-lines", Tags: []string{tag}, Security: api.Protected,
		Summary:     "List runtimes and their lines",
		Description: "Lists every runtime and tool sites use with their release lines, when each stops getting security fixes, and the stacks with the runtime each runs on."}
	api.Describe(&op, api.Info{Kind: Runtime.Name(), Operation: "lines", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*runtimesOutput, error) {
		out := &runtimesOutput{Body: RuntimeLines{Runtimes: Runtimes}}
		for _, s := range Stacks {
			out.Body.Stacks = append(out.Body.Stacks, StackInfo{Stack: s, Runtime: stackRuntime[s]})
		}
		return out, nil
	})

	op = huma.Operation{OperationID: "listWebPresets", Method: http.MethodGet, Path: base + "/presets", Tags: []string{tag}, Security: api.Protected,
		Summary:     "List framework presets",
		Description: "Lists the framework presets sites can start from, with the settings each gives: its stack, build, hooks, processes, scheduled jobs and PHP settings."}
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "presets", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*presetsOutput, error) {
		out := &presetsOutput{}
		out.Body.Presets = Presets
		return out, nil
	})

	// The push is the host's JSON, which the API doesn't validate against a
	// schema of its own; GitHub may also send it as a form.
	op = huma.Operation{OperationID: "receiveWebSiteWebhook", Method: http.MethodPost, Path: base + "/webhooks/{site}", Tags: []string{tag},
		Summary: "Receive a push from a Git host",
		Description: "Takes a push event from GitHub, GitLab, Gitea, Forgejo or another host that signs its webhooks the same way, as JSON or, as GitHub " +
			"can send it, as a form whose payload field holds the JSON. A push to the production branch deploys the site when it deploys automatically; " +
			"a push to another branch deploys its preview, and deleting a branch removes it. Other events, such as GitHub's ping, are answered and " +
			"ignored. It needs no sign-in: the signature made with the site's webhook secret is the credential.",
		MaxBodyBytes: 4 << 20, SkipValidateBody: true,
		RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{"application/x-www-form-urlencoded": {Schema: &huma.Schema{
			Type: "object", Properties: map[string]*huma.Schema{"payload": {Type: "string", Description: "The push event as JSON"}},
		}}}}}
	api.Describe(&op, api.Info{Kind: Site.Name(), Operation: "webhook", Risk: store.RiskMedium})
	huma.Register(a, op, func(ctx context.Context, in *webhookInput) (*webhookOutput, error) {
		return m.receiveWebhook(ctx, m.svc(), in)
	})
}

// upload keeps an uploaded archive in the site's directory.
func (m *Module) upload(ctx context.Context, svc *modules.Services, site *store.Object[SiteSpec, SiteStatus], body []byte, dryRun bool) (*uploadOutput, error) {
	if len(body) > maxUpload {
		return nil, ErrUploadTooLarge.New("limit", "1 GiB")
	}
	ext := ""
	switch {
	case bytes.HasPrefix(body, []byte("PK\x03\x04")):
		ext = ".zip"
	case bytes.HasPrefix(body, []byte{0x1f, 0x8b}):
		ext = ".tar.gz"
	default:
		return nil, ErrUploadBad.New("reason", "it is neither a zip nor a gzipped tar archive")
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	name := "u" + hex.EncodeToString(b[:]) + ext
	out := &uploadOutput{Body: Upload{Upload: name, Size: int64(len(body))}}
	if dryRun {
		return out, nil
	}
	acct, err := accountSlug(ctx, svc.Store, site.Scope.ID)
	if err != nil {
		return nil, err
	}
	client, err := m.agentOf(ctx, svc, site.Server)
	if err != nil {
		return nil, err
	}
	streamer, ok := client.(agent.Streamer)
	if !ok {
		return nil, i18n.ErrUnavailable.New("what", "Uploading to the server")
	}
	dir := path.Join(siteDirOf(acct, site.Spec.Name), ".racksail", "uploads")
	if _, err := agent.EnsureDir.Call(ctx, client, agent.EnsureDirInput{Path: dir, Mode: 0o700, Owner: system.Owner{User: acct, Group: acct}, Parents: true}, agent.CallOptions{Owner: site.ID}); err != nil {
		return nil, err
	}
	err = streamer.Upload(ctx, agent.UploadInput{Path: path.Join(dir, name), Mode: 0o600, Owner: system.Owner{User: acct, Group: acct}}, bytes.NewReader(body))
	return out, err
}

// newDeployKey makes an Ed25519 key in OpenSSH's format.
func newDeployKey(comment string) (private, public string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, "racksail "+comment)
	if err != nil {
		return "", "", err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(block)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " racksail " + comment, nil
}

// webhookURL is a site's webhook address, at the panel's hostname when it
// has one.
func (m *Module) webhookURL(id store.ID) string {
	host := ""
	if svc := m.svc(); svc != nil {
		host = svc.Config.Panel.Hostname
	}
	if host == "" {
		fqdn, _ := m.serverName()
		host = fqdn
	}
	if host == "" {
		host = "localhost"
	}
	return "https://" + host + api.Prefix + "/web/webhooks/" + string(id)
}

// secretChange sets or removes one encrypted variable of a site, keeping
// the others, which are read here and never leave the server.
func (m *Module) secretChange(ctx context.Context, svc *modules.Services, id store.ID, name string, value *string) (changeset.Request, error) {
	site, err := m.loadSite(ctx, svc, id, permSiteUpdate)
	if err != nil {
		return changeset.Request{}, err
	}
	if !envKeyPattern.MatchString(name) {
		return changeset.Request{}, ErrSecretName.New("name", name)
	}
	values := map[string]string{}
	if ref := site.Spec.Secrets; ref != "" {
		data, err := svc.Secrets.Get(ctx, secrets.Ref(ref))
		if err != nil {
			return changeset.Request{}, err
		}
		if err := json.Unmarshal(data, &values); err != nil {
			return changeset.Request{}, err
		}
	}
	spec := site.Spec
	title := "Set " + name + " of " + site.Spec.Name
	if value == nil {
		if _, ok := values[name]; !ok {
			return changeset.Request{}, ErrSecretMissing.New("site", site.Spec.Name, "name", name)
		}
		delete(values, name)
		spec.SecretNames = slices.DeleteFunc(slices.Clone(spec.SecretNames), func(n string) bool { return n == name })
		title = "Remove " + name + " of " + site.Spec.Name
	} else {
		values[name] = *value
		if !slices.Contains(spec.SecretNames, name) {
			spec.SecretNames = append(slices.Clone(spec.SecretNames), name)
			slices.Sort(spec.SecretNames)
		}
	}
	data, _ := json.Marshal(values)
	change := changeset.Change{Op: changeset.OpUpdate, Kind: Site.Name(), ID: site.ID, Revision: site.Revision, Spec: mustJSON(spec), Secrets: map[string]string{"secrets": string(data)}}
	if len(values) == 0 {
		change.Secrets = map[string]string{"secrets": ""}
	}
	return changeset.Request{Title: title, Changes: []changeset.Change{change}}, nil
}

// passwordChange sets or removes a protected path's user.
func (m *Module) passwordChange(ctx context.Context, svc *modules.Services, in *passwordInput) (changeset.Request, error) {
	site, err := m.loadSite(ctx, svc, in.ID, permSiteUpdate)
	if err != nil {
		return changeset.Request{}, err
	}
	creds := credentials{}
	if ref := site.Spec.Rules.Credentials; ref != "" {
		data, err := svc.Secrets.Get(ctx, secrets.Ref(ref))
		if err != nil {
			return changeset.Request{}, err
		}
		if creds, err = parseCredentials(data); err != nil {
			return changeset.Request{}, err
		}
	}
	spec := site.Spec
	spec.Rules.Protected = slices.Clone(spec.Rules.Protected)
	i := slices.IndexFunc(spec.Rules.Protected, func(p ProtectedPath) bool { return p.Path == in.Body.Path })
	user := in.Body.Username
	if in.Body.Password == "" {
		if i < 0 || !slices.Contains(spec.Rules.Protected[i].Users, user) {
			return changeset.Request{}, ErrUserMissing.New("path", in.Body.Path, "user", user)
		}
		spec.Rules.Protected[i].Users = slices.DeleteFunc(slices.Clone(spec.Rules.Protected[i].Users), func(u string) bool { return u == user })
		delete(creds[in.Body.Path], user)
	} else {
		hash, err := bcrypt.GenerateFromPassword([]byte(in.Body.Password), bcrypt.DefaultCost)
		if err != nil {
			return changeset.Request{}, err
		}
		if i < 0 {
			spec.Rules.Protected = append(spec.Rules.Protected, ProtectedPath{Path: in.Body.Path})
			i = len(spec.Rules.Protected) - 1
		}
		if !slices.Contains(spec.Rules.Protected[i].Users, user) {
			spec.Rules.Protected[i].Users = append(slices.Clone(spec.Rules.Protected[i].Users), user)
		}
		if creds[in.Body.Path] == nil {
			creds[in.Body.Path] = map[string]string{}
		}
		creds[in.Body.Path][user] = string(hash)
	}
	data, _ := json.Marshal(creds)
	return changeset.Request{Title: "Set who may open " + in.Body.Path + " of " + site.Spec.Name, Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: Site.Name(), ID: site.ID, Revision: site.Revision, Spec: mustJSON(spec),
		Secrets: map[string]string{"rules.credentials": string(data)},
	}}}, nil
}

// stagingRequest makes a staging copy of a site: a site with its settings
// and its own temporary address, a database of its own when asked, filled
// from production by its first reconcile.
func (m *Module) stagingRequest(ctx context.Context, svc *modules.Services, in *stagingInput) (changeset.Request, error) {
	prod, err := m.loadSite(ctx, svc, in.ID, permSiteRead)
	if err != nil {
		return changeset.Request{}, err
	}
	if prod.Spec.Staging != nil {
		return changeset.Request{}, fmt.Errorf("%s is itself a staging site", prod.Spec.Name)
	}
	existing, _, err := Site.List(ctx, svc.Store, store.Query{Kind: Site.Name(), Scope: &prod.Scope, Index: map[string]string{"stagingOf": string(prod.ID)}, Limit: 1})
	if err != nil {
		return changeset.Request{}, err
	}
	// Only a copy in production's own account is its staging copy; what
	// another account's site claims says nothing about it.
	for _, s := range existing {
		if !s.Deleted() {
			return changeset.Request{}, ErrStagingExists.New("site", prod.Spec.Name, "staging", s.Spec.Name)
		}
	}
	name := in.Body.Name
	if name == "" {
		name = prod.Spec.Name
		if len(name) > 24 {
			name = strings.TrimRight(name[:24], "-")
		}
		name += "-staging"
	}
	spec := prod.Spec
	spec.Name = name
	spec.Domains, spec.Port, spec.Database, spec.Suspended = nil, 0, "", nil
	spec.Staging = &StagingLink{Of: prod.ID}
	spec.Previews = PreviewSettings{}
	spec.Secrets, spec.SecretNames = "", nil
	spec.Rules.Credentials, spec.Rules.Protected = "", nil
	spec.Source.Git.DeployKey, spec.Source.Git.WebhookSecret, spec.Source.Git.AutoDeploy = "", "", false
	spec.AlwaysOn = false
	if spec.Source.Type != SourceDirect {
		spec.Release = "r1"
	}
	// Staging keeps search engines out.
	spec.Rules.Robots = &RobotsRule{Mode: "block-all"}
	id := store.NewID("site")
	var changes []changeset.Change
	if in.Body.Database && prod.Spec.Database != "" {
		dbs, err := capabilities.Databases.Get(m.caps())
		if err != nil {
			return changeset.Request{}, err
		}
		conn, err := dbs.Connection(ctx, svc.Store, prod.Spec.Database)
		if err != nil {
			return changeset.Request{}, err
		}
		plan, err := dbs.Provision(ctx, svc.Store, capabilities.DatabaseRequest{
			Owner: capabilities.Owner{ID: id, Kind: Site.Name(), Scope: prod.Scope}, Name: "staging", Family: conn.Family, Engine: conn.Engine, Version: conn.Version,
		})
		if err != nil {
			return changeset.Request{}, err
		}
		changes = append(changes, plan.Changes...)
		spec.Database = plan.Database
	}
	// The production site's encrypted variables come along.
	secretValues := map[string]string{}
	if ref := prod.Spec.Secrets; ref != "" {
		data, err := svc.Secrets.Get(ctx, secrets.Ref(ref))
		if err != nil {
			return changeset.Request{}, err
		}
		secretValues["secrets"] = string(data)
		spec.SecretNames = prod.Spec.SecretNames
	}
	if ref := prod.Spec.Source.Git.DeployKey; ref != "" {
		data, err := svc.Secrets.Get(ctx, secrets.Ref(ref))
		if err != nil {
			return changeset.Request{}, err
		}
		secretValues["source.git.deployKey"] = string(data)
	}
	site := changeset.Change{Op: changeset.OpCreate, Kind: Site.Name(), ID: id, Scope: prod.Scope, Spec: mustJSON(spec)}
	if len(secretValues) > 0 {
		site.Secrets = secretValues
	}
	return changeset.Request{Title: "Make a staging copy of " + prod.Spec.Name, Changes: append(changes, site)}, nil
}

// push is what a Git host says about a push.
type push struct {
	Ref     string
	After   string
	Deleted bool
	Message string
}

// parsePush reads the push events of GitHub, GitLab, Gitea and Forgejo,
// which share these fields.
func parsePush(body []byte) (push, error) {
	var p struct {
		Ref        string `json:"ref"`
		After      string `json:"after"`
		Deleted    bool   `json:"deleted"`
		HeadCommit struct {
			Message string `json:"message"`
		} `json:"head_commit"`
		Commits []struct {
			Message string `json:"message"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return push{}, err
	}
	out := push{Ref: p.Ref, After: p.After, Deleted: p.Deleted || strings.Trim(p.After, "0") == "" && p.After != "", Message: p.HeadCommit.Message}
	if out.Message == "" && len(p.Commits) > 0 {
		out.Message = p.Commits[len(p.Commits)-1].Message
	}
	if i := strings.IndexByte(out.Message, '\n'); i >= 0 {
		out.Message = out.Message[:i]
	}
	if len(out.Message) > 400 {
		out.Message = out.Message[:400]
	}
	return out, nil
}

// pushBody is the push's JSON: the body, or the payload field of a form.
func pushBody(in *webhookInput) ([]byte, error) {
	if !in.form {
		return in.RawBody, nil
	}
	form, err := url.ParseQuery(string(in.RawBody))
	if err != nil {
		return nil, err
	}
	if !form.Has("payload") {
		return nil, errors.New("the form has no payload")
	}
	return []byte(form.Get("payload")), nil
}

// isPush reports whether a delivery is a push. Gitea and Forgejo name the
// event in GitHub's header as well as their own, so every header there
// has to say push; a delivery that names no event is taken for one.
func isPush(events ...string) bool {
	for _, e := range events {
		switch strings.ToLower(strings.TrimSpace(e)) {
		case "", "push", "push hook":
		default:
			return false
		}
	}
	return true
}

// verifySignature checks a push against the site's webhook secret: an
// HMAC-SHA256 of the body, or GitLab's token.
func verifySignature(secret []byte, in *webhookInput) bool {
	mac := hmac.New(sha256.New, secret)
	mac.Write(in.RawBody)
	want := mac.Sum(nil)
	for _, sig := range []string{strings.TrimPrefix(in.Signature, "sha256="), in.GiteaSign, in.ForgejoSign} {
		if got, err := hex.DecodeString(sig); err == nil && len(got) == len(want) && hmac.Equal(got, want) {
			return true
		}
	}
	return in.GitLabTok != "" && subtle.ConstantTimeCompare([]byte(in.GitLabTok), secret) == 1
}

// receiveWebhook deploys production or a preview for a push.
func (m *Module) receiveWebhook(ctx context.Context, svc *modules.Services, in *webhookInput) (*webhookOutput, error) {
	site, err := Site.Get(ctx, svc.Store, in.Site)
	if err != nil || site.Spec.Source.Type != SourceGit || site.Spec.Source.Git.WebhookSecret == "" {
		return nil, ErrNoWebhook.New()
	}
	secret, err := svc.Secrets.Get(ctx, secrets.Ref(site.Spec.Source.Git.WebhookSecret))
	if err != nil || !verifySignature(secret, in) {
		return nil, ErrBadWebhook.New()
	}
	if !isPush(in.Event, in.GiteaEvent, in.ForgejoEvent, in.GitLabEvt) {
		return &webhookOutput{Status: http.StatusOK, Body: WebhookResult{Result: "ignored", Reason: "only pushes deploy"}}, nil
	}
	body, err := pushBody(in)
	if err != nil {
		return nil, ErrBadPush.New()
	}
	p, err := parsePush(body)
	if err != nil {
		return nil, ErrBadPush.New()
	}
	branch, ok := strings.CutPrefix(p.Ref, "refs/heads/")
	if !ok || !branchPattern.MatchString(branch) {
		return &webhookOutput{Status: http.StatusOK, Body: WebhookResult{Result: "ignored", Reason: "only pushes to branches deploy"}}, nil
	}
	actor := &auth.Actor{
		Type: auth.ActorSystem, Name: "webhook of " + site.Spec.Name, Source: auth.SourceAPI, IP: auth.ClientFrom(ctx).IP,
		Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: site.Scope, Permissions: []auth.Permission{
			permDeploy, "web.preview.create", "web.preview.update", "web.preview.delete", "web.preview.read", permSiteRead,
		}}},
	}
	var req changeset.Request
	result := ""
	switch {
	case branch == site.Spec.Source.Git.Branch:
		if !site.Spec.Source.Git.AutoDeploy || p.Deleted {
			return &webhookOutput{Status: http.StatusOK, Body: WebhookResult{Result: "ignored", Reason: "the site doesn't deploy on pushes"}}, nil
		}
		ref := branch
		if commitPattern.MatchString(p.After) {
			ref = p.After
		}
		req = changeset.Request{Title: "Deploy " + site.Spec.Name + " from a push", Changes: []changeset.Change{{
			Op: changeset.OpAction, Kind: Site.Name(), ID: site.ID, Action: actionDeploy, Input: mustJSON(DeployInput{Ref: ref, Message: p.Message}),
		}}}
		result = "deployed"
	case !site.Spec.Previews.Enabled || !previewBranch(site.Spec, branch):
		return &webhookOutput{Status: http.StatusOK, Body: WebhookResult{Result: "ignored", Reason: "the branch has no preview"}}, nil
	default:
		existing, _, err := Preview.List(ctx, svc.Store, store.Query{Kind: Preview.Name(), Index: map[string]string{"site": string(site.ID), "branch": branch}, Limit: 1})
		if err != nil {
			return nil, err
		}
		var prev *store.Object[PreviewSpec, PreviewStatus]
		for _, e := range existing {
			if !e.Deleted() {
				prev = e
			}
		}
		commit := ""
		if commitPattern.MatchString(p.After) {
			commit = p.After
		}
		switch {
		case p.Deleted && prev == nil:
			return &webhookOutput{Status: http.StatusOK, Body: WebhookResult{Result: "ignored", Reason: "the branch had no preview"}}, nil
		case p.Deleted:
			req = changeset.Request{Title: "Remove the preview of " + branch, Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: Preview.Name(), ID: prev.ID}}}
			result = "removed"
		case prev == nil:
			req = changeset.Request{Title: "Deploy a preview of " + branch, Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: Preview.Name(), Scope: site.Scope, Spec: mustJSON(PreviewSpec{Site: site.ID, Branch: branch, Commit: commit}),
			}}}
			result = "previewed"
		default:
			spec := prev.Spec
			spec.Commit = commit
			req = changeset.Request{Title: "Deploy the preview of " + branch, Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Preview.Name(), ID: prev.ID, Spec: mustJSON(spec)}}}
			result = "previewed"
		}
	}
	req.Actor = actor
	cs, err := svc.Pipeline.Submit(ctx, req)
	if err != nil {
		return nil, err
	}
	return &webhookOutput{Status: http.StatusAccepted, Body: WebhookResult{Result: result, ChangeSet: cs.ID}}, nil
}

// previewBranch reports whether a branch gets a preview.
func previewBranch(spec SiteSpec, branch string) bool {
	if len(spec.Previews.Branches) == 0 {
		return branch != spec.Source.Git.Branch
	}
	for _, pattern := range spec.Previews.Branches {
		if ok, _ := path.Match(pattern, branch); ok {
			return true
		}
	}
	return false
}

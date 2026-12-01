package cluster

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Candidate is a server as placement sees it.
type Candidate struct {
	ID   store.ID `json:"server,omitempty" doc:"The server; empty for the panel's own"`
	Name string   `json:"name" doc:"The server's name"`
	// Panel is the panel's own server.
	Panel                bool              `json:"panel,omitempty" doc:"Whether this is the server the panel runs on"`
	Roles                []string          `json:"roles,omitempty" enum:"web,database,dns,storage,vms" doc:"The server's roles"`
	Labels               map[string]string `json:"labels,omitempty" doc:"The server's labels"`
	Drain                bool              `json:"drain,omitempty" doc:"Whether the server is drained"`
	Online               bool              `json:"online" doc:"Whether the server's agent answers"`
	Skew                 string            `json:"skew,omitempty" doc:"How the server's release stands to the panel's"`
	MaxAccounts          int               `json:"maxAccounts,omitempty" doc:"The server's own cap on accounts"`
	Accounts             int               `json:"accounts" doc:"Accounts placed on the server"`
	MemoryBytes          int64             `json:"memoryBytes,omitempty" doc:"The server's memory, in bytes"`
	MemoryAvailableBytes int64             `json:"memoryAvailableBytes,omitempty" doc:"Memory it can still give out, in bytes"`
	DiskBytes            int64             `json:"diskBytes,omitempty" doc:"The size of its data filesystem, in bytes"`
	DiskFreeBytes        int64             `json:"diskFreeBytes,omitempty" doc:"Free space there, in bytes"`
}

// Ranked is a candidate with what placement makes of it.
type Ranked struct {
	Candidate
	// Eligible servers can take a new account; Score orders them, highest
	// first.
	Eligible bool    `json:"eligible" doc:"Whether the server can take a new account now"`
	Score    float64 `json:"score" doc:"How well the server fits, from 0 to 1; the highest takes the next account"`
	// Refusal says why the server can't take it, as a code the screens
	// word in the reader's language; Reason is the same in English, for
	// errors and logs.
	Refusal *Refusal `json:"refusal,omitempty" doc:"Why the server can't take a new account, as a code with what fills it in"`
	Reason  string   `json:"-"`
}

// Refusal codes: why a server can't take a new resource.
const (
	RefusePanel    = "panel"
	RefuseDrained  = "drained"
	RefuseOffline  = "offline"
	RefuseSkew     = "skew"
	RefuseRole     = "role"
	RefuseLabel    = "label"
	RefuseAccounts = "accounts"
	RefuseMemory   = "memory"
	RefuseDisk     = "disk"
)

// Refusal is why a server can't take a new resource.
type Refusal struct {
	Code string `json:"code" enum:"panel,drained,offline,skew,role,label,accounts,memory,disk" doc:"panel: the settings keep accounts off the panel's own server; drained; offline: its agent doesn't answer; skew: its release doesn't work with the panel's; role: it lacks the role; label: it lacks a label; accounts: it has as many accounts as it may; memory or disk: less than the reserve is free"`
	// Role, Label, Count and Percent fill in the code's message.
	Role    string `json:"role,omitempty" enum:"web,database,dns,storage,vms" doc:"The role it lacks"`
	Label   string `json:"label,omitempty" doc:"The label it lacks, as name=value"`
	Count   int    `json:"count,omitempty" doc:"How many accounts it has"`
	Percent int    `json:"percent,omitempty" doc:"The share of memory or disk kept free, in percent"`
}

// String words a refusal in English, for errors and logs.
func (r Refusal) String() string {
	switch r.Code {
	case RefusePanel:
		return "the placement settings keep accounts off the panel's own server"
	case RefuseDrained:
		return "it is drained"
	case RefuseOffline:
		return "its agent doesn't answer"
	case RefuseSkew:
		return "its Racksail release doesn't work with the panel's; upgrade it"
	case RefuseRole:
		return "it doesn't have the " + r.Role + " role"
	case RefuseLabel:
		return "it doesn't have the label " + r.Label
	case RefuseAccounts:
		return fmt.Sprintf("it has %d accounts, as many as it may", r.Count)
	case RefuseMemory:
		return fmt.Sprintf("less than %d%% of its memory is free", r.Percent)
	case RefuseDisk:
		return fmt.Sprintf("less than %d%% of its disk is free", r.Percent)
	}
	return r.Code
}

// What runs on the panel's own server alone, which what is placed on
// another server of the cluster goes without while the module behind it
// is on.
const (
	// PanelOnlyScanning is Security scanning's ClamAV, so an account's
	// files there are scanned with the web-shell rules alone.
	PanelOnlyScanning = "scanning"
	// PanelOnlyAdminer is the databases module's Adminer, which doesn't
	// open the databases of a database server there.
	PanelOnlyAdminer = "adminer"
	// PanelOnlyBuilder is the builder's runtimes, so an account's sites
	// there run on stock runtimes.
	PanelOnlyBuilder = "builder"
	// PanelOnlyMail is the mail module's local mail command, so an
	// account's sites there send their mail over SMTP.
	PanelOnlyMail = "mail"
)

// goesWithout lists what a resource that needs role goes without on another
// server than the panel's own, of what the modules that are on run on the
// panel's own server alone: an account all of it, its own database servers
// among it, and a database server Adminer.
func goesWithout(role string, on func(module string) bool) []string {
	var out []string
	for _, p := range [...]struct{ module, what string }{
		{"security", PanelOnlyScanning},
		{"databases", PanelOnlyAdminer},
		{"builder", PanelOnlyBuilder},
		{"mail", PanelOnlyMail},
	} {
		if (role == RoleWeb || (role == RoleDatabase && p.what == PanelOnlyAdminer)) && on(p.module) {
			out = append(out, p.what)
		}
	}
	return out
}

// free is the share of a total still free, or -1 when it isn't known.
func free(avail, total int64) float64 {
	if total <= 0 {
		return -1
	}
	return float64(avail) / float64(total)
}

// Rank orders servers for a new resource that needs a role: the eligible
// first, best first, then the rest with why they can't take it. A server
// whose capacity isn't known yet counts as empty, so a server that just
// joined takes accounts before its first reading, as long as it answers.
func Rank(p PlacementSpec, role string, cands []Candidate) []Ranked {
	p = p.policy()
	out := make([]Ranked, 0, len(cands))
	for _, c := range cands {
		r := Ranked{Candidate: c}
		r.Refusal = refusal(p, role, c)
		if r.Refusal != nil {
			r.Reason = r.Refusal.String()
		} else {
			r.Eligible = true
			mem, disk := free(c.MemoryAvailableBytes, c.MemoryBytes), free(c.DiskFreeBytes, c.DiskBytes)
			if mem < 0 {
				mem = 1
			}
			if disk < 0 {
				disk = 1
			}
			room := min(mem, disk)
			if p.Strategy == StrategyPacked {
				// The fullest server that still has room comes first.
				r.Score = 1 - room
			} else {
				r.Score = room
			}
		}
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b Ranked) int {
		if a.Eligible != b.Eligible {
			if a.Eligible {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}
		// Fewer accounts first, then by name, so ties end the same way
		// every time.
		if c := cmp.Compare(a.Accounts, b.Accounts); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}

// refusal says why a candidate can't take a new resource needing role, or
// returns nil when it can. The panel's own server has every role.
func refusal(p PlacementSpec, role string, c Candidate) *Refusal {
	switch {
	case c.Panel && !p.IncludePanel:
		return &Refusal{Code: RefusePanel}
	case c.Drain:
		return &Refusal{Code: RefuseDrained}
	case !c.Online:
		return &Refusal{Code: RefuseOffline}
	case !Placeable(c.Skew):
		return &Refusal{Code: RefuseSkew}
	case role != "" && !c.Panel && !slices.Contains(c.Roles, role):
		return &Refusal{Code: RefuseRole, Role: role}
	}
	for _, k := range sortedKeys(p.Labels) {
		if c.Labels[k] != p.Labels[k] {
			return &Refusal{Code: RefuseLabel, Label: k + "=" + p.Labels[k]}
		}
	}
	limit := p.MaxAccounts
	if c.MaxAccounts > 0 {
		limit = c.MaxAccounts
	}
	if limit > 0 && c.Accounts >= limit {
		return &Refusal{Code: RefuseAccounts, Count: c.Accounts}
	}
	if m := free(c.MemoryAvailableBytes, c.MemoryBytes); m >= 0 && m*100 < float64(*p.MemoryReserve) {
		return &Refusal{Code: RefuseMemory, Percent: *p.MemoryReserve}
	}
	if d := free(c.DiskFreeBytes, c.DiskBytes); d >= 0 && d*100 < float64(*p.DiskReserve) {
		return &Refusal{Code: RefuseDisk, Percent: *p.DiskReserve}
	}
	return nil
}

// placementPolicy reads the placement settings, or the defaults when none
// were saved.
func placementPolicy(ctx context.Context, rd store.Reader) (PlacementSpec, error) {
	list, _, err := Placement.List(ctx, rd, store.Query{Limit: 1})
	if err != nil {
		return PlacementSpec{}, err
	}
	if len(list) == 0 {
		return PlacementSpec{}.policy(), nil
	}
	return list[0].Spec.policy(), nil
}

// candidates lists the cluster's servers, the panel's own first, as
// placement sees them.
func (m *Module) candidates(ctx context.Context, rd store.Reader) ([]Candidate, error) {
	servers, err := listServers(ctx, rd)
	if err != nil {
		return nil, err
	}
	counts, err := accountCounts(ctx, rd)
	if err != nil {
		return nil, err
	}
	own := m.panelCandidate(ctx)
	own.Accounts = counts[""]
	out := []Candidate{own}
	for _, s := range servers {
		if s.Deleted() {
			continue
		}
		out = append(out, Candidate{
			ID: s.ID, Name: s.Spec.Name, Roles: s.Spec.Roles, Labels: s.Spec.Labels, Drain: s.Spec.Drain,
			Online: s.Status.Online && s.Status.JoinedAt != nil, Skew: s.Status.Skew, MaxAccounts: s.Spec.MaxAccounts,
			Accounts: counts[s.ID], MemoryBytes: s.Status.MemoryBytes, MemoryAvailableBytes: s.Status.MemoryAvailableBytes,
			DiskBytes: s.Status.DiskBytes, DiskFreeBytes: s.Status.DiskFreeBytes,
		})
	}
	return out, nil
}

// accountCounts counts the accounts placed on each server, the panel's own
// under "".
func accountCounts(ctx context.Context, rd store.Reader) (map[store.ID]int, error) {
	out := map[store.ID]int{}
	cursor := ""
	for {
		page, err := rd.List(ctx, store.Query{Kind: "core.account", Cursor: cursor, Limit: store.MaxLimit})
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if !r.Deleted() {
				out[r.Server]++
			}
		}
		if page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
}

// kindRoles are the kinds placement puts on servers by role: a server needs
// the role to run one, whether placement chose it or a person did.
var kindRoles = map[string]string{
	"core.account":     RoleWeb,
	"databases.server": RoleDatabase,
	"vms.machine":      RoleVMs,
	"dns.secondary":    RoleDNS,
	"storage.pool":     RoleStorage,
}

// roleOf is the role a server needs to run a resource of a kind; "" when
// any server may.
func roleOf(kind string) string { return kindRoles[kind] }

// databaseServerKind is the databases module's servers, shared ones on a
// server with the databases role, and those of an account's own, its
// dedicated servers and its sites' caches, beside the account's files.
const databaseServerKind = "databases.server"

// roleFor is the role a server needs to run a resource: its kind's, but
// none for a database server of an account's own, which runs as the
// account, beside its files, on whatever server the account is on.
func roleFor(kind string, scope store.Scope) string {
	if kind == databaseServerKind && scope.Level == store.ScopeAccount {
		return ""
	}
	return roleOf(kind)
}

// cacheEngines are the engines of the databases module's caches, which
// hold nothing that can't be made again, so they move with their account.
var cacheEngines = []string{"valkey", "memcached"}

// accountDatabaseServer reports whether a resource is a database server of
// an account's own, and whether it is a cache.
func accountDatabaseServer(r *store.Resource) (own, cache bool) {
	if r.Kind != databaseServerKind || r.Scope.Level != store.ScopeAccount {
		return false, false
	}
	var spec struct {
		Engine string `json:"engine"`
	}
	_ = json.Unmarshal(r.Spec, &spec)
	return true, slices.Contains(cacheEngines, spec.Engine)
}

// followsAccount reports whether a kind's resources run beside their
// account's files, on the server the account is placed on: its sites and
// apps, their previews, caches and analytics, what it installed from the
// marketplace, whose upgrades snapshot those files, its SFTP users and
// shell access, which reach its files there, and its hosting, whose
// limits, throttle and suspension apply where it runs. Databases follow
// their database server instead, and what the panel serves for every
// account, such as zones and mail, stays there, as do its archives and
// restores, which backups make and run on the panel's own server.
func followsAccount(kind string) bool {
	for _, prefix := range []string{"web.", "apps.", "containers.", "shop.", "notes.", "performance.", "files."} {
		if strings.HasPrefix(kind, prefix) {
			return true
		}
	}
	return kind == "monitoring.site_analytics" || kind == hostingCustomerKind || kind == installationKind
}

// installationKind is an account's installations from the marketplace.
const installationKind = "core.installation"

// hostingCustomerKind is the hosting module's customers: an account's
// plan and state, which limit and freeze its slice and put the suspension
// page in front of its sites, on the server it runs on.
const hostingCustomerKind = "hosting.customer"

// publicationKind is the edge's publications of web interfaces, such as an
// app's, which the edge of the server their owner runs on serves, since
// only that edge reaches the owner's port.
const publicationKind = "core.publication"

// publishedOn is the server a publication's owner runs on: "" for the
// panel's own, or when the owner can't be read.
func publishedOn(ctx context.Context, rd store.Reader, r *store.Resource) store.ID {
	owner := r.Labels[capabilities.OwnerLabel]
	if owner == "" {
		var spec struct {
			Owner string `json:"owner"`
		}
		if json.Unmarshal(r.Spec, &spec) != nil {
			return ""
		}
		owner = spec.Owner
	}
	if owner == "" {
		return ""
	}
	res, err := rd.Get(ctx, store.ID(owner))
	if err != nil {
		return ""
	}
	return res.Server
}

// checkPlacement refuses placing a new resource on a server of the cluster
// that can't run it: one that isn't in the cluster or doesn't answer, one
// without the role its kind needs, and for an account, one the placement
// rules keep it off.
func (m *Module) checkPlacement(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op != changeset.OpCreate || ch.Server == "" {
		return nil
	}
	rd := readerOf(ctx, m.services())
	if rd == nil {
		return nil
	}
	srv, err := Server.Get(ctx, rd, ch.Server)
	if err != nil || srv.Deleted() {
		return ErrNoServer.New("server", string(ch.Server))
	}
	cands, err := m.candidates(ctx, rd)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(cands, func(c Candidate) bool { return c.ID == ch.Server })
	if i < 0 {
		return ErrNoServer.New("server", srv.Spec.Name)
	}
	role := roleFor(ch.Kind, ch.Scope)
	if ch.Kind != "core.account" {
		// What hooks add for a server, such as its secondary, may go on it
		// before its agent first connects.
		byRequest := ch.Source.Type == changeset.RequestSource.Type
		switch {
		case !cands[i].Online && byRequest:
			return ErrNotPlaceable.New("server", srv.Spec.Name, "reason", Refusal{Code: RefuseOffline}.String())
		case !Placeable(cands[i].Skew) && byRequest:
			return ErrNotPlaceable.New("server", srv.Spec.Name, "reason", Refusal{Code: RefuseSkew}.String())
		case role != "" && !slices.Contains(cands[i].Roles, role):
			return ErrNotPlaceable.New("server", srv.Spec.Name, "reason", Refusal{Code: RefuseRole, Role: role}.String())
		}
		return nil
	}
	p, err := placementPolicy(ctx, rd)
	if err != nil {
		return err
	}
	if r := refusal(p, RoleWeb, cands[i]); r != nil {
		return ErrNotPlaceable.New("server", srv.Spec.Name, "reason", r.String())
	}
	return nil
}

// place chooses the server a new resource goes on when its change names
// none: an account by the placement settings among the servers with the
// web role, a database server or a virtual machine on a server with its
// role, what runs beside an account's files on the account's server, an
// account's own database servers and caches among them, a database or its
// user on its database server's, a publication on its owner's, whose edge
// serves it, and a cache on its owner's, which alone reaches it.
// Everything else, and everything while no other server has the role,
// stays on the panel's own server, as does an account labelled to, such
// as one a migration brings, and a virtual machine with ISO images or
// network cards, which need what is there alone.
func (m *Module) place(ctx context.Context, rd store.Reader, r *store.Resource) (store.ID, error) {
	servers, err := listServers(ctx, rd)
	if err != nil {
		return "", err
	}
	joined := 0
	for _, s := range servers {
		if !s.Deleted() && s.Status.JoinedAt != nil {
			joined++
		}
	}
	if joined == 0 {
		return "", nil
	}
	switch {
	case r.Kind == "core.account" && r.Labels[capabilities.PlaceOnPanelLabel] == "true":
		// What brought it put its data on the panel's own server.
		return "", nil
	case r.Kind == "databases.database" || r.Kind == "databases.user":
		var spec struct {
			Server store.ID `json:"server"`
		}
		if json.Unmarshal(r.Spec, &spec) != nil || spec.Server == "" {
			return "", nil
		}
		host, err := rd.Get(ctx, spec.Server)
		if err != nil {
			return "", nil
		}
		return host.Server, nil
	case r.Kind == publicationKind:
		return publishedOn(ctx, rd, r), nil
	case r.Kind == databaseServerKind && r.Scope.Level == store.ScopeServer && r.Labels[capabilities.OwnerLabel] != "":
		// A cache made for something of the server's own, such as an app,
		// is reached beside it alone.
		return publishedOn(ctx, rd, r), nil
	case r.Kind == machineKind:
		if _, reason := panelOnly(r.Spec); reason != "" {
			// What its CD drives or network cards need is there alone.
			return "", nil
		}
	case r.Scope.Level == store.ScopeAccount && (followsAccount(r.Kind) || r.Kind == databaseServerKind):
		account, err := rd.Get(ctx, r.Scope.ID)
		if err != nil {
			return "", nil
		}
		return account.Server, nil
	}
	role := roleOf(r.Kind)
	if role == "" || r.Kind == "dns.secondary" || r.Kind == "storage.pool" {
		// Secondaries and pools belong to the server whose disks or name
		// server they are, which whoever makes them names.
		return "", nil
	}
	if !slices.ContainsFunc(servers, func(s *store.Object[ServerSpec, ServerStatus]) bool {
		return !s.Deleted() && s.Status.JoinedAt != nil && slices.Contains(s.Spec.Roles, role)
	}) {
		return "", nil
	}
	best, _, err := m.Suggest(ctx, rd, role)
	if err != nil {
		return "", err
	}
	return best.ID, nil
}

// Suggest picks the server for a new resource that needs a role, by the
// placement settings, or says why none can take it.
func (m *Module) Suggest(ctx context.Context, rd store.Reader, role string) (Ranked, []Ranked, error) {
	p, err := placementPolicy(ctx, rd)
	if err != nil {
		return Ranked{}, nil, err
	}
	cands, err := m.candidates(ctx, rd)
	if err != nil {
		return Ranked{}, nil, err
	}
	if role != RoleWeb {
		// The placement settings are about accounts; other resources go
		// wherever their role is, the panel's own server included.
		p.IncludePanel, p.Labels, p.MaxAccounts = true, nil, 0
	}
	ranked := Rank(p, role, cands)
	if len(ranked) == 0 || !ranked[0].Eligible {
		return Ranked{}, ranked, ErrNoCapacity.New("reason", noCapacityReason(ranked))
	}
	return ranked[0], ranked, nil
}

// noCapacityReason says why no server can take a resource. The servers
// that could but for their state come first, such as one that is offline
// or full, then the panel's own server the settings keep accounts off;
// servers without the role count only when no server has it, since they
// are rarely what to fix.
func noCapacityReason(ranked []Ranked) string {
	if len(ranked) == 0 {
		return "the cluster has no server"
	}
	var near, panel, lacking []string
	for _, r := range ranked {
		line := r.Name + ": " + r.Reason
		switch {
		case r.Refusal != nil && r.Refusal.Code == RefusePanel:
			panel = append(panel, line)
		case r.Refusal != nil && r.Refusal.Code == RefuseRole:
			lacking = append(lacking, line)
		default:
			near = append(near, line)
		}
	}
	reasons := append(near, panel...)
	if len(reasons) == 0 {
		reasons = lacking
	}
	return strings.Join(reasons, "; ")
}

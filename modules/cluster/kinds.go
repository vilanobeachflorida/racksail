package cluster

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Roles a server can have: what it is for, which placement matches.
const (
	RoleWeb      = "web"
	RoleDatabase = "database"
	RoleDNS      = "dns"
	RoleStorage  = "storage"
	RoleVMs      = "vms"
)

// Roles lists every role in the order the screens show them.
var Roles = []string{RoleWeb, RoleDatabase, RoleDNS, RoleStorage, RoleVMs}

// ServerSpec is a server of the cluster: another machine running Racksail's
// agent, which joins with a one-time token and then connects out to the
// panel over mutual TLS.
type ServerSpec struct {
	Name string `json:"name" pattern:"^[a-z0-9][a-z0-9-]{0,62}$" doc:"What the cluster calls the server: lowercase letters, digits and dashes" example:"web2"`
	// Address is where the cluster's other servers reach it, such as its
	// address on a private network between them.
	Address string   `json:"address,omitempty" maxLength:"45" doc:"Where the cluster's other servers reach this one, such as its address on a private network; virtual machines and standby copies move between servers over it" example:"10.0.0.12"`
	Roles   []string `json:"roles,omitempty" maxItems:"5" enum:"web,database,dns,storage,vms" doc:"What the server is for: web, database, dns, storage or vms. New accounts go only to servers with the web role"`
	// PublicAddresses are where the server serves its accounts' sites, which
	// moved accounts' DNS records point at.
	PublicAddresses []string `json:"publicAddresses,omitempty" maxItems:"8" doc:"The addresses the server serves its accounts' sites at, which the DNS records of accounts moved to it point at; its address when left out" example:"[\"203.0.113.12\"]"`
	// Labels are matched by placement rules, such as region=eu.
	Labels map[string]string `json:"labels,omitempty" doc:"Labels placement can ask for, such as region=eu or disk=ssd" example:"{\"region\":\"eu\"}"`
	// Drain keeps new resources off the server.
	Drain bool `json:"drain,omitempty" doc:"Place nothing new on the server, as before maintenance or removing it; what runs there keeps running"`
	// MaxAccounts caps how many accounts placement puts on it; 0 leaves it
	// to the cluster's placement settings.
	MaxAccounts int `json:"maxAccounts,omitempty" minimum:"0" maximum:"100000" doc:"The most accounts placement puts on the server; the placement settings decide when left out"`
	// JoinToken is a reference to the server's secret holding the hash and
	// expiry of its one-time join token, never the token itself.
	JoinToken string `json:"joinToken,omitempty" doc:"A reference to the hash of the server's one-time join token. Only adding the server or giving it a new join token sets it, which needs the cluster.server.join permission"`
}

// ServerStatus is what the panel last saw of a server.
type ServerStatus struct {
	store.Status
	JoinedAt *time.Time `json:"joinedAt,omitempty" doc:"When the server joined the cluster"`
	Hostname string     `json:"hostname,omitempty" doc:"The host name the server joined with"`
	// TokenExpires is when the join token stops working, while there is
	// one.
	TokenExpires *time.Time `json:"tokenExpires,omitempty" doc:"When the server's join token stops working"`
	Online       bool       `json:"online" doc:"Whether the server's agent is connected to the panel"`
	LastSeen     *time.Time `json:"lastSeen,omitempty" doc:"When the server's agent last connected"`
	Version      string     `json:"version,omitempty" doc:"The Racksail release the server runs"`
	// Protocol is the version of the agent protocol the server's agent
	// speaks, which the skew accounts for.
	Protocol string `json:"protocol,omitempty" doc:"The version of the agent protocol the server's agent speaks"`
	// Skew is how the server's release stands to the panel's.
	Skew string `json:"skew,omitempty" enum:"same,behind,ahead,unsupported" doc:"How the server's release stands to the panel's: the same, one minor release behind (fine while a rolling upgrade goes on), ahead, or too far apart to work, as another major release is or an agent that speaks another major version of the agent protocol"`
	Arch string `json:"arch,omitempty" doc:"amd64 or arm64"`
	CPU  string `json:"cpu,omitempty" doc:"The model of the server's processor"`
	CPUs int    `json:"cpus,omitempty" doc:"How many CPU threads the server has"`
	KVM  bool   `json:"kvm,omitempty" doc:"Whether the server can run virtual machines"`
	// Load is the one-minute load average.
	Load                 float64    `json:"load,omitempty" doc:"The server's load averaged over the last minute"`
	MemoryBytes          int64      `json:"memoryBytes,omitempty" doc:"The server's memory, in bytes"`
	MemoryAvailableBytes int64      `json:"memoryAvailableBytes,omitempty" doc:"Memory the server can still give out, in bytes"`
	DiskBytes            int64      `json:"diskBytes,omitempty" doc:"The size of the filesystem accounts' data is kept on, in bytes"`
	DiskFreeBytes        int64      `json:"diskFreeBytes,omitempty" doc:"Free space on that filesystem, in bytes"`
	Accounts             int        `json:"accounts" doc:"How many accounts are placed on the server"`
	CheckedAt            *time.Time `json:"checkedAt,omitempty" doc:"When the panel last read the server's capacity"`
	// Peers are the addresses the cluster added to the server's firewall,
	// which it takes out again once their servers leave.
	Peers []string `json:"peers,omitempty" doc:"The addresses of the cluster's other servers, the panel's included, that the server's firewall lets in"`
}

// Server is the cluster.server kind.
var Server = store.Define[ServerSpec, ServerStatus](store.KindInfo{
	Name: "cluster.server", Prefix: "srv", Scope: store.ScopeServer,
	Title: "Server", Plural: "servers",
	Description: "Another server of the cluster. Add it here, then run the join command the panel shows on it once: its agent trades the one-time token for a certificate, " +
		"pins the panel's own authority, and from then on connects out to the panel over mutual TLS, so the server needs no open management port. " +
		"Roles and labels decide what placement puts on it, and the panel keeps reading its health and capacity.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, Fold: true, Conflict: ErrServerTaken}},
	Risks:   store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskHigh},
	Actions: []store.Action{
		{
			Name: "refresh", Title: "Check now", Summary: "Read the server's health and capacity now",
			Description: "Asks the server's agent for its release, processor, memory, disk and load now, rather than at the next regular check.",
			Risk:        store.RiskLow, Past: "refreshed", ChangeTitle: "Check a server of the cluster",
		},
		{
			Name: "upgrade", Title: "Upgrade", Summary: "Install the panel's Racksail release on the server",
			Description: "Has the server's agent install the release the panel runs, checked against Racksail's signature, with a snapshot first and an automatic rollback " +
				"if it doesn't come back healthy. A rolling upgrade does this one server at a time; the version-skew policy lets a server be one minor release behind the panel meanwhile.",
			Risk: store.RiskHigh, Long: true, Past: "upgraded", Output: UpgradeOutput{},
		},
	},
	UI: store.UIHints{
		Icon: "server", TitleField: "name", SubtitleField: "address",
		Columns: []store.Column{
			{Field: "spec.name"}, {Field: "spec.roles", Format: "badge"}, {Field: "status.online", Format: "badge"},
			{Field: "status.version"}, {Field: "status.accounts"}, {Field: "status.phase", Format: "status"},
		},
		Groups: []store.FieldGroup{
			{Name: "server", Fields: []string{"name", "address", "publicAddresses"}},
			{Name: "placement", Fields: []string{"roles", "labels", "drain", "maxAccounts"}},
			{Name: "join", Fields: []string{"joinToken"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"name":      {CreateOnly: true, Placeholder: "web2"},
			"address":   {Placeholder: "10.0.0.12"},
			"roles":     {Widget: "checkboxes"},
			"joinToken": {Sensitive: true, Advanced: true},
		},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateServer)

// UpgradeOutput is what upgrading a server did.
type UpgradeOutput struct {
	From string `json:"from,omitempty" doc:"The release the server ran before"`
	To   string `json:"to" doc:"The release it runs now"`
}

var labelKey = lazyregexp.New(`^[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?$`)

func validateServer(ctx context.Context, obj, old *store.Object[ServerSpec, ServerStatus]) error {
	var f fields
	s := obj.Spec
	if s.Address != "" {
		if a, err := netip.ParseAddr(s.Address); err != nil || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() || a.IsLoopback() {
			f.bad("address", "use the address the other servers reach it at, such as 10.0.0.12")
		}
	}
	for i, v := range s.PublicAddresses {
		if a, err := netip.ParseAddr(v); err != nil || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() || a.IsLoopback() || a.IsPrivate() {
			f.bad(fmt.Sprintf("publicAddresses[%d]", i), "use a public address the server serves at, such as 203.0.113.12")
		}
	}
	seen := map[string]bool{}
	for i, r := range s.Roles {
		switch {
		case !slices.Contains(Roles, r):
			f.bad(fmt.Sprintf("roles[%d]", i), "use web, database, dns, storage or vms")
		case seen[r]:
			f.bad(fmt.Sprintf("roles[%d]", i), "name each role once")
		}
		seen[r] = true
	}
	if len(s.Labels) > 32 {
		f.bad("labels", "give at most 32 labels")
	}
	for _, k := range sortedKeys(s.Labels) {
		v := s.Labels[k]
		if !labelKey.MatchString(k) {
			f.bad("labels."+k, "use lowercase letters, digits, dots, dashes and underscores for the name")
		} else if len(v) > 63 || !labelValue.MatchString(v) {
			f.bad("labels."+k, "use up to 63 letters, digits, dots, dashes and underscores for the value")
		}
	}
	if old != nil && old.Spec.Name != s.Name {
		f.bad("name", "a server keeps its name; remove it and add it again to rename it")
	}
	return f.err()
}

var labelValue = lazyregexp.New(`^[A-Za-z0-9._-]*$`)

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Placement strategies.
const (
	// StrategyBalanced puts each new account where the most room is left.
	StrategyBalanced = "balanced"
	// StrategyPacked fills servers one after another, keeping others free.
	StrategyPacked = "packed"
)

// PlacementSpec is how new accounts are spread over the cluster's servers.
type PlacementSpec struct {
	Strategy string `json:"strategy,omitempty" enum:"balanced,packed" doc:"balanced puts each new account on the server with the most room left; packed fills one server before the next, keeping others free for large accounts. balanced when left out"`
	// MemoryReserve and DiskReserve are kept free on every server; 0
	// keeps nothing free.
	MemoryReserve *int `json:"memoryReserve,omitempty" minimum:"0" maximum:"90" doc:"The share of each server's memory, in percent, kept free: a server with less available takes no new accounts. 10 when left out; 0 keeps none free"`
	DiskReserve   *int `json:"diskReserve,omitempty" minimum:"0" maximum:"90" doc:"The share of each server's disk, in percent, kept free. 15 when left out; 0 keeps none free"`
	// MaxAccounts caps the accounts on any one server; 0 sets no cap.
	MaxAccounts int `json:"maxAccounts,omitempty" minimum:"0" maximum:"100000" doc:"The most accounts on any one server, unless the server says otherwise; no cap when left out"`
	// IncludePanel lets accounts go on the panel's own server.
	IncludePanel bool `json:"includePanel,omitempty" doc:"Let new accounts go on the panel's own server too, as on a small cluster"`
	// Labels new accounts ask for, such as region=eu.
	Labels map[string]string `json:"labels,omitempty" doc:"Labels a server must have to take new accounts, such as region=eu"`
}

// PlacementStatus is what placement would do now.
type PlacementStatus struct {
	store.Status
	// Next is the server the next account would go on.
	Next     store.ID `json:"next,omitempty" doc:"The server the next account would go on; empty for the panel's own"`
	NextName string   `json:"nextName,omitempty" doc:"That server's name"`
	Eligible int      `json:"eligible" doc:"How many servers can take new accounts now"`
}

// Placement is the cluster.placement kind, one per installation.
var Placement = store.Define[PlacementSpec, PlacementStatus](store.KindInfo{
	Name: "cluster.placement", Prefix: "placement", Scope: store.ScopeServer, Singleton: true,
	Title: "Placement", Plural: "placement",
	Description: "How new accounts are spread over the cluster's servers: on the server with the most room left or filling one at a time, keeping some memory and disk free on each, " +
		"on servers with the web role that aren't drained and answer. Placing something on a server by hand is checked against the same rules.",
	UI: store.UIHints{
		Icon: "scale", TitleField: "strategy",
		Fields: map[string]store.FieldHint{"strategy": {Widget: "select"}},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(func(ctx context.Context, obj, old *store.Object[PlacementSpec, PlacementStatus]) error {
	var f fields
	for _, k := range sortedKeys(obj.Spec.Labels) {
		if !labelKey.MatchString(k) || !labelValue.MatchString(obj.Spec.Labels[k]) || len(obj.Spec.Labels[k]) > 63 {
			f.bad("labels."+k, "use lowercase letters, digits, dots, dashes and underscores")
		}
	}
	return f.err()
})

// policy is a placement spec with its defaults filled in.
func (p PlacementSpec) policy() PlacementSpec {
	if p.Strategy == "" {
		p.Strategy = StrategyBalanced
	}
	if p.MemoryReserve == nil {
		p.MemoryReserve = new(10)
	}
	if p.DiskReserve == nil {
		p.DiskReserve = new(15)
	}
	return p
}

// fields collects what is wrong with a spec.
type fields []i18n.FieldError

func (f *fields) bad(path, reason string) {
	*f = append(*f, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
}

func (f fields) err() error {
	if len(f) == 0 {
		return nil
	}
	return i18n.Invalid(f...)
}

var kinds = []store.Kind{Server, Placement, Move, Standby, PanelStandby}

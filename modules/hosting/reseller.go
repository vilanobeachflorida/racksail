package hosting

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// ResellerSpec is a reseller: someone who sells hosting from this server,
// with plans of their own, customers, and their own brand.
type ResellerSpec struct {
	Name       string     `json:"name" minLength:"1" maxLength:"128" doc:"What the reseller is called, as their customers see it" example:"Brightweb Hosting"`
	Contact    Contact    `json:"contact,omitzero" doc:"Who emails about the reseller go to"`
	Allocation Allocation `json:"allocation,omitzero" doc:"What the reseller may sell: how many accounts, and how much of each meter across them"`
	Branding   Branding   `json:"branding,omitzero" doc:"Where the reseller's customers find the panel and help; their theme is set with the panel's theme settings"`
	// Nameservers are the reseller's own names for this server's name
	// servers.
	Nameservers []string `json:"nameservers,omitempty" maxItems:"4" doc:"The reseller's own names for the server's name servers, such as ns1.example.net, which their customers' domains use" example:"[\"ns1.brightweb.example\",\"ns2.brightweb.example\"]"`
	// Addresses are the server's addresses dedicated to the reseller.
	Addresses []string `json:"addresses,omitempty" maxItems:"64" doc:"The server's IP addresses dedicated to the reseller, which their customers' sites are reached at" example:"[\"203.0.113.20\"]"`
	Note      string   `json:"note,omitempty" maxLength:"1000" doc:"Notes for the server's admins"`
}

// Allocation is what a reseller may sell.
type Allocation struct {
	Accounts int `json:"accounts,omitempty" minimum:"0" doc:"How many accounts the reseller may have; no limit when left out"`
	// Limits cap the sum of the reseller's customers' plan limits, by
	// meter, unless Oversell is set.
	Limits map[string]int64 `json:"limits,omitempty" doc:"The most the limits of the reseller's customers' plans may add up to, by meter, such as hosting.disk in bytes; every plan of the reseller must limit these meters"`
	// Resources cap what any one of the reseller's plans gives an account.
	Resources PlanResources `json:"resources,omitzero" doc:"The most any one of the reseller's plans may give an account"`
	Oversell  bool          `json:"oversell,omitempty" doc:"Whether the reseller's customers' plans may add up to more than the allocation, which then only shows how far they went"`
}

// Branding is where a reseller's customers find the panel and help.
type Branding struct {
	// PanelHostname serves the panel under the reseller's own name.
	PanelHostname string `json:"panelHostname,omitempty" maxLength:"253" doc:"A host name of the reseller's that serves the panel, such as panel.example.net, with its own certificate" example:"panel.brightweb.example"`
	SupportEmail  string `json:"supportEmail,omitempty" maxLength:"254" doc:"Where the reseller's customers write for help, which their emails and suspension pages show" example:"help@brightweb.example"`
	SupportURL    string `json:"supportUrl,omitempty" maxLength:"2048" doc:"The reseller's help page, which their emails show" example:"https://brightweb.example/help"`
}

// ResellerStatus is what the panel last saw of a reseller.
type ResellerStatus struct {
	store.Status
	Accounts int `json:"accounts" doc:"How many accounts the reseller has"`
	// Allocated is what the limits of the reseller's customers add up to,
	// against the allocation, which caps them unless it oversells.
	Allocated []UsageLine `json:"allocated,omitempty" doc:"What the limits of the reseller's customers, their plans' and their own, add up to, against the allocation, for every meter it caps"`
	// Usage is what the reseller's customers use together, against the
	// allocation.
	Usage   []UsageLine `json:"usage,omitempty" doc:"What the reseller's customers use together, against the allocation"`
	UsageAt *time.Time  `json:"usageAt,omitempty" doc:"When the usage was last measured"`
	// Nameservers say where each vanity name server's records are.
	Nameservers []NameserverStatus `json:"nameservers,omitempty" doc:"Each of the reseller's name servers, with the addresses its records give"`
	Addresses   []string           `json:"addresses,omitempty" doc:"The addresses dedicated to the reseller"`
	Panel       PanelStatus        `json:"panel,omitzero" doc:"Whether the panel is served under the reseller's host name"`
}

// NameserverStatus is one of a reseller's name servers.
type NameserverStatus struct {
	Name      string   `json:"name" doc:"The name server's name" example:"ns1.brightweb.example"`
	Addresses []string `json:"addresses,omitempty" doc:"The addresses its records give"`
	// Zone is the zone on this server that holds its records; empty when
	// they have to be made where the name's DNS is hosted.
	Zone string `json:"zone,omitempty" doc:"The zone on this server its records are in; left out when they have to be made at the domain's DNS host and registrar, as glue"`
}

// PanelStatus is how the panel is served under a reseller's host name.
type PanelStatus struct {
	Hostname string `json:"hostname,omitempty" doc:"The host name"`
	URL      string `json:"url,omitempty" doc:"Where the reseller's customers sign in"`
	Routed   bool   `json:"routed,omitempty" doc:"Whether the edge serves the panel there"`
	// Reason is why it isn't served, for screens to say in the person's
	// words; Note says the same in English, with the details.
	Reason string `json:"reason,omitempty" enum:"no_edge,panel_host,host_taken,edge_failed" doc:"Why it isn't served, when it isn't: no edge, the panel's own name, a name served for someone else, or the edge refusing it"`
	Note   string `json:"note,omitempty" doc:"Why it isn't served, when it isn't, in English"`
}

// Errors of resellers.
var (
	ErrAdminOnly        = i18n.Define("hosting.admin_only", http.StatusForbidden, "Only the server's admins change resellers, their allocations and their addresses.")
	ErrResellerHasUsers = i18n.Define("hosting.reseller_has_customers", http.StatusConflict, "{reseller} still has {count, plural, one {# account} other {# accounts}}. Move or remove them first.")
	// ErrResellerNotEmpty's kinds are the titles of the kinds left with
	// how many of each, such as Theme: 1, Plan: 2.
	ErrResellerNotEmpty = i18n.Define("hosting.reseller_not_empty", http.StatusConflict,
		"{reseller} still has {count, plural, one {# resource} other {# resources}} of its own ({kinds}). Delete them first, or remove the reseller with everything it has.")
)

// Reseller is hosting.reseller, the kind of the owners of resellers'
// resources, as an account is of accounts'.
var Reseller = store.Define[ResellerSpec, ResellerStatus](store.KindInfo{
	Name: "hosting.reseller", Prefix: "rsl", Scope: store.ScopeReseller,
	Title: "Reseller", Plural: "resellers",
	Description: "Someone who sells hosting from this server: plans of their own within the allocation the server's admins give them, " +
		"customers whose accounts belong to them, their own theme and host name for the panel, their own names for the server's name servers, " +
		"and addresses of the server dedicated to them. A reseller belongs to itself; the people who run it have a reseller grant on it.",
	Indexes: []store.Index{{Name: "panelHostname", Path: "branding.panelHostname", Unique: true, Fold: true}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "store", TitleField: "name", SubtitleField: "branding.panelHostname",
		Columns: []store.Column{{Field: "status.accounts"}, {Field: "spec.branding.panelHostname"}, {Field: "status.phase", Format: "status"}},
		Groups: []store.FieldGroup{
			{Name: "Reseller", Fields: []string{"name", "contact", "note"}},
			{Name: "Allocation", Fields: []string{"allocation"}},
			{Name: "Brand", Fields: []string{"branding", "nameservers"}},
			{Name: "Addresses", Fields: []string{"addresses"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{"name": {Order: 0}, "note": {Widget: "textarea", Advanced: true}},
	},
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validateReseller)

var hostnamePattern = lazyregexp.New(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

func validateReseller(ctx context.Context, obj, old *store.Object[ResellerSpec, ResellerStatus]) error {
	if obj.Scope.ID != obj.ID {
		return i18n.Invalid(i18n.Field("scope.id", i18n.ErrBadValue, "reason", "a reseller belongs to itself: give it the same ID in id and in scope"))
	}
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	s := obj.Spec
	if c := s.Contact; c.Email != "" && !validEmail(c.Email) {
		bad("spec.contact.email", "use an email address such as jo@example.com")
	}
	if c := s.Contact; c.Locale != "" && !localePattern.MatchString(c.Locale) {
		bad("spec.contact.locale", "use a language tag such as en, de or pt-BR")
	}
	for _, meter := range slices.Sorted(maps.Keys(s.Allocation.Limits)) {
		switch {
		case !meterNamePattern.MatchString(meter):
			bad("spec.allocation.limits."+meter, "name a meter as <module>.<meter>, such as hosting.disk")
		case s.Allocation.Limits[meter] < 0:
			bad("spec.allocation.limits."+meter, "an allocation can't be negative; leave the meter out for none")
		}
	}
	if a := s.Allocation.Resources; a.Memory > 0 && a.Memory < minAccountMemory {
		bad("spec.allocation.resources.memory", "an account needs at least 32 MiB")
	}
	b := s.Branding
	if b.PanelHostname != "" && !hostnamePattern.MatchString(b.PanelHostname) {
		bad("spec.branding.panelHostname", "use a host name in lowercase, such as panel.example.net")
	}
	if b.SupportEmail != "" && !validEmail(b.SupportEmail) {
		bad("spec.branding.supportEmail", "use an email address such as help@example.net")
	}
	if b.SupportURL != "" {
		if u, err := url.Parse(b.SupportURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			bad("spec.branding.supportUrl", "use a web address starting with https://")
		}
	}
	seen := map[string]bool{}
	for i, ns := range s.Nameservers {
		switch {
		case !hostnamePattern.MatchString(ns):
			bad(fmt.Sprintf("spec.nameservers[%d]", i), "use a host name in lowercase, such as ns1.example.net")
		case seen[ns]:
			bad(fmt.Sprintf("spec.nameservers[%d]", i), "this name server is listed already")
		}
		seen[ns] = true
	}
	if len(s.Nameservers) == 1 {
		bad("spec.nameservers", "registries ask for at least two name servers")
	}
	addrs := map[netip.Addr]bool{}
	for i, a := range s.Addresses {
		ip, err := netip.ParseAddr(a)
		switch {
		case err != nil || ip.Zone() != "" || ip.String() != a:
			bad(fmt.Sprintf("spec.addresses[%d]", i), "use an IPv4 or IPv6 address as the server lists it, such as 203.0.113.20")
		case addrs[ip]:
			bad(fmt.Sprintf("spec.addresses[%d]", i), "this address is listed already")
		}
		addrs[ip] = true
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	// What a reseller may sell, and the server's addresses, are the server
	// admins' to give; the reseller changes the rest of its own settings.
	if old == nil || !maps.Equal(old.Spec.Allocation.Limits, s.Allocation.Limits) || old.Spec.Allocation.Accounts != s.Allocation.Accounts ||
		old.Spec.Allocation.Resources != s.Allocation.Resources || old.Spec.Allocation.Oversell != s.Allocation.Oversell ||
		!slices.Equal(old.Spec.Addresses, s.Addresses) {
		return checkAdmin(ctx)
	}
	return nil
}

// checkAdmin makes sure whoever makes a change holds a grant on the whole
// server. It runs in the change pipeline, which gives the context the
// actor and the authorizer; without them there is nobody to check.
func checkAdmin(ctx context.Context) error {
	actor, ok := auth.ActorFrom(ctx)
	if !ok {
		return nil
	}
	az, ok := auth.AuthorizerFrom(ctx)
	if !ok {
		return nil
	}
	if err := az.Authorize(ctx, actor, "hosting.reseller.create", auth.Target{Scope: store.ServerScope()}); err != nil {
		return ErrAdminOnly.New()
	}
	return nil
}

// allocatedLines are what the limits of a reseller's customers add up to,
// against its allocation, for every meter the allocation caps.
func allocatedLines(ctx context.Context, rd store.Reader, r *store.Object[ResellerSpec, ResellerStatus], subs []*store.Object[CustomerSpec, CustomerStatus], meters meterSet) ([]UsageLine, error) {
	caps := r.Spec.Allocation.Limits
	if len(caps) == 0 {
		return nil, nil
	}
	totals := map[string]int64{}
	plans := map[store.ID]*store.Object[PlanSpec, PlanStatus]{}
	for _, sub := range subs {
		plan, ok := plans[sub.Spec.Plan]
		if !ok {
			p, err := Plan.Get(ctx, rd, sub.Spec.Plan)
			if err != nil && !store.ErrNotFound.Is(err) {
				return nil, err
			}
			plan, plans[sub.Spec.Plan] = p, p
		}
		if plan == nil {
			continue
		}
		limits := sub.Spec.Limits(plan.Spec)
		for meter := range caps {
			totals[meter] += limits[meter]
		}
	}
	out := make([]UsageLine, 0, len(caps))
	for _, meter := range slices.Sorted(maps.Keys(caps)) {
		limit := caps[meter]
		line := UsageLine{Meter: meter, Title: meters.title(meter), Unit: string(meters.unit(meter)), Value: totals[meter], Limit: &limit}
		line.Level, line.Percent = levelOf(totals[meter], limit, defaultWarnPercent)
		out = append(out, line)
	}
	return out, nil
}

// supportLine is how emails and pages say where to get help.
func (b Branding) supportLine() string {
	switch {
	case b.SupportEmail != "" && b.SupportURL != "":
		return b.SupportEmail + " · " + b.SupportURL
	case b.SupportEmail != "":
		return b.SupportEmail
	}
	return b.SupportURL
}

// panelURL is where a reseller's customers sign in.
func (b Branding) panelURL() string {
	if b.PanelHostname == "" {
		return ""
	}
	return "https://" + strings.ToLower(b.PanelHostname) + "/"
}

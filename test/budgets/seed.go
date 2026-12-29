package main

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// How long turning modules on and taking the data in may keep the panel
// busy.
const workTimeout = 15 * time.Minute

// moduleState is what GET /api/v1/modules says of a module.
type moduleState struct {
	Manifest struct {
		ID string `json:"id"`
	} `json:"manifest"`
	State string `json:"state"`
}

func (p *panel) modules(ctx context.Context) ([]moduleState, error) {
	var answer struct {
		Modules []moduleState `json:"modules"`
	}
	if err := p.getJSON(ctx, "/api/v1/modules", &answer); err != nil {
		return nil, err
	}
	return answer.Modules, nil
}

// isOn says whether a module is on: visible and ready, or active once a
// resource needs it.
func (m moduleState) isOn() bool { return m.State == "on" || m.State == "active" }

// off lists the modules that aren't on, of those named, or of all of them
// when names is empty.
func off(modules []moduleState, names []string) []string {
	var ids []string
	for _, m := range modules {
		if len(names) > 0 && !slices.Contains(names, m.Manifest.ID) {
			continue
		}
		if !m.isOn() {
			ids = append(ids, m.Manifest.ID)
		}
	}
	return ids
}

// onSet is the modules that are on.
func onSet(modules []moduleState) map[string]bool {
	on := map[string]bool{}
	for _, m := range modules {
		if m.isOn() {
			on[m.Manifest.ID] = true
		}
	}
	return on
}

// turnOn turns modules on, every one with all, and waits for the jobs that
// puts in place. A module another one needs may come on with it, so each
// round turns on what is still off, until everything is on or a round
// changes nothing.
func turnOn(ctx context.Context, p *panel, names []string, all bool) error {
	if !all && len(names) == 0 {
		return nil
	}
	if all {
		names = nil
		// The profile turns most modules on in one change set.
		if _, err := p.post(ctx, "/api/v1/modules/profiles/all-in-one", struct{}{}); err != nil {
			return err
		}
		if err := p.waitIdle(ctx, workTimeout); err != nil {
			return err
		}
	}
	var left []string
	for range 5 {
		modules, err := p.modules(ctx)
		if err != nil {
			return err
		}
		next := off(modules, names)
		if len(next) == 0 {
			return nil
		}
		if slices.Equal(next, left) {
			break
		}
		left = next
		for _, id := range next {
			_, err := p.post(ctx, "/api/v1/modules/"+id+"/actions/turn_on", struct{}{})
			var api *apiError
			if errors.As(err, &api) && api.code() == "modules.already_on" {
				continue
			}
			if err != nil {
				return err
			}
		}
		if err := p.waitIdle(ctx, workTimeout); err != nil {
			return err
		}
	}
	return fmt.Errorf("these modules didn't come on: %s", strings.Join(left, ", "))
}

// change is one change of a change set.
type change struct {
	Op      string            `json:"op"`
	Kind    string            `json:"kind"`
	ID      string            `json:"id,omitempty"`
	Scope   *scope            `json:"scope,omitempty"`
	Spec    fields            `json:"spec"`
	Secrets map[string]string `json:"secrets,omitempty"`
	Confirm string            `json:"confirm,omitempty"`
}

type fields = map[string]any

type scope struct {
	Level string `json:"level"`
	ID    string `json:"id,omitempty"`
}

var serverScope = &scope{Level: "server"}

type changeSet struct {
	Title   string   `json:"title"`
	Changes []change `json:"changes"`
}

func create(kind string, in *scope, spec fields) change {
	return change{Op: "create", Kind: kind, Scope: in, Spec: spec}
}

func (c change) withID(id string) change { c.ID = id; return c }

func (c change) withSecrets(secrets map[string]string) change { c.Secrets = secrets; return c }

// withConfirm types again the value a create that removes data asks for,
// as a pool's name, whose disks making it formats.
func (c change) withConfirm(value string) change { c.Confirm = value; return c }

// unfilled are the kinds the data leaves empty, with why: each needs what
// racksail dev can't give it. Any other kind of a module that is on and has
// nothing to get fails the run, since its get can't be timed, unless it is
// one of needsModules with its modules off.
var unfilled = map[string]string{
	"core.addon":                "add-ons are installed from packages, and racksail dev has none",
	"core.account_addon":        "it gives an account an add-on, and racksail dev has none",
	"core.signin_provider":      "only add-ons provide sign-in providers",
	"core.installation":         "apps install from a catalog's releases, which racksail dev can't download",
	"core.server_installation":  "apps install from a catalog's releases, which racksail dev can't download",
	"core.usb_stick":            "only a server that runs from a USB stick has one, and racksail dev is started without --usb",
	"web.preview":               "a preview deploys a branch of a site's Git repository, which racksail dev can't fetch",
	"cluster.move":              "it moves an account to another server, and racksail dev is the only one",
	"cluster.panel_standby":     "it needs a second server, and racksail dev is the only one",
	"cluster.server":            "it needs a second server, and racksail dev is the only one",
	"cluster.standby":           "it needs a second server, and racksail dev is the only one",
	"migration.migration":       "a migration reads another server over SSH",
	"backups.replication":       "it copies backups to another server",
	"backups.restore":           "it restores a backup point, and the data's backup policies are paused so that none runs while the panel is measured",
	"ai.model":                  "a local model is a download of gigabytes",
	"network.interface":         "a change to an interface waits for someone to confirm it, or is rolled back",
	"network.failover_provider": "it signs in to a hosting provider's API",
	"dns.connection":            "DNS services elsewhere are reached through add-ons, and racksail dev has none",
	"mail.import":               "it copies mail from another server over IMAP, or from Maildir folders a new account doesn't have",
}

// needsModules are the kinds the data can't fill without other modules,
// with those modules and why: while every one of them is off, as in the
// core and web scenarios, the kind is empty. Most are made for those
// modules' resources, never on their own.
var needsModules = map[string]struct {
	modules []string
	why     string
}{
	"core.publication": {
		[]string{"containers", "databases", "home", "shares"},
		"only resources of the containers, databases, home and shares modules publish web interfaces through the edge",
	},
	"core.service_certificate": {[]string{"mail"}, "only the mail module asks for certificates for its services"},
	"network.opening": {
		[]string{"cluster", "containers", "databases", "home", "mail", "shares", "vms"},
		"only resources of the cluster, containers, databases, home, mail, shares and vms modules open ports in the firewall",
	},
	"core.reseller_policy": {[]string{"hosting"}, "it belongs to a reseller, which only the hosting module makes"},
}

// seeding works a scenario's data out as change sets: it knows which
// modules are on, the kinds' ID prefixes, so a change can refer to what
// another creates before the panel has made it, and what the panel has
// that some changes need.
type seeding struct {
	data     Data
	on       map[string]bool
	prefixes map[string]string
	// developer is the signed-in user, whose notifications are set up.
	developer string
	// disks are the serials of the server's disks that nothing uses.
	disks []string
	// providerType is an API the assistant speaks itself, which its model
	// provider is set up with.
	providerType string

	// IDs given out ahead, of what later changes refer to.
	dbServer, plan, reseller, pool, group string
	first                                 firstAccount
}

// firstAccount is what of the first account the last stage refers to.
type firstAccount struct {
	id, slug, domain string
	sites            []string
	shop             string
}

func (s *seeding) has(module string) bool { return module == "" || s.on[module] }

func (s *seeding) id(kind string) string { return string(store.NewID(s.prefixes[kind])) }

// stages are the change sets that put the data in. Each stage's sets go in
// once the panel has carried out the stage before, since they refer to
// what it made: the modules' server-wide resources, those that need some
// of them, the first account, the others, and what the first account has
// besides.
func (s *seeding) stages() [][]changeSet {
	// Accounts refer to what the server-wide stages give out, and what
	// the first account has besides to that account.
	stages := [][]changeSet{s.serverWide(), s.dependents()}
	if s.data.Accounts > 0 {
		// The first account goes in alone, as an admin's first customer
		// would: it sets up what every account's mail and sites then share.
		stages = append(stages, []changeSet{s.account(1)})
		var accounts []changeSet
		for a := 2; a <= s.data.Accounts; a++ {
			accounts = append(accounts, s.account(a))
		}
		stages = append(stages, accounts, s.firstAccountExtras())
	}
	return slices.DeleteFunc(stages, func(stage []changeSet) bool { return len(stage) == 0 })
}

// serverWide is each module's server-wide resources, one change set a
// module, as an admin setting the server up would make them.
func (s *seeding) serverWide() []changeSet {
	var sets []changeSet
	add := func(module, title string, changes ...change) {
		if s.has(module) && len(changes) > 0 {
			sets = append(sets, changeSet{Title: title, Changes: changes})
		}
	}
	var admins []change
	for i := 1; i <= s.data.Admins; i++ {
		admins = append(admins, create("core.user", serverScope, fields{
			"username": fmt.Sprintf("admin%d", i), "name": fmt.Sprintf("Admin %d", i), "email": fmt.Sprintf("admin%d@example.com", i),
		}))
	}
	add("", "Add the admins", admins...)
	add("", "Set up the panel",
		// Nothing during the run deletes or fails an account, so neither
		// the webhook nor the channel sends anything.
		create("core.webhook", serverScope, fields{"url": "https://hooks.example.com/racksail", "events": []string{"core.account.deleted", "core.account.failed"}}).
			withSecrets(map[string]string{"secret": "budgets-webhook-secret"}),
		create("core.notification_channel", serverScope, fields{
			"name": "Ops by email", "type": "email", "events": []string{"core.account.failed"}, "settings": fields{"to": []string{"ops@example.com"}},
		}),
		create("core.notification_preferences", serverScope, fields{"person": s.developer, "email": true}),
		create("core.policy", serverScope, fields{
			"name": "Accounts have a name", "type": "validate", "kinds": []string{"core.account"}, "expression": "true", "message": "Give the account a name",
		}),
		create("core.signin_policy", serverScope, fields{
			"lockoutAttempts": 5, "lockoutMinutes": 15, "rememberDeviceDays": 30, "sessionIdleMinutes": 60, "sessionLifetimeHours": 24, "stepUpMinutes": 10,
		}),
		create("core.smtp_relay", serverScope, fields{"from": "panel@example.com", "host": "smtp.example.com", "port": 587, "security": "starttls"}),
		create("core.theme", serverScope, fields{"theme": brandTheme(), "brandName": "Brightweb"}),
	)
	add("network", "Set up the network",
		create("network.bridge", serverScope, fields{"name": "rsbr1", "mode": "nat", "subnets": []string{"10.64.1.0/24"}}))
	add("dns", "Set up DNS",
		create("dns.settings", serverScope, fields{"contact": "hostmaster@example.net"}),
		create("dns.nameservers", serverScope, fields{"hosts": []fields{{"name": "ns1.example.net"}, {"name": "ns2.example.net"}}}),
		create("dns.secondary", serverScope, fields{
			"title": "Hurricane Electric", "type": "external", "addresses": []string{"216.218.133.2"}, "nameservers": []string{"ns2.he.net"},
		}))
	add("mail", "Set up mail", create("mail.webmail", serverScope, fields{"host": "webmail.example.com"}))
	add("containers", "Set up containers",
		create("containers.engine", serverScope, fields{"runtime": "docker"}),
		create("containers.network", serverScope, fields{"name": "apps", "driver": "bridge", "subnet": "10.89.0.0/24"}))
	if s.has("databases") {
		s.dbServer = s.id("databases.server")
	}
	add("databases", "Set up databases",
		create("databases.adminer", serverScope, fields{"host": "adminer.example.com"}),
		create("databases.server", serverScope, fields{"name": "main", "engine": "mariadb", "default": true}).withID(s.dbServer),
		create("databases.server", serverScope, fields{"name": "reports", "engine": "postgresql"}),
		create("databases.server", serverScope, fields{"name": "cache", "engine": "valkey"}))
	add("monitoring", "Set up monitoring",
		create("monitoring.check", serverScope, fields{"name": "Panel", "type": "http", "target": "https://example.com/"}),
		create("monitoring.alert_rule", serverScope, fields{
			"name": "Disk almost full", "condition": fields{"type": "metric", "metric": "system.fs.percent", "target": "/", "threshold": 90},
		}))
	add("security", "Set up security",
		create("security.integrity", serverScope, fields{"paths": []string{"/etc"}, "schedule": "daily"}),
		create("security.scan", serverScope, fields{"name": "nightly", "schedule": "daily", "onUpload": true, "webShells": true}))
	if s.has("shares") {
		s.group = s.id("shares.group")
	}
	add("shares", "Set up shares",
		create("shares.group", serverScope, fields{"name": "family"}).withID(s.group),
		create("shares.user", serverScope, fields{"name": "alice", "fullName": "Alice"}).withSecrets(map[string]string{"password": "budgets share password"}))
	if s.has("hosting") {
		s.plan, s.reseller = s.id("hosting.plan"), s.id("hosting.reseller")
	}
	add("hosting", "Set up hosting",
		create("hosting.plan", serverScope, fields{"code": "starter", "name": "Starter"}),
		create("hosting.plan", serverScope, fields{
			"code": "business", "name": "Business", "shell": true,
			"features": []string{"always-on", "git-deploy", "staging", "cron", "ssh-keys", "analytics", "page-cache", "object-cache", "assistant", "containers"},
		}).withID(s.plan),
		create("hosting.email_template", serverScope, fields{"template": "welcome", "subject": "Welcome to {brand}, {name}", "body": "Hello {name}"}),
		create("hosting.notice", serverScope, fields{"subject": "Planned maintenance on Sunday night", "body": "We will restart the server."}),
		create("hosting.reseller", &scope{Level: "reseller", ID: s.reseller}, fields{"name": "Brightweb Hosting"}).withID(s.reseller),
		create("hosting.billing", serverScope, fields{"provider": "invoiceninja", "events": []string{"hosting.customer.*"}}).
			withSecrets(map[string]string{"secret": "budgets-billing-token"}))
	// Nothing during the run asks the provider anything, so neither its
	// address nor its model's name matters. The terminal gets the stand-in
	// that racksail dev has for its program.
	add("ai", "Set up the assistant",
		create("ai.provider", serverScope, fields{"name": "primary", "type": s.providerType, "models": []string{"general"}}).
			withSecrets(map[string]string{"apiKey": "budgets-provider-key"}),
		create("ai.local", serverScope, fields{}),
		create("ai.terminal", serverScope, fields{"program": "claude-code", "acceptTerms": true}))
	add("automations", "Set up automations",
		create("automations.workflow", serverScope, fields{
			"name": "Tell the team", "triggers": []fields{{"id": "now", "type": "manual"}},
			"steps": []fields{{"id": "tell", "type": "notify", "notify": fields{"title": "Checked", "to": []fields{{"email": "ops@example.com"}}}}},
		}))
	add("builder", "Set up the builder",
		create("builder.cache", serverScope, fields{"keepRootsDays": 30, "keepUnusedDays": 14}),
		create("builder.recipe", serverScope, fields{"runtime": "php", "version": "8.4"}))
	add("home", "Set up the home server", create("home.mesh", serverScope, fields{"host": "mesh.example.com"}))
	if s.has("storage") && len(s.disks) >= 3 {
		s.pool = s.id("storage.pool")
		add("storage", "Set up storage",
			create("storage.settings", serverScope, fields{"monitoring": true}),
			create("storage.disk", serverScope, fields{"serial": s.disks[0], "label": "Bay 1"}),
			create("storage.pool", serverScope, fields{
				"name": "tank", "type": "btrfs", "layout": "raid1", "disks": []fields{{"serial": s.disks[1]}, {"serial": s.disks[2]}},
			}).withID(s.pool).withConfirm("tank"))
	}
	add("vms", "Set up virtual machines",
		create("vms.template", serverScope, fields{"name": "Web server", "type": "container", "cpus": 1, "memoryMB": 512, "diskGB": 4, "image": "debian/13"}),
		create("vms.iso", serverScope, fields{
			"name": "debian-13.1.0-amd64-netinst.iso", "os": "linux",
			"source": fields{
				"type": "url", "url": "https://cdimage.debian.org/cdimage/archive/13.1.0/amd64/iso-cd/debian-13.1.0-amd64-netinst.iso",
				"checksum": fields{"algorithm": "sha256", "list": "https://cdimage.debian.org/cdimage/archive/13.1.0/amd64/iso-cd/SHA256SUMS"},
			},
		}))
	add("cluster", "Set up the cluster", create("cluster.placement", serverScope, fields{"strategy": "balanced"}))
	if s.has("backups") {
		dest := s.id("backups.destination")
		// Paused, so that no backup runs while the panel is measured.
		add("backups", "Set up backups",
			create("backups.destination", serverScope, fields{"name": "local", "type": "local"}).withID(dest),
			create("backups.policy", serverScope, fields{
				"name": "nightly", "target": fields{"server": true, "allAccounts": true}, "frequency": "daily",
				"destinations": []string{dest}, "keep": fields{"daily": 7, "weekly": 4}, "paused": true,
			}),
			create("backups.schedule", serverScope, fields{
				"name": "hourly-sites", "everyMinutes": 60, "target": fields{"allAccounts": true}, "keep": fields{"hourly": 24}, "paused": true,
			}))
	}
	return sets
}

// dependents are the server-wide resources that need others of the first
// stage in place: a route through the bridge, the mesh's users, a share on
// the pool.
func (s *seeding) dependents() []changeSet {
	var sets []changeSet
	add := func(ok bool, title string, changes ...change) {
		if ok {
			sets = append(sets, changeSet{Title: title, Changes: changes})
		}
	}
	add(s.has("network"), "Route the lab network",
		create("network.route", serverScope, fields{"gateway": "10.64.1.254", "interface": "rsbr1", "destination": "10.65.0.0/24"}))
	if s.has("home") {
		vpn := s.id("home.vpn")
		add(true, "Set up the home",
			create("home.mesh_user", serverScope, fields{"name": "ann"}),
			create("home.oidc_client", serverScope, fields{"name": "Nextcloud", "redirectUris": []string{"https://cloud.example.com/apps/user_oidc/code"}}).
				withSecrets(map[string]string{"secret": "budgets-oidc-client-secret-0123456789"}),
			create("home.sso_app", serverScope, fields{"name": "Home Assistant", "upstream": "192.168.1.20:8123", "host": "ha.example.com"}),
			create("home.sensors", serverScope, fields{}),
			create("home.wake_device", serverScope, fields{"name": "Desktop", "mac": "52:54:00:12:34:56"}),
			create("home.ups", serverScope, fields{"name": "rack", "connection": "usb", "driver": "usbhid-ups"}),
			create("home.dynamic_dns", serverScope, fields{"name": "home.example.com"}),
			create("home.vpn", serverScope, fields{"interface": "wg0", "network": "10.8.0.0/24"}).withID(vpn),
			create("home.vpn_peer", serverScope, fields{"name": "Ann's phone", "vpn": vpn, "publicKey": "xTIBA5rboUvnH4htodjb6e697QjLERt1NAB4mZqp8Dg="}))
	}
	if s.pool != "" {
		add(true, "Add the media volume", create("storage.volume", serverScope, fields{"name": "media", "pool": s.pool, "purpose": "share"}))
		add(s.has("shares"), "Share the media",
			create("shares.share", serverScope, fields{
				"name": "Media", "pool": s.pool, "protocols": fields{"smb": true}, "access": []fields{{"group": s.group, "access": "read"}},
			}))
	}
	add(s.has("containers"), "Run the apps",
		create("containers.app", serverScope, fields{"name": "web", "image": "nginx:1.27", "ports": []fields{{"container": 80, "host": 8080}}}),
		create("containers.stack", serverScope, fields{"name": "whoami", "compose": "services:\n  whoami:\n    image: traefik/whoami:v1.10\n"}))
	add(s.has("vms"), "Start a machine",
		create("vms.machine", serverScope, fields{
			"name": "box", "type": "container", "os": "linux", "source": fields{"type": "image", "image": "debian/13"},
			"cpus": 1, "memoryMB": 512, "disks": []fields{{"name": "root", "sizeGB": 4}}, "state": "running",
		}))
	add(s.reseller != "", "Set the reseller's rules",
		create("core.reseller_policy", &scope{Level: "reseller", ID: s.reseller}, fields{
			"name": "Small plans", "type": "validate", "kinds": []string{"hosting.plan"}, "expression": "true", "message": "Keep plans small",
		}))
	return sets
}

// account is one account as the change set that puts it in, as someone
// adding a customer would: its owner and what it has in each module that
// is on.
func (s *seeding) account(a int) changeSet {
	slug := fmt.Sprintf("cust%03d", a)
	domain := slug + ".example.com"
	id := s.id("core.account")
	owned := &scope{Level: "account", ID: id}
	changes := []change{
		create("core.account", owned, fields{"slug": slug, "name": fmt.Sprintf("Customer %d", a)}).withID(id),
		create("core.user", owned, fields{"username": slug + "-owner", "name": fmt.Sprintf("Owner of customer %d", a), "email": "owner@" + domain}),
	}
	if s.plan != "" {
		changes = append(changes, create("hosting.customer", owned, fields{"plan": s.plan}))
	}
	var sites []string
	if s.has("web") {
		for n := 1; n <= s.data.SitesPerAccount; n++ {
			site := s.id("web.site")
			sites = append(sites, site)
			changes = append(changes, create("web.site", owned, fields{
				"name": fmt.Sprintf("site%d", n), "stack": "static", "domains": []fields{{"name": fmt.Sprintf("site%d.%s", n, domain)}},
			}).withID(site))
		}
	}
	if s.has("dns") {
		zone := s.id("dns.zone")
		changes = append(changes, create("dns.zone", owned, fields{"name": domain}).withID(zone))
		for _, r := range [][3]string{
			{"@", "MX", "10 mail." + domain}, {"@", "TXT", "v=spf1 mx -all"}, {"shop", "A", "203.0.113.40"}, {"shop", "AAAA", "2001:db8::40"},
			{"blog", "CNAME", "site1." + domain}, {"_dmarc", "TXT", "v=DMARC1; p=quarantine"}, {"@", "CAA", `0 issue "letsencrypt.org"`}, {"vpn", "A", "203.0.113.41"},
		} {
			changes = append(changes, create("dns.record", owned, fields{"zone": zone, "name": r[0], "type": r[1], "value": r[2]}))
		}
	}
	var mailboxes []string
	if s.has("mail") {
		changes = append(changes, create("mail.domain", owned, fields{"name": domain}))
		for _, name := range []string{"info", "sales", "support", "jo", "sam"} {
			box := s.id("mail.mailbox")
			mailboxes = append(mailboxes, box)
			changes = append(changes, create("mail.mailbox", owned, fields{"address": name + "@" + domain, "name": strings.ToUpper(name[:1]) + name[1:], "quotaMB": 1024}).
				withID(box).withSecrets(map[string]string{"password": fmt.Sprintf("budgets mailbox password %s %d", name, a)}))
		}
		changes = append(changes,
			create("mail.alias", owned, fields{"address": "hello@" + domain, "destinations": []string{"info@" + domain}}),
			create("mail.alias", owned, fields{"address": "billing@" + domain, "destinations": []string{"sales@" + domain, "jo@" + domain}}),
			create("mail.filter", owned, fields{
				"mailbox": mailboxes[0], "name": "Newsletters",
				"rules": []fields{{"field": "from", "match": "contains", "value": "news@", "action": "move", "target": "Newsletters"}},
			}),
			create("mail.autoresponder", owned, fields{"mailbox": mailboxes[3], "subject": "Out of office", "body": "Back on Monday.", "mode": "off"}),
			create("mail.app_password", owned, fields{"mailbox": mailboxes[3], "name": "Phone"}).
				withSecrets(map[string]string{"password": fmt.Sprintf("budgets app password %d", a)}))
	}
	if s.dbServer != "" {
		db := s.id("databases.database")
		changes = append(changes,
			create("databases.database", owned, fields{"name": slug + "_shop", "server": s.dbServer}).withID(db),
			create("databases.user", owned, fields{"username": slug + "_shop", "server": s.dbServer, "grants": []fields{{"database": db, "access": "all"}}}).
				withSecrets(map[string]string{"password": fmt.Sprintf("budgets database password %d", a)}))
	}
	if s.has("files") {
		changes = append(changes, create("files.sftp_user", owned, fields{"name": "designer", "directory": "sites"}).
			withSecrets(map[string]string{"password": fmt.Sprintf("budgets sftp password %d", a)}))
		// SSH access comes with a plan that has a shell.
		if s.plan != "" {
			changes = append(changes, create("files.shell", owned, fields{"ssh": true}))
		}
	}
	if len(sites) > 0 && s.has("monitoring") {
		changes = append(changes,
			create("monitoring.check", owned, fields{"name": "Site 1", "type": "http", "target": "https://site1." + domain + "/", "resource": sites[0]}),
			create("monitoring.site_analytics", owned, fields{"site": sites[0]}))
	}
	if len(sites) > 0 && s.has("performance") {
		changes = append(changes, create("performance.profile", owned, fields{"target": sites[0]}))
	}
	if s.has("ai") {
		changes = append(changes, create("ai.access", serverScope, fields{"account": id, "monthlyTokens": 100000}))
	}
	if a == 1 {
		s.first = firstAccount{id: id, slug: slug, domain: domain, sites: sites}
		changes = append(changes, create("core.account_policy", owned, fields{
			"name": "Small sites", "type": "validate", "kinds": []string{"core.user"}, "expression": "true", "message": "Keep the team small",
		}))
		// Its shop runs on PHP, which the web module installs for it: it
		// keeps only the runtimes sites need. A preset tunes the shop when
		// performance is on.
		if len(sites) > 0 {
			s.first.shop = s.id("web.site")
			changes = append(changes, create("web.site", owned, fields{
				"name": "shop", "stack": "php", "domains": []fields{{"name": "shop." + domain}},
			}).withID(s.first.shop))
		}
	}
	return changeSet{Title: "Add " + slug, Changes: changes}
}

// firstAccountExtras are what one account has that few do: its first
// site's performance work, an archive of it and a certificate bought for
// its shop, each in a change set of its own, as each is someone's request.
func (s *seeding) firstAccountExtras() []changeSet {
	f := s.first
	if f.id == "" {
		return nil
	}
	owned := &scope{Level: "account", ID: f.id}
	var sets []changeSet
	if len(f.sites) > 0 && s.has("performance") {
		site := f.sites[0]
		tune := changeSet{Title: "Tune " + f.slug + "'s sites", Changes: []change{
			create("performance.image_optimization", owned, fields{"site": site, "schedule": "off"}),
			create("performance.capacity_test", owned, fields{"site": site}),
			create("performance.comparison", owned, fields{"source": "manual", "target": site, "title": "Raise PHP workers from 5 to 8"}),
			create("performance.object_cache", owned, fields{"site": site, "engine": "valkey"}),
		}}
		if f.shop != "" {
			tune.Changes = append(tune.Changes, create("performance.preset", owned, fields{"site": f.shop, "app": "wordpress"}))
		}
		sets = append(sets, tune)
	}
	if s.has("backups") {
		sets = append(sets, changeSet{Title: "Archive " + f.slug, Changes: []change{
			create("backups.archive", owned, fields{"description": "Before the move"}),
		}})
	}
	if f.shop != "" {
		name := "shop." + f.domain
		chain, key := boughtCertificate(name)
		sets = append(sets, changeSet{Title: "Upload " + f.slug + "'s shop certificate", Changes: []change{
			create("web.certificate", owned, fields{"name": name, "chain": chain}).withSecrets(map[string]string{"key": key}),
		}})
	}
	return sets
}

// boughtCertificate makes a certificate for a name and its key, in PEM,
// as one bought from an authority would come: a site's own, valid now and
// for a year. Who signed it doesn't matter to the panel, which serves it
// as it is.
func boughtCertificate(name string) (chain, key string) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &priv.PublicKey, priv)
	if err != nil {
		panic(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

// brandTheme is a hosting company's theme: the compact built-in one under
// a name of its own.
func brandTheme() json.RawMessage {
	t := theme.Compact()
	t.ID, t.Name = "brightweb", "Brightweb"
	data, err := json.Marshal(t)
	if err != nil {
		panic(err)
	}
	return data
}

// describe says what the data is, from the change sets of an account that
// is like the others.
func (s *seeding) describe(sample changeSet) string {
	counts := map[string]int{}
	for _, c := range sample.Changes {
		counts[c.Kind]++
	}
	var parts []string
	for _, d := range descriptions {
		n := counts[d.kind]
		delete(counts, d.kind)
		switch {
		case d.one == "":
		case n == 1:
			parts = append(parts, d.one)
		case n > 1:
			parts = append(parts, fmt.Sprintf("%d %s", n, d.many))
		}
	}
	left := make([]string, 0, len(counts))
	for kind := range counts {
		left = append(left, kind)
	}
	slices.Sort(left)
	for _, kind := range left {
		parts = append(parts, fmt.Sprintf("%d %s", counts[kind], kind))
	}
	text := fmt.Sprintf("%d admins and %d accounts", s.data.Admins, s.data.Accounts)
	if len(parts) > 0 {
		text += ", each with " + joinAnd(parts)
	}
	if s.first.shop != "" {
		text += ", the first with a PHP shop besides"
	}
	return text + ", and the server-wide resources of the modules that are on"
}

// descriptions name an account's resources, in the order they're told.
var descriptions = []struct{ kind, one, many string }{
	{"core.account", "", ""},
	{"core.user", "an owner", "users"},
	{"hosting.customer", "a hosting plan", "hosting plans"},
	{"web.site", "a site", "sites"},
	{"dns.zone", "a DNS zone", "DNS zones"},
	{"dns.record", "a DNS record", "DNS records"},
	{"mail.domain", "a mail domain", "mail domains"},
	{"mail.mailbox", "a mailbox", "mailboxes"},
	{"mail.alias", "an alias", "aliases"},
	{"mail.filter", "a mail filter", "mail filters"},
	{"mail.autoresponder", "an autoresponder", "autoresponders"},
	{"mail.app_password", "an app password", "app passwords"},
	{"databases.database", "a database", "databases"},
	{"databases.user", "a database user", "database users"},
	{"files.sftp_user", "an SFTP user", "SFTP users"},
	{"files.shell", "SSH access", ""},
	{"monitoring.check", "a site check", "site checks"},
	{"monitoring.site_analytics", "site analytics", ""},
	{"performance.profile", "a performance profile", "performance profiles"},
	{"ai.access", "an assistant allowance", "assistant allowances"},
}

func joinAnd(parts []string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// newSeeding reads what the change sets need from the panel: the kinds'
// prefixes, the modules that are on, the signed-in user, the disks nothing
// uses and an API the assistant speaks. With backups on it also makes the
// backup key, which an admin confirms by typing it back.
func newSeeding(ctx context.Context, p *panel, d Data) (*seeding, error) {
	s := &seeding{data: d, prefixes: map[string]string{}}
	var kinds struct {
		Kinds []struct {
			Name   string `json:"name"`
			Prefix string `json:"prefix"`
		} `json:"kinds"`
	}
	if err := p.getJSON(ctx, "/api/v1/kinds", &kinds); err != nil {
		return nil, err
	}
	for _, k := range kinds.Kinds {
		s.prefixes[k.Name] = k.Prefix
	}
	modules, err := p.modules(ctx)
	if err != nil {
		return nil, err
	}
	s.on = onSet(modules)
	var session struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := p.getJSON(ctx, "/api/v1/session", &session); err != nil {
		return nil, err
	}
	s.developer = session.User.ID
	if s.has("storage") {
		var inventory struct {
			Disks []struct {
				Serial    string `json:"serial"`
				System    bool   `json:"system"`
				Available bool   `json:"available"`
			} `json:"disks"`
		}
		if err := p.getJSON(ctx, "/api/v1/storage/inventory", &inventory); err != nil {
			return nil, err
		}
		for _, disk := range inventory.Disks {
			if disk.Available && !disk.System && disk.Serial != "" {
				s.disks = append(s.disks, disk.Serial)
			}
		}
	}
	if s.has("ai") {
		t, err := providerType(ctx, p)
		if err != nil {
			return nil, err
		}
		s.providerType = t
	}
	if s.has("backups") {
		if err := makeBackupKey(ctx, p); err != nil {
			return nil, fmt.Errorf("making the backup key: %w", err)
		}
	}
	return s, nil
}

// providerType is the first of the APIs the assistant lists that it speaks
// itself, rather than through an add-on, which racksail dev has none of.
func providerType(ctx context.Context, p *panel) (string, error) {
	var answer struct {
		Types []struct {
			Type  string `json:"type"`
			Addon string `json:"addon"`
		} `json:"types"`
	}
	if err := p.getJSON(ctx, "/api/v1/ai/provider-types", &answer); err != nil {
		return "", err
	}
	for _, t := range answer.Types {
		if t.Addon == "" && t.Type != "" {
			return t.Type, nil
		}
	}
	return "", errors.New("the assistant lists no API it speaks itself, so no model provider can be set up")
}

// makeBackupKey makes the key backups are encrypted to and confirms it.
func makeBackupKey(ctx context.Context, p *panel) error {
	body, err := p.post(ctx, "/api/v1/backups/key/ceremony", struct{}{})
	if err != nil {
		return err
	}
	var ceremony struct {
		Ceremony string `json:"ceremony"`
		Key      string `json:"key"`
	}
	if err := json.Unmarshal(body, &ceremony); err != nil {
		return err
	}
	_, err = p.post(ctx, "/api/v1/backups/key/ceremony/"+ceremony.Ceremony+"/confirm", fields{"key": ceremony.Key})
	return err
}

// seed puts the data in, stage by stage, waiting for the panel to carry
// each out, and says what went in.
func seed(ctx context.Context, p *panel, d Data) (string, error) {
	s, err := newSeeding(ctx, p, d)
	if err != nil {
		return "", err
	}
	stages := s.stages()
	sets := 0
	for _, stage := range stages {
		var taken []takenSet
		for _, set := range stage {
			body, err := p.post(ctx, "/api/v1/changesets", set)
			if err != nil {
				return "", fmt.Errorf("%s: %w", set.Title, err)
			}
			var cs struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(body, &cs); err != nil || cs.ID == "" {
				return "", fmt.Errorf("%s: the panel answered without the change set's ID: %s", set.Title, snippet(body))
			}
			taken = append(taken, takenSet{id: cs.ID, title: set.Title})
			sets++
		}
		if err := p.waitIdle(ctx, workTimeout); err != nil {
			return "", err
		}
		if err := carriedOut(ctx, p, taken); err != nil {
			return "", err
		}
	}
	description := d.String()
	if d.Accounts > 1 {
		description = s.describe(s.account(2))
	}
	log.Printf("  carried out %d change sets in %d stages: %s", sets, len(stages), description)
	return description, nil
}

// takenSet is a change set the panel took, which carriedOut checks.
type takenSet struct{ id, title string }

// carriedOut checks that the panel carried out every change set it took. A
// change set that failed leaves the data short of what the report says it
// holds, and its kinds perhaps empty.
func carriedOut(ctx context.Context, p *panel, sets []takenSet) error {
	var failed []string
	for _, set := range sets {
		var cs struct {
			State string `json:"state"`
			Error string `json:"error"`
		}
		if err := p.getJSON(ctx, "/api/v1/changesets/"+url.PathEscape(set.id), &cs); err != nil {
			return err
		}
		if cs.State != "applied" {
			failed = append(failed, fmt.Sprintf("%s, %s: %s", set.title, cmp.Or(cs.State, "in no state"), cmp.Or(cs.Error, "the panel didn't say why")))
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the panel didn't carry out %d of the data's change sets: %s", len(failed), strings.Join(failed, "; "))
	}
	return nil
}

// failedJob is a job that failed while the modules came on and the data
// went in, such as an archive the data asked for that couldn't be made,
// though its change set was carried out.
type failedJob struct {
	ID, Type, Title string
	Resource        string
	Error           string
	// Logged is the error racksail dev logged for the job, when it failed
	// through one of the panel's own, which the job doesn't show (joblog.go).
	Logged string
}

func (j failedJob) String() string {
	s := j.Title + " (" + j.Type
	if j.Resource != "" {
		s += " of " + j.Resource
	}
	return s + ", " + j.ID + "): " + j.Error
}

// failedJobs lists the jobs that failed. The panel started on a fresh data
// directory, so every job it has is the scenario's.
func failedJobs(ctx context.Context, p *panel) ([]failedJob, error) {
	var out []failedJob
	query := url.Values{"state": {"failed"}, "limit": {"1000"}}
	for {
		var page struct {
			Jobs []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Title    string `json:"title"`
				Resource string `json:"resource"`
				Error    struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"jobs"`
			Next string `json:"next"`
		}
		if err := p.getJSON(ctx, "/api/v1/jobs?"+query.Encode(), &page); err != nil {
			return nil, err
		}
		for _, j := range page.Jobs {
			out = append(out, failedJob{ID: j.ID, Type: j.Type, Title: j.Title, Resource: j.Resource, Error: cmp.Or(j.Error.Message, "the panel didn't say why")})
		}
		if page.Next == "" {
			return out, nil
		}
		query.Set("cursor", page.Next)
	}
}

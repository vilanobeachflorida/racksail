package network

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// gameModule serves a game on a port its manifest names, which the
// firewall opens while it is active, that is while a server of it exists.
type gameModule struct{ modules.Base }

type gameSpec struct {
	Name string `json:"name" minLength:"1"`
}

var gameKind = store.Define[gameSpec, store.Status](store.KindInfo{
	Name: "game.server", Prefix: "gamesrv", Scope: store.ScopeServer, Title: "Game server", Plural: "servers",
	Description: "A game server.",
})

func newGame() *gameModule {
	return &gameModule{modules.NewBase([]byte(`id: game
name: Game
description: Game servers, for tests.
version: 0.1.0
license: AGPL-3.0-or-later
category: operations
dependencies: {}
profiles: [all-in-one]
hardware: {arch: [amd64, arm64]}
cost: {idleMemoryMB: 1, activeMemoryMB: 2, diskMB: 1}
upstream: []
ports: [{port: 25565, protocol: tcp, description: Players}]
`))}
}

func (g *gameModule) Kinds() []store.Kind { return []store.Kind{gameKind} }

// open lists what the firewall's status says is open, as source protocol/ports.
func openPorts(fw *store.Object[FirewallSpec, FirewallStatus]) []string {
	var out []string
	for _, o := range fw.Status.Open {
		out = append(out, o.Source+" "+o.Protocol+"/"+o.Ports)
	}
	return out
}

func TestModulePortsOpenWhileTheyreActive(t *testing.T) {
	e, _ := started(t, modulestest.Options{}, newGame())
	ctx := context.Background()
	fw := firewallOf(t, e)
	open := openPorts(fw)
	if !slices.Contains(open, "core tcp/22") || !slices.Contains(open, "core tcp/8443") || slices.Contains(open, "module tcp/25565") {
		t.Errorf("open = %v", open)
	}
	ruleset := func() string {
		r, _ := e.Machine.Backend().Firewall.Ruleset(ctx)
		return string(r)
	}
	if strings.Contains(ruleset(), "dport 25565 ") {
		t.Errorf("a port no active module needs is open:\n%s", ruleset())
	}

	// On but unused, the module needs nothing open.
	e.TurnOn(t, "game")
	e.RequireState(t, "game", modules.StateOn)
	e.Settle(t)
	if strings.Contains(ruleset(), "dport 25565 ") {
		t.Errorf("the port of a module that is on but not active is open:\n%s", ruleset())
	}

	// A server makes it active, and its port opens.
	cs := e.MustApply(t, changeset.Request{Title: "A game server", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: gameKind.Name(), Scope: store.ServerScope(), Spec: spec(t, gameSpec{Name: "survival"}),
	}}})
	e.RequireState(t, "game", modules.StateActive)
	waitFor(t, "the module's port to open", func() bool {
		return strings.Contains(ruleset(), `tcp dport 25565 accept comment "Game Players"`) &&
			slices.Contains(openPorts(firewallOf(t, e)), "module tcp/25565")
	})

	// Without a server it is on but no longer active, and the port closes.
	var id store.ID
	for _, c := range cs.Changes {
		id = c.ID
	}
	e.MustApply(t, changeset.Request{Title: "No game server", Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: gameKind.Name(), ID: id}}})
	e.RequireState(t, "game", modules.StateOn)
	waitFor(t, "the module's port to close", func() bool {
		return !strings.Contains(ruleset(), "dport 25565 ") && !slices.Contains(openPorts(firewallOf(t, e)), "module tcp/25565")
	})
}

// patch registers a system hook of the firewall's point that patches the
// policy as fn does, and returns what applying the firewall then did.
func patched(t *testing.T, override bool, fn func(p *system.FirewallPolicy)) (*hooks.PatchResult, error) {
	t.Helper()
	reg := hooks.NewRegistry()
	if err := reg.DeclareConfig(rulesetService()); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(hooks.Registration{
		Point: PointRuleset, Kind: hooks.System, Owner: "addon:guard", Override: override,
		OnConfig: func(ctx context.Context, cp *hooks.ConfigPatch) error {
			var p system.FirewallPolicy
			if err := decodeDoc(cp.Config, &p); err != nil {
				return err
			}
			fn(&p)
			doc, err := toDoc(p)
			cp.Config = doc
			return err
		},
	}); err != nil {
		t.Fatal(err)
	}
	c := sampleConfig()
	policy, _ := c.firewallPolicy(firewallInputs{PanelPort: 8443, Accounts: map[store.ID]accountUser{"acct_01j9x3acme": {UID: 20001, Slug: "acme"}}})
	policy.Rules = append(policy.Rules, system.CustomRule{Action: "drop", Comment: "Scanner", From: []string{"192.0.2.66"}})
	doc, err := toDoc(policy)
	if err != nil {
		t.Fatal(err)
	}
	runner := &hooks.Runner{Registry: reg}
	return runner.PatchConfig(context.Background(), "nftables", "ruleset", doc)
}

// Hooks of the firewall's point make it stricter; whatever lets more in
// needs core.override.
func TestFirewallHooksCantOpenItWithoutOverride(t *testing.T) {
	looser := map[string]func(p *system.FirewallPolicy){
		"opens a port": func(p *system.FirewallPolicy) {
			p.Open = append(p.Open, system.PortRule{Protocol: "tcp", Ports: []string{"3306"}})
		},
		"allows an address":     func(p *system.FirewallPolicy) { p.AllowFrom = append(p.AllowFrom, "192.0.2.9") },
		"forgives a denied one": func(p *system.FirewallPolicy) { p.DenyFrom = nil },
		"drops a ban set":       func(p *system.FirewallPolicy) { p.Bans = p.Bans[1:] },
		"stops blocking":        func(p *system.FirewallPolicy) { p.BlockSets = nil },
		"forwards a port": func(p *system.FirewallPolicy) {
			p.Forwards = append(p.Forwards, system.PortForward{Protocol: "tcp", Ports: "3389", Address: "10.64.0.9"})
		},
		"routes an interface": func(p *system.FirewallPolicy) { p.Forward = append(p.Forward, system.ForwardRule{In: "wg0"}) },
		"adds an accepting rule": func(p *system.FirewallPolicy) {
			p.Rules = append(p.Rules, system.CustomRule{Action: "accept", Comment: "all"})
		},
		"drops a dropping rule": func(p *system.FirewallPolicy) {
			p.Rules = slices.DeleteFunc(p.Rules, func(r system.CustomRule) bool { return r.Action == "drop" })
		},
		"lets a bridge reach a port": func(p *system.FirewallPolicy) {
			p.Services = append(p.Services, system.InterfaceRule{Interface: "rsbr1", Protocol: "tcp", Ports: []string{"22"}})
		},
		"drops the rate limits": func(p *system.FirewallPolicy) { p.RateLimits = nil },
		"raises a rate limit":   func(p *system.FirewallPolicy) { p.RateLimits[0].Rate *= 10 },
		"raises a burst":        func(p *system.FirewallPolicy) { p.RateLimits[0].Burst = 100 },
		"frees an isolated bridge": func(p *system.FirewallPolicy) {
			p.Isolated = nil
		},
		"lets everyone reach what an engine forwards": func(p *system.FirewallPolicy) { p.Published = nil },
		"lets another network reach what an engine forwards": func(p *system.FirewallPolicy) {
			p.Published = append(p.Published, system.PortRule{Protocol: "udp", Ports: []string{"9987"}, From: []string{"192.0.2.0/24"}})
		},
	}
	for name, fn := range looser {
		res, err := patched(t, false, fn)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Applied) != 0 || len(res.Refused) != 1 || res.Refused[0].Code != hooks.ErrInvariant.Code {
			t.Errorf("a hook that %s without core.override: applied %+v, refused %+v", name, res.Applied, res.Refused)
		}
		if res, err := patched(t, true, fn); err != nil || len(res.Applied) != 1 || len(res.Applied[0].Loosened) == 0 {
			t.Errorf("a hook that %s with core.override: %+v, %v", name, res, err)
		}
	}
	stricter := map[string]func(p *system.FirewallPolicy){
		"denies an address": func(p *system.FirewallPolicy) { p.DenyFrom = append(p.DenyFrom, "192.0.2.10") },
		"adds a dropping rule": func(p *system.FirewallPolicy) {
			p.Rules = append(p.Rules, system.CustomRule{Action: "drop", Comment: "x", From: []string{"192.0.2.11"}})
		},
		"lowers a rate limit": func(p *system.FirewallPolicy) { p.RateLimits[0].Rate = 1 },
		"adds a rate limit": func(p *system.FirewallPolicy) {
			p.RateLimits = append(p.RateLimits, system.RateLimit{Protocol: "tcp", Port: 25, Rate: 5, Per: "minute"})
		},
		"closes a port": func(p *system.FirewallPolicy) { p.Open = p.Open[:len(p.Open)-1] },
		"takes an accepting one": func(p *system.FirewallPolicy) {
			p.Rules = slices.DeleteFunc(p.Rules, func(r system.CustomRule) bool { return r.Action == "accept" })
		},
	}
	for name, fn := range stricter {
		res, err := patched(t, false, fn)
		if err != nil || len(res.Applied) != 1 || len(res.Refused) != 0 {
			t.Errorf("a hook that %s: %+v, %v", name, res, err)
		}
	}
	// Putting an accepting rule ahead of one that drops lets in what it
	// dropped.
	before := []any{map[string]any{"action": "drop", "comment": "a"}, map[string]any{"action": "accept", "comment": "b"}}
	after := []any{before[1], before[0]}
	if !rulesLooser(before, after) || rulesLooser(before, before) {
		t.Error("the order of rules isn't held")
	}
	// Taking away a published rule that lets everyone in holds its port to
	// the networks the others name, which lets nothing more through.
	held := map[string]any{"protocol": "tcp", "ports": []any{"8920"}, "from": []any{"192.168.1.0/24"}}
	everyone := map[string]any{"protocol": "tcp", "ports": []any{"8920"}, "to": []any{"203.0.113.10"}}
	if publishedLooser([]any{held, everyone}, []any{held}) || publishedLooser([]any{held}, []any{held}) {
		t.Error("holding an engine's port to fewer senders counts as letting more in")
	}
	if !publishedLooser([]any{held, everyone}, []any{everyone}) {
		t.Error("letting everyone reach a held port isn't looser")
	}
}

// A container engine forwards what reaches a port it publishes into the
// container, past the input chain, so an opening that lets only some
// networks reach its port holds what the engine forwards to them too,
// with the openings of the same port that let others in. What the engine
// forwards for other ports goes on once the incoming chain lets it.
func TestOpeningsHoldWhatEnginesForward(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	firewall, err := capabilities.Firewall.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	ruleset := func() string {
		r, _ := e.Machine.Backend().Firewall.Ruleset(ctx)
		return string(r)
	}
	open := func(owner capabilities.Owner, openings ...capabilities.FirewallOpening) {
		t.Helper()
		changes, err := firewall.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: owner, Openings: openings})
		if err != nil {
			t.Fatal(err)
		}
		e.MustApply(t, changeset.Request{Title: "Open " + string(owner.ID), Changes: changes})
	}
	lan := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")}
	media := capabilities.Owner{ID: store.NewID("app"), Kind: "containers.app", Scope: store.ServerScope()}
	open(media,
		capabilities.FirewallOpening{Name: "jellyfin-8920-tcp", Protocol: "tcp", Port: 8920, From: lan, Description: "Port 8920/tcp of the app jellyfin"},
		capabilities.FirewallOpening{Name: "jellyfin-1900-udp", Protocol: "udp", Port: 1900, Description: "Port 1900/udp of the app jellyfin"},
	)
	waitFor(t, "the published chain", func() bool { return strings.Contains(ruleset(), "chain published {") })
	text := ruleset()
	chain := text[strings.Index(text, "chain published {"):]
	chain = chain[:strings.Index(chain, "\t}\n")]
	for _, want := range []string{
		`ip saddr { 192.168.1.0/24 } meta l4proto tcp ct original proto-dst 8920 accept comment "jellyfin-8920-tcp"`,
		`meta l4proto tcp ct original proto-dst 8920 drop comment "jellyfin-8920-tcp"`,
	} {
		if !strings.Contains(chain, want) {
			t.Errorf("the published chain lacks %q:\n%s", want, chain)
		}
	}
	if strings.Contains(chain, "1900") {
		t.Errorf("a port open to everyone is held all the same:\n%s", chain)
	}
	if !strings.Contains(text, "ct status dnat jump incoming\n\t\tct status dnat jump published\n\t\tct status dnat accept") {
		t.Errorf("what engines forward skips the openings:\n%s", text)
	}
	// Ports that aren't open are published on the loopback address, which
	// an engine may forward what another machine sends to as well; that
	// never goes on, whoever sent it.
	if !strings.Contains(text, "ct status dnat meta nfproto ipv4 ct original ip daddr 127.0.0.0/8 drop\n"+
		"\t\tct status dnat meta nfproto ipv6 ct original ip6 daddr ::1 drop\n\t\tct status dnat jump incoming") {
		t.Errorf("what engines forward from the loopback address goes on:\n%s", text)
	}
	// The server's own input chain holds the port to the same network, for
	// what reaches it without a forward.
	if !strings.Contains(text, `ip saddr { 192.168.1.0/24 } tcp dport 8920 accept comment "jellyfin-8920-tcp"`) {
		t.Errorf("the opening isn't in the input chain:\n%s", text)
	}

	// Another owner opening the same port to everyone on one address lets
	// everyone in there, and the held port stays held elsewhere.
	public := capabilities.Owner{ID: store.NewID("app"), Kind: "containers.app", Scope: store.ServerScope()}
	open(public, capabilities.FirewallOpening{
		Name: "public-8920-tcp", Protocol: "tcp", Port: 8920, To: []netip.Addr{netip.MustParseAddr("203.0.113.10")}, Description: "Port 8920/tcp of the app public",
	})
	want := `meta nfproto ipv4 ct original ip daddr { 203.0.113.10 } meta l4proto tcp ct original proto-dst 8920 accept comment "public-8920-tcp"`
	waitFor(t, "the public opening in the published chain", func() bool { return strings.Contains(ruleset(), want) })
	text = ruleset()
	if strings.Index(text, want) > strings.Index(text, `ct original proto-dst 8920 drop`) {
		t.Errorf("a connection the public opening lets in is dropped first:\n%s", text)
	}

	// Once the openings that hold the port close, the chain goes.
	for _, owner := range []capabilities.Owner{media, public} {
		changes, err := firewall.Close(ctx, e.Store, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		e.MustApply(t, changeset.Request{Title: "Close " + string(owner.ID), Changes: changes})
	}
	waitFor(t, "the published chain to go", func() bool { return !strings.Contains(ruleset(), "chain published") })
}

func netipAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

// lockoutActor is an admin connected from an address of KP, as the
// simulated registries' lists have it.
func lockoutActor(e *modulestest.Env) *auth.Actor {
	a := *e.Admin
	a.IP = "198.19.0.5"
	return &a
}

func TestChangesThatShutOutWhoeverMakesThemAreRefused(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	admin := lockoutActor(e)
	fw := firewallOf(t, e)
	update := func(next FirewallSpec) error {
		_, err := e.Submit(t, changeset.Request{Actor: admin, Title: "Change the firewall", Changes: []changeset.Change{{
			Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next),
		}}})
		return err
	}
	// Before the countries' lists are there, blocking one can't be checked.
	next := fw.Spec
	next.Countries = []string{"RU"}
	if err := update(next); !ErrCountriesUnknown.Is(err) {
		t.Errorf("blocking a country before the lists are there = %v", err)
	}
	e.MustApply(t, changeset.Request{Title: "Download", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Firewall.Name(), ID: fw.ID, Action: ActionRefreshCountries}}})
	fw = firewallOf(t, e)

	next = fw.Spec
	next.Deny = []string{"198.19.0.0/22"}
	if err := update(next); !ErrLockout.Is(err) {
		t.Errorf("denying the network the admin is in = %v", err)
	}
	next = fw.Spec
	next.Countries = []string{"RU", "KP"}
	if err := update(next); !ErrLockoutCountry.Is(err) {
		t.Errorf("blocking the country the admin is in = %v", err)
	}
	next.Countries = []string{"RU"}
	if err := update(next); err != nil {
		t.Errorf("blocking another country = %v", err)
	}
	// With the address on the allow list, its country can be blocked.
	fw = firewallOf(t, e)
	next = fw.Spec
	next.Allow = []string{"198.19.0.5"}
	next.Countries = []string{"RU", "KP"}
	if err := update(next); err != nil {
		t.Errorf("blocking the country of an allowed address = %v", err)
	}
	// Refreshing the lists blocks the countries again, which the allow list
	// keeps the admin out of; without it, the refresh is refused.
	fw = firewallOf(t, e)
	refresh := func() error {
		_, err := e.Submit(t, changeset.Request{Actor: admin, Title: "Refresh", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Firewall.Name(), ID: fw.ID, Action: ActionRefreshCountries}}})
		return err
	}
	if err := refresh(); err != nil {
		t.Errorf("refreshing with the admin allowed = %v", err)
	}
	next = fw.Spec
	next.Allow = nil
	e.MustApply(t, changeset.Request{Title: "Forget the allow list", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next)}}})
	fw = firewallOf(t, e)
	if err := refresh(); !ErrLockoutCountry.Is(err) {
		t.Errorf("refreshing what blocks the admin = %v", err)
	}
	// Banning by hand the admin's own address, or a network it is in.
	for _, addr := range []string{"198.19.0.5", "198.19.0.0/16"} {
		_, err := e.Submit(t, changeset.Request{Actor: admin, Title: "Ban", Changes: []changeset.Change{{
			Op: changeset.OpAction, Kind: Firewall.Name(), ID: fw.ID, Action: ActionBan, Input: spec(t, BanInput{Address: addr}),
		}}})
		if !ErrLockout.Is(err) {
			t.Errorf("banning %s = %v", addr, err)
		}
	}
	if _, err := e.Submit(t, changeset.Request{Actor: admin, Title: "Ban", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: Firewall.Name(), ID: fw.ID, Action: ActionBan, Input: spec(t, BanInput{Address: "203.0.113.66"}),
	}}}); err != nil {
		t.Errorf("banning another address = %v", err)
	}
}

// Every plan that applies the firewall again fills the set of blocked
// countries again, which applying it empties, before the copy that loads
// at boot is saved.
func TestEveryFirewallPlanKeepsTheCountriesBlocked(t *testing.T) {
	e, m := started(t, modulestest.Options{})
	ctx := context.Background()
	fw := firewallOf(t, e)
	e.MustApply(t, changeset.Request{Title: "Download", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Firewall.Name(), ID: fw.ID, Action: ActionRefreshCountries}}})
	next := firewallOf(t, e).Spec
	next.Countries = []string{"RU"}
	e.MustApply(t, changeset.Request{Title: "Block", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next)}}})
	blocked := func() int {
		v4, _ := e.Machine.Backend().Firewall.Elements(ctx, system.FirewallSet("block_countries", false))
		return len(v4)
	}
	waitFor(t, "the country to be blocked", func() bool { return blocked() > 0 })

	p, err := m.planFirewall(ctx, e.Store)
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, s := range p.steps {
		ops = append(ops, s.Op)
	}
	apply, sync, persist := slices.Index(ops, agent.ApplyFirewall.Name()), slices.Index(ops, SyncCountrySets.Name()), slices.Index(ops, agent.PersistFirewall.Name())
	if apply < 0 || sync < apply || persist < sync {
		t.Errorf("the firewall's plan = %v", ops)
	}

	// An address that changes the ruleset, as an opening naming it does,
	// applies the firewall again; the countries stay blocked, in the boot
	// copy too.
	firewall, _ := capabilities.Firewall.Get(e.Capabilities)
	owner := capabilities.Owner{ID: store.NewID("app"), Kind: "containers.app", Scope: store.ServerScope()}
	openings, err := firewall.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: owner, Openings: []capabilities.FirewallOpening{
		{Name: "web", Protocol: "tcp", Port: 8080, Description: "The app"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Open", Changes: openings})
	ruleset, _ := e.Machine.Backend().Firewall.Ruleset(ctx)
	if !strings.Contains(string(ruleset), "dport 8080") {
		t.Fatalf("the opening wasn't applied:\n%s", ruleset)
	}
	if blocked() == 0 {
		t.Error("applying the firewall for an opening left the countries unblocked")
	}
	saved, err := e.Machine.Backend().Files.ReadFile(ctx, system.FirewallBootFile, 1<<20)
	if err != nil || !strings.Contains(string(saved), "198.19.176.0/20") {
		t.Errorf("the boot copy lacks the countries: %v", err)
	}

	// Blocking them again reads the networks worked out the first time,
	// not the registries' lists.
	if err := e.Machine.Backend().Files.Remove(ctx, countryCacheFile); err != nil {
		t.Fatal(err)
	}
	res, err := SyncCountrySets.Call(ctx, e.Agent, SyncCountrySetsInput{Countries: []string{"RU"}}, agent.CallOptions{})
	if err != nil || res.Blocked["RU"] == 0 {
		t.Errorf("blocking again without the lists = %+v, %v", res, err)
	}
	var kept countryBlocked
	data, _ := e.Machine.Backend().Files.ReadFile(ctx, countryBlockedFile, 1<<20)
	if json.Unmarshal(data, &kept) != nil || !slices.Equal(kept.Countries, []string{"RU"}) || len(kept.V4) == 0 {
		t.Errorf("the networks kept = %s", data)
	}
}

// A forward never takes what SSH or the panel answer, nor what another
// forward already takes.
func TestForwardsKeepToTheirOwnPorts(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	fw := firewallOf(t, e)
	update := func(forwards ...Forward) error {
		next := fw.Spec
		next.Forwards = forwards
		_, err := e.Submit(t, changeset.Request{Title: "Forward", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next)}}})
		return err
	}
	if err := update(Forward{Name: "VM SSH", Protocol: "tcp", Ports: "20-30", Address: "10.64.0.9"}); !ErrForwardReserved.Is(err) {
		t.Errorf("forwarding SSH's port = %v", err)
	}
	if err := update(Forward{Name: "VM panel", Protocol: "tcp", Ports: "8443", Address: "10.64.0.9"}); !ErrForwardReserved.Is(err) {
		t.Errorf("forwarding the panel's port = %v", err)
	}
	if err := update(Forward{Name: "DNS", Protocol: "udp", Ports: "22", Address: "10.64.0.9"}); err != nil {
		t.Errorf("forwarding UDP on SSH's port number = %v", err)
	}
	if err := update(Forward{Name: "A", Protocol: "tcp", Ports: "8000-8100", Address: "10.64.0.9"}, Forward{Name: "B", Protocol: "tcp", Ports: "8100", Address: "10.64.0.10"}); !ErrForwardTaken.Is(err) {
		t.Errorf("two forwards of one port = %v", err)
	}
	// Forwards of one port to different addresses of the server are two.
	if err := update(
		Forward{Name: "A", Protocol: "tcp", Ports: "8000", Address: "10.64.0.9", To: []string{"203.0.113.10"}},
		Forward{Name: "B", Protocol: "tcp", Ports: "8000", Address: "10.64.0.10", To: []string{"203.0.113.11"}},
	); err != nil {
		t.Errorf("forwards for different addresses = %v", err)
	}
	// A forward names addresses of the family it sends to.
	if err := update(Forward{Name: "C", Protocol: "tcp", Ports: "9000", Address: "10.64.0.10", To: []string{"2001:db8::10"}}); !i18n.ErrInvalid.Is(err) {
		t.Errorf("a forward to IPv4 for an IPv6 address = %v", err)
	}
	// An opening's forward is held to the same.
	firewall, _ := capabilities.Firewall.Get(e.Capabilities)
	owner := capabilities.Owner{ID: store.NewID("vm"), Kind: "vms.machine", Scope: store.ServerScope()}
	openings, err := firewall.Open(ctx, e.Store, capabilities.OpeningsRequest{Owner: owner, Openings: []capabilities.FirewallOpening{
		{Name: "web", Protocol: "tcp", Port: 8000, Forward: &capabilities.PortForward{Address: netipAddr("10.64.0.11")}, Description: "Web"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit(t, changeset.Request{Title: "Open", Changes: openings}); !ErrForwardTaken.Is(err) {
		t.Errorf("an opening forwarding a port a forward takes = %v", err)
	}
}

// What the edge serves at a port in place of a name is reached at that port
// alone, so no forward takes it from there, while one for another of the
// server's addresses, such as a VM's own, leaves it be. What gives such
// ports out sees the firewall's forwards with every other opening.
func TestForwardsLeaveAppsTheirPorts(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	ctx := context.Background()
	fw := firewallOf(t, e)
	update := func(forwards ...Forward) error {
		next := firewallOf(t, e).Spec
		next.Forwards = forwards
		cs, err := e.Submit(t, changeset.Request{Title: "Forward", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Firewall.Name(), ID: fw.ID, Spec: spec(t, next)}}})
		if err == nil && cs.State != changeset.StateApplied {
			t.Fatalf("the forwards ended %s: %s", cs.State, cs.Error)
		}
		return err
	}
	e.MustApply(t, changeset.Request{Title: "An app at a port", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: spec(t, AddressSpec{
			Address: "192.0.2.30", Prefix: 24, Interface: "enp9s0", External: true, Role: capabilities.AddressDedicated, Owner: e.Account(t).ID,
		})},
		{Op: changeset.OpCreate, Kind: Opening.Name(), Scope: store.ServerScope(), Spec: spec(t, OpeningSpec{
			Owner: store.NewID("pub"), OwnerKind: "core.publication", Openings: []capabilities.FirewallOpening{{Name: "https", Protocol: "tcp", Port: 62000, Description: "HTTPS"}},
		})},
	}})
	if err := update(Forward{Name: "Games", Protocol: "tcp", Ports: "61000-63000", Address: "10.64.0.9"}); !ErrForwardReserved.Is(err) || !strings.Contains(err.Error(), "port 62000") {
		t.Errorf("forwarding an app's port = %v", err)
	}
	if err := update(
		Forward{Name: "Calls", Protocol: "udp", Ports: "62000", Address: "10.64.0.9"},
		Forward{Name: "VM", Protocol: "tcp", Ports: "61000-63000", Address: "10.64.0.9", To: []string{"192.0.2.30"}},
	); err != nil {
		t.Errorf("forwarding it over UDP, and on a VM's address = %v", err)
	}
	openings, err := capabilities.Firewall.Get(e.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	all, err := openings.(capabilities.AllFirewallOpenings).AllOpenings(ctx, e.Store)
	if err != nil {
		t.Fatal(err)
	}
	got := all[fw.ID]
	if len(got) != 2 || got[0].Protocol != "udp" || got[0].Port != 62000 || got[0].ToPort != 0 || len(got[0].To) != 0 ||
		got[1].Port != 61000 || got[1].ToPort != 63000 || !slices.Equal(got[1].To, []netip.Addr{netipAddr("192.0.2.30")}) || got[1].Forward == nil {
		t.Errorf("the firewall's forwards among the openings = %+v", got)
	}
}

// What an account's resource opens to every address is open on the
// addresses the account is reached at, its own when it has some and the
// shared ones otherwise, never on another account's; what the server's
// own resources open stays open on every address.
func TestTenantOpeningsStayOnTheirAddresses(t *testing.T) {
	acme, globex := store.ID("acct_acme"), store.ID("acct_globex")
	opening := func(id string, owner store.ID, port uint16, to ...netip.Addr) *store.Object[OpeningSpec, OpeningStatus] {
		return obj(Opening, id, OpeningSpec{Owner: owner, OwnerKind: "containers.app", Openings: []capabilities.FirewallOpening{
			{Name: "app", Protocol: "tcp", Port: port, To: to, Description: string(owner)},
		}})
	}
	c := &netConfig{
		addresses: []*store.Object[AddressSpec, AddressStatus]{
			obj(Address, "01s", AddressSpec{Address: "203.0.113.10", Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared}),
			obj(Address, "01s6", AddressSpec{Address: "2001:db8::10", Prefix: 64, Interface: "eth0", Role: capabilities.AddressShared}),
			obj(Address, "01d", AddressSpec{Address: "10.0.0.11", Public: "198.51.100.11", Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated, Owner: acme}),
		},
		openings: []*store.Object[OpeningSpec, OpeningStatus]{
			opening("01a", "app_acme", 25565),
			opening("01b", "app_globex", 8080),
			opening("01c", "app_named", 8081, netip.MustParseAddr("198.51.100.11")),
			opening("01d", "mod_server", 9000),
			opening("01e", "app_unknown", 9001),
		},
		owners: map[store.ID]ownerInfo{
			"app_acme":   {Scope: store.AccountScope(acme)},
			"app_globex": {Scope: store.AccountScope(globex)},
			"app_named":  {Scope: store.AccountScope(acme)},
			"mod_server": {Scope: store.ServerScope()},
		},
	}
	p, _ := c.firewallPolicy(firewallInputs{})
	to := map[string][]string{}
	for _, r := range p.Open {
		if len(r.Ports) == 1 {
			to[r.Ports[0]] = r.To
		}
	}
	for port, want := range map[string][]string{
		"25565": {"10.0.0.11"},
		"8080":  {"203.0.113.10", "2001:db8::10"},
		"8081":  {"10.0.0.11"},
		"9000":  nil,
		"9001":  nil,
	} {
		if !slices.Equal(to[port], want) {
			t.Errorf("port %s is open to %v, want %v", port, to[port], want)
		}
	}
	ruleset, err := p.Render()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ruleset), "10.0.0.11") || !strings.Contains(string(ruleset), "25565") {
		t.Errorf("the ruleset leaves out the account's own address:\n%s", ruleset)
	}
}

// An opening whose networks none of its addresses is reached from lets
// nobody in. It is left out, rather than failing the whole firewall, as an
// account's IPv6 networks would on an account reached at IPv4 addresses
// alone.
func TestOpeningsNobodyCanReachAreLeftOut(t *testing.T) {
	acme := store.ID("acct_acme")
	lan6 := netip.MustParsePrefix("2001:db8:1::/48")
	opening := func(id string, owner store.ID, o capabilities.FirewallOpening) *store.Object[OpeningSpec, OpeningStatus] {
		o.Protocol, o.Description = "tcp", string(owner)
		return obj(Opening, id, OpeningSpec{Owner: owner, OwnerKind: "containers.app", Openings: []capabilities.FirewallOpening{o}})
	}
	c := &netConfig{
		addresses: []*store.Object[AddressSpec, AddressStatus]{
			obj(Address, "01s", AddressSpec{Address: "203.0.113.10", Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared}),
			obj(Address, "01s6", AddressSpec{Address: "2001:db8::10", Prefix: 64, Interface: "eth0", Role: capabilities.AddressShared}),
			obj(Address, "01d", AddressSpec{Address: "10.0.0.11", Public: "198.51.100.11", Prefix: 24, Interface: "eth0", Role: capabilities.AddressDedicated, Owner: acme}),
		},
		openings: []*store.Object[OpeningSpec, OpeningStatus]{
			// The account is reached at its IPv4 address alone.
			opening("01a", "app_acme", capabilities.FirewallOpening{Name: "acme-57300-tcp", Port: 57300, From: []netip.Prefix{lan6}}),
			opening("01b", "app_server", capabilities.FirewallOpening{Name: "web-8443-tcp", Port: 8443, From: []netip.Prefix{lan6}, To: []netip.Addr{netip.MustParseAddr("203.0.113.10")}}),
			opening("01c", "vm_acme", capabilities.FirewallOpening{
				Name: "vm-2222-tcp", Port: 2222, From: []netip.Prefix{lan6}, To: []netip.Addr{netip.MustParseAddr("198.51.100.11")},
				Forward: &capabilities.PortForward{Address: netip.MustParseAddr("10.64.0.5"), Port: 22},
			}),
			// Both families on one side meet the other's.
			opening("01d", "app_both", capabilities.FirewallOpening{
				Name: "both-8920-tcp", Port: 8920, From: []netip.Prefix{lan6, netip.MustParsePrefix("192.168.1.0/24")},
				To: []netip.Addr{netip.MustParseAddr("203.0.113.10")},
			}),
			opening("01e", "app_server6", capabilities.FirewallOpening{Name: "web6-8444-tcp", Port: 8444, From: []netip.Prefix{lan6}}),
		},
		owners: map[store.ID]ownerInfo{
			"app_acme":    {Scope: store.AccountScope(acme)},
			"vm_acme":     {Scope: store.AccountScope(acme)},
			"app_server":  {Scope: store.ServerScope()},
			"app_both":    {Scope: store.ServerScope()},
			"app_server6": {Scope: store.ServerScope()},
		},
	}
	p, open := c.firewallPolicy(firewallInputs{})
	ruleset, err := p.Render()
	if err != nil {
		t.Fatalf("an opening nobody can reach fails the firewall: %v", err)
	}
	text := string(ruleset)
	for _, port := range []string{"57300", "8443", "2222"} {
		if strings.Contains(text, " "+port+" ") || slices.ContainsFunc(open, func(o OpenPort) bool { return o.Ports == port }) {
			t.Errorf("port %s, which nobody can reach, is open:\n%s", port, text)
		}
	}
	for _, want := range []string{
		`ip saddr { 192.168.1.0/24 } ip daddr { 203.0.113.10 } tcp dport 8920 accept comment "both-8920-tcp"`,
		`ip6 saddr { 2001:db8:1::/48 } tcp dport 8444 accept comment "web6-8444-tcp"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the ruleset lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "ip6 saddr { 2001:db8:1::/48 } ip6 daddr { 203.0.113.10 }") {
		t.Errorf("an IPv6 network is let in on an IPv4 address:\n%s", text)
	}
}

// The networks an opening lets in can reach the addresses it names, or
// the one it forwards to: networks of another family would let nobody in.
func TestOpeningsNameNetworksOfTheirAddresses(t *testing.T) {
	v4, v6 := netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("2001:db8:1::/48")
	addr4, addr6 := netip.MustParseAddr("203.0.113.10"), netip.MustParseAddr("2001:db8::10")
	base := capabilities.FirewallOpening{Name: "app", Protocol: "tcp", Port: 8920, Description: "App"}
	with := func(from []netip.Prefix, to []netip.Addr, forward *capabilities.PortForward) capabilities.FirewallOpening {
		o := base
		o.From, o.To, o.Forward = from, to, forward
		return o
	}
	for name, c := range map[string]struct {
		op capabilities.FirewallOpening
		ok bool
	}{
		"everyone, everywhere":                 {with(nil, nil, nil), true},
		"IPv6 networks, every address":         {with([]netip.Prefix{v6}, nil, nil), true},
		"IPv4 networks on an IPv4 address":     {with([]netip.Prefix{v4}, []netip.Addr{addr4}, nil), true},
		"both families on an IPv4 address":     {with([]netip.Prefix{v4, v6}, []netip.Addr{addr4}, nil), true},
		"IPv6 networks on an IPv4 address":     {with([]netip.Prefix{v6}, []netip.Addr{addr4}, nil), false},
		"IPv4 networks on an IPv6 address":     {with([]netip.Prefix{v4}, []netip.Addr{addr6}, nil), false},
		"IPv4 networks forwarded to IPv4":      {with([]netip.Prefix{v4}, []netip.Addr{addr4}, &capabilities.PortForward{Address: netip.MustParseAddr("10.64.0.5")}), true},
		"IPv6 networks forwarded to IPv4":      {with([]netip.Prefix{v6}, nil, &capabilities.PortForward{Address: netip.MustParseAddr("10.64.0.5")}), false},
		"everyone forwarded to a VM's address": {with(nil, []netip.Addr{addr4}, &capabilities.PortForward{Address: netip.MustParseAddr("10.64.0.5")}), true},
	} {
		problems := checkOpenings([]capabilities.FirewallOpening{c.op})
		if ok := len(problems) == 0; ok != c.ok {
			t.Errorf("%s: problems %v", name, problems)
		}
	}
}

package network

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// fakeProvider is a provider's API: it answers the listing each provider's
// client reads and records what the client asked.
type fakeProvider struct {
	mu       sync.Mutex
	auth     []string
	requests []string
	bodies   []string
	list     map[string]string
}

func (f *fakeProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	f.bodies = append(f.bodies, string(body))
	f.mu.Unlock()
	if strings.Contains(r.Header.Get("Authorization"), "wrong") {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"invalid token"}}`)
		return
	}
	if r.Method == http.MethodGet {
		io.WriteString(w, f.list[r.URL.Path])
		return
	}
	io.WriteString(w, `{}`)
}

func (f *fakeProvider) last() (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1], f.bodies[len(f.bodies)-1]
}

// The listings of each provider's API, with 203.0.113.40 routed to server
// 7 or somewhere else.
var providerListings = map[string]map[string]string{
	ProviderHetznerCloud: {"/floating_ips": `{"floating_ips":[{"id":4711,"ip":"203.0.113.40","type":"ipv4","server":9},{"id":4712,"ip":"2001:db8:40::/64","type":"ipv6","server":null}],"meta":{"pagination":{"page":1,"next_page":null}}}`},
	ProviderHetznerRobot: {"/failover": `[{"failover":{"ip":"203.0.113.40","netmask":"255.255.255.255","server_ip":"198.51.100.9","active_server_ip":"198.51.100.9"}}]`},
	ProviderDigitalOcean: {"/reserved_ips": `{"reserved_ips":[{"ip":"203.0.113.40","droplet":{"id":9}},{"ip":"203.0.113.41","droplet":null}],"links":{},"meta":{"total":2}}`},
	ProviderVultr:        {"/reserved-ips": `{"reserved_ips":[{"id":"cb676a46","subnet":"203.0.113.40","subnet_size":32,"ip_type":"v4","instance_id":"9"}],"meta":{"total":1,"links":{"next":"","prev":""}}}`},
	ProviderLinode:       {"/networking/ips": `{"data":[{"address":"203.0.113.40","linode_id":9,"region":"us-east","public":true,"type":"ipv4"},{"address":"10.0.0.1","linode_id":9,"region":"us-east","public":false,"type":"ipv4"}],"page":1,"pages":1,"results":2}`},
}

// The server each provider calls this one, and the request moving the
// address here.
var providerMoves = map[string][3]string{
	ProviderHetznerCloud: {"7", "POST /floating_ips/4711/actions/assign", `{"server":7}`},
	ProviderHetznerRobot: {"198.51.100.7", "POST /failover/203.0.113.40", "active_server_ip=198.51.100.7"},
	ProviderDigitalOcean: {"7", "POST /reserved_ips/203.0.113.40/actions", `{"droplet_id":7,"type":"assign"}`},
	ProviderVultr:        {"7", "POST /reserved-ips/cb676a46/attach", `{"instance_id":"7"}`},
	ProviderLinode:       {"7", "POST /networking/ips/assign", `{"assignments":[{"address":"203.0.113.40","linode_id":7}],"region":"us-east"}`},
}

func TestFailoverProviders(t *testing.T) {
	for _, name := range []string{ProviderHetznerCloud, ProviderHetznerRobot, ProviderDigitalOcean, ProviderVultr, ProviderLinode} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeProvider{list: providerListings[name]}
			srv := httptest.NewServer(fake)
			defer srv.Close()
			m := testModule()
			m.endpoints = map[string]string{name: srv.URL}
			e := modulestest.New(t, modulestest.Options{}, modulestest.StandIn("dns", capabilities.DNS.Provide(capabilitiestestDNS())), m)
			waitFor(t, "the module to set up", func() bool {
				s, _ := singleton(context.Background(), e.Store, Settings)
				return s != nil
			})
			e.Settle(t)

			move := providerMoves[name]
			providerSpec := FailoverProviderSpec{Provider: name, Name: "Test", Server: move[0]}
			secrets := map[string]string{"token": "the-token"}
			if name == ProviderHetznerRobot {
				providerSpec.Username, secrets = "robot-user", map[string]string{"password": "the-password"}
			}
			pid := store.NewID(FailoverProvider.Info().Prefix)
			e.MustApply(t, changeset.Request{Title: "Connect", Changes: []changeset.Change{
				{Op: changeset.OpCreate, Kind: FailoverProvider.Name(), ID: pid, Scope: store.ServerScope(), Spec: spec(t, providerSpec), Secrets: secrets},
				{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: spec(t, AddressSpec{
					Address: "203.0.113.40", Prefix: 32, Interface: "enp1s0", External: true, Role: capabilities.AddressDedicated, Failover: &FailoverSpec{Provider: pid},
				})},
			}})
			p, err := FailoverProvider.Get(context.Background(), e.Store, pid)
			if err != nil {
				t.Fatal(err)
			}
			if p.Status.Phase != store.PhaseReady || len(p.Status.Addresses) == 0 || p.Status.Addresses[0].Address == "" || p.Status.Addresses[0].Here {
				t.Fatalf("provider status = %+v", p.Status)
			}
			if strings.Contains(p.Spec.Token+p.Spec.Password, "the-") {
				t.Fatal("a secret is in the spec")
			}
			fake.mu.Lock()
			auth := fake.auth[0]
			fake.mu.Unlock()
			if (name == ProviderHetznerRobot && !strings.HasPrefix(auth, "Basic ")) || (name != ProviderHetznerRobot && auth != "Bearer the-token") {
				t.Errorf("authorization = %q", auth)
			}

			a := addressOf(t, e, "203.0.113.40")
			cs := e.MustApply(t, changeset.Request{Title: "Move here", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Address.Name(), ID: a.ID, Action: ActionTakeOver}}})
			req, body := fake.last()
			if req != move[1] {
				t.Errorf("request = %s, want %s", req, move[1])
			}
			if strings.HasPrefix(move[2], "{") {
				var got, want any
				_ = json.Unmarshal([]byte(body), &got)
				_ = json.Unmarshal([]byte(move[2]), &want)
				if jsonOf(got) != jsonOf(want) {
					t.Errorf("body = %s, want %s", body, move[2])
				}
			} else if v, _ := url.ParseQuery(body); v.Get("active_server_ip") != move[0] {
				t.Errorf("form = %s", body)
			}
			var out TakeOverResult
			if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Server != move[0] {
				t.Errorf("output = %s, %v", cs.Changes[0].Output, err)
			}
			if here := addressOf(t, e, "203.0.113.40").Status.RoutedHere; here == nil || !*here {
				t.Error("the address isn't marked as routed here")
			}
		})
	}
}

func TestFailoverProviderErrors(t *testing.T) {
	fake := &fakeProvider{list: providerListings[ProviderDigitalOcean]}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	c := &apiClient{provider: "DigitalOcean", base: srv.URL, creds: FailoverCredentials{Token: "wrong"}, http: srv.Client()}
	_, err := (&digitalOcean{c}).List(context.Background())
	if !ErrProvider.Is(err) || !strings.Contains(err.Error(), "credentials aren't accepted") || strings.Contains(err.Error(), "wrong") {
		t.Errorf("a refused token: %v", err)
	}
	c.creds.Token = "fine"
	if err := (&hetznerCloud{&apiClient{provider: "Hetzner Cloud", base: srv.URL, creds: c.creds, http: srv.Client()}}).Route(context.Background(), netip.MustParseAddr("203.0.113.99"), "7"); !ErrNotAtProvider.Is(err) && !ErrProvider.Is(err) {
		t.Errorf("an address the provider doesn't have: %v", err)
	}
	if apiError(500, []byte(`{"message":"`+strings.Repeat("x", 500)+`"}`)) == "" {
		t.Error("an error without its text")
	}
	if !matchesAddress("2001:db8:40::/64", netip.MustParseAddr("2001:db8:40::1")) || matchesAddress("203.0.113.40", netip.MustParseAddr("203.0.113.41")) {
		t.Error("addresses are matched wrong")
	}
}

func capabilitiestestDNS() *capabilitiestest.DNS { return capabilitiestest.NewDNS("example.com") }

// jsonOf encodes a value the way JSON bodies compare.
func jsonOf(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// addonCaller answers the methods of provide.failover-ip as an add-on
// would over its socket.
type addonCaller struct {
	mu     sync.Mutex
	routed []hooks.FailoverRoute
}

func (c *addonCaller) Call(ctx context.Context, method string, in, out any) error {
	var answer any = struct{}{}
	switch method {
	case hooks.MethodFailoverList:
		answer = hooks.FailoverAddressList{Addresses: []hooks.FailoverAddress{{Address: "203.0.113.50", Target: "other", ID: "f1"}}}
	case hooks.MethodFailoverRoute:
		raw, _ := json.Marshal(in)
		var r hooks.FailoverRoute
		_ = json.Unmarshal(raw, &r)
		c.mu.Lock()
		c.routed = append(c.routed, r)
		c.mu.Unlock()
	default:
		return errors.New("no method " + method)
	}
	raw, _ := json.Marshal(answer)
	return json.Unmarshal(raw, out)
}

// Add-ons provide failover providers as built-in ones are, through the
// capability's point.
func TestFailoverProvidersFromAddOns(t *testing.T) {
	e, _ := started(t, modulestest.Options{})
	caller := &addonCaller{}
	if err := e.Services.Hooks.Registry.Register(hooks.Registration{
		Point: PointFailover, Kind: hooks.Provide, Owner: "addon:floaty", Provider: &hooks.Provider{
			Name: "floaty", Title: "Floaty", Settings: map[string]any{},
			Open: func(ctx context.Context, settings json.RawMessage) (any, error) { return caller, nil },
		},
	}); err != nil {
		t.Fatal(err)
	}
	pid := store.NewID(FailoverProvider.Info().Prefix)
	e.MustApply(t, changeset.Request{Title: "Connect", Changes: []changeset.Change{
		{Op: changeset.OpCreate, Kind: FailoverProvider.Name(), ID: pid, Scope: store.ServerScope(), Spec: spec(t, FailoverProviderSpec{Provider: "floaty", Name: "Floaty", Server: "here"}), Secrets: map[string]string{"token": "t"}},
		{Op: changeset.OpCreate, Kind: Address.Name(), Scope: store.ServerScope(), Spec: spec(t, AddressSpec{
			Address: "203.0.113.50", Prefix: 32, Interface: "enp1s0", External: true, Role: capabilities.AddressDedicated, Failover: &FailoverSpec{Provider: pid},
		})},
	}})
	p, err := FailoverProvider.Get(context.Background(), e.Store, pid)
	if err != nil || p.Status.Phase != store.PhaseReady || len(p.Status.Addresses) != 1 || p.Status.Addresses[0].Target != "other" {
		t.Fatalf("provider = %+v, %v", p, err)
	}
	a := addressOf(t, e, "203.0.113.50")
	e.MustApply(t, changeset.Request{Title: "Move here", Changes: []changeset.Change{{Op: changeset.OpAction, Kind: Address.Name(), ID: a.ID, Action: ActionTakeOver}}})
	caller.mu.Lock()
	defer caller.mu.Unlock()
	if len(caller.routed) != 1 || caller.routed[0].Server != "here" || caller.routed[0].Address != netip.MustParseAddr("203.0.113.50") {
		t.Errorf("routed = %+v", caller.routed)
	}
}

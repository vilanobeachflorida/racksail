package all

import (
	"context"
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/dns"
	"github.com/vilanobeachflorida/racksail/modules/home"
)

// slowLookups is an agent that finds the server's public address only once
// it is told to, as when the address services take their time.
type slowLookups struct {
	agent.Client
	asked  chan struct{}
	answer chan struct{}
}

func (s *slowLookups) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	if op == home.LookupAddress.Name() {
		select {
		case s.asked <- struct{}{}:
		default:
		}
		select {
		case <-s.answer:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.Client.Call(ctx, op, input, opts)
}

// A dynamic DNS name deleted while its address is still being looked up
// leaves no records behind, neither in a zone this server serves nor at an
// outside provider: the deletion waits for the check, which would otherwise
// point the name after its records went.
func TestNamesDeletedWhileCheckedLeaveNoRecords(t *testing.T) {
	for _, tc := range []struct {
		where string
		spec  home.DynamicDNSSpec
	}{
		{"in a zone here", home.DynamicDNSSpec{Name: "home.example.com"}},
		{"at a provider", home.DynamicDNSSpec{Name: "home.example.net", Provider: "cloud"}},
	} {
		t.Run(tc.where, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			addrs := capabilitiestest.NewAddresses(capabilities.NetworkAddress{
				ID: "addr_shared", IP: netip.MustParseAddr("203.0.113.10"), Prefix: 24, Interface: "eth0", Role: capabilities.AddressShared,
			})
			e := modulestest.New(t, modulestest.Options{},
				modulestest.StandIn("network", capabilities.Firewall.Provide(capabilitiestest.NewFirewall()), capabilities.Addresses.Provide(addrs)),
				dns.New(), home.New())
			lookups := &slowLookups{Client: e.Services.Agent, asked: make(chan struct{}, 1), answer: make(chan struct{})}
			e.Services.Agent = lookups
			running(t, e)
			e.TurnOn(t, "dns")
			e.TurnOn(t, "home")
			cloud := capabilitiestest.NewDNSProvider("example.net")
			if err := e.Hooks.Registry.Register(hooks.Registration{
				Point: hooks.ProvideDNS, Kind: hooks.Provide, Owner: "addon:cloud-dns",
				Provider: &hooks.Provider{Name: "cloud", Title: "Cloud DNS", Open: func(context.Context, json.RawMessage) (any, error) { return cloud, nil }},
			}); err != nil {
				t.Fatal(err)
			}
			e.MustApply(t, changeset.Request{Title: "Create example.com", Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: dns.Zone.Name(), ID: store.NewID(dns.Zone.Info().Prefix), Scope: store.ServerScope(),
				Spec: modulestest.JSON(t, dns.ZoneSpec{Name: "example.com"}),
			}}})
			id := store.NewID(home.DynamicDNS.Info().Prefix)
			e.MustApply(t, changeset.Request{Title: "Keep " + tc.spec.Name + " current", Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: home.DynamicDNS.Name(), ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, tc.spec),
			}}})
			// The new name's first check asks for the address, and the name
			// is deleted before it is answered.
			select {
			case <-lookups.asked:
			case <-ctx.Done():
				t.Fatal("a new name wasn't checked")
			}
			cs, err := e.Pipeline.Submit(ctx, changeset.Request{Actor: e.Admin, Title: "Stop keeping " + tc.spec.Name, Changes: []changeset.Change{{
				Op: changeset.OpDelete, Kind: home.DynamicDNS.Name(), ID: id,
			}}})
			if err != nil {
				t.Fatal(err)
			}
			soon, stop := context.WithTimeout(ctx, 200*time.Millisecond)
			defer stop()
			if _, err := e.Queue.Wait(soon, cs.Job); err == nil {
				t.Error("the deletion didn't wait for the check")
			}
			close(lookups.answer)
			if job, err := e.Queue.Wait(ctx, cs.Job); err != nil || job.State != jobs.StateSucceeded {
				t.Fatalf("deleting the name: %+v, %v", job, err)
			}
			until(t, "the check's end", func() bool {
				evs, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{home.EventAddressChanged}})
				return err == nil && len(evs) == 1
			})

			list, _, err := dns.Record.List(ctx, e.Store, store.Query{Kind: dns.Record.Name(), Labels: map[string]string{capabilities.OwnerLabel: string(id)}, Limit: store.MaxLimit})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range list {
				t.Errorf("the zone kept %s %s %s", r.Spec.Name, r.Spec.Type, r.Spec.Value)
			}
			if recs, err := cloud.Records(ctx, "example.net"); err != nil || len(recs) != 0 {
				t.Errorf("the provider kept %+v, %v", recs, err)
			}
		})
	}
}

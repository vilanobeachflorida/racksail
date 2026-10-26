package hooks

import (
	"context"
	"encoding/json"
	"net/netip"
	"testing"
)

func TestRemoteFailoverIPs(t *testing.T) {
	ctx := context.Background()
	c := &caller{answers: map[string]any{
		MethodFailoverList: FailoverAddressList{Addresses: []FailoverAddress{
			{Address: "198.51.100.40", Target: "4711", ID: "1"},
			{Address: "2001:db8:40::/64", ID: "2"},
		}},
		MethodFailoverRoute: struct{}{},
	}}
	p := RemoteFailoverIPs(c)
	list, err := p.List(ctx)
	if err != nil || len(list) != 2 || list[0].Target != "4711" {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if err := p.Route(ctx, netip.MustParseAddr("::ffff:198.51.100.40"), "4712"); err != nil {
		t.Fatal(err)
	}
	var sent FailoverRoute
	if err := json.Unmarshal(c.sent[MethodFailoverRoute], &sent); err != nil || sent.Address != netip.MustParseAddr("198.51.100.40") || sent.Server != "4712" {
		t.Errorf("route sent %s", c.sent[MethodFailoverRoute])
	}

	// What isn't valid never reaches the add-on, and what it answers that
	// isn't valid never reaches the network module.
	delete(c.sent, MethodFailoverRoute)
	for _, server := range []string{"", "../servers/1", "a b", "x/y"} {
		if err := p.Route(ctx, netip.MustParseAddr("198.51.100.40"), server); err == nil {
			t.Errorf("routing to %q was sent", server)
		}
	}
	if err := p.Route(ctx, netip.Addr{}, "1"); err == nil {
		t.Error("routing no address was sent")
	}
	if _, ok := c.sent[MethodFailoverRoute]; ok {
		t.Error("a bad route reached the add-on")
	}
	for _, bad := range [][]FailoverAddress{
		{{Address: "not an address"}},
		{{Address: "198.51.100.40"}, {Address: "198.51.100.40"}},
		{{Address: "198.51.100.40", Target: "server one"}},
		{{Address: "198.51.100.40", ID: "a\nb"}},
	} {
		c.answers[MethodFailoverList] = FailoverAddressList{Addresses: bad}
		if list, err := p.List(ctx); err == nil {
			t.Errorf("List took %+v", list)
		}
	}
}

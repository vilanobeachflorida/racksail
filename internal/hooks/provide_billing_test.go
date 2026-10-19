package hooks

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A billing add-on gets notices as they are, and none that isn't about an
// account or one of the hosting module's events.
func TestRemoteBillingProvider(t *testing.T) {
	ctx := context.Background()
	c := &caller{answers: map[string]any{MethodBillingNotify: struct{}{}}}
	p := RemoteBillingProvider(c)
	account := BillingAccount{ID: store.NewID("acct"), Slug: "acme", Service: "42"}
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	n := BillingNotice{
		ID: "evt_1", Event: "hosting.usage.monthly", Time: start.AddDate(0, 1, 0), Account: account, Plan: "starter",
		Usage:  []BillingUsage{{Meter: "web.bandwidth", Unit: "bytes-per-month", Value: 5 << 30, Limit: 10 << 30}},
		Period: &BillingPeriod{Start: start, End: start.AddDate(0, 1, 0)},
	}
	if err := p.Notify(ctx, n); err != nil {
		t.Fatal(err)
	}
	var sent BillingNotice
	if err := json.Unmarshal(c.sent[MethodBillingNotify], &sent); err != nil || sent.Account.Service != "42" || len(sent.Usage) != 1 {
		t.Errorf("sent %s, %v", c.sent[MethodBillingNotify], err)
	}

	for name, bad := range map[string]BillingNotice{
		"no ID":            {Event: "hosting.subscription.suspended", Account: account},
		"another module's": {ID: "evt_2", Event: "web.site.created", Account: account},
		"no account":       {ID: "evt_3", Event: "hosting.subscription.suspended"},
		"a period ending before it starts": {
			ID: "evt_4", Event: "hosting.usage.monthly", Account: account, Period: &BillingPeriod{Start: start, End: start},
		},
	} {
		c.sent = nil
		if err := p.Notify(ctx, bad); err == nil || c.sent != nil {
			t.Errorf("%s: %v, sent %s", name, err, c.sent)
		}
	}
}

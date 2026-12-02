package addon_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
	"github.com/vilanobeachflorida/racksail/sdk/go/addontest"
)

// echo is a model that calls the first tool it is offered, once, and then
// says what the tool answered.
type echo struct{ key string }

func (e echo) Chat(ctx context.Context, req addon.AIChatRequest) (addon.AIChatAnswer, error) {
	last := req.Messages[len(req.Messages)-1]
	if last.Role == addon.AIRoleTool {
		return addon.AIChatAnswer{Text: "The tool said " + last.Content, Usage: addon.AIUsage{Input: 20, Output: 5}, Stop: "end_turn"}, nil
	}
	if len(req.Tools) == 0 {
		return addon.AIChatAnswer{Text: "Hello from " + req.Model, Usage: addon.AIUsage{Input: 10, Output: 3}}, nil
	}
	// No arguments at all go out as an empty object.
	return addon.AIChatAnswer{ToolCalls: []addon.AIToolCall{{ID: "call_1", Name: req.Tools[0].Name}}, Usage: addon.AIUsage{Input: 12, Output: 4}}, nil
}

func TestProvideAI(t *testing.T) {
	a := bare("models")
	a.ProvideAI(func(ctx context.Context, settings json.RawMessage) (addon.AIProvider, error) {
		var s struct {
			APIKey string `json:"apiKey"`
		}
		if err := addon.DecodeSettings(settings, &s); err != nil {
			return nil, err
		}
		if s.APIKey == "" {
			return nil, addon.Invalid("give the provider's API key")
		}
		return echo{key: s.APIKey}, nil
	})
	if !slices.Contains(a.Manifest().Provides, addon.CapabilityAI) {
		t.Fatalf("the manifest provides %v", a.Manifest().Provides)
	}
	p := addontest.New(t, a)
	settings := map[string]string{"apiKey": "k-123"}
	round := addon.AIChatRequest{
		Model: "large-2", System: "Be brief.", MaxTokens: 512,
		Messages: []addon.AIMessage{{Role: addon.AIRoleUser, Content: "Which sites are down?"}},
		Tools:    []addon.AITool{{Name: "list_sites", Description: "Lists the sites", Schema: json.RawMessage(`{"type": "object"}`)}},
	}
	var answer addon.AIChatAnswer
	if err := p.Provide("ai", "chat", settings, round, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.ToolCalls) != 1 || answer.ToolCalls[0].Name != "list_sites" || string(answer.ToolCalls[0].Arguments) != "{}" || answer.Usage.Input != 12 {
		t.Fatalf("the answer %+v", answer)
	}
	round.Messages = append(round.Messages,
		addon.AIMessage{Role: addon.AIRoleAssistant, ToolCalls: answer.ToolCalls},
		addon.AIMessage{Role: addon.AIRoleTool, ToolCallID: "call_1", Name: "list_sites", Content: "none"})
	answer = addon.AIChatAnswer{}
	if err := p.Provide("ai", "chat", settings, round, &answer); err != nil || answer.Text != "The tool said none" || answer.Stop != "end_turn" {
		t.Errorf("the answer to the tool's result %+v, %v", answer, err)
	}
	// What a later panel adds to a round doesn't stop the model.
	var raw map[string]any
	if err := p.Provide("ai", "chat", settings, map[string]any{"model": "m", "maxTokens": 10, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "temperature": 0.2}, &raw); err != nil || raw["text"] != "Hello from m" {
		t.Errorf("a round with more fields answered %v, %v", raw, err)
	}
	var f *addontest.Failure
	if err := p.Provide("ai", "chat", map[string]string{}, round, nil); !errors.As(err, &f) || f.Status != http.StatusUnprocessableEntity {
		t.Errorf("settings without a key answered %v", err)
	}
	if err := p.Provide("ai", "chat", settings, map[string]any{"messages": "hi"}, nil); !errors.As(err, &f) || f.Problem.Code != "addon.invalid" {
		t.Errorf("a round that can't be read answered %v", err)
	}
}

// ledger is a billing system that keeps what it is told, once each.
type ledger struct {
	mu      *sync.Mutex
	notices *[]addon.BillingNotice
}

func (l ledger) Notify(ctx context.Context, n addon.BillingNotice) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n.Account.Slug == "unknown" {
		return addon.Failed("the billing system doesn't know %s", n.Account.Slug)
	}
	if !slices.ContainsFunc(*l.notices, func(o addon.BillingNotice) bool { return o.ID == n.ID }) {
		*l.notices = append(*l.notices, n)
	}
	return nil
}

func TestProvideBilling(t *testing.T) {
	a := bare("ledger")
	var mu sync.Mutex
	var notices []addon.BillingNotice
	a.ProvideBilling(func(ctx context.Context, settings json.RawMessage) (addon.BillingSystem, error) {
		return ledger{mu: &mu, notices: &notices}, nil
	})
	p := addontest.New(t, a)
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	n := addon.BillingNotice{
		ID: "evt_01", Event: "hosting.usage.monthly", Time: start.AddDate(0, 1, 0), Plan: "starter",
		Account: addon.BillingAccount{ID: "acct_01", Slug: "acme", Customer: "C-7", Service: "S-9"},
		Usage:   []addon.BillingUsage{{Meter: "hosting.bandwidth", Unit: "bytes", Value: 5 << 30, Limit: 100 << 30}},
		Period:  &addon.BillingPeriod{Start: start, End: start.AddDate(0, 1, 0)},
	}
	var answer map[string]any
	if err := p.Provide("billing", "notify", nil, n, &answer); err != nil || len(answer) != 0 {
		t.Fatalf("notify answered %v, %v", answer, err)
	}
	// A notice sent again after a failure keeps its ID.
	if err := p.Provide("billing", "notify", nil, n, nil); err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || notices[0].Account.Customer != "C-7" || notices[0].Usage[0].Value != 5<<30 || !notices[0].Period.Start.Equal(start) {
		t.Errorf("the billing system holds %+v", notices)
	}
	var f *addontest.Failure
	n.ID, n.Account.Slug = "evt_02", "unknown"
	if err := p.Provide("billing", "notify", nil, n, nil); !errors.As(err, &f) || f.Status != http.StatusBadGateway {
		t.Errorf("a notice the billing system turned down answered %v", err)
	}
	if err := p.Provide("billing", "notify", nil, map[string]any{"id": 7}, nil); !errors.As(err, &f) || f.Problem.Code != "addon.invalid" {
		t.Errorf("a notice that can't be read answered %v", err)
	}
}

// floating is a provider account with movable addresses.
type floating struct {
	mu     *sync.Mutex
	routes map[netip.Addr]string
}

func (f floating) List(ctx context.Context) ([]addon.FailoverAddress, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []addon.FailoverAddress
	for addr, server := range f.routes {
		out = append(out, addon.FailoverAddress{Address: addr.String(), Target: server, ID: "ip-" + addr.String()})
	}
	slices.SortFunc(out, func(a, b addon.FailoverAddress) int {
		return netip.MustParseAddr(a.Address).Compare(netip.MustParseAddr(b.Address))
	})
	return out, nil
}

func (f floating) Route(ctx context.Context, address netip.Addr, server string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.routes[address]; !ok {
		return &addon.Error{Status: http.StatusNotFound, Code: "floating.unknown_address", Detail: "the account has no address " + address.String()}
	}
	f.routes[address] = server
	return nil
}

func TestProvideFailoverIPs(t *testing.T) {
	a := bare("floating")
	var mu sync.Mutex
	routes := map[netip.Addr]string{netip.MustParseAddr("198.51.100.40"): "101", netip.MustParseAddr("2001:db8::1"): ""}
	a.ProvideFailoverIPs(func(ctx context.Context, settings json.RawMessage) (addon.FailoverIPs, error) {
		return floating{mu: &mu, routes: routes}, nil
	})
	p := addontest.New(t, a)
	var list struct {
		Addresses []addon.FailoverAddress `json:"addresses"`
	}
	if err := p.Provide("failover-ip", "list", nil, nil, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Addresses) != 2 || list.Addresses[0].Address != "198.51.100.40" || list.Addresses[0].Target != "101" || list.Addresses[1].Target != "" {
		t.Fatalf("listed %+v", list.Addresses)
	}
	if err := p.Provide("failover-ip", "route", nil, map[string]string{"address": "2001:db8::1", "server": "102"}, nil); err != nil {
		t.Fatal(err)
	}
	if routes[netip.MustParseAddr("2001:db8::1")] != "102" {
		t.Errorf("the routes are %v", routes)
	}
	var f *addontest.Failure
	if err := p.Provide("failover-ip", "route", nil, map[string]string{"address": "203.0.113.9", "server": "102"}, nil); !errors.As(err, &f) || f.Status != http.StatusNotFound {
		t.Errorf("routing an address the account doesn't have answered %v", err)
	}
	for _, bad := range []map[string]string{{"address": "not-an-address", "server": "102"}, {"address": "198.51.100.40"}, {"address": "198.51.100.40", "server": "102", "zone": "x"}} {
		if err := p.Provide("failover-ip", "route", nil, bad, nil); !errors.As(err, &f) || f.Problem.Code != "addon.invalid" {
			t.Errorf("the route call %v answered %v", bad, err)
		}
	}
}

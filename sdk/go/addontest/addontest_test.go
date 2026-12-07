package addontest_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
	"github.com/vilanobeachflorida/racksail/sdk/go/addontest"
)

func backups(t *testing.T, modify func(c *addon.ModifyCall) error) (*addon.Addon, *addontest.Panel) {
	a := addon.New(addon.Manifest{
		ID: "offsite", Name: "Offsite", Version: "1.0.0", License: "MIT", Source: "https://example.com/offsite",
		Author: "Example", Description: "Copies backups offsite.",
		Permissions: addon.Permissions{
			Read:  []addon.DataScope{{Kind: "web.site", Fields: []string{"domains"}, Labels: true}},
			Write: []addon.DataScope{{Kind: "backups.policy", Fields: []string{"destinations"}}, {Kind: "backups.policy", Fields: []string{"retention.days"}}},
		},
	})
	if modify != nil {
		a.Modify(addon.Hook{Point: "backups.policy.*.plan"}, func(ctx context.Context, c *addon.ModifyCall) error { return modify(c) })
	}
	a.Route(addon.RouteDecl{Method: "POST", Path: "/echo", Summary: "Echo the body"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Length", r.Header.Get("Content-Length"))
		w.Header().Set("X-Chunked", strings.Join(r.TransferEncoding, ","))
		w.Write(body)
	}))
	p := addontest.New(t, a)
	p.KindTitle("backups.policy", "Backup policy")
	return a, p
}

func spec(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return m
}

func TestChangeSetsAreFilledInAsThePanelFillsThem(t *testing.T) {
	_, p := backups(t, nil)
	cs := p.ChangeSet(
		addon.ResourceChange{Op: addon.OpUpdate, Kind: "backups.policy", ID: "bpol_01", Before: json.RawMessage(`{"destinations":[]}`), After: json.RawMessage(`{"destinations":["bdst_a"]}`)},
		addon.ResourceChange{Op: addon.OpDelete, Kind: "web.site", ID: "site_01"},
		addon.ResourceChange{Op: addon.OpAction, Action: "deploy", Kind: "web.site", ID: "site_02"},
	)
	if cs.Title != "Update backup policy and 2 more changes" || cs.Risk != "high" || cs.State != "planned" || cs.Actor == nil {
		t.Errorf("the change set is %q, risk %s, %s, by %v", cs.Title, cs.Risk, cs.State, cs.Actor)
	}
	ch := cs.Changes[0]
	if ch.Scope != addon.ServerScope() || ch.Source.Type != "request" || len(ch.Diff) != 1 || ch.Diff[0].Path != "destinations[0]" || ch.Diff[0].Op != "add" {
		t.Errorf("the change is %+v", ch)
	}
	diffs, err := addontest.Diff(json.RawMessage(`{"a":{"b":1},"c d":[1,2]}`), json.RawMessage(`{"a":{"b":2},"c d":[1]}`))
	if err != nil || len(diffs) != 2 || diffs[0].Path != "a.b" || diffs[1].Path != `["c d"][1]` || diffs[1].Op != "remove" {
		t.Errorf("diffs = %+v, %v", diffs, err)
	}
	if !addontest.PathAllowed("retention.days", []string{"retention"}) || addontest.PathAllowed("retention", []string{"retention.days"}) {
		t.Error("paths are allowed as the panel doesn't allow them")
	}
}

func TestModifyTakesNestedFields(t *testing.T) {
	_, p := backups(t, func(c *addon.ModifyCall) error {
		return c.Each(func(ch *addon.ResourceChange) error {
			s := map[string]any{}
			json.Unmarshal(ch.After, &s)
			retention, _ := s["retention"].(map[string]any)
			retention["days"] = 30
			if ch.ID == "bpol_02" {
				retention["copies"] = 9
			}
			return addon.SetAfter(ch, s)
		})
	})
	before := json.RawMessage(`{"name":"nightly","retention":{"days":7,"copies":2}}`)
	cs, err := p.Modify("backups.policy.update.plan", addon.ResourceChange{Op: addon.OpUpdate, Kind: "backups.policy", ID: "bpol_01", Before: before, After: before})
	if err != nil {
		t.Fatal(err)
	}
	got := spec(t, cs.Changes[0].After)
	if got["name"] != "nightly" || got["retention"].(map[string]any)["days"] != float64(30) || got["retention"].(map[string]any)["copies"] != float64(2) {
		t.Errorf("the change set holds %s", cs.Changes[0].After)
	}
	if len(cs.Changes[0].Diff) != 1 || cs.Changes[0].Diff[0].Path != "retention.days" {
		t.Errorf("the diff is %+v", cs.Changes[0].Diff)
	}
	if len(cs.Contributions) != 1 || cs.Contributions[0].Source.Name != "offsite" || !slices.Equal(cs.Contributions[0].Changes, []int{0}) {
		t.Errorf("contributions = %+v", cs.Contributions)
	}
	_, err = p.Modify("backups.policy.update.plan", addon.ResourceChange{Op: addon.OpUpdate, Kind: "backups.policy", ID: "bpol_02", Before: before, After: before})
	if err == nil || !strings.Contains(err.Error(), "retention.copies") {
		t.Errorf("changing retention.copies answered %v", err)
	}
}

func TestModifyAddsWhatItMayWrite(t *testing.T) {
	var add addon.ResourceChange
	_, p := backups(t, func(c *addon.ModifyCall) error {
		c.Add(add)
		c.AddEffect(addon.Effect{Type: "network", Action: "notify", Target: "offsite.example.com"})
		return nil
	})
	p.Defaults("backups.policy", map[string]any{"retention": map[string]any{"days": 7}})
	p.Put("backups.policy", addon.Resource{ID: "bpol_01", Spec: json.RawMessage(`{"destinations":[],"name":"nightly"}`)})
	create := addon.ResourceChange{Op: addon.OpCreate, Kind: "backups.policy", ID: "bpol_09", After: json.RawMessage(`{"destinations":["bdst_local"]}`)}

	add = addon.ResourceChange{Op: addon.OpCreate, Kind: "backups.policy", After: json.RawMessage(`{"destinations":["bdst_offsite"]}`)}
	cs, err := p.Modify("backups.policy.create.plan", create)
	if err != nil {
		t.Fatal(err)
	}
	added := cs.Changes[1]
	if added.ID == "" || added.Source.Name != "offsite" || added.Source.Hook != "backups.policy.create.plan" || spec(t, added.After)["retention"] == nil {
		t.Errorf("the added change is %+v", added)
	}
	if cs.Effects[0].Contributor != "addon:offsite" || !slices.Equal(cs.Contributions[0].Effects, []int{0}) {
		t.Errorf("effects = %+v, contributions = %+v", cs.Effects, cs.Contributions)
	}

	// An update is read as the add-on sees the resource, so the fields it
	// can't read stay as they are.
	add = addon.ResourceChange{Op: addon.OpUpdate, Kind: "backups.policy", ID: "bpol_01", After: json.RawMessage(`{"destinations":["bdst_offsite"]}`)}
	if cs, err = p.Modify("backups.policy.create.plan", create); err != nil {
		t.Fatal(err)
	}
	if got := spec(t, cs.Changes[1].After); got["name"] != "nightly" || len(got["destinations"].([]any)) != 1 {
		t.Errorf("the update holds %s", cs.Changes[1].After)
	}

	for _, refused := range []struct {
		change addon.ResourceChange
		says   string
	}{
		{addon.ResourceChange{Op: addon.OpCreate, Kind: "web.site", After: json.RawMessage(`{}`)}, "web.site"},
		{addon.ResourceChange{Op: addon.OpCreate, Kind: "backups.policy", After: json.RawMessage(`{"name":"x"}`)}, "name"},
		{addon.ResourceChange{Op: addon.OpCreate, Kind: "backups.policy", ID: "bpol_01", After: json.RawMessage(`{}`)}, "exists already"},
		{addon.ResourceChange{Op: addon.OpCreate, Kind: "backups.policy", Labels: map[string]string{"a": "b"}, After: json.RawMessage(`{}`)}, "labels"},
		{addon.ResourceChange{Op: addon.OpDelete, Kind: "backups.policy", ID: "bpol_01"}, "delete"},
		{addon.ResourceChange{Op: addon.OpUpdate, Kind: "backups.policy", ID: "bpol_77", After: json.RawMessage(`{}`)}, "isn't a backups.policy"},
		{addon.ResourceChange{Op: addon.OpAction, Action: "run", Kind: "backups.policy", ID: "bpol_01"}, "action"},
	} {
		add = refused.change
		if _, err := p.Modify("backups.policy.create.plan", create); err == nil || !strings.Contains(err.Error(), refused.says) {
			t.Errorf("adding %+v answered %v", refused.change, err)
		}
	}
}

func TestRouteBodiesComeInChunks(t *testing.T) {
	_, p := backups(t, nil)
	body := strings.Repeat("x", 70000)
	resp := p.Request("POST", "/echo", strings.NewReader(body), nil)
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(got) != body || resp.Header.Get("X-Length") != "" || resp.Header.Get("X-Chunked") != "chunked" {
		t.Errorf("the route answered %d with %d bytes, length %q, encoding %q", resp.StatusCode, len(got), resp.Header.Get("X-Length"), resp.Header.Get("X-Chunked"))
	}
}

func TestPanelClientChanges(t *testing.T) {
	a, p := backups(t, nil)
	ctx := context.Background()
	p.Defaults("backups.policy", map[string]any{"schedule": "daily", "retention": map[string]any{"days": 7}})
	cs, err := a.Panel.Create(ctx, "backups.policy", addon.NewResource{Spec: map[string]any{"destinations": []string{"bdst_local"}}}, addon.Change{})
	if err != nil {
		t.Fatal(err)
	}
	created := cs.Changes[0]
	if cs.State != "applied" || created.State != "done" || cs.Actor == nil || cs.Actor.Type != "addon" || cs.Title != "Create backup policy" || created.Diff[0].Path != "destinations" {
		t.Errorf("the change set is %+v", cs)
	}
	r, ok := p.Resource(created.ID)
	if got := spec(t, r.Spec); !ok || got["schedule"] != "daily" {
		t.Errorf("the policy holds %s", r.Spec)
	}
	full := map[string]any{"destinations": []string{"bdst_a"}, "schedule": "daily", "retention": map[string]any{"days": 3}}
	if cs, err = a.Panel.Update(ctx, "backups.policy", created.ID, addon.Update{Spec: full}, addon.Change{IdempotencyKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	if paths := []string{cs.Changes[0].Diff[0].Path, cs.Changes[0].Diff[1].Path}; !slices.Equal(paths, []string{"destinations[0]", "retention.days"}) {
		t.Errorf("the update's diff is %+v", cs.Changes[0].Diff)
	}
	again, err := a.Panel.Update(ctx, "backups.policy", created.ID, addon.Update{Spec: full}, addon.Change{IdempotencyKey: "k1"})
	if err != nil || again.ID != cs.ID {
		t.Errorf("a retry answered %v, %v", again, err)
	}
	for _, refused := range []struct {
		do   func() error
		code string
	}{
		{func() error {
			_, err := a.Panel.Update(ctx, "backups.policy", created.ID, addon.Update{Spec: map[string]any{"destinations": []string{}}}, addon.Change{})
			return err
		}, "addons.field_denied"},
		{func() error {
			_, err := a.Panel.Update(ctx, "backups.policy", created.ID, addon.Update{Spec: full, Revision: 1}, addon.Change{})
			return err
		}, "core.conflict"},
		{func() error {
			_, err := a.Panel.Create(ctx, "backups.policy", addon.NewResource{ID: created.ID, Spec: full}, addon.Change{})
			return err
		}, "core.already_exists"},
		{func() error { _, err := a.Panel.Delete(ctx, "backups.policy", created.ID, addon.Change{}); return err }, "core.forbidden"},
		{func() error {
			_, err := a.Panel.Update(ctx, "backups.policy", "bpol_77", addon.Update{Spec: full}, addon.Change{})
			return err
		}, "core.not_found"},
		{func() error {
			_, err := a.Panel.Create(ctx, "backups.policy", addon.NewResource{Spec: full, Labels: map[string]string{"a": "b"}}, addon.Change{})
			return err
		}, "addons.labels_denied"},
	} {
		if err := refused.do(); !addon.IsCode(err, refused.code) {
			t.Errorf("answered %v, want %s", err, refused.code)
		}
	}
}

func TestPanelShapesChangeSets(t *testing.T) {
	a, p := backups(t, nil)
	p.OnChange(func(cs *addon.ChangeSet) {
		cs.Effects = append(cs.Effects, addon.Effect{Type: "network", Action: "open", Target: "tcp/873"})
		cs.Risk = "high"
	})
	cs, err := a.Panel.Create(context.Background(), "backups.policy", addon.NewResource{Spec: map[string]any{"destinations": []string{"x"}}}, addon.Change{DryRun: true})
	if err != nil || cs.State != "planned" || !cs.DryRun || cs.Risk != "high" || len(cs.Effects) != 1 {
		t.Errorf("the dry run answered %+v, %v", cs, err)
	}
	if subs := p.Submitted(); len(subs) != 1 || !subs[0].DryRun {
		t.Errorf("submitted %+v", subs)
	}
}

func TestPanelClientReads(t *testing.T) {
	a, p := backups(t, nil)
	ctx := context.Background()
	for i, team := range []string{"mail", "web", "web"} {
		p.Put("web.site", addon.Resource{ID: "site_0" + string(rune('0'+i)), Labels: map[string]string{"team": team},
			Spec: json.RawMessage(`{"domains":["` + team + `.example.com"],"repository":"secret"}`)})
	}
	page, err := a.Panel.List(ctx, "web.site", addon.ListOptions{Limit: 2})
	if err != nil || len(page.Items) != 2 || page.Next == "" || string(page.Items[0].Spec) != `{"domains":["mail.example.com"]}` {
		t.Fatalf("page = %+v, %v", page, err)
	}
	all, err := a.Panel.All(ctx, "web.site", addon.ListOptions{Labels: []string{"team=web"}})
	if err != nil || len(all) != 2 || all[0].ID != "site_01" {
		t.Errorf("all = %+v, %v", all, err)
	}
	if _, err := a.Panel.List(ctx, "web.site", addon.ListOptions{Query: "shop"}); !addon.IsCode(err, "addons.query_denied") {
		t.Errorf("searching what it can't read answered %v", err)
	}
	if _, err := a.Panel.Secret(ctx, "site_01/key"); !addon.IsCode(err, "addons.no_secrets") {
		t.Errorf("reading a secret answered %v", err)
	}
}

// The fake panel keeps the values of an add-on's kind's secret fields as
// the panel does: as the resource's secrets, with references in its
// settings, never as values in them.
func TestPanelKeepsSecretFields(t *testing.T) {
	a := addon.New(addon.Manifest{
		ID: "chat", Name: "Chat", Version: "1.0.0", License: "MIT", Source: "https://example.com/chat",
		Author: "Example", Description: "Posts to rooms.",
		Permissions: addon.Permissions{Read: []addon.DataScope{{Kind: "chat.room"}}, Write: []addon.DataScope{{Kind: "chat.room"}}, Secrets: true},
	})
	a.Kind(addon.KindDecl{Name: "chat.room", Prefix: "room", Scope: addon.ScopeServer, Title: "Room", Plural: "rooms", Description: "A room.",
		Schema:  map[string]any{"type": "object", "properties": map[string]any{"url": map[string]any{"type": "string"}, "name": map[string]any{"type": "string"}}},
		Secrets: []string{"url"},
	}, nil)
	p := addontest.New(t, a)
	ctx := context.Background()
	cs, err := a.Panel.Create(ctx, "chat.room", addon.NewResource{Spec: map[string]any{"name": "ops"}, Secrets: map[string]string{"url": "https://hooks.example.com/1"}}, addon.Change{})
	if err != nil {
		t.Fatal(err)
	}
	id := cs.Changes[0].ID
	room, _ := p.Resource(id)
	var settings struct {
		URL string `json:"url"`
	}
	json.Unmarshal(room.Spec, &settings)
	if !strings.HasPrefix(settings.URL, id+"/url.chg_api") {
		t.Fatalf("the room holds %s", room.Spec)
	}
	if v, err := a.Panel.Secret(ctx, settings.URL); err != nil || v != "https://hooks.example.com/1" {
		t.Errorf("the secret = %q, %v", v, err)
	}
	if _, err := a.Panel.Create(ctx, "chat.room", addon.NewResource{Spec: map[string]any{"url": "https://hooks.example.com/2"}}, addon.Change{}); !addon.IsCode(err, "core.invalid") {
		t.Errorf("a value in a secret field answered %v", err)
	}
	if _, err := a.Panel.Create(ctx, "chat.room", addon.NewResource{Spec: map[string]any{}, Secrets: map[string]string{"name": "ops"}}, addon.Change{}); !addon.IsCode(err, "core.invalid") {
		t.Errorf("a value for a field that isn't a secret's answered %v", err)
	}
}

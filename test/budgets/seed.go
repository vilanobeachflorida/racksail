package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// How long turning modules on and taking the data in may keep the panel
// busy.
const workTimeout = 10 * time.Minute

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

// off lists the modules that aren't on, of those named, or of all of them
// when names is empty. A module is on once it's visible and ready, and
// active once a resource needs it.
func off(modules []moduleState, names []string) []string {
	var ids []string
	for _, m := range modules {
		if len(names) > 0 && !slices.Contains(names, m.Manifest.ID) {
			continue
		}
		if m.State != "on" && m.State != "active" {
			ids = append(ids, m.Manifest.ID)
		}
	}
	return ids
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
	Op    string         `json:"op"`
	Kind  string         `json:"kind"`
	ID    string         `json:"id,omitempty"`
	Scope *scope         `json:"scope,omitempty"`
	Spec  map[string]any `json:"spec"`
}

type scope struct {
	Level string `json:"level"`
	ID    string `json:"id,omitempty"`
}

type changeSet struct {
	Title   string   `json:"title"`
	Changes []change `json:"changes"`
}

// changeSets is the data as the change sets that put it in: the admins in
// one, and each account with its owner and its sites in one of its own, as
// someone adding a customer would.
func changeSets(d Data) []changeSet {
	var sets []changeSet
	if d.Admins > 0 {
		admins := changeSet{Title: "Add the admins"}
		for i := 1; i <= d.Admins; i++ {
			admins.Changes = append(admins.Changes, change{
				Op: "create", Kind: "core.user", Scope: &scope{Level: "server"},
				Spec: map[string]any{
					"username": fmt.Sprintf("admin%d", i),
					"name":     fmt.Sprintf("Admin %d", i),
					"email":    fmt.Sprintf("admin%d@example.com", i),
				},
			})
		}
		sets = append(sets, admins)
	}
	for a := 1; a <= d.Accounts; a++ {
		slug := fmt.Sprintf("cust%03d", a)
		id := string(store.NewID("acct"))
		owned := &scope{Level: "account", ID: id}
		set := changeSet{Title: "Add " + slug, Changes: []change{
			{
				Op: "create", Kind: "core.account", ID: id, Scope: owned,
				Spec: map[string]any{"slug": slug, "name": fmt.Sprintf("Customer %d", a)},
			},
			{
				Op: "create", Kind: "core.user", Scope: owned,
				Spec: map[string]any{
					"username": slug + "-owner",
					"name":     fmt.Sprintf("Owner of customer %d", a),
					"email":    "owner@" + slug + ".example.com",
				},
			},
		}}
		for s := 1; s <= d.SitesPerAccount; s++ {
			set.Changes = append(set.Changes, change{
				Op: "create", Kind: "web.site", Scope: owned,
				Spec: map[string]any{
					"name":    fmt.Sprintf("site%d", s),
					"stack":   "static",
					"domains": []map[string]any{{"name": fmt.Sprintf("site%d.%s.example.com", s, slug)}},
				},
			})
		}
		sets = append(sets, set)
	}
	return sets
}

// seed puts the data in and waits for the panel to carry it out.
func seed(ctx context.Context, p *panel, d Data) error {
	sets := changeSets(d)
	for _, set := range sets {
		if _, err := p.post(ctx, "/api/v1/changesets", set); err != nil {
			return fmt.Errorf("%s: %w", set.Title, err)
		}
	}
	log.Printf("  submitted %d change sets: %s", len(sets), d)
	return p.waitIdle(ctx, workTimeout)
}

package capabilitiestest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Runtimes is a fake of builder.runtimes. It offers PHP 8.3.30 and 8.4.20
// with a few extensions, keeps each owner's recipe as if its changes had
// been applied, and has a build ready once SetReady says so.
type Runtimes struct {
	// Err, when set, is what every call answers.
	Err error

	mu       sync.Mutex
	recipes  map[store.ID]fakeRecipe
	ready    map[string]bool
	requests []capabilities.RuntimeRequest
}

type fakeRecipe struct {
	owner store.ID
	name  string
	hash  string
	spec  json.RawMessage
	// active is the build its link leads to: the newest of its hashes
	// SetReady made ready.
	active string
}

var _ capabilities.RuntimeBuilds = (*Runtimes)(nil)

// NewRuntimes returns a fake with nothing built.
func NewRuntimes() *Runtimes {
	return &Runtimes{recipes: map[store.ID]fakeRecipe{}, ready: map[string]bool{}}
}

// fakeVersions are what the fake offers.
var fakeVersions = []capabilities.RuntimeVersion{
	{Version: "8.3.30", Line: "8.3", Debian: "bookworm", Included: []string{"ctype", "json"}, Extensions: []capabilities.RuntimeOption{
		{Name: "intl", Available: true}, {Name: "redis", Available: true, Versions: []string{"6.3.0"}},
	}},
	{Version: "8.4.20", Line: "8.4", Debian: "bookworm", Included: []string{"ctype", "json"}, Extensions: []capabilities.RuntimeOption{
		{Name: "intl", Available: true}, {Name: "redis", Available: true, Versions: []string{"6.3.0"}},
		{Name: "imap", Reason: "needs_package", Message: "imap needs c-client, which Debian 13 doesn't have.", Params: map[string]string{"package": "c-client"}},
	}},
}

// Requests lists what Ensure was asked, in order.
func (r *Runtimes) Requests() []capabilities.RuntimeRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}

// SetReady says the build of a hash is installed, and switches the
// recipes that ask for it to it.
func (r *Runtimes) SetReady(hash string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ready[hash] = true
	for id, made := range r.recipes {
		if made.hash == hash {
			made.active = hash
			r.recipes[id] = made
		}
	}
}

// Offers implements capabilities.RuntimeBuilds.
func (r *Runtimes) Offers(ctx context.Context) ([]capabilities.RuntimeOffer, error) {
	if r.Err != nil {
		return nil, r.Err
	}
	return []capabilities.RuntimeOffer{{Runtime: "php", Title: "PHP", Versions: slices.Clone(fakeVersions)}}, nil
}

// Hash implements capabilities.RuntimeBuilds: it resolves a line to its
// version, gives redis its release and sorts the extensions.
func (r *Runtimes) Hash(recipe capabilities.RuntimeRecipe) (capabilities.RuntimeRecipe, string, error) {
	if r.Err != nil {
		return recipe, "", r.Err
	}
	if recipe.Runtime != "php" {
		return recipe, "", fmt.Errorf("the fake builds PHP only, not %s", recipe.Runtime)
	}
	var version *capabilities.RuntimeVersion
	for i, v := range fakeVersions {
		if v.Version == recipe.Version || v.Line == recipe.Version {
			version = &fakeVersions[i]
		}
	}
	if version == nil {
		return recipe, "", fmt.Errorf("the fake doesn't build PHP %s", recipe.Version)
	}
	out := recipe
	out.Version = version.Version
	out.Extensions = slices.Clone(recipe.Extensions)
	out.Flags = slices.Clone(recipe.Flags)
	out.Ini = maps.Clone(recipe.Ini)
	for i, e := range out.Extensions {
		j := slices.IndexFunc(version.Extensions, func(o capabilities.RuntimeOption) bool { return o.Name == e.Name })
		if j < 0 || !version.Extensions[j].Available {
			return recipe, "", fmt.Errorf("the fake can't build %s for PHP %s", e.Name, version.Version)
		}
		if e.Version == "" && len(version.Extensions[j].Versions) > 0 {
			out.Extensions[i].Version = version.Extensions[j].Versions[0]
		}
	}
	slices.SortFunc(out.Extensions, func(a, b capabilities.RuntimeExtension) int { return strings.Compare(a.Name, b.Name) })
	slices.Sort(out.Flags)
	data, _ := json.Marshal(out)
	sum := sha256.Sum256(data)
	return out, hex.EncodeToString(sum[:]), nil
}

// Ensure implements capabilities.RuntimeBuilds.
func (r *Runtimes) Ensure(ctx context.Context, rd store.Reader, req capabilities.RuntimeRequest) (capabilities.RuntimePlan, error) {
	if r.Err != nil {
		return capabilities.RuntimePlan{}, r.Err
	}
	if err := req.Validate(); err != nil {
		return capabilities.RuntimePlan{}, err
	}
	recipe, hash, err := r.Hash(req.Recipe)
	if err != nil {
		return capabilities.RuntimePlan{}, err
	}
	spec, _ := json.Marshal(map[string]any{
		"runtime": recipe.Runtime, "version": recipe.Version, "extensions": recipe.Extensions, "flags": recipe.Flags,
		"ini": recipe.Ini, "restart": req.Restart, "checks": req.Checks,
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, req)
	plan := capabilities.RuntimePlan{Hash: hash, BundlePath: "/opt/racksail/runtimes/builds/" + hash, Ready: r.ready[hash]}
	for id, made := range r.recipes {
		if made.owner == req.Owner.ID && made.name == req.Name {
			plan.Recipe, plan.Path, plan.Active = id, "/opt/racksail/runtimes/current/"+string(id), made.active
			if made.hash != hash {
				plan.Changes = []changeset.Change{{Op: changeset.OpUpdate, Kind: "builder.recipe", ID: id, Spec: spec}}
				active := made.active
				if r.ready[hash] {
					active = hash
				}
				r.recipes[id] = fakeRecipe{owner: made.owner, name: made.name, hash: hash, spec: spec, active: active}
			}
			return plan, nil
		}
	}
	id := store.NewID("brcp")
	r.recipes[id] = fakeRecipe{owner: req.Owner.ID, name: req.Name, hash: hash, spec: spec}
	if r.ready[hash] {
		r.recipes[id] = fakeRecipe{owner: req.Owner.ID, name: req.Name, hash: hash, spec: spec, active: hash}
	}
	plan.Recipe, plan.Path = id, "/opt/racksail/runtimes/current/"+string(id)
	plan.Changes = []changeset.Change{{
		Op: changeset.OpCreate, Kind: "builder.recipe", ID: id, Scope: req.Owner.Scope, Spec: spec,
		Labels: req.Owner.Labels(map[string]string{"racksail.com/runtime": req.Name}),
	}}
	return plan, nil
}

// Bundle implements capabilities.RuntimeBuilds.
func (r *Runtimes) Bundle(ctx context.Context, rd store.Reader, hash string) (capabilities.RuntimeBundle, error) {
	if r.Err != nil {
		return capabilities.RuntimeBundle{}, r.Err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	b := capabilities.RuntimeBundle{Hash: hash, Ready: r.ready[hash]}
	for id, made := range r.recipes {
		if made.hash == hash {
			b.Recipes = append(b.Recipes, id)
		}
	}
	slices.Sort(b.Recipes)
	b.Building = !b.Ready && len(b.Recipes) > 0
	return b, nil
}

// Release implements capabilities.RuntimeBuilds.
func (r *Runtimes) Release(ctx context.Context, rd store.Reader, owner capabilities.Owner) ([]changeset.Change, error) {
	if r.Err != nil {
		return nil, r.Err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []changeset.Change
	for id, made := range r.recipes {
		if made.owner == owner.ID {
			out = append(out, changeset.Change{Op: changeset.OpDelete, Kind: "builder.recipe", ID: id})
			delete(r.recipes, id)
		}
	}
	slices.SortFunc(out, func(a, b changeset.Change) int { return strings.Compare(string(a.ID), string(b.ID)) })
	return out, nil
}

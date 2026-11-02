package builder

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// RuntimeLabel names which of an owner's builds a recipe is, such as php.
const RuntimeLabel = "racksail.com/runtime"

// runtimes provides builder.runtimes.
type runtimes struct{ m *Module }

var _ capabilities.RuntimeBuilds = runtimes{}

// Offers implements capabilities.RuntimeBuilds.
func (runtimes) Offers(context.Context) ([]capabilities.RuntimeOffer, error) { return Offers(), nil }

// Offers lists every runtime, its versions and what each can be built
// with: the availability matrix screens build their forms from.
func Offers() []capabilities.RuntimeOffer {
	var out []capabilities.RuntimeOffer
	for _, rt := range runtimeNames {
		offer := capabilities.RuntimeOffer{Runtime: rt, Title: runtimeTitles[rt]}
		for _, rel := range Releases(rt) {
			latest, _ := LatestRelease(rt, rel.Line())
			v := capabilities.RuntimeVersion{Version: rel.Version, Line: rel.Line(), EndOfLife: rel.EndOfLife, Latest: latest.Version == rel.Version,
				Debian: rel.Debian, DownloadBytes: rel.Source.Size}
			if bin, ok := rel.Binaries[AMD64]; ok {
				v.DownloadBytes = bin.Size
			}
			if rt == PHP {
				v.Included = slices.Clone(phpBase)
				for _, ext := range Extensions() {
					b, a := ExtensionBuildFor(ext, rel)
					if a.Reason == "not_in_line" {
						continue
					}
					o := capabilities.RuntimeOption{Name: ext.Name, Summary: ext.Summary, Available: a.Available, Reason: a.Reason, Params: a.Params,
						Message: a.Message, Requires: slices.Clone(ext.Requires)}
					for _, p := range b.PECL {
						o.Versions = append(o.Versions, p.Version)
					}
					v.Extensions = append(v.Extensions, o)
				}
			}
			for _, f := range Flags(rt) {
				a := FlagFor(f, rel)
				if a.Reason == "not_in_line" {
					continue
				}
				v.Flags = append(v.Flags, capabilities.RuntimeOption{Name: f.Name, Summary: f.Summary, Available: a.Available, Reason: a.Reason, Params: a.Params, Message: a.Message})
			}
			offer.Versions = append(offer.Versions, v)
		}
		out = append(out, offer)
	}
	return out
}

func toSpec(r capabilities.RuntimeRecipe) RecipeSpec {
	s := RecipeSpec{Runtime: r.Runtime, Version: r.Version, Flags: slices.Clone(r.Flags), Ini: r.Ini}
	for _, e := range r.Extensions {
		s.Extensions = append(s.Extensions, RecipeExtension{Name: e.Name, Version: e.Version})
	}
	return s
}

func fromContent(c RecipeContent) capabilities.RuntimeRecipe {
	r := capabilities.RuntimeRecipe{Runtime: c.Runtime, Version: c.Version, Flags: slices.Clone(c.Flags), Ini: c.Ini}
	for _, e := range c.Extensions {
		r.Extensions = append(r.Extensions, capabilities.RuntimeExtension{Name: e.Name, Version: e.Version})
	}
	return r
}

// Hash implements capabilities.RuntimeBuilds.
func (runtimes) Hash(recipe capabilities.RuntimeRecipe) (capabilities.RuntimeRecipe, string, error) {
	s := toSpec(recipe)
	normalizeRecipe(&s)
	if fields := recipeProblems(s); len(fields) > 0 {
		return recipe, "", i18n.Invalid(fields...)
	}
	c := s.Content()
	return fromContent(c), c.Hash(), nil
}

// Ensure implements capabilities.RuntimeBuilds.
func (rt runtimes) Ensure(ctx context.Context, rd store.Reader, req capabilities.RuntimeRequest) (capabilities.RuntimePlan, error) {
	if err := req.Validate(); err != nil {
		return capabilities.RuntimePlan{}, err
	}
	spec := toSpec(req.Recipe)
	normalizeRecipe(&spec)
	spec.Restart, spec.Checks = slices.Clone(req.Restart), slices.Clone(req.Checks)
	fields := append(recipeProblems(spec), usesProblems(spec, req.Owner.Scope.Level)...)
	if len(fields) > 0 {
		return capabilities.RuntimePlan{}, i18n.Invalid(fields...)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return capabilities.RuntimePlan{}, err
	}
	c := spec.Content()
	hash := c.Hash()
	plan := capabilities.RuntimePlan{Hash: hash, BundlePath: BundlePath(hash)}
	b, err := rt.Bundle(ctx, rd, hash)
	if err != nil {
		return capabilities.RuntimePlan{}, err
	}
	plan.Ready = b.Ready
	owned, err := capabilities.OwnedBy(ctx, rd, Recipe.Name(), req.Owner.ID)
	if err != nil {
		return capabilities.RuntimePlan{}, err
	}
	for _, r := range owned {
		if r.Labels[RuntimeLabel] != req.Name {
			continue
		}
		plan.Recipe, plan.Path = r.ID, LinkPath(r.ID)
		if obj, err := Recipe.Decode(r); err == nil && obj.Status.Active != nil {
			plan.Active = obj.Status.Active.Hash
		}
		if !sameSpec(r.Spec, raw) {
			plan.Changes = []changeset.Change{{Op: changeset.OpUpdate, Kind: Recipe.Name(), ID: r.ID, Spec: raw}}
		}
		return plan, nil
	}
	id := store.NewID(Recipe.Info().Prefix)
	plan.Recipe, plan.Path = id, LinkPath(id)
	plan.Changes = []changeset.Change{{
		Op: changeset.OpCreate, Kind: Recipe.Name(), ID: id, Scope: req.Owner.Scope, Spec: raw,
		Labels: req.Owner.Labels(map[string]string{RuntimeLabel: req.Name}),
	}}
	return plan, nil
}

// sameSpec compares two specs as JSON values.
func sameSpec(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	ja, _ := json.Marshal(x)
	jb, _ := json.Marshal(y)
	return bytes.Equal(ja, jb)
}

// Bundle implements capabilities.RuntimeBuilds: what the recipes and the
// cache say of a hash.
func (rt runtimes) Bundle(ctx context.Context, rd store.Reader, hash string) (capabilities.RuntimeBundle, error) {
	if !ValidHash(hash) {
		return capabilities.RuntimeBundle{}, ErrBadHash.New("hash", hash)
	}
	b := capabilities.RuntimeBundle{Hash: hash}
	q := store.Query{Kind: Recipe.Name(), Limit: store.MaxLimit}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return b, err
		}
		for _, r := range page.Items {
			if r.Deleted() {
				continue
			}
			obj, err := Recipe.Decode(r)
			if err != nil {
				return b, err
			}
			c := obj.Spec.Content()
			if c.Hash() == hash {
				b.Recipes = append(b.Recipes, obj.ID)
				b.Runtime, b.Version, b.Path = c.Runtime, c.Version, BundlePath(hash)
				if bu := obj.Status.Build; bu != nil && bu.Hash == hash && bu.pending() {
					b.Building = true
				}
			}
			for _, ref := range []*BuildRef{obj.Status.Active, obj.Status.Previous} {
				if ref != nil && ref.Hash == hash {
					b.Ready, b.Path, b.Source, b.Size = true, ref.Path, ref.Source, ref.Size
					b.Runtime, b.Version = ref.Recipe.Runtime, ref.Recipe.Version
				}
			}
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	if _, cache, err := cacheSettings(ctx, rd); err == nil && cache != nil {
		for _, cb := range cache.Status.Bundles {
			if cb.Hash == hash {
				b.Ready, b.Path, b.Source, b.Size, b.Runtime, b.Version = true, cb.Path, cb.Source, cb.Size, cb.Runtime, cb.Version
			}
		}
	}
	if b.Ready {
		b.Building = false
	}
	slices.SortFunc(b.Recipes, func(x, y store.ID) int { return strings.Compare(string(x), string(y)) })
	return b, nil
}

// ErrBadHash refuses something that isn't a recipe hash.
var ErrBadHash = i18n.Define("builder.bad_hash", 400, "{hash} isn't a recipe hash: it has 64 hexadecimal digits.")

// Release implements capabilities.RuntimeBuilds.
func (runtimes) Release(ctx context.Context, rd store.Reader, owner capabilities.Owner) ([]changeset.Change, error) {
	if err := owner.Validate(); err != nil {
		return nil, fmt.Errorf("builder: %w", err)
	}
	return capabilities.ReleaseOwned(ctx, rd, owner.ID, Recipe.Name())
}

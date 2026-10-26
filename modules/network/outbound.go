package network

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An account's outbound address carries what runs in its slice: the
// firewall marks what the account's user sends, and what the slice's
// control group sends, which systemd adds to a set of the firewall as the
// slice starts. A drop-in on the slice names the set; applying the firewall
// empties its sets, so what runs already is added to them again.

// outboundDropIn names the drop-in that puts an account's slice in its set.
const outboundDropIn = "racksail-network"

// cgroupRoot is where the cgroup2 tree is mounted.
const cgroupRoot = "/sys/fs/cgroup"

// outboundDropInContent is the drop-in of a slice whose control group goes
// in a set of the firewall.
func outboundDropInContent(set string) []byte {
	return []byte(system.GeneratedHeader + "\n[Slice]\nNFTSet=cgroup:inet:" + system.FirewallTable + ":" + set + "\n")
}

// OutboundSlice is an account's slice and the set its control group goes in.
type OutboundSlice struct {
	Slice string `json:"slice" doc:"The account's slice" example:"racksail-accounts-acme.slice"`
	Set   string `json:"set" doc:"The firewall's set of control groups whose traffic leaves from the account's address" example:"out_acme"`
}

// SyncOutboundSetsInput lists the slices whose traffic leaves from an
// address of their account's own.
type SyncOutboundSetsInput struct {
	Slices []OutboundSlice `json:"slices,omitempty" doc:"The accounts' slices with their sets"`
}

// Validate implements agent.Input.
func (in SyncOutboundSetsInput) Validate() error {
	if len(in.Slices) > 10000 {
		return fmt.Errorf("give at most 10000 slices")
	}
	for _, s := range in.Slices {
		slug, ok := strings.CutPrefix(strings.TrimSuffix(s.Slice, ".slice"), "racksail-accounts-")
		if !ok || !strings.HasSuffix(s.Slice, ".slice") || !accountSlugPattern.MatchString(slug) || s.Set != outboundSet(slug) {
			return fmt.Errorf("%s with %s isn't an account's slice and its set", s.Slice, s.Set)
		}
	}
	return nil
}

// SyncOutboundSets keeps what puts accounts' slices in the firewall's sets:
// it takes the drop-in off the slices of accounts that no longer send from
// an address of their own, and adds the control groups of the slices that
// run now to their sets, which applying the firewall emptied.
var SyncOutboundSets = agent.Register(agent.Def[SyncOutboundSetsInput, agent.Result]{
	Name:    "network.SyncOutboundSets",
	Summary: "Mark what accounts send from their own addresses",
	Description: "Removes the drop-in that puts an account's slice in a set of the firewall from the slices not listed, and adds the " +
		"control groups of the listed slices that are running to their sets, so the firewall marks what they send. Slices that " +
		"start later add themselves, as their drop-in says.",
	Effects: func(in SyncOutboundSetsInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFirewall, Action: "mark", Target: "accounts", Detail: fmt.Sprintf("%d slices", len(in.Slices))}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SyncOutboundSetsInput) (agent.Result, error) {
		units, files, fw := env.System.Units, env.System.Files, env.System.Firewall
		var effects []system.Effect
		// Drop-ins of slices that aren't listed any more.
		keep := map[string]bool{}
		for _, s := range in.Slices {
			keep[s.Slice] = true
		}
		var stale []string
		entries, err := files.ReadDir(ctx, system.UnitDir)
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return agent.Result{}, err
		}
		for _, e := range entries {
			name := path.Base(e.Path)
			unit, isDropIns := strings.CutSuffix(name, ".d")
			if !isDropIns || !strings.HasPrefix(unit, "racksail-accounts-") || !strings.HasSuffix(unit, ".slice") || keep[unit] {
				continue
			}
			if _, err := files.Stat(ctx, path.Join(system.UnitDir, name, outboundDropIn+".conf")); err == nil {
				stale = append(stale, unit)
			}
		}
		slices.Sort(stale)
		for _, unit := range stale {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: path.Join(system.UnitDir, unit+".d", outboundDropIn+".conf")})
		}
		// Running slices whose control group isn't in their set.
		type missing struct {
			ref  system.SetRef
			path string
		}
		var add []missing
		for _, s := range in.Slices {
			st, err := units.Status(ctx, s.Slice)
			if err != nil || !st.Active() {
				continue
			}
			cg, _ := slicePath(s.Slice)
			if _, err := files.Stat(ctx, path.Join(cgroupRoot, cg)); err != nil {
				continue
			}
			ref := system.SetRef{Family: "inet", Table: system.FirewallTable, Set: s.Set}
			elems, err := fw.Elements(ctx, ref)
			if errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, fmt.Errorf("the firewall has no set %s; apply the firewall first", s.Set)
			}
			if err != nil {
				return agent.Result{}, err
			}
			if !slices.ContainsFunc(elems, func(e system.SetElement) bool { return e.Value == cg }) {
				add = append(add, missing{ref: ref, path: cg})
				effects = append(effects, system.Effect{Type: system.EffectFirewall, Action: "mark", Target: s.Slice})
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		for _, unit := range stale {
			if err := units.RemoveDropIn(ctx, unit, outboundDropIn); err != nil {
				return agent.Result{}, err
			}
		}
		if len(stale) > 0 {
			if err := units.DaemonReload(ctx); err != nil {
				return agent.Result{}, err
			}
		}
		for _, m := range add {
			if err := fw.AddElements(ctx, m.ref, system.SetElement{Value: m.path}); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effects...), nil
	},
})

// outboundSteps are what puts the slices of accounts with an outbound
// address in their sets: a drop-in on each, and, once the firewall with the
// sets is applied, filling them. Slices without one lose the drop-in.
func outboundSteps(rules []system.OutboundRule, accounts map[int]string) (dropIns []agent.Step, sync agent.Step) {
	var in SyncOutboundSetsInput
	for _, o := range rules {
		slug, ok := accounts[o.UID]
		if !ok || o.Cgroups == "" {
			continue
		}
		slice := system.AccountSlice(slug)
		in.Slices = append(in.Slices, OutboundSlice{Slice: slice, Set: o.Cgroups})
		dropIns = append(dropIns, agent.EnsureDropIn.Titled("Mark what "+slug+" sends",
			agent.DropInInput{Unit: slice, Name: outboundDropIn, Content: outboundDropInContent(o.Cgroups)}))
	}
	return dropIns, SyncOutboundSets.Titled("Mark what accounts send from their own addresses", in)
}

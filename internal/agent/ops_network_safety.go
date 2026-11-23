package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// RollBackNetworkInput names the change to roll back.
type RollBackNetworkInput struct {
	Token string `json:"token" doc:"The token ApplyNetworkConfig returned"`
}

// Validate implements Input.
func (in RollBackNetworkInput) Validate() error {
	if !tokenPattern.MatchString(in.Token) {
		return fmt.Errorf("the token isn't one ApplyNetworkConfig returns")
	}
	return nil
}

// RollBackNetworkConfig puts the previous network configuration back now,
// rather than when the time to confirm runs out, for someone who sees the
// change didn't do what they wanted.
var RollBackNetworkConfig = Register(Def[RollBackNetworkInput, Result]{
	Name:    "RollBackNetworkConfig",
	Summary: "Undo a network change now",
	Description: "Puts back the network configuration from before a change applied with confirmWithin, without waiting for its time to run out. " +
		"A change that was already rolled back changes nothing; a change that was confirmed, or a token when no change is waiting, is a conflict.",
	Effects: func(in RollBackNetworkInput) []system.Effect {
		return []system.Effect{{Type: system.EffectNetwork, Action: "roll-back", Target: "systemd-networkd"}}
	},
	Run: func(ctx context.Context, env *Env, in RollBackNetworkInput) (Result, error) {
		if env.Runtime == nil {
			return Result{}, errNoRuntime
		}
		done, err := env.Runtime.rollBackNow(ctx, in.Token, env.Check)
		if err != nil || !done {
			return Unchanged(), err
		}
		return Changed(system.Effect{Type: system.EffectNetwork, Action: "roll-back", Target: "systemd-networkd"}), nil
	},
})

// rollBackNow rolls the pending change back at once, reporting whether it
// was still waiting. In check mode nothing changes.
func (rt *Runtime) rollBackNow(ctx context.Context, token string, check bool) (bool, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	pending, err := rt.loadPending(ctx)
	if err != nil {
		return false, err
	}
	if pending == nil {
		last, err := rt.loadLast(ctx)
		switch {
		case err != nil:
			return false, err
		case last != nil && last.Token == token && last.Outcome == networkRolledBack:
			return false, nil
		case last != nil && last.Token == token && last.Outcome == networkConfirmed:
			return false, ErrConflict.New("op", "RollBackNetworkConfig", "reason", "the change was confirmed at "+last.Time.Format(time.RFC3339))
		}
		return false, ErrConflict.New("op", "RollBackNetworkConfig", "reason", "no network change is waiting to be confirmed")
	}
	if pending.Token != token {
		return false, ErrConflict.New("op", "RollBackNetworkConfig", "reason", "the token is for another network change")
	}
	if check {
		return true, nil
	}
	previous := map[string][]byte{}
	for name, content := range pending.Previous {
		previous[name] = []byte(content)
	}
	if err := rt.backend.Network.ApplyConfig(ctx, previous); err != nil {
		return false, err
	}
	if rt.rollback != nil {
		rt.rollback.Stop()
		rt.rollback = nil
	}
	if err := rt.saveLast(ctx, pending.Token, networkRolledBack); err != nil {
		return false, err
	}
	if err := rt.removeState(ctx, networkPendingFile); err != nil {
		return false, err
	}
	rt.log.Info("the network change was undone before its time ran out")
	rt.events.publish(Event{
		Type: EventNetworkRolledBack, Time: rt.now().UTC(), Token: pending.Token, Fingerprint: pending.Fingerprint, Undone: true,
		Message: "The network change was undone before it was confirmed.",
	})
	return true, nil
}

// PersistFirewall saves the firewall the agent last applied, with the
// addresses its sets hold for good, where the boot unit loads it before the
// network comes up, and keeps that unit installed and enabled.
var PersistFirewall = Register(Def[Empty, Result]{
	Name:    "PersistFirewall",
	Summary: "Keep the firewall across reboots",
	Description: "Saves the ruleset ApplyFirewall last applied, with the addresses its sets hold for good, such as blocked countries, to " +
		system.FirewallBootFile + ", and installs and enables " + system.FirewallBootUnitName + ", which loads it at boot " +
		"before any network interface comes up. Bans that expire aren't saved. Before any ruleset was applied it changes nothing.",
	Effects: func(Empty) []system.Effect {
		return []system.Effect{
			{Type: system.EffectFile, Action: "write", Target: system.FirewallBootFile},
			{Type: system.EffectService, Action: "enable", Target: system.FirewallBootUnitName},
		}
	},
	Run: func(ctx context.Context, env *Env, _ Empty) (Result, error) {
		files := env.System.Files
		ruleset, err := files.ReadFile(ctx, lastRuleset, 8<<20)
		if errors.Is(err, system.ErrNotFound) {
			return Unchanged(), nil
		}
		if err != nil {
			return Result{}, err
		}
		tables, err := system.CheckRuleset(ruleset)
		if err != nil {
			return Result{}, err
		}
		elements := map[system.SetRef][]system.SetElement{}
		for _, t := range tables {
			for _, set := range t.Sets {
				ref := system.SetRef{Family: t.Family, Table: t.Name, Set: set}
				if !ref.Valid() {
					continue
				}
				elems, err := env.System.Firewall.Elements(ctx, ref)
				if errors.Is(err, system.ErrNotFound) {
					continue
				}
				if err != nil {
					return Result{}, err
				}
				// Addresses that expire, such as bans, aren't kept: they
				// would make the file differ every time it is saved, and a
				// watcher bans an address again when it comes back. Nor are
				// control groups, which systemd adds as slices start: they
				// don't exist yet when the file loads at boot.
				var kept []system.SetElement
				for _, e := range elems {
					if e.Timeout <= 0 && (system.ValidSetElement(e.Value) || system.ValidPortElement(e.Value)) {
						kept = append(kept, e)
					}
				}
				if len(kept) > 0 {
					elements[ref] = kept
				}
			}
		}
		script, err := system.FirewallBootScript(ruleset, elements)
		if err != nil {
			return Result{}, err
		}
		unit := system.FirewallBootUnit()
		var effects []system.Effect
		if old, err := files.ReadFile(ctx, system.FirewallBootFile, 64<<20); err != nil || !bytes.Equal(old, script) {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: system.FirewallBootFile})
		}
		units := env.System.Units
		if old, err := units.ReadUnit(ctx, system.FirewallBootUnitName); err != nil || !bytes.Equal(old, unit) {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: system.UnitDir + "/" + system.FirewallBootUnitName})
		}
		st, err := units.Status(ctx, system.FirewallBootUnitName)
		enabled := err == nil && st.UnitFileState == "enabled"
		if !enabled {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "enable", Target: system.FirewallBootUnitName})
		}
		if len(effects) == 0 {
			return Unchanged(), nil
		}
		if env.Check {
			return Changed(effects...), nil
		}
		if err := ensureStateDir(ctx, env); err != nil {
			return Result{}, err
		}
		if err := files.WriteFile(ctx, system.FirewallBootFile, script, 0o600, system.Owner{}); err != nil {
			return Result{}, err
		}
		if err := units.WriteUnit(ctx, system.FirewallBootUnitName, unit); err != nil {
			return Result{}, err
		}
		if err := units.DaemonReload(ctx); err != nil {
			return Result{}, err
		}
		if err := units.Enable(ctx, system.FirewallBootUnitName); err != nil {
			return Result{}, err
		}
		return Changed(effects...), nil
	},
})

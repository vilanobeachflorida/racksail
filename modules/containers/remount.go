package containers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A container mounts its directories as they were mounted when it started,
// so it never sees a pool it uses become writable, and the pool can't
// become so while a container or its pins have it read-only.

func init() { agent.OnRemount("containers", holdOn) }

// heldContainer is a container to stop, or whose pins to take away, while
// what it mounts is mounted another way.
type heldContainer struct {
	engine  system.EngineRef
	name    string
	pinned  bool
	state   string
	started time.Time
}

// runs reports whether the container has processes.
func (h heldContainer) runs() bool {
	return slices.Contains([]string{"running", "restarting", "paused"}, h.state)
}

// scopes are the units the engines run their containers in, by what comes
// before a container's ID.
var scopes = map[string]string{system.RuntimeDocker: "docker-", system.RuntimePodman: "libpod-"}

// holdOn finds the containers of the server's engines that have something at
// or below the mount points.
func holdOn(ctx context.Context, env *agent.Env, mounts []string) (*agent.Hold, error) {
	below := func(m pinnedMount) bool {
		return slices.ContainsFunc(mounts, func(dir string) bool { return m.Source == dir || strings.HasPrefix(m.Source, dir+"/") })
	}
	var held []heldContainer
	hold := &agent.Hold{}
	for _, runtime := range []string{system.RuntimeDocker, system.RuntimePodman} {
		e := system.EngineRef{Runtime: runtime}
		names, err := recorded(ctx, env, e)
		if err != nil {
			return nil, err
		}
		pinned := map[string]bool{}
		for _, name := range names {
			rec, _, err := readRecord(ctx, env, e, name)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(rec.Mounts, below) {
				pinned[name] = true
			}
		}
		if len(pinned) == 0 {
			continue
		}
		list, err := env.System.Containers.ListContainers(ctx, e, nil)
		if err != nil && !errors.Is(err, system.ErrEngineStopped) {
			return nil, engineErr(e, err)
		}
		// A container in the network of one that restarts loses it, so it
		// restarts too.
		affected := map[string]bool{}
		for grown := true; grown; {
			grown = false
			for _, c := range list {
				if affected[c.Name] || !pinned[c.Name] && !affected[c.NetworkOf] {
					continue
				}
				affected[c.Name], affected[c.ID], grown = true, true, true
			}
		}
		for _, c := range list {
			if !affected[c.Name] {
				continue
			}
			h := heldContainer{engine: e, name: c.Name, pinned: pinned[c.Name], state: c.State, started: c.StartedAt}
			held = append(held, h)
			delete(pinned, c.Name)
			if h.runs() {
				hold.Effects = append(hold.Effects, system.Effect{Type: system.EffectProcess, Action: "restart", Target: "container " + c.Name})
				hold.Units = append(hold.Units, scopes[runtime]+c.ID+".scope")
			}
		}
		// Those the engine doesn't list have pins all the same.
		for _, name := range names {
			if pinned[name] {
				held = append(held, heldContainer{engine: e, name: name, pinned: true})
			}
		}
	}
	if len(held) == 0 {
		return nil, nil
	}
	// They start again in the order they were started in, which has those
	// that need another after it, and stop the other way round.
	slices.SortStableFunc(held, func(a, b heldContainer) int { return a.started.Compare(b.started) })
	c := env.System.Containers
	hold.LetGo = func(ctx context.Context) error {
		for _, h := range slices.Backward(held) {
			if h.state == "paused" {
				if err := c.UnpauseContainer(ctx, h.engine, h.name); err != nil {
					return engineErr(h.engine, err)
				}
			}
			if h.runs() {
				if err := c.StopContainer(ctx, h.engine, h.name, 0); err != nil && !errors.Is(err, system.ErrNotFound) {
					return engineErr(h.engine, err)
				}
			}
			if h.pinned {
				if err := unpin(ctx, env, h.engine, h.name, false); err != nil {
					return err
				}
			}
		}
		return nil
	}
	hold.Again = func(ctx context.Context) error {
		var errs []error
		for _, h := range held {
			if err := h.again(ctx, env); err != nil && h.runs() {
				errs = append(errs, fmt.Errorf("starting the container %s again: %w", h.name, err))
			}
		}
		return errors.Join(errs...)
	}
	return hold, nil
}

// again pins what a container mounts to what is mounted now and has it go
// on as it did. One that didn't run is pinned again when it starts, too.
func (h heldContainer) again(ctx context.Context, env *agent.Env) error {
	if h.pinned {
		if err := repin(ctx, env, h.engine, h.name); err != nil {
			return err
		}
	}
	if !h.runs() {
		return nil
	}
	c := env.System.Containers
	if err := c.StartContainer(ctx, h.engine, h.name); err != nil {
		return engineErr(h.engine, err)
	}
	if h.state == "paused" {
		return engineErr(h.engine, c.PauseContainer(ctx, h.engine, h.name))
	}
	return nil
}

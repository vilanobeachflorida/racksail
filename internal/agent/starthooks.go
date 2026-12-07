package agent

import (
	"context"
	"slices"
	"sync"
)

// startHooks are what modules' agent code does each time the agent starts,
// before it tells systemd it is ready: what a boot took away, such as the
// mounts below /run, is put back before the services ordered after the
// agent start and look for it.
var startHooks struct {
	sync.Mutex
	list []startHook
}

type startHook struct {
	name string
	run  func(ctx context.Context, env *Env) error
}

// OnStart registers what the agent does each time it starts, before it is
// ready, in the order registered. A hook that fails is logged and the
// others still run, since a service waiting on the agent must not wait for
// ever. A hook never calls on what starts after the agent, such as the
// container engines, which would wait for the agent in turn.
func OnStart(name string, run func(ctx context.Context, env *Env) error) {
	startHooks.Lock()
	defer startHooks.Unlock()
	startHooks.list = append(startHooks.list, startHook{name: name, run: run})
}

// runStartHooks runs the registered hooks against the runtime's backend.
func (rt *Runtime) runStartHooks(ctx context.Context) {
	startHooks.Lock()
	hooks := slices.Clone(startHooks.list)
	startHooks.Unlock()
	for _, h := range hooks {
		env := &Env{System: rt.backend, Log: rt.log.With("hook", h.name), Runtime: rt, Caller: CallerLocal, InProcess: true}
		if err := h.run(ctx, env); err != nil {
			rt.log.Error("putting back what the agent keeps across boots", "hook", h.name, "error", err)
		}
	}
}

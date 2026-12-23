package containers

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// What an app or a stack mounts of the server as it is, a server directory
// volume or an absolute path a compose file binds, isn't made for it, as
// the directories of its data volumes and a stack's own directories are,
// and an engine refuses to make a container whose bind mount's source
// isn't there. A change that would mount such a path is refused when it is
// planned, rather than fail once it is applied, and EnsureContainer refuses
// one that went missing since before it touches the container that runs.

// hostMount is a path of the server an app or a stack mounts as it is,
// with the field of its settings that names it, and whether it may write
// there.
type hostMount struct {
	path, field string
	written     bool
}

// checkHostPaths refuses a change that has an app or a stack mount a path
// of the server that isn't there: every one it mounts when the change makes
// it or starts it again, and otherwise the ones the change adds, so an app
// whose directory went missing can still be changed, stopped and removed.
func (m *Module) checkHostPaths(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op == changeset.OpDelete || len(ch.After) == 0 {
		return nil
	}
	svc := m.services()
	if svc == nil || svc.Agent == nil {
		return nil
	}
	// Settings that can't be read are the kind's validation's to refuse.
	mounts, err := hostMounts(ch.Kind, ch.After)
	if err != nil || len(mounts) == 0 {
		return nil
	}
	_, starts, err := startsContainers(ch)
	if err != nil {
		return nil
	}
	if !starts && len(ch.Before) > 0 {
		if before, err := hostMounts(ch.Kind, ch.Before); err == nil {
			mounts = slices.DeleteFunc(mounts, func(h hostMount) bool {
				return slices.ContainsFunc(before, func(b hostMount) bool { return b.path == h.path })
			})
		}
	}
	if len(mounts) == 0 {
		return nil
	}
	client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, ch.Server)
	if err != nil {
		// A server that can't be asked now is asked again before the
		// container is made.
		return nil
	}
	var fields []i18n.FieldError
	for _, h := range mounts {
		info, err := agent.StatPath.Call(ctx, client, agent.PathInput{Path: h.path}, agent.CallOptions{Owner: ch.ID})
		if err == nil && !info.Exists {
			fields = append(fields, ErrHostPathMissing.New("path", h.path).At(h.field))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

// hostMounts are the paths of the server an app's or a stack's settings
// mount as they are.
func hostMounts(kind string, raw json.RawMessage) ([]hostMount, error) {
	switch kind {
	case AppKind.Name():
		var s AppSpec
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		var out []hostMount
		for i, v := range s.Volumes {
			if v.Type == VolumeHost && hostPath(v.Source) {
				out = append(out, hostMount{path: v.Source, field: fmt.Sprintf("spec.volumes[%d].source", i), written: !v.ReadOnly})
			}
		}
		return out, nil
	case StackKind.Name():
		var s StackSpec
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return stackHostMounts(s)
	}
	return nil, nil
}

// stackHostMounts are the absolute paths a stack's compose file binds out
// of the stack's own directory, whose directories its plan makes. A path
// that takes the value of a secret variable, which only applying the stack
// reads, is left for the agent to find.
func stackHostMounts(s StackSpec) ([]hostMount, error) {
	vars := stackVars(s)
	p, err := ParseCompose([]byte(s.Compose), vars)
	if err != nil {
		return nil, err
	}
	// Read again with other values for the secret variables, what takes
	// one of them moves.
	for _, n := range s.SecretEnvNames {
		if _, ok := s.Env[n]; !ok {
			vars[n] = "another-secret"
		}
	}
	q, err := ParseCompose([]byte(s.Compose), vars)
	if err != nil {
		return nil, err
	}
	var out []hostMount
	for i, svc := range p.Services {
		for j, mnt := range svc.Mounts {
			src := mnt.Source
			if mnt.Type != MountBind || !hostPath(src) || src == s.DataDir || under(src, s.DataDir) {
				continue
			}
			if i >= len(q.Services) || j >= len(q.Services[i].Mounts) || q.Services[i].Mounts[j].Source != src {
				continue
			}
			if k := slices.IndexFunc(out, func(h hostMount) bool { return h.path == src }); k >= 0 {
				out[k].written = out[k].written || !mnt.ReadOnly
				continue
			}
			out = append(out, hostMount{path: src, field: "spec.compose", written: !mnt.ReadOnly})
		}
	}
	return out, nil
}

// hostPath reports whether a mount's source is a path of the server to
// find there: not the engine's socket nor the server's time zone, which
// every server has.
func hostPath(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && !slices.Contains(engineSockets, p) && !slices.Contains(readOnlyHostFiles, p)
}

package containers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The server's engines run as root and open a bind mount's source by its
// path each time a container starts, at boot and on restarts the agent
// never sees, so a link put in place of a directory on the way would have
// them mount whatever it names. Their containers mount pins instead
// (system.Pins): the agent checks each source, opens it without following
// links and mounts what it opened on a pin, which stays that directory
// whatever becomes of its path. It pins again before every start it makes
// and, from what pinRecords keep, as it starts after a boot, before the
// engines do. An account's engine runs as its user, who could reach what a
// link names anyway, so its mounts aren't pinned.

// pinRecords is where the agent keeps what the pins of the server's
// containers hold: a file a container, in a directory an engine.
var pinRecords = path.Join(system.AgentStateDir, "container-pins")

// pinnedMount is what one pin holds.
type pinnedMount struct {
	Source   string `json:"source"`
	ReadOnly bool   `json:"readOnly,omitempty"`
}

// pinRecord is what a container's pins hold, by their numbers.
type pinRecord struct {
	Mounts []pinnedMount `json:"mounts"`
}

// recordsMu keeps two operations from writing records at once.
var recordsMu sync.Mutex

// maxPinRecord bounds a record read back.
const maxPinRecord = 1 << 20

func init() { agent.OnStart("containers.pins", restorePins) }

// pinDir holds a container's pins.
func pinDir(e system.EngineRef, name string) string {
	return path.Join(system.PinsDir, e.Runtime, name)
}

// pinTarget is a container's pin numbered i.
func pinTarget(e system.EngineRef, name string, i int) string {
	return path.Join(pinDir(e, name), strconv.Itoa(i))
}

func recordPath(e system.EngineRef, name string) string {
	return path.Join(pinRecords, e.Runtime, name+".json")
}

// pinnable reports whether a mount of an engine's container is pinned:
// every bind mount of the server's engines' containers but of what root
// alone keeps, the engine's socket and the time zone, in whose place
// nobody else can put a link.
func pinnable(e system.EngineRef, m system.ContainerMount) bool {
	return !e.Rootless() && m.Type == "bind" && !rootOwned(e, m)
}

// pinPlan is how a container mounts through its pins: its mounts as its
// engine is given them, each pinned one's source the pin's, and what the
// pins hold, in order.
func pinPlan(e system.EngineRef, name string, mounts []system.ContainerMount) ([]system.ContainerMount, []pinnedMount) {
	out := slices.Clone(mounts)
	var held []pinnedMount
	for i, m := range mounts {
		if !pinnable(e, m) {
			continue
		}
		out[i].Source = pinTarget(e, name, len(held))
		held = append(held, pinnedMount{Source: m.Source, ReadOnly: m.ReadOnly})
	}
	return out, held
}

// pinsLabel says what a container's pins hold. It is among the settings
// the container's hash covers, so a container made before its mounts were
// pinned is made again.
func pinsLabel(held []pinnedMount) string {
	raw, _ := json.Marshal(held)
	return string(raw)
}

// ensurePinned pins source on target unless target holds it already.
func ensurePinned(ctx context.Context, env *agent.Env, e system.EngineRef, source, target string, readOnly bool) error {
	base, err := dataBase(e, source)
	if err != nil {
		return err
	}
	rel := strings.TrimPrefix(source, base+"/")
	pins := env.System.Pins
	if ok, err := pins.Pinned(ctx, base, rel, target, readOnly); err != nil || ok {
		return err
	}
	return pins.Pin(ctx, base, rel, target, readOnly)
}

// pin keeps a record of what a container's pins hold and pins each of its
// mounts that isn't pinned to what it names now, which checkBinds checked.
// It returns the mounts its engine is given. fresh takes the pins the
// container had away first, as making it again does.
func pin(ctx context.Context, env *agent.Env, e system.EngineRef, name string, mounts []system.ContainerMount, fresh bool) ([]system.ContainerMount, error) {
	out, held := pinPlan(e, name, mounts)
	if fresh {
		if err := unpin(ctx, env, e, name, len(held) == 0); err != nil {
			return nil, err
		}
	}
	if len(held) == 0 {
		return out, nil
	}
	if err := writeRecord(ctx, env, e, name, pinRecord{Mounts: held}); err != nil {
		return nil, err
	}
	for i, m := range held {
		if err := ensurePinned(ctx, env, e, m.Source, pinTarget(e, name, i), m.ReadOnly); err != nil {
			return nil, fmt.Errorf("pinning %s for the container %s: %w", m.Source, name, err)
		}
	}
	return out, nil
}

// repin pins a container's mounts again from its record, once they pass
// the checks making the container passed, before its engine starts it. A
// container with no record mounts nothing pinned.
func repin(ctx context.Context, env *agent.Env, e system.EngineRef, name string) error {
	if e.Rootless() {
		return nil
	}
	rec, ok, err := readRecord(ctx, env, e, name)
	if err != nil || !ok {
		return err
	}
	mounts := make([]system.ContainerMount, 0, len(rec.Mounts))
	for _, m := range rec.Mounts {
		mount := system.ContainerMount{Type: "bind", Source: m.Source, ReadOnly: m.ReadOnly}
		if err := allowedSource(e, mount); err != nil {
			return fmt.Errorf("%w: %w", err, system.ErrInvalid)
		}
		mounts = append(mounts, mount)
	}
	if err := checkBinds(ctx, env, e, mounts); err != nil {
		return err
	}
	for i, m := range rec.Mounts {
		if err := ensurePinned(ctx, env, e, m.Source, pinTarget(e, name, i), m.ReadOnly); err != nil {
			return fmt.Errorf("pinning %s for the container %s: %w", m.Source, name, err)
		}
	}
	return nil
}

// unpin takes a container's pins away and, with forget, its record, as
// removing the container does.
func unpin(ctx context.Context, env *agent.Env, e system.EngineRef, name string, forget bool) error {
	if e.Rootless() {
		return nil
	}
	if err := env.System.Pins.Unpin(ctx, pinDir(e, name)); err != nil {
		return err
	}
	if !forget {
		return nil
	}
	recordsMu.Lock()
	defer recordsMu.Unlock()
	err := env.System.Files.Beneath(system.AgentStateDir).Remove(ctx, recordPath(e, name))
	if errors.Is(err, system.ErrNotFound) {
		return nil
	}
	return err
}

// unpinEngine takes every pin of an engine's containers away, with their
// records, as removing what the engine kept does.
func unpinEngine(ctx context.Context, env *agent.Env, e system.EngineRef) error {
	if e.Rootless() {
		return nil
	}
	if err := env.System.Pins.Unpin(ctx, path.Join(system.PinsDir, e.Runtime)); err != nil {
		return err
	}
	recordsMu.Lock()
	defer recordsMu.Unlock()
	err := env.System.Files.Beneath(system.AgentStateDir).RemoveAll(ctx, path.Join(pinRecords, e.Runtime))
	if errors.Is(err, system.ErrNotFound) {
		return nil
	}
	return err
}

// writeRecord keeps what a container's pins hold, unless it is kept so
// already.
func writeRecord(ctx context.Context, env *agent.Env, e system.EngineRef, name string, rec pinRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	recordsMu.Lock()
	defer recordsMu.Unlock()
	files := env.System.Files.Beneath(system.AgentStateDir)
	if have, err := files.ReadFile(ctx, recordPath(e, name), maxPinRecord); err == nil && string(have) == string(raw) {
		return nil
	}
	if err := env.System.Files.Beneath(path.Dir(system.AgentStateDir)).Mkdir(ctx, system.AgentStateDir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	for _, dir := range []string{pinRecords, path.Join(pinRecords, e.Runtime)} {
		if err := files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return err
		}
	}
	return files.WriteFile(ctx, recordPath(e, name), raw, 0o600, system.Owner{})
}

// readRecord reads what a container's pins hold, reporting whether it has
// a record.
func readRecord(ctx context.Context, env *agent.Env, e system.EngineRef, name string) (pinRecord, bool, error) {
	recordsMu.Lock()
	raw, err := env.System.Files.Beneath(system.AgentStateDir).ReadFile(ctx, recordPath(e, name), maxPinRecord)
	recordsMu.Unlock()
	if errors.Is(err, system.ErrNotFound) {
		return pinRecord{}, false, nil
	}
	if err != nil {
		return pinRecord{}, false, err
	}
	var rec pinRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return pinRecord{}, false, fmt.Errorf("the record of what the container %s mounts: %w", name, err)
	}
	return rec, true, nil
}

// recorded lists the containers of an engine that have a record of their
// pins.
func recorded(ctx context.Context, env *agent.Env, e system.EngineRef) ([]string, error) {
	entries, err := env.System.Files.Beneath(system.AgentStateDir).ReadDir(ctx, path.Join(pinRecords, e.Runtime))
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(path.Base(entry.Path), ".json"); ok && system.ValidContainerName(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// restorePins pins the mounts of the server's containers again as the
// agent starts, since a boot empties system.PinsDir, before the engines
// start the containers their restart policies say to. A container whose
// mounts don't pass the checks any more stays unpinned, so its engine
// can't start it, rather than mount whatever its path names now.
func restorePins(ctx context.Context, env *agent.Env) error {
	var errs []error
	for _, runtime := range []string{system.RuntimeDocker, system.RuntimePodman} {
		e := system.EngineRef{Runtime: runtime}
		names, err := recorded(ctx, env, e)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, name := range names {
			if err := repin(ctx, env, e, name); err != nil {
				errs = append(errs, fmt.Errorf("the mounts of the container %s of %s: %w", name, engineName(e), err))
			}
		}
	}
	return errors.Join(errs...)
}

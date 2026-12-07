package agent

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The virtual machines module's operations: Incus's storage pools,
// instances, their power, snapshots, backups and disks, moving instances
// between servers, and the media they boot from. Incus runs every instance;
// the operations only ever pass it the config keys and devices that
// system.InstanceSpec allows.

var virtPoolPattern = lazyregexp.New(`^[a-z][a-z0-9-]{0,62}$`)

// checkVirtDir accepts a directory instances' disks or media may be kept
// in: under the VMs module's own directory or on a data disk.
func checkVirtDir(p string) error {
	if err := checkWrite(p); err != nil {
		return err
	}
	if !strings.HasPrefix(p, system.VirtDir+"/") && !strings.HasPrefix(p, system.DataDisksDir+"/") {
		return fmt.Errorf("%s isn't under %s or a data disk", p, system.VirtDir)
	}
	return nil
}

// checkSpec checks an instance's spec, and that the media it attaches are
// files Racksail reads.
func checkSpec(spec system.InstanceSpec) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	for _, d := range spec.Devices {
		if src := d["source"]; d["type"] == "disk" && strings.HasPrefix(src, "/") {
			if err := checkRead(src); err != nil {
				return err
			}
		}
	}
	return nil
}

// noSymlinkMedia refuses media reached through a symbolic link, before
// Incus is handed their paths.
func noSymlinkMedia(ctx context.Context, env *Env, spec system.InstanceSpec) error {
	for _, d := range spec.Devices {
		if src := d["source"]; d["type"] == "disk" && strings.HasPrefix(src, "/") {
			if err := checkNoSymlinks(ctx, env, src); err != nil {
				return err
			}
		}
	}
	return nil
}

// noHostDevices refuses a virtual machine a PCI device or graphics card the
// server needs, as its facts say: the controller of a disk it uses, a
// network card that is up, a bridge, the console's graphics card or part
// of the motherboard. The panel refuses them first; the agent holds to it
// whatever asks. A system container shares graphics cards with the server.
func noHostDevices(ctx context.Context, env *Env, spec system.InstanceSpec) error {
	if spec.Type != system.InstanceVM {
		return nil
	}
	var addresses []string
	for _, d := range spec.Devices {
		if a, ok := system.PassedThrough(d); ok {
			addresses = append(addresses, a)
		}
	}
	if len(addresses) == 0 {
		return nil
	}
	slices.Sort(addresses)
	facts, err := env.System.Facts.Facts(ctx)
	if err != nil {
		return err
	}
	for _, a := range addresses {
		if d, use, taken := facts.TakenFromHost(a); taken {
			name := d.Address
			if d.Name != "" {
				name = d.Name + " (" + d.Address + ")"
			}
			return ErrDeviceHost.New("device", name, "use", use)
		}
	}
	return nil
}

// instanceEffect describes an instance being made or changed: the memory
// it may use and the disk its disks may take.
func instanceEffect(action string, spec system.InstanceSpec) system.Effect {
	detail := "virtual machine"
	if spec.Type == system.InstanceContainer {
		detail = "system container"
	}
	e := system.Effect{Type: system.EffectService, Action: action, Target: spec.Name, Detail: detail}
	if action == "create" {
		e.MemoryBytes = system.SizeBytes(spec.Config["limits.memory"])
		for _, d := range spec.Devices {
			if d["type"] == "disk" && d["path"] == "/" {
				e.DiskBytes += system.SizeBytes(d["size"])
			}
		}
		for _, v := range spec.Volumes {
			e.DiskBytes += system.SizeBytes(v.Size)
		}
	}
	return e
}

// imageEffect is the download of the image an instance is made from, as
// far as is known without asking the image server.
func imageEffect(spec system.InstanceSpec) system.Effect {
	detail := "virtual machine image"
	if spec.Type == system.InstanceContainer {
		detail = "system container image"
	}
	return system.Effect{Type: system.EffectDownload, Action: "download", Target: spec.Source.Image, Source: spec.Source.Server, Detail: detail}
}

// imageDownload is the download of the image a new instance is made from,
// with its size, unless Incus keeps the image already. When the image
// server can't be asked, it still says where the image comes from.
func imageDownload(ctx context.Context, env *Env, spec system.InstanceSpec) (system.Effect, bool) {
	if spec.Source.Type != "image" {
		return system.Effect{}, false
	}
	e := imageEffect(spec)
	info, err := env.System.Virt.Image(ctx, spec.Source, spec.Type)
	switch {
	case err != nil:
	case info.Cached:
		return system.Effect{}, false
	default:
		e.DownloadBytes, e.DiskBytes = info.SizeBytes, info.SizeBytes
	}
	return e, true
}

// PoolInput makes a storage pool for instances' disks.
type PoolInput struct {
	Pool system.VirtPool `json:"pool" doc:"The storage pool"`
}

// Validate implements Input.
func (in PoolInput) Validate() error {
	p := in.Pool
	if !virtPoolPattern.MatchString(p.Name) {
		return fmt.Errorf("%q isn't a storage pool's name", p.Name)
	}
	if p.Driver != "" && p.Driver != "dir" && p.Driver != "btrfs" {
		return fmt.Errorf("storage driver %q", p.Driver)
	}
	return checkVirtDir(p.Source)
}

// EnsureVirtPool makes a storage pool for instances' disks.
var EnsureVirtPool = Register(Def[PoolInput, Result]{
	Name:        "vms.EnsurePool",
	Summary:     "Make a storage pool for machines' disks",
	Description: "Makes an Incus storage pool that keeps machines' disks in a directory under the VMs module's own or on a data disk. Nothing happens when the pool is there.",
	Effects: func(in PoolInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "create", Target: "incus pool " + in.Pool.Name, Detail: in.Pool.Source}}
	},
	Run: func(ctx context.Context, env *Env, in PoolInput) (Result, error) {
		effect := system.Effect{Type: system.EffectStorage, Action: "create", Target: "incus pool " + in.Pool.Name, Detail: in.Pool.Source}
		if err := checkNoSymlinks(ctx, env, in.Pool.Source); err != nil {
			return Result{}, err
		}
		if env.Check {
			st, err := env.System.Virt.Status(ctx)
			if err == nil && slices.ContainsFunc(st.Pools, func(p system.VirtPool) bool { return p.Name == in.Pool.Name }) {
				return Unchanged(), nil
			}
			return Changed(effect), nil
		}
		made, err := env.System.Virt.EnsurePool(ctx, in.Pool)
		if err != nil || !made {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// VirtPoolName names a storage pool.
type VirtPoolName struct {
	Name string `json:"name" doc:"The storage pool's name"`
}

// Validate implements Input.
func (in VirtPoolName) Validate() error {
	if !virtPoolPattern.MatchString(in.Name) {
		return fmt.Errorf("%q isn't a storage pool's name", in.Name)
	}
	return nil
}

// DeleteVirtPool removes a storage pool nothing uses.
var DeleteVirtPool = Register(Def[VirtPoolName, Result]{
	Name:        "vms.DeletePool",
	Summary:     "Remove a storage pool for machines' disks",
	Description: "Removes an Incus storage pool that no machine and no volume uses any more. A pool that isn't there is left alone; one still in use is refused.",
	Effects: func(in VirtPoolName) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "delete", Target: "incus pool " + in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in VirtPoolName) (Result, error) {
		effect := system.Effect{Type: system.EffectStorage, Action: "delete", Target: "incus pool " + in.Name}
		st, err := env.System.Virt.Status(ctx)
		if errors.Is(err, system.ErrNotFound) {
			return Unchanged(), nil
		}
		if err != nil {
			return Result{}, err
		}
		i := slices.IndexFunc(st.Pools, func(p system.VirtPool) bool { return p.Name == in.Name })
		if i < 0 {
			return Unchanged(), nil
		}
		if env.Check {
			if st.Pools[i].UsedBy > 0 {
				return Result{}, fmt.Errorf("the storage pool %s still holds %d disks: %w", in.Name, st.Pools[i].UsedBy, system.ErrNotEmpty)
			}
			return Changed(effect), nil
		}
		if _, err := env.System.Virt.DeletePool(ctx, in.Name); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// InstanceInput is an instance's spec.
type InstanceInput struct {
	Spec system.InstanceSpec `json:"spec" doc:"The instance as it should be"`
}

// Validate implements Input.
func (in InstanceInput) Validate() error { return checkSpec(in.Spec) }

// sameInstance reports whether an instance already is as spec says: the
// config keys Racksail manages, its devices, its description and its
// volumes, none smaller than asked.
func sameInstance(cur system.Instance, spec system.InstanceSpec) bool {
	if cur.Description != spec.Description || cur.Type != spec.Type {
		return false
	}
	want := maps.Clone(spec.Config)
	if want == nil {
		want = map[string]string{}
	}
	want[system.InstanceOwnerKey] = spec.Owner
	have := map[string]string{}
	for k, v := range cur.Config {
		if system.ManagedInstanceConfig(k) || k == system.InstanceOwnerKey {
			have[k] = v
		}
	}
	if !maps.Equal(have, want) || len(cur.Devices) != len(spec.Devices) {
		return false
	}
	for k, d := range spec.Devices {
		if !maps.Equal(map[string]string(cur.Devices[k]), map[string]string(d)) {
			return false
		}
	}
	if len(cur.Volumes) != len(spec.Volumes) {
		return false
	}
	for _, v := range spec.Volumes {
		i := slices.IndexFunc(cur.Volumes, func(c system.VolumeSpec) bool { return c.Name == v.Name })
		if i < 0 || system.SizeBytes(cur.Volumes[i].Size) < system.SizeBytes(v.Size) {
			return false
		}
	}
	return true
}

// EnsureInstance makes an instance, or changes one to its spec.
var EnsureInstance = Register(Def[InstanceInput, Result]{
	Name:    "vms.EnsureInstance",
	Summary: "Make or change a machine",
	Description: "Makes an Incus virtual machine or system container from an image, empty or as a copy, or gives an existing one the config, devices and volumes asked for. " +
		"Only the config keys and devices Racksail sets are allowed: nothing makes an instance privileged or gives it raw settings, " +
		"and a virtual machine isn't given a PCI device or graphics card the server needs, such as the controller of a disk it uses or a network card that is up. " +
		"A running virtual machine whose change needs a reboot, such as a new PCI device, is restarted. Nothing happens when the instance is as asked.",
	Effects: func(in InstanceInput) []system.Effect {
		out := []system.Effect{instanceEffect("create", in.Spec)}
		if in.Spec.Source.Type == "image" {
			out = append([]system.Effect{imageEffect(in.Spec)}, out...)
		}
		return out
	},
	Run: func(ctx context.Context, env *Env, in InstanceInput) (Result, error) {
		spec := in.Spec
		if err := noSymlinkMedia(ctx, env, spec); err != nil {
			return Result{}, err
		}
		cur, err := env.System.Virt.Instance(ctx, spec.Name)
		missing := errors.Is(err, system.ErrNotFound)
		switch {
		case missing && spec.Source.Type == "backup":
			// Only importing its backup makes it, which hasn't yet.
			return Unchanged(), nil
		case missing:
		case err != nil:
			return Result{}, err
		case cur.Owner != spec.Owner:
			return Result{}, ErrConflict.New("op", "vms.EnsureInstance", "reason", fmt.Sprintf("an instance called %s is already there and isn't this machine", spec.Name))
		case sameInstance(cur, spec):
			return Unchanged(), nil
		}
		if err := noHostDevices(ctx, env, spec); err != nil {
			return Result{}, err
		}
		if missing {
			effects := []system.Effect{instanceEffect("create", spec)}
			if download, ok := imageDownload(ctx, env, spec); ok {
				effects = append([]system.Effect{download}, effects...)
			}
			if env.Check {
				return Changed(effects...), nil
			}
			if err := env.System.Virt.CreateInstance(ctx, spec); err != nil {
				return Result{}, err
			}
			return Changed(effects...), nil
		}
		effects := []system.Effect{instanceEffect("update", spec)}
		if system.UpdateNeedsRestart(cur, spec) {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: spec.Name, Detail: "to apply its new hardware"})
		}
		for _, v := range cur.Volumes {
			if !slices.ContainsFunc(spec.Volumes, func(s system.VolumeSpec) bool { return s.Name == v.Name }) {
				effects = append(effects, system.Effect{Type: system.EffectStorage, Action: "delete", Target: v.Name, Destructive: true, Detail: "a disk of " + spec.Name})
			}
		}
		if env.Check {
			return Changed(effects...), nil
		}
		if err := env.System.Virt.UpdateInstance(ctx, spec); err != nil {
			return Result{}, err
		}
		return Changed(effects...), nil
	},
})

var ownerPattern = lazyregexp.New(`^[A-Za-z0-9_.-]{1,100}$`)

// InstanceName names one of the instances Racksail manages: its name, and
// the resource it belongs to, which must match.
type InstanceName struct {
	Name  string `json:"name" doc:"The instance's name"`
	Owner string `json:"owner" doc:"The resource the instance belongs to"`
}

// Validate implements Input.
func (in InstanceName) Validate() error {
	if !system.ValidInstanceName(in.Name) {
		return fmt.Errorf("%q isn't an instance name", in.Name)
	}
	if !ownerPattern.MatchString(in.Owner) {
		return fmt.Errorf("owner %q", in.Owner)
	}
	return nil
}

// owned finds an instance and checks whose it is.
func owned(ctx context.Context, env *Env, op string, in InstanceName) (system.Instance, error) {
	cur, err := env.System.Virt.Instance(ctx, in.Name)
	if err != nil {
		return system.Instance{}, err
	}
	if cur.Owner != in.Owner {
		return system.Instance{}, ErrConflict.New("op", op, "reason", fmt.Sprintf("the instance %s isn't this machine", in.Name))
	}
	return cur, nil
}

// DeleteInstance removes an instance with its snapshots and volumes.
var DeleteInstance = Register(Def[InstanceName, Result]{
	Name:        "vms.DeleteInstance",
	Summary:     "Remove a machine",
	Description: "Stops and removes an instance with its disks, snapshots and the volumes made for it. An instance that isn't there is left alone.",
	Effects: func(in InstanceName) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "delete", Target: in.Name, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in InstanceName) (Result, error) {
		effect := system.Effect{Type: system.EffectService, Action: "delete", Target: in.Name, Destructive: true}
		_, err := owned(ctx, env, "vms.DeleteInstance", in)
		if errors.Is(err, system.ErrNotFound) {
			return Unchanged(), nil
		}
		if err != nil {
			return Result{}, err
		}
		if env.Check {
			return Changed(effect), nil
		}
		if err := env.System.Virt.DeleteInstance(ctx, in.Name); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// InstanceStateInput asks for an instance to be running, stopped or
// paused.
type InstanceStateInput struct {
	InstanceName
	// State is running, stopped or paused.
	State string `json:"state" enum:"running,stopped,paused" doc:"running, stopped or paused"`
	// Force stops without asking the guest to shut down.
	Force bool `json:"force,omitempty" doc:"Whether to stop without asking the guest to shut down"`
	// TimeoutSeconds is how long a clean stop waits for the guest.
	TimeoutSeconds int `json:"timeoutSeconds,omitempty" doc:"How long a clean stop waits for the guest, in seconds"`
	// IfPresent leaves an instance that isn't there, or an Incus that isn't
	// installed, alone, as when a module is turned off.
	IfPresent bool `json:"ifPresent,omitempty" doc:"Whether to leave an instance that isn't there alone rather than fail"`
	// SeenRunning is when the panel last saw the instance running. A
	// stopped instance that should run isn't started when the server
	// booted since: Incus starts those that autostart as the server boots,
	// in their order, and the others stay stopped.
	SeenRunning time.Time `json:"seenRunning,omitzero" doc:"When the panel last saw the instance running: one the server stopped as it restarted since is left to Incus, which starts those that autostart, in their order"`
}

// Validate implements Input.
func (in InstanceStateInput) Validate() error {
	if err := in.InstanceName.Validate(); err != nil {
		return err
	}
	if !slices.Contains([]string{"running", "stopped", "paused"}, in.State) {
		return fmt.Errorf("state %q", in.State)
	}
	if in.TimeoutSeconds < 0 || in.TimeoutSeconds > 3600 {
		return errors.New("a stop waits an hour at most")
	}
	return nil
}

// StateOutput is what changing an instance's state did.
type StateOutput struct {
	Result
	// Waiting names the bridge a network card waits for, when the instance
	// couldn't start because it isn't there yet.
	Waiting string `json:"waiting,omitempty" doc:"The bridge a network card waits for, when the instance couldn't start because it isn't there yet"`
	// Rebooted says the instance was left stopped because the server
	// restarted since it was last seen running.
	Rebooted bool `json:"rebooted,omitempty" doc:"Whether the instance was left stopped because the server restarted since it was last seen running"`
}

// AutostartGrace is how long after the server boots Incus has to start
// the machines that autostart before SetInstanceState starts them itself.
const AutostartGrace = 10 * time.Minute

// SetInstanceState starts, stops, pauses or resumes an instance as asked.
var SetInstanceState = Register(Def[InstanceStateInput, StateOutput]{
	Name:    "vms.SetInstanceState",
	Summary: "Start, stop or pause a machine",
	Description: "Brings an instance to the state asked for: running, stopped or paused. A clean stop asks the guest to shut down and cuts its power when it doesn't in time. " +
		"An instance whose network card's bridge isn't there yet waits for it, which the answer says. Nothing happens when the instance is in that state, " +
		"or when it should run but the server restarted since it was last seen running, since Incus starts the instances that autostart as the server boots.",
	Effects: func(in InstanceStateInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: stateVerb(in.State), Target: in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in InstanceStateInput) (StateOutput, error) {
		cur, err := owned(ctx, env, "vms.SetInstanceState", in.InstanceName)
		if in.IfPresent && errors.Is(err, system.ErrNotFound) {
			return StateOutput{}, nil
		}
		if err != nil {
			return StateOutput{}, err
		}
		var steps []string
		switch in.State {
		case "running":
			switch cur.State {
			case system.StateStopped, system.StateError:
				steps = []string{"start"}
			case system.StateFrozen:
				steps = []string{"unfreeze"}
			}
		case "stopped":
			if cur.State != system.StateStopped {
				steps = []string{"stop"}
			}
		case "paused":
			switch cur.State {
			case system.StateStopped, system.StateError:
				steps = []string{"start", "freeze"}
			case system.StateRunning:
				steps = []string{"freeze"}
			}
		}
		if len(steps) == 0 {
			return StateOutput{}, nil
		}
		if in.State == "running" && cur.State == system.StateStopped && !in.SeenRunning.IsZero() {
			// A machine that doesn't autostart stays stopped after the
			// server restarted. One that does is Incus's to start in its
			// order, and is started here once Incus had time to and
			// didn't, as when its bridge wasn't up yet.
			f, err := env.System.Facts.Facts(ctx)
			if err == nil && f.BootTime.After(in.SeenRunning) && (cur.Config["boot.autostart"] != "true" || f.CollectedAt.Sub(f.BootTime) < AutostartGrace) {
				return StateOutput{Rebooted: true}, nil
			}
		}
		effect := system.Effect{Type: system.EffectService, Action: stateVerb(in.State), Target: in.Name}
		if env.Check {
			return StateOutput{Result: Changed(effect)}, nil
		}
		for _, action := range steps {
			change := system.StateChange{Action: action, Force: in.Force, Timeout: time.Duration(in.TimeoutSeconds) * time.Second}
			err := env.System.Virt.SetInstanceState(ctx, in.Name, change)
			if errors.Is(err, system.ErrNoBridge) {
				return StateOutput{Waiting: bridgeOf(err)}, nil
			}
			if err != nil {
				return StateOutput{}, err
			}
		}
		return StateOutput{Result: Changed(effect)}, nil
	},
})

// bridgeOf reads the bridge's name out of an ErrNoBridge, which adapters
// write as "...: <bridge>: <ErrNoBridge>".
func bridgeOf(err error) string {
	msg := strings.TrimSuffix(err.Error(), ": "+system.ErrNoBridge.Error())
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		msg = msg[i+2:]
	}
	return msg
}

func stateVerb(state string) string {
	switch state {
	case "running":
		return "start"
	case "paused":
		return "pause"
	}
	return "stop"
}

// RestartInput restarts an instance.
type RestartInput struct {
	InstanceName
	Force bool `json:"force,omitempty" doc:"Whether to restart without asking the guest to shut down"`
}

// RestartInstance restarts a running instance.
var RestartInstance = Register(Def[RestartInput, Result]{
	Name:        "vms.RestartInstance",
	Summary:     "Restart a machine",
	Description: "Restarts a running instance, asking the guest to shut down first unless forced. An instance that isn't running is started.",
	Effects: func(in RestartInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "restart", Target: in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in RestartInput) (Result, error) {
		cur, err := owned(ctx, env, "vms.RestartInstance", in.InstanceName)
		if err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectService, Action: "restart", Target: in.Name}
		if env.Check {
			return Changed(effect), nil
		}
		action := "restart"
		switch cur.State {
		case system.StateStopped, system.StateError:
			action = "start"
		case system.StateFrozen:
			if err := env.System.Virt.SetInstanceState(ctx, in.Name, system.StateChange{Action: "unfreeze"}); err != nil {
				return Result{}, err
			}
		}
		if err := env.System.Virt.SetInstanceState(ctx, in.Name, system.StateChange{Action: action, Force: in.Force}); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// InstanceStatusInput names an instance to report on.
type InstanceStatusInput struct {
	Name string `json:"name" doc:"The instance's name"`
}

// Validate implements Input.
func (in InstanceStatusInput) Validate() error {
	if !system.ValidInstanceName(in.Name) {
		return fmt.Errorf("%q isn't an instance name", in.Name)
	}
	return nil
}

// InstanceStatusOutput is an instance as Incus has it, if it is there.
type InstanceStatusOutput struct {
	Found    bool            `json:"found" doc:"Whether the instance is there"`
	Instance system.Instance `json:"instance,omitzero" doc:"The instance, when it is there"`
	// Problem says why Incus couldn't be asked, such as when it isn't
	// installed yet.
	Problem string `json:"problem,omitempty" doc:"Why Incus couldn't be asked"`
}

// InstanceStatus reports an instance's state, usage, addresses and
// snapshots.
var InstanceStatus = Register(Def[InstanceStatusInput, InstanceStatusOutput]{
	Name:        "vms.InstanceStatus",
	Summary:     "Report a machine's state",
	Description: "Reports an instance as Incus has it: its state, what it uses, its addresses, its snapshots and what its guest says. An instance that isn't there, or an Incus that doesn't answer, is reported as such.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *Env, in InstanceStatusInput) (InstanceStatusOutput, error) {
		cur, err := env.System.Virt.Instance(ctx, in.Name)
		switch {
		case errors.Is(err, system.ErrNotFound):
			out := InstanceStatusOutput{}
			if _, serr := env.System.Virt.Status(ctx); serr != nil {
				out.Problem = serr.Error()
			}
			return out, nil
		case err != nil:
			return InstanceStatusOutput{Problem: err.Error()}, nil
		}
		return InstanceStatusOutput{Found: true, Instance: cur}, nil
	},
})

// InstanceList is every instance Racksail manages here.
type InstanceList struct {
	Instances []system.Instance `json:"instances" doc:"The instances"`
	// Problem says why Incus couldn't be asked.
	Problem string `json:"problem,omitempty" doc:"Why Incus couldn't be asked"`
}

// ListInstances lists the instances Racksail manages on the server.
var ListInstances = Register(Def[Empty, InstanceList]{
	Name:        "vms.ListInstances",
	Summary:     "List the machines",
	Description: "Lists every instance Racksail manages on the server with its state and what it uses. An Incus that doesn't answer is reported as such.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *Env, _ Empty) (InstanceList, error) {
		list, err := env.System.Virt.Instances(ctx)
		if err != nil {
			return InstanceList{Instances: []system.Instance{}, Problem: err.Error()}, nil
		}
		if list == nil {
			list = []system.Instance{}
		}
		return InstanceList{Instances: list}, nil
	},
})

// VirtStatus reports what Incus says about itself.
var VirtStatus = Register(Def[Empty, system.VirtStatus]{
	Name:        "vms.Status",
	Summary:     "Report Incus's state",
	Description: "Reports Incus's version, its storage pools and where it answers other servers.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *Env, _ Empty) (system.VirtStatus, error) {
		return env.System.Virt.Status(ctx)
	},
})

// InstanceSnapshotInput takes a snapshot of an instance.
type InstanceSnapshotInput struct {
	InstanceName
	Snapshot system.SnapshotRequest `json:"snapshot" doc:"The snapshot"`
}

// Validate implements Input.
func (in InstanceSnapshotInput) Validate() error {
	if err := in.InstanceName.Validate(); err != nil {
		return err
	}
	return in.Snapshot.Validate()
}

// CreateInstanceSnapshot takes a snapshot, unless one of that name is there.
var CreateInstanceSnapshot = Register(Def[InstanceSnapshotInput, Result]{
	Name:        "vms.CreateSnapshot",
	Summary:     "Take a snapshot of a machine",
	Description: "Takes a snapshot of an instance's disks, and of a running virtual machine's memory when asked. Nothing happens when a snapshot of that name is there.",
	Effects: func(in InstanceSnapshotInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "snapshot", Target: in.Name + "/" + in.Snapshot.Name}}
	},
	Run: func(ctx context.Context, env *Env, in InstanceSnapshotInput) (Result, error) {
		cur, err := owned(ctx, env, "vms.CreateSnapshot", in.InstanceName)
		if err != nil {
			return Result{}, err
		}
		if slices.ContainsFunc(cur.Snapshots, func(s system.InstanceSnapshot) bool { return s.Name == in.Snapshot.Name }) {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "snapshot", Target: in.Name + "/" + in.Snapshot.Name}
		if env.Check {
			return Changed(effect), nil
		}
		if err := env.System.Virt.CreateSnapshot(ctx, in.Name, in.Snapshot); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// SnapshotName names one of an instance's snapshots.
type SnapshotName struct {
	InstanceName
	Snapshot string `json:"snapshot" doc:"The snapshot's name"`
}

// Validate implements Input.
func (in SnapshotName) Validate() error {
	if err := in.InstanceName.Validate(); err != nil {
		return err
	}
	if !system.ValidSnapshotName(in.Snapshot) {
		return fmt.Errorf("%q isn't a snapshot name", in.Snapshot)
	}
	return nil
}

// RestoreInstanceSnapshot puts an instance back as a snapshot has it.
var RestoreInstanceSnapshot = Register(Def[SnapshotName, Result]{
	Name:        "vms.RestoreSnapshot",
	Summary:     "Restore a machine from a snapshot",
	Description: "Puts an instance's disks back as one of its snapshots has them, and its memory when the snapshot holds it. What changed since the snapshot is lost.",
	Effects: func(in SnapshotName) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "restore", Target: in.Name + "/" + in.Snapshot, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in SnapshotName) (Result, error) {
		cur, err := owned(ctx, env, "vms.RestoreSnapshot", in.InstanceName)
		if err != nil {
			return Result{}, err
		}
		if !slices.ContainsFunc(cur.Snapshots, func(s system.InstanceSnapshot) bool { return s.Name == in.Snapshot }) {
			return Result{}, fmt.Errorf("snapshot %s/%s: %w", in.Name, in.Snapshot, system.ErrNotFound)
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "restore", Target: in.Name + "/" + in.Snapshot, Destructive: true}
		if env.Check {
			return Changed(effect), nil
		}
		if err := env.System.Virt.RestoreSnapshot(ctx, in.Name, in.Snapshot); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// DeleteInstanceSnapshot removes a snapshot.
var DeleteInstanceSnapshot = Register(Def[SnapshotName, Result]{
	Name:        "vms.DeleteSnapshot",
	Summary:     "Remove a snapshot of a machine",
	Description: "Removes one of an instance's snapshots. A snapshot that isn't there is left alone.",
	Effects: func(in SnapshotName) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "delete", Target: in.Name + "/" + in.Snapshot, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in SnapshotName) (Result, error) {
		cur, err := owned(ctx, env, "vms.DeleteSnapshot", in.InstanceName)
		if err != nil {
			return Result{}, err
		}
		if !slices.ContainsFunc(cur.Snapshots, func(s system.InstanceSnapshot) bool { return s.Name == in.Snapshot }) {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "delete", Target: in.Name + "/" + in.Snapshot, Destructive: true}
		if env.Check {
			return Changed(effect), nil
		}
		if err := env.System.Virt.DeleteSnapshot(ctx, in.Name, in.Snapshot); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// ExportInput writes an instance's backup to a file.
type ExportInput struct {
	InstanceName
	Path string `json:"path" doc:"The file to write the backup to"`
	// Volumes are the volumes made for the instance to back up beside it.
	Volumes []system.VolumeFile `json:"volumes,omitempty" doc:"The volumes made for the instance to back up beside it, each to a file of its own"`
}

// Validate implements Input.
func (in ExportInput) Validate() error {
	if err := in.InstanceName.Validate(); err != nil {
		return err
	}
	if err := system.ValidVolumeFiles(in.Name, in.Volumes); err != nil {
		return err
	}
	for _, v := range in.Volumes {
		if err := checkWrite(v.Path); err != nil {
			return err
		}
	}
	return checkWrite(in.Path)
}

// ExportInstance writes a backup of an instance as a compressed tarball.
var ExportInstance = Register(Def[ExportInput, Result]{
	Name:    "vms.ExportInstance",
	Summary: "Write a machine's backup",
	Description: "Writes a backup of an instance, its config and root disk without its snapshots, as a compressed tarball inside a location Racksail manages, " +
		"and one of each of the volumes made for it that are asked for beside it.",
	Effects: func(in ExportInput) []system.Effect {
		return exportEffects(in)
	},
	Run: func(ctx context.Context, env *Env, in ExportInput) (Result, error) {
		if _, err := owned(ctx, env, "vms.ExportInstance", in.InstanceName); err != nil {
			return Result{}, err
		}
		for _, p := range append([]string{in.Path}, volumePaths(in.Volumes)...) {
			if err := checkNoSymlinks(ctx, env, path.Dir(p)); err != nil {
				return Result{}, err
			}
		}
		if env.Check {
			return Changed(exportEffects(in)...), nil
		}
		if err := env.System.Virt.ExportInstance(ctx, system.ExportRequest{Name: in.Name, Path: in.Path, Volumes: in.Volumes}); err != nil {
			return Result{}, err
		}
		return Changed(exportEffects(in)...), nil
	},
})

func exportEffects(in ExportInput) []system.Effect {
	out := []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Path, Detail: "a backup of " + in.Name}}
	for _, v := range in.Volumes {
		out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: v.Path, Detail: "a backup of " + v.Volume})
	}
	return out
}

func volumePaths(files []system.VolumeFile) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

// ImportInput makes an instance from a backup.
type ImportInput struct {
	InstanceName
	Pool string `json:"pool" doc:"The storage pool its disks go in"`
	Path string `json:"path" doc:"The backup, one ExportInstance wrote or another Incus server's"`
	// Volumes are backups of the volumes made for it, made into its
	// volumes first.
	Volumes []system.VolumeFile `json:"volumes,omitempty" doc:"Backups of the volumes made for it, made into its volumes first"`
	// WaitForFile answers that the backup isn't there yet rather than
	// fail, for a machine that is made before its backup is in place.
	WaitForFile bool `json:"waitForFile,omitempty" doc:"Whether to answer that the backup isn't there yet rather than fail"`
	// Replace puts the backup in place of an instance that is there, as a
	// restore does; otherwise one that is there is left as it is.
	Replace bool `json:"replace,omitempty" doc:"Whether to replace the instance when it is there, as a restore does; otherwise it is left as it is"`
}

// Validate implements Input.
func (in ImportInput) Validate() error {
	if err := in.InstanceName.Validate(); err != nil {
		return err
	}
	if !virtPoolPattern.MatchString(in.Pool) {
		return fmt.Errorf("%q isn't a storage pool's name", in.Pool)
	}
	if err := system.ValidVolumeFiles(in.Name, in.Volumes); err != nil {
		return err
	}
	for _, v := range in.Volumes {
		if err := checkRead(v.Path); err != nil {
			return err
		}
	}
	return checkRead(in.Path)
}

// ImportOutput says what of a backup didn't come with the instance.
type ImportOutput struct {
	Result
	// Dropped is what the backup had that Racksail doesn't give an
	// instance, such as config raw.lxc or a device of the server.
	Dropped []string `json:"dropped,omitempty" doc:"What the backup had that Racksail doesn't give an instance and was left out, such as config raw.lxc or device hostfs"`
	// Waiting says the backup isn't there yet, when asked to wait for it.
	Waiting bool `json:"waiting,omitempty" doc:"Whether the backup isn't there yet, when the import was asked to wait for it"`
}

// ImportInstance makes an instance from a backup, as the owner's. A backup
// is anyone's file, so only what Racksail would give an instance itself
// comes with it.
var ImportInstance = Register(Def[ImportInput, ImportOutput]{
	Name:    "vms.ImportInstance",
	Summary: "Restore a machine from its backup",
	Description: "Makes a stopped instance from a backup, with its disks in a storage pool, and its volumes from their backups. " +
		"Before anything can start it, every config key and device Racksail wouldn't give an instance, such as a PCI device the server needs, its profiles and its snapshots are dropped, " +
		"and a backup without a root disk, or of a container that would map the server's root user, is refused. " +
		"An instance of the machine already there is left as it is, or replaced when asked, as a restore does, and brought back as it was when the backup can't replace it; " +
		"a backup that isn't there yet is answered as such when asked to wait for it.",
	Effects: func(in ImportInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "create", Target: in.Name, Detail: "from " + in.Path, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in ImportInput) (ImportOutput, error) {
		effect := system.Effect{Type: system.EffectService, Action: "create", Target: in.Name, Detail: "from " + in.Path, Destructive: true}
		cur, err := env.System.Virt.Instance(ctx, in.Name)
		switch {
		case err == nil && cur.Owner == in.Owner && !in.Replace:
			return ImportOutput{}, nil
		case err == nil && cur.Owner != in.Owner:
			return ImportOutput{}, ErrConflict.New("op", "vms.ImportInstance", "reason", fmt.Sprintf("an instance called %s is already there and isn't this machine", in.Name))
		case err != nil && !errors.Is(err, system.ErrNotFound):
			return ImportOutput{}, err
		}
		if in.WaitForFile {
			files, ferr := beneath(env, in.Path, true)
			if ferr != nil {
				return ImportOutput{}, ferr
			}
			if _, serr := files.Stat(ctx, in.Path); errors.Is(serr, system.ErrNotFound) {
				return ImportOutput{Waiting: true}, nil
			}
		}
		for _, p := range append([]string{in.Path}, volumePaths(in.Volumes)...) {
			if err := checkNoSymlinks(ctx, env, p); err != nil {
				return ImportOutput{}, err
			}
		}
		if env.Check {
			return ImportOutput{Result: Changed(effect)}, nil
		}
		// A backup can come from another server, where the same addresses
		// were other devices, so a virtual machine's PCI devices are held
		// to what this server needs.
		facts, ferr := env.System.Facts.Facts(ctx)
		if ferr != nil {
			return ImportOutput{}, ferr
		}
		host := facts.HostDevices()
		var previous *system.ImportRequest
		if err == nil {
			// The instance there is kept in a backup of its own before it
			// goes, and brought back from it when the restore fails, so a
			// backup that is refused or broken doesn't lose the machine.
			dir := path.Join(system.VirtDir, "imports")
			if err := env.System.Files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
				return ImportOutput{}, err
			}
			prev := system.ImportRequest{Name: in.Name, Pool: cur.Pool, Owner: in.Owner, Path: path.Join(dir, in.Name+".previous.tar.gz"), HostDevices: host}
			for _, v := range cur.Volumes {
				prev.Volumes = append(prev.Volumes, system.VolumeFile{Volume: v.Name, Path: strings.TrimSuffix(prev.Path, ".tar.gz") + "." + v.Name + ".tar.gz"})
			}
			if err := env.System.Virt.ExportInstance(ctx, system.ExportRequest{Name: in.Name, Path: prev.Path, Volumes: prev.Volumes}); err != nil {
				return ImportOutput{}, fmt.Errorf("keeping %s before replacing it: %w", in.Name, err)
			}
			defer func() {
				for _, p := range append([]string{prev.Path}, volumePaths(prev.Volumes)...) {
					_ = env.System.Files.Remove(context.WithoutCancel(ctx), p)
				}
			}()
			if err := env.System.Virt.DeleteInstance(ctx, in.Name); err != nil {
				return ImportOutput{}, err
			}
			previous = &prev
		}
		res, err := env.System.Virt.ImportInstance(ctx, system.ImportRequest{Name: in.Name, Pool: in.Pool, Path: in.Path, Owner: in.Owner, Volumes: in.Volumes, HostDevices: host})
		if err != nil {
			if previous != nil {
				if _, rerr := env.System.Virt.ImportInstance(context.WithoutCancel(ctx), *previous); rerr != nil {
					return ImportOutput{}, errors.Join(err, fmt.Errorf("bringing %s back as it was: %w", in.Name, rerr))
				}
			}
			return ImportOutput{}, err
		}
		if len(res.Dropped) > 0 {
			effect.Detail += ", without " + strings.Join(res.Dropped, ", ")
		}
		return ImportOutput{Result: Changed(effect), Dropped: res.Dropped}, nil
	},
})

// KeepBackupInput copies a machine's backup into the imports directory.
type KeepBackupInput struct {
	From string `json:"from" doc:"The backup, such as one an account's archive holds"`
	To   string `json:"to" doc:"Where to keep it, in the imports directory"`
}

// Validate implements Input.
func (in KeepBackupInput) Validate() error {
	if !strings.HasPrefix(in.To, system.VirtDir+"/imports/") {
		return fmt.Errorf("%s isn't in the imports directory", in.To)
	}
	if err := checkRead(in.From); err != nil {
		return err
	}
	return checkWrite(in.To)
}

// KeepBackup copies a machine's backup into the imports directory, where
// the machine is made from it.
var KeepBackup = Register(Def[KeepBackupInput, Result]{
	Name:    "vms.KeepBackup",
	Summary: "Keep a machine's backup to make it from",
	Description: "Copies a machine's backup, such as one an account's archive holds, into the imports directory machines are made from. " +
		"Nothing happens when a file of the same size is there.",
	Effects: func(in KeepBackupInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.To, Source: in.From}}
	},
	Run: func(ctx context.Context, env *Env, in KeepBackupInput) (Result, error) {
		for _, p := range []string{in.From, path.Dir(in.To)} {
			if err := checkNoSymlinks(ctx, env, p); err != nil {
				return Result{}, err
			}
		}
		from, err := beneath(env, in.From, true)
		if err != nil {
			return Result{}, err
		}
		to, err := beneath(env, in.To, false)
		if err != nil {
			return Result{}, err
		}
		src, err := from.Stat(ctx, in.From)
		if err != nil {
			return Result{}, err
		}
		if !src.Mode.IsRegular() {
			return Result{}, fmt.Errorf("%s isn't a file: %w", in.From, system.ErrInvalid)
		}
		if cur, err := to.Stat(ctx, in.To); err == nil && cur.Mode.IsRegular() && cur.Size == src.Size {
			return Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.To, Source: in.From, DiskBytes: src.Size}
		if env.Check {
			return Changed(effect), nil
		}
		f, err := from.Open(ctx, in.From)
		if err != nil {
			return Result{}, err
		}
		defer f.Close()
		tmp := in.To + ".part"
		if err := to.WriteFrom(ctx, tmp, f, 0o600, system.Owner{}); err != nil {
			to.Remove(ctx, tmp)
			return Result{}, err
		}
		if err := to.Rename(ctx, tmp, in.To); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// DiskWriteInput writes a disk image into one of an instance's disks.
type DiskWriteInput struct {
	InstanceName
	Disk   system.DiskWrite `json:"disk" doc:"The disk and the image to write into it"`
	SHA256 string           `json:"sha256,omitempty" doc:"The image's SHA-256, checked before it is written"`
}

var sha256Pattern = lazyregexp.New(`^[0-9a-f]{64}$`)

// Validate implements Input.
func (in DiskWriteInput) Validate() error {
	if err := in.InstanceName.Validate(); err != nil {
		return err
	}
	if in.Disk.Instance != in.Name {
		return errors.New("the disk is another instance's")
	}
	if in.Disk.Disk != "root" && !(system.ValidInstanceName(in.Disk.Disk) && strings.HasPrefix(in.Disk.Disk, in.Name+"-")) {
		return fmt.Errorf("disk %q", in.Disk.Disk)
	}
	if !slices.Contains(system.DiskFormats, in.Disk.Format) {
		return fmt.Errorf("disk format %q", in.Disk.Format)
	}
	if in.SHA256 != "" && !sha256Pattern.MatchString(in.SHA256) {
		return errors.New("the image's SHA-256 is 64 hexadecimal digits")
	}
	return checkRead(in.Disk.Image)
}

// WriteInstanceDisk converts a disk image into one of a stopped instance's
// disks, for machines imported from another hypervisor.
var WriteInstanceDisk = Register(Def[DiskWriteInput, Result]{
	Name:    "vms.WriteDisk",
	Summary: "Write a disk image into a machine's disk",
	Description: "Converts a disk image, raw, qcow2, vmdk, vdi or vhdx, into one of a stopped virtual machine's disks with qemu-img, replacing what the disk held. " +
		"The image is checked against its SHA-256 first when one is given.",
	Effects: func(in DiskWriteInput) []system.Effect {
		return []system.Effect{{Type: system.EffectStorage, Action: "write", Target: in.Name + "/" + in.Disk.Disk, Detail: "from " + in.Disk.Image, Destructive: true}}
	},
	Run: func(ctx context.Context, env *Env, in DiskWriteInput) (Result, error) {
		if _, err := owned(ctx, env, "vms.WriteDisk", in.InstanceName); err != nil {
			return Result{}, err
		}
		if err := checkNoSymlinks(ctx, env, in.Disk.Image); err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectStorage, Action: "write", Target: in.Name + "/" + in.Disk.Disk, Detail: "from " + in.Disk.Image, Destructive: true}
		if env.Check {
			return Changed(effect), nil
		}
		if in.SHA256 != "" {
			sum, _, err := fileSum(ctx, env, in.Disk.Image, "sha256")
			if err != nil {
				return Result{}, err
			}
			if sum != in.SHA256 {
				return Result{}, fmt.Errorf("%s isn't the image that was checked: its SHA-256 is %s: %w", in.Disk.Image, sum, system.ErrInvalid)
			}
		}
		if err := env.System.Virt.WriteDisk(ctx, in.Disk); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// DiskReadInput writes one of an instance's disks to a file.
type DiskReadInput struct {
	InstanceName
	Disk system.DiskRead `json:"disk" doc:"The disk and where to write it"`
}

// Validate implements Input.
func (in DiskReadInput) Validate() error {
	if err := in.InstanceName.Validate(); err != nil {
		return err
	}
	if in.Disk.Instance != in.Name {
		return errors.New("the disk is another instance's")
	}
	if in.Disk.Disk != "root" && !(system.ValidInstanceName(in.Disk.Disk) && strings.HasPrefix(in.Disk.Disk, in.Name+"-")) {
		return fmt.Errorf("disk %q", in.Disk.Disk)
	}
	if in.Disk.Format != "raw" && in.Disk.Format != "qcow2" {
		return fmt.Errorf("disk format %q", in.Disk.Format)
	}
	if in.Disk.Snapshot != "" && !system.ValidSnapshotName(in.Disk.Snapshot) {
		return fmt.Errorf("snapshot %q", in.Disk.Snapshot)
	}
	return checkWrite(in.Disk.Path)
}

// ReadInstanceDisk writes one of an instance's disks to a file.
var ReadInstanceDisk = Register(Def[DiskReadInput, Result]{
	Name:    "vms.ReadDisk",
	Summary: "Write a machine's disk to a file",
	Description: "Writes one of a virtual machine's disks to a file inside a location Racksail manages, as raw or qcow2, for archives other hypervisors read: " +
		"as it is while the machine is stopped, or as one of its snapshots has it while it runs.",
	Effects: func(in DiskReadInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Disk.Path, Detail: "the disk " + in.Disk.Disk + " of " + in.Name}}
	},
	Run: func(ctx context.Context, env *Env, in DiskReadInput) (Result, error) {
		if _, err := owned(ctx, env, "vms.ReadDisk", in.InstanceName); err != nil {
			return Result{}, err
		}
		if err := checkNoSymlinks(ctx, env, path.Dir(in.Disk.Path)); err != nil {
			return Result{}, err
		}
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.Disk.Path, Detail: "the disk " + in.Disk.Disk + " of " + in.Name}
		if env.Check {
			return Changed(effect), nil
		}
		if err := env.System.Virt.ReadDisk(ctx, in.Disk); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// InspectDiskImage says what a disk image holds.
var InspectDiskImage = Register(Def[PathInput, system.DiskImageInfo]{
	Name:        "vms.DiskImage",
	Summary:     "Read what a disk image holds",
	Description: "Says what format a disk image file is in and how large the disk it holds is, with qemu-img.",
	ReadOnly:    true,
	Run: func(ctx context.Context, env *Env, in PathInput) (system.DiskImageInfo, error) {
		if err := checkNoSymlinks(ctx, env, in.Path); err != nil {
			return system.DiskImageInfo{}, err
		}
		return env.System.Virt.DiskImage(ctx, in.Path)
	},
})

// Checksum is what a download is checked against: its value, or a list of
// checksums published beside it.
type Checksum struct {
	// Algorithm is sha256 or sha512.
	Algorithm string `json:"algorithm" enum:"sha256,sha512" doc:"sha256 or sha512"`
	// Value is the checksum in hexadecimal; or, empty, List is fetched
	// and the entry for Name read from it.
	Value string `json:"value,omitempty" doc:"The checksum, in hexadecimal"`
	List  string `json:"list,omitempty" doc:"A list of checksums published beside the file, such as SHA256SUMS"`
	Name  string `json:"name,omitempty" doc:"The file's name in the list"`
}

var (
	hexPattern      = lazyregexp.New(`^[0-9a-f]+$`)
	listNamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,200}$`)
)

// Validate checks the algorithm and where the checksum comes from.
func (c Checksum) Validate() error {
	length := map[string]int{"sha256": 64, "sha512": 128}[c.Algorithm]
	switch {
	case length == 0:
		return fmt.Errorf("checksum algorithm %q", c.Algorithm)
	case c.Value != "":
		if len(c.Value) != length || !hexPattern.MatchString(c.Value) {
			return fmt.Errorf("a %s checksum is %d hexadecimal digits in lowercase", c.Algorithm, length)
		}
		if c.List != "" {
			return errors.New("give the checksum or a list of them, not both")
		}
	case c.List != "":
		if err := system.CheckFetchURL(c.List); err != nil {
			return err
		}
		if !listNamePattern.MatchString(c.Name) {
			return fmt.Errorf("%q isn't a file's name in the list", c.Name)
		}
	default:
		return errors.New("a download is checked against its checksum or a list of them")
	}
	return nil
}

func newHash(algorithm string) hash.Hash {
	if algorithm == "sha512" {
		return sha512.New()
	}
	return sha256.New()
}

// fileSum reads a file through its managed root and returns its checksum
// and size.
func fileSum(ctx context.Context, env *Env, p, algorithm string) (string, int64, error) {
	files, err := beneath(env, p, true)
	if err != nil {
		return "", 0, err
	}
	f, err := files.Open(ctx, p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := newHash(algorithm)
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// FetchMediaInput downloads a file, such as an ISO image, and checks it.
type FetchMediaInput struct {
	URL      string   `json:"url" doc:"Where the file comes from, over https"`
	Path     string   `json:"path" doc:"Where to keep it, in the ISO library"`
	Checksum Checksum `json:"checksum" doc:"What the file is checked against"`
	// Public downloads the file and its checksums from addresses anyone on
	// the internet reaches and from nowhere else, for URLs an account gave.
	Public bool `json:"public,omitempty" doc:"Whether to download only from public addresses, for URLs an account gave"`
	// Have is the file as it was when it was last checked.
	Have *MediaFile `json:"have,omitempty" doc:"The file as it was when it was last checked; when it is there unchanged, it is neither read nor downloaded again"`
}

// MediaFile is a file of the ISO library as it was when it was checked.
type MediaFile struct {
	SHA256    string    `json:"sha256" doc:"Its SHA-256"`
	SizeBytes int64     `json:"sizeBytes" doc:"Its size, in bytes"`
	ModTime   time.Time `json:"modTime" doc:"When it was last written"`
}

// unchanged reports whether a file is there as it was when it was checked,
// by its size and when it was written, which reading it again to hash it
// would only confirm.
func (h *MediaFile) unchanged(ctx context.Context, files system.Files, p string) (MediaOutput, bool) {
	if h == nil || !sha256Pattern.MatchString(h.SHA256) {
		return MediaOutput{}, false
	}
	info, err := files.Stat(ctx, p)
	if err != nil || !info.Mode.IsRegular() || info.Size != h.SizeBytes || !info.ModTime.Equal(h.ModTime) {
		return MediaOutput{}, false
	}
	return MediaOutput{SHA256: h.SHA256, SizeBytes: info.Size, ModTime: info.ModTime}, true
}

// MaxMediaBytes bounds a download.
const MaxMediaBytes = 64 << 30

// KeptFree is how much of a filesystem of size bytes downloads and
// uploads leave free for the server, whatever they are: a twentieth of it,
// and at least 1 GiB.
func KeptFree(size int64) int64 { return max(size/20, 1<<30) }

// roomUnder is how much may still be written under dir before its
// filesystem cuts into what KeptFree keeps, and false when the server
// can't tell.
func roomUnder(ctx context.Context, env *Env, dir string) (int64, bool) {
	m, err := env.System.Metrics.System(ctx)
	if err != nil {
		return 0, false
	}
	var fs *system.FSUsage
	for i, f := range m.Filesystems {
		if (f.Mount == "/" || dir == f.Mount || strings.HasPrefix(dir, f.Mount+"/")) && (fs == nil || len(f.Mount) > len(fs.Mount)) {
			fs = &m.Filesystems[i]
		}
	}
	if fs == nil {
		return 0, false
	}
	return fs.FreeBytes - KeptFree(fs.SizeBytes), true
}

// Validate implements Input.
func (in FetchMediaInput) Validate() error {
	check := system.CheckFetchURL
	if in.Public {
		check = system.CheckPublicURL
	}
	if err := check(in.URL); err != nil {
		return err
	}
	if in.Checksum.List != "" {
		if err := check(in.Checksum.List); err != nil {
			return err
		}
	}
	if !strings.HasPrefix(in.Path, system.VirtDir+"/isos/") {
		return fmt.Errorf("%s isn't in the ISO library", in.Path)
	}
	if err := checkWrite(in.Path); err != nil {
		return err
	}
	return in.Checksum.Validate()
}

// MediaOutput is what a downloaded or assembled file is.
type MediaOutput struct {
	Result
	SHA256    string    `json:"sha256" doc:"The file's SHA-256"`
	SizeBytes int64     `json:"sizeBytes" doc:"The file's size, in bytes"`
	ModTime   time.Time `json:"modTime,omitzero" doc:"When the file was last written"`
}

// FetchMedia downloads a file into the ISO library and checks it.
var FetchMedia = Register(Def[FetchMediaInput, MediaOutput]{
	Name:    "vms.FetchMedia",
	Summary: "Download an ISO image",
	Description: "Downloads a file over https into the ISO library and checks it against its SHA-256 or SHA-512, given or read from the list of checksums published beside it. " +
		"A file that doesn't match is thrown away. Nothing is downloaded when the file is there and matches, and nothing is read when it is there as it was last checked. " +
		"A download for an account only reaches public addresses.",
	Effects: func(in FetchMediaInput) []system.Effect {
		return []system.Effect{{Type: system.EffectDownload, Action: "download", Target: in.Path, Source: in.URL}}
	},
	Run: func(ctx context.Context, env *Env, in FetchMediaInput) (MediaOutput, error) {
		effect := system.Effect{Type: system.EffectDownload, Action: "download", Target: in.Path, Source: in.URL}
		files, err := beneath(env, in.Path, false)
		if err != nil {
			return MediaOutput{}, err
		}
		if out, ok := in.Have.unchanged(ctx, files, in.Path); ok {
			return out, nil
		}
		fetch, err := fetcher(env, in.Public)
		if err != nil {
			return MediaOutput{}, err
		}
		want := in.Checksum.Value
		if want == "" && !env.Check {
			list, err := fetchSmall(ctx, fetch, in.Checksum.List, system.MaxChecksumsBytes)
			if err != nil {
				return MediaOutput{}, err
			}
			if want, err = system.ChecksumOf(list, in.Checksum.Name, in.Checksum.Algorithm); err != nil {
				return MediaOutput{}, err
			}
		}
		if info, err := files.Stat(ctx, in.Path); err == nil && info.Mode.IsRegular() {
			sums, size, err := fileSums(ctx, env, in.Path, in.Checksum.Algorithm)
			if err == nil && (sums[0] == want || env.Check) {
				return MediaOutput{SHA256: sums[1], SizeBytes: size, ModTime: info.ModTime}, nil
			}
		}
		// What is downloaded leaves the server what KeptFree keeps of its
		// filesystem, so an image can't fill it.
		limit := int64(MaxMediaBytes)
		room, known := roomUnder(ctx, env, path.Dir(in.Path))
		if known {
			limit = min(limit, max(room, 0))
		}
		size, sizeErr := fetch.size(ctx, in.URL)
		if sizeErr == nil && known && size > room {
			return MediaOutput{}, fmt.Errorf("%s is %d bytes, and the server has %d to spare beyond what it keeps free: %w", in.URL, size, max(room, 0), system.ErrTooLarge)
		}
		if env.Check {
			// The preview says how much is downloaded when the server says.
			if sizeErr == nil {
				effect.DownloadBytes, effect.DiskBytes = size, size
			}
			return MediaOutput{Result: Changed(effect)}, nil
		}
		body, err := fetch.get(ctx, in.URL)
		if err != nil {
			return MediaOutput{}, err
		}
		defer body.Close()
		h, s256 := newHash(in.Checksum.Algorithm), sha256.New()
		limited := &limitedReader{r: io.TeeReader(io.TeeReader(body, h), s256), left: limit}
		tmp := in.Path + ".part"
		if err := files.WriteFrom(ctx, tmp, limited, 0o644, system.Owner{}); err != nil {
			files.Remove(ctx, tmp)
			return MediaOutput{}, err
		}
		if limited.over {
			files.Remove(ctx, tmp)
			if limit < MaxMediaBytes {
				return MediaOutput{}, fmt.Errorf("%s is larger than the %d bytes the server has to spare beyond what it keeps free: %w", in.URL, limit, system.ErrTooLarge)
			}
			return MediaOutput{}, fmt.Errorf("%s is larger than %d bytes: %w", in.URL, int64(MaxMediaBytes), system.ErrTooLarge)
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			files.Remove(ctx, tmp)
			return MediaOutput{}, fmt.Errorf("%s doesn't match its checksum: its %s is %s, not %s: %w", in.URL, in.Checksum.Algorithm, got, want, system.ErrInvalid)
		}
		if err := files.Rename(ctx, tmp, in.Path); err != nil {
			return MediaOutput{}, err
		}
		info, err := files.Stat(ctx, in.Path)
		if err != nil {
			return MediaOutput{}, err
		}
		effect.DownloadBytes, effect.DiskBytes = info.Size, info.Size
		return MediaOutput{Result: Changed(effect), SHA256: hex.EncodeToString(s256.Sum(nil)), SizeBytes: info.Size, ModTime: info.ModTime}, nil
	},
})

// mediaFetcher downloads media, from anywhere Fetch reaches or from public
// addresses only.
type mediaFetcher struct {
	get  func(ctx context.Context, url string) (io.ReadCloser, error)
	size func(ctx context.Context, url string) (int64, error)
}

func fetcher(env *Env, public bool) (mediaFetcher, error) {
	if public {
		pf, ok := env.System.Packages.(system.PublicFetcher)
		if !ok {
			return mediaFetcher{}, fmt.Errorf("this server can't limit downloads to public addresses: %w", system.ErrInvalid)
		}
		return mediaFetcher{get: pf.FetchPublic, size: pf.FetchPublicSize}, nil
	}
	f := mediaFetcher{get: env.System.Packages.Fetch, size: func(context.Context, string) (int64, error) { return 0, system.ErrNotFound }}
	if sizer, ok := env.System.Packages.(system.FetchSizer); ok {
		f.size = sizer.FetchSize
	}
	return f, nil
}

// fileSums reads a file once for its checksum in an algorithm and its
// SHA-256, in that order, and its size.
func fileSums(ctx context.Context, env *Env, p, algorithm string) ([2]string, int64, error) {
	files, err := beneath(env, p, true)
	if err != nil {
		return [2]string{}, 0, err
	}
	f, err := files.Open(ctx, p)
	if err != nil {
		return [2]string{}, 0, err
	}
	defer f.Close()
	h, s256 := newHash(algorithm), sha256.New()
	w := io.Writer(h)
	if algorithm != "sha256" {
		w = io.MultiWriter(h, s256)
	}
	n, err := io.Copy(w, f)
	if err != nil {
		return [2]string{}, 0, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if algorithm != "sha256" {
		return [2]string{sum, hex.EncodeToString(s256.Sum(nil))}, n, nil
	}
	return [2]string{sum, sum}, n, nil
}

// fetchSmall downloads a small file, such as a list of checksums.
func fetchSmall(ctx context.Context, fetch mediaFetcher, url string, max int64) ([]byte, error) {
	body, err := fetch.get(ctx, url)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes: %w", url, max, system.ErrTooLarge)
	}
	return data, nil
}

// UploadDir is where an upload's pieces wait until they are put together.
func UploadDir(upload string) string { return path.Join(system.VirtDir, "uploads", upload) }

var uploadPattern = lazyregexp.New(`^[a-z0-9]{8,40}$`)

// ValidUpload reports whether id can name an upload.
func ValidUpload(id string) bool { return uploadPattern.MatchString(id) }

// UploadChunk is where an upload's piece i waits.
func UploadChunk(upload string, i int) string {
	return path.Join(UploadDir(upload), fmt.Sprintf("%06d.part", i))
}

// AssembleInput puts an upload's pieces together into a file.
type AssembleInput struct {
	Upload    string `json:"upload" doc:"The upload"`
	Chunks    int    `json:"chunks" doc:"How many pieces it has"`
	SizeBytes int64  `json:"sizeBytes" doc:"The size of the whole file, in bytes"`
	// SHA256 is checked when it is given.
	SHA256 string `json:"sha256,omitempty" doc:"The whole file's SHA-256, checked when given"`
	Path   string `json:"path" doc:"Where to keep the file, in the ISO library"`
	// Have is the file as it was when it was last checked.
	Have *MediaFile `json:"have,omitempty" doc:"The file as it was when it was last checked; when it is there unchanged, it isn't read again"`
}

// Validate implements Input.
func (in AssembleInput) Validate() error {
	switch {
	case !ValidUpload(in.Upload):
		return fmt.Errorf("upload %q", in.Upload)
	case in.Chunks < 1 || in.Chunks > 100000:
		return errors.New("an upload has from 1 to 100000 pieces")
	case in.SizeBytes < 1 || in.SizeBytes > MaxMediaBytes:
		return fmt.Errorf("an upload takes up to %d bytes", int64(MaxMediaBytes))
	case in.SHA256 != "" && !sha256Pattern.MatchString(in.SHA256):
		return errors.New("the SHA-256 is 64 hexadecimal digits in lowercase")
	case !strings.HasPrefix(in.Path, system.VirtDir+"/isos/") && !strings.HasPrefix(in.Path, system.VirtDir+"/imports/"):
		return fmt.Errorf("%s isn't in the ISO library or the imports directory", in.Path)
	}
	return checkWrite(in.Path)
}

// AssembleUpload puts an upload's pieces together, checks the file and
// removes the pieces.
var AssembleUpload = Register(Def[AssembleInput, MediaOutput]{
	Name:    "vms.AssembleUpload",
	Summary: "Put an uploaded file together",
	Description: "Puts the pieces of an upload together, in order, into a file in the ISO library or the imports directory, checks its size and its SHA-256 when given, and removes the pieces. " +
		"Nothing happens when the file is there with that size.",
	Effects: func(in AssembleInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Path, DiskBytes: in.SizeBytes}}
	},
	Run: func(ctx context.Context, env *Env, in AssembleInput) (MediaOutput, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.Path, DiskBytes: in.SizeBytes}
		files, err := beneath(env, in.Path, false)
		if err != nil {
			return MediaOutput{}, err
		}
		if out, ok := in.Have.unchanged(ctx, files, in.Path); ok && out.SizeBytes == in.SizeBytes && (in.SHA256 == "" || out.SHA256 == in.SHA256) {
			return out, nil
		}
		if info, err := files.Stat(ctx, in.Path); err == nil && info.Mode.IsRegular() && info.Size == in.SizeBytes {
			sum, _, err := fileSum(ctx, env, in.Path, "sha256")
			if err == nil && (in.SHA256 == "" || sum == in.SHA256) {
				return MediaOutput{SHA256: sum, SizeBytes: info.Size, ModTime: info.ModTime}, nil
			}
		}
		dir := UploadDir(in.Upload)
		pieces, err := beneath(env, dir, false)
		if err != nil {
			return MediaOutput{}, err
		}
		for i := range in.Chunks {
			if _, err := pieces.Stat(ctx, UploadChunk(in.Upload, i)); err != nil {
				return MediaOutput{}, fmt.Errorf("piece %d of the upload: %w", i+1, system.ErrNotFound)
			}
		}
		if env.Check {
			return MediaOutput{Result: Changed(effect)}, nil
		}
		pr, pw := io.Pipe()
		go func() {
			for i := range in.Chunks {
				f, err := pieces.Open(ctx, UploadChunk(in.Upload, i))
				if err != nil {
					pw.CloseWithError(err)
					return
				}
				_, err = io.Copy(pw, f)
				f.Close()
				if err != nil {
					pw.CloseWithError(err)
					return
				}
			}
			pw.Close()
		}()
		h := sha256.New()
		counted := &countingReader{r: io.TeeReader(pr, h)}
		tmp := in.Path + ".part"
		err = files.WriteFrom(ctx, tmp, &limitedReader{r: counted, left: in.SizeBytes}, 0o644, system.Owner{})
		pr.CloseWithError(io.ErrClosedPipe)
		if err != nil {
			files.Remove(ctx, tmp)
			return MediaOutput{}, err
		}
		sum := hex.EncodeToString(h.Sum(nil))
		switch {
		case counted.n != in.SizeBytes:
			files.Remove(ctx, tmp)
			return MediaOutput{}, fmt.Errorf("the upload holds %d bytes, not %d: %w", counted.n, in.SizeBytes, system.ErrInvalid)
		case in.SHA256 != "" && sum != in.SHA256:
			files.Remove(ctx, tmp)
			return MediaOutput{}, fmt.Errorf("the upload's SHA-256 is %s, not %s: %w", sum, in.SHA256, system.ErrInvalid)
		}
		if err := files.Rename(ctx, tmp, in.Path); err != nil {
			return MediaOutput{}, err
		}
		if err := pieces.RemoveAll(ctx, dir); err != nil {
			return MediaOutput{}, err
		}
		out := MediaOutput{Result: Changed(effect), SHA256: sum, SizeBytes: counted.n}
		if info, err := files.Stat(ctx, in.Path); err == nil {
			out.ModTime = info.ModTime
		}
		return out, nil
	},
})

// The Windows versions and architectures distrobuilder repacks.
var (
	WindowsVersions = []string{"w11", "w10", "2k25", "2k22", "2k19", "2k16"}
	WindowsArches   = []string{"amd64", "ARM64"}
)

// progDistrobuilder injects drivers into Windows installation media.
const progDistrobuilder = "/usr/bin/distrobuilder"

// RepackInput injects the virtio drivers into Windows installation media.
type RepackInput struct {
	Source  string `json:"source" doc:"The Windows ISO image"`
	Drivers string `json:"drivers" doc:"The virtio drivers' ISO image"`
	Path    string `json:"path" doc:"Where to write the image with the drivers in it"`
	Version string `json:"version" enum:"w11,w10,2k25,2k22,2k19,2k16" doc:"The Windows version: w11, w10, 2k25, 2k22, 2k19 or 2k16"`
	Arch    string `json:"arch" enum:"amd64,ARM64" doc:"amd64 or ARM64"`
}

// Validate implements Input.
func (in RepackInput) Validate() error {
	for _, p := range []string{in.Source, in.Drivers, in.Path} {
		if !system.MediaPath(p) {
			return fmt.Errorf("%s isn't an ISO image Racksail keeps", p)
		}
	}
	if !strings.HasPrefix(in.Path, system.VirtDir+"/") {
		return fmt.Errorf("%s isn't under %s", in.Path, system.VirtDir)
	}
	if !slices.Contains(WindowsVersions, in.Version) || !slices.Contains(WindowsArches, in.Arch) {
		return fmt.Errorf("distrobuilder doesn't repack Windows %s on %s", in.Version, in.Arch)
	}
	return checkWrite(in.Path)
}

// RepackWindowsMedia injects the virtio drivers into Windows installation
// media, so Windows Setup sees a virtual machine's virtio disks and
// network, with distrobuilder.
var RepackWindowsMedia = Register(Def[RepackInput, Result]{
	Name:    "vms.RepackWindowsMedia",
	Summary: "Put the virtio drivers into Windows installation media",
	Description: "Injects the virtio drivers into the boot and install images of a Windows ISO image with distrobuilder, as Incus's virtual machines need. " +
		"Nothing happens when the repacked image is there.",
	Effects: func(in RepackInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: in.Path, Detail: "Windows media with the virtio drivers"}}
	},
	Run: func(ctx context.Context, env *Env, in RepackInput) (Result, error) {
		effect := system.Effect{Type: system.EffectFile, Action: "write", Target: in.Path, Detail: "Windows media with the virtio drivers"}
		for _, p := range []string{in.Source, in.Drivers, path.Dir(in.Path)} {
			if err := checkNoSymlinks(ctx, env, p); err != nil {
				return Result{}, err
			}
		}
		files, err := beneath(env, in.Path, false)
		if err != nil {
			return Result{}, err
		}
		if info, err := files.Stat(ctx, in.Path); err == nil && info.Mode.IsRegular() && info.Size > 0 {
			return Unchanged(), nil
		}
		if env.Check {
			return Changed(effect), nil
		}
		tmp := strings.TrimSuffix(in.Path, ".iso") + ".part.iso"
		files.Remove(ctx, tmp)
		args := []string{"repack-windows", "--drivers", in.Drivers, "--windows-version", in.Version, "--windows-arch", in.Arch, "--", in.Source, tmp}
		if _, err := env.System.Exec.Run(ctx, system.Command{Path: progDistrobuilder, Args: args, Timeout: 2 * time.Hour}); err != nil {
			files.Remove(ctx, tmp)
			return Result{}, err
		}
		if err := files.Rename(ctx, tmp, in.Path); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// SendInput gets an instance ready to move to another server.
type SendInput struct {
	InstanceName
	Send system.MigrationSend `json:"send" doc:"Where Incus answers the receiving server, and whether the instance moves while it runs"`
}

// Validate implements Input.
func (in SendInput) Validate() error {
	if err := in.InstanceName.Validate(); err != nil {
		return err
	}
	return in.Send.Validate()
}

// SendInstance gets an instance ready for another server to pull it.
var SendInstance = Register(Def[SendInput, system.MigrationSource]{
	Name:    "vms.SendInstance",
	Summary: "Get a machine ready to move to another server",
	Description: "Has Incus answer other servers on the address given and starts a migration of the instance, which the receiving server pulls with what this answers: " +
		"the migration's URL, Incus's certificate and the migration's secrets.",
	Sensitive: true,
	Run: func(ctx context.Context, env *Env, in SendInput) (system.MigrationSource, error) {
		if _, err := owned(ctx, env, "vms.SendInstance", in.InstanceName); err != nil {
			return system.MigrationSource{}, err
		}
		if env.Check {
			return system.MigrationSource{}, nil
		}
		return env.System.Virt.SendInstance(ctx, in.Name, in.Send)
	},
})

// ReceiveInput pulls an instance from another server.
type ReceiveInput struct {
	Spec   system.InstanceSpec    `json:"spec" doc:"The instance as it should be here"`
	Source system.MigrationSource `json:"source" doc:"What the sending server answered"`
}

// Validate implements Input.
func (in ReceiveInput) Validate() error {
	if err := checkSpec(in.Spec); err != nil {
		return err
	}
	return in.Source.Validate()
}

// ReceiveInstance pulls an instance another server is sending.
var ReceiveInstance = Register(Def[ReceiveInput, Result]{
	Name:    "vms.ReceiveInstance",
	Summary: "Receive a machine from another server",
	Description: "Pulls an instance from the server that is sending it, with the migration's URL, certificate and secrets that server answered, and makes it here as its spec says. " +
		"A virtual machine isn't given a PCI device or graphics card this server needs.",
	Sensitive: true,
	Effects: func(in ReceiveInput) []system.Effect {
		return []system.Effect{instanceEffect("create", in.Spec)}
	},
	Run: func(ctx context.Context, env *Env, in ReceiveInput) (Result, error) {
		effect := instanceEffect("create", in.Spec)
		if err := noHostDevices(ctx, env, in.Spec); err != nil {
			return Result{}, err
		}
		if env.Check {
			return Changed(effect), nil
		}
		if err := env.System.Virt.ReceiveInstance(ctx, in.Spec, in.Source); err != nil {
			return Result{}, err
		}
		return Changed(effect), nil
	},
})

// CompleteSend removes an instance's copy here once another server has it.
var CompleteSend = Register(Def[InstanceName, Result]{
	Name:        "vms.CompleteSend",
	Summary:     "Finish moving a machine away",
	Description: "Waits for the receiving server to have pulled an instance, then removes the copy on this server.",
	Effects: func(in InstanceName) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "delete", Target: in.Name, Detail: "moved to another server"}}
	},
	Run: func(ctx context.Context, env *Env, in InstanceName) (Result, error) {
		if _, err := owned(ctx, env, "vms.CompleteSend", in); err != nil {
			return Result{}, err
		}
		if env.Check {
			return Changed(system.Effect{Type: system.EffectService, Action: "delete", Target: in.Name, Detail: "moved to another server"}), nil
		}
		if err := env.System.Virt.CompleteSend(ctx, in.Name); err != nil {
			return Result{}, err
		}
		return Changed(system.Effect{Type: system.EffectService, Action: "delete", Target: in.Name, Detail: "moved to another server"}), nil
	},
})

// AbortSend gives up moving an instance away.
var AbortSend = Register(Def[InstanceName, Result]{
	Name:        "vms.AbortSend",
	Summary:     "Stop moving a machine away",
	Description: "Gives up a migration of an instance that hasn't finished, keeping the instance on this server.",
	Run: func(ctx context.Context, env *Env, in InstanceName) (Result, error) {
		if env.Check {
			return Unchanged(), nil
		}
		return Unchanged(), env.System.Virt.AbortSend(ctx, in.Name)
	},
})

// ParseUploadChunk reads a piece's index from its file name.
func ParseUploadChunk(name string) (int, bool) {
	n, ok := strings.CutSuffix(name, ".part")
	if !ok || len(n) != 6 {
		return 0, false
	}
	i, err := strconv.Atoi(n)
	return i, err == nil
}

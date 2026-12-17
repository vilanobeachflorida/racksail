package linux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	incus "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Incus answers on its local socket, and qemu-img converts disk images.
const (
	incusSocket = "/var/lib/incus/unix.socket"
	progQemuImg = "/usr/bin/qemu-img"
	// incusVolumeInstanceKey names the instance a volume was made for.
	incusVolumeInstanceKey = "user.racksail.instance"
)

// virt drives Incus through its Go client over the local socket.
type virt struct {
	h *host

	mu   sync.Mutex
	conn incus.InstanceServer
	// sends are the migrations of instances being moved away, by name,
	// until the receiving server has pulled them.
	sends map[string]incus.Operation
	// images are what image servers said of their images lately, so
	// previews don't read a server's whole index each time.
	images map[string]imageAnswer
}

// imageAnswer is what an image server said of an image, and when.
type imageAnswer struct {
	fingerprint string
	size        int64
	at          time.Time
}

// imageAnswerAge is how long an image server's answer is used again.
const imageAnswerAge = 15 * time.Minute

func newVirt(h *host) *virt {
	return &virt{h: h, sends: map[string]incus.Operation{}, images: map[string]imageAnswer{}}
}

// server connects to Incus the first time it is needed, and again after
// Incus was missing. The connection serves the calls after this one as
// well, so it doesn't end with this one's context, which the client would
// make every later request with.
func (v *virt) server(ctx context.Context) (incus.InstanceServer, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.conn != nil {
		return v.conn, nil
	}
	sock := v.h.path(incusSocket)
	if _, err := os.Stat(sock); err != nil {
		return nil, fmt.Errorf("incus isn't running: %w", system.ErrNotFound)
	}
	c, err := incus.ConnectIncusUnixWithContext(context.WithoutCancel(ctx), sock, &incus.ConnectionArgs{UserAgent: "racksail-agent"})
	if err != nil {
		return nil, fmt.Errorf("connecting to incus: %w", err)
	}
	v.conn = c
	return c, nil
}

// incusErr turns Incus's answers into the adapters' errors.
func incusErr(what string, err error) error {
	if err == nil {
		return nil
	}
	if api.StatusErrorCheck(err, http.StatusNotFound) {
		return fmt.Errorf("%s: %w", what, system.ErrNotFound)
	}
	if api.StatusErrorCheck(err, http.StatusConflict) {
		return fmt.Errorf("%s: %v: %w", what, err, system.ErrExists)
	}
	if api.StatusErrorCheck(err, http.StatusBadRequest) {
		return fmt.Errorf("%s: %v: %w", what, err, system.ErrInvalid)
	}
	return fmt.Errorf("%s: %w", what, err)
}

func wait(ctx context.Context, what string, op incus.Operation, err error) error {
	if err != nil {
		return incusErr(what, err)
	}
	return incusErr(what, op.WaitContext(ctx))
}

func (v *virt) Status(ctx context.Context) (system.VirtStatus, error) {
	c, err := v.server(ctx)
	if err != nil {
		return system.VirtStatus{}, err
	}
	srv, _, err := c.GetServer()
	if err != nil {
		return system.VirtStatus{}, incusErr("incus", err)
	}
	out := system.VirtStatus{Version: srv.Environment.ServerVersion, Listen: srv.Config["core.https_address"]}
	if out.Listen != "" {
		out.Certificate = srv.Environment.Certificate
	}
	pools, err := c.GetStoragePools()
	if err != nil {
		return system.VirtStatus{}, incusErr("storage pools", err)
	}
	for _, p := range pools {
		out.Pools = append(out.Pools, system.VirtPool{Name: p.Name, Driver: p.Driver, Source: p.Config["source"], UsedBy: len(p.UsedBy)})
	}
	slices.SortFunc(out.Pools, func(a, b system.VirtPool) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (v *virt) EnsurePool(ctx context.Context, pool system.VirtPool) (bool, error) {
	c, err := v.server(ctx)
	if err != nil {
		return false, err
	}
	cur, _, err := c.GetStoragePool(pool.Name)
	if err == nil {
		if cur.Config["source"] != pool.Source {
			return false, fmt.Errorf("the storage pool %s keeps its disks in %s, not %s: %w", pool.Name, cur.Config["source"], pool.Source, system.ErrExists)
		}
		return false, nil
	}
	if !api.StatusErrorCheck(err, http.StatusNotFound) {
		return false, incusErr("storage pool "+pool.Name, err)
	}
	driver := pool.Driver
	if driver == "" {
		driver = "dir"
		if magic, err := fsMagic(v.h.path(pool.Source)); err == nil && magic == btrfsMagic {
			driver = "btrfs"
		}
	}
	err = c.CreateStoragePool(api.StoragePoolsPost{
		Name: pool.Name, Driver: driver,
		StoragePoolPut: api.StoragePoolPut{Config: api.ConfigMap{"source": pool.Source}, Description: "Disks of the machines Racksail runs"},
	})
	return err == nil, incusErr("storage pool "+pool.Name, err)
}

// btrfsMagic is the Btrfs filesystem's type in statfs.
const btrfsMagic = 0x9123683e

func (v *virt) DeletePool(ctx context.Context, name string) (bool, error) {
	c, err := v.server(ctx)
	if err != nil {
		return false, err
	}
	cur, _, err := c.GetStoragePool(name)
	if api.StatusErrorCheck(err, http.StatusNotFound) {
		return false, nil
	}
	if err != nil {
		return false, incusErr("storage pool "+name, err)
	}
	var used []string
	for _, u := range cur.UsedBy {
		// Profiles that name the pool don't keep anything in it.
		if !strings.Contains(u, "/profiles/") {
			used = append(used, u)
		}
	}
	if len(used) > 0 {
		return false, fmt.Errorf("the storage pool %s still holds %d disks: %w", name, len(used), system.ErrNotEmpty)
	}
	if err := c.DeleteStoragePool(name); err != nil {
		return false, incusErr("storage pool "+name, err)
	}
	return true, nil
}

func (v *virt) Instances(ctx context.Context) ([]system.Instance, error) {
	c, err := v.server(ctx)
	if err != nil {
		return nil, err
	}
	all, err := c.GetInstancesFull(api.InstanceTypeAny)
	if err != nil {
		return nil, incusErr("instances", err)
	}
	var out []system.Instance
	for _, in := range all {
		if in.Config[system.InstanceOwnerKey] == "" {
			continue
		}
		out = append(out, v.instanceOf(c, &in))
	}
	slices.SortFunc(out, func(a, b system.Instance) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (v *virt) Instance(ctx context.Context, name string) (system.Instance, error) {
	c, err := v.server(ctx)
	if err != nil {
		return system.Instance{}, err
	}
	in, _, err := c.GetInstanceFull(name)
	if err != nil {
		return system.Instance{}, incusErr("instance "+name, err)
	}
	return v.instanceOf(c, in), nil
}

// instanceOf is what Incus has of an instance, as the adapters say it.
func (v *virt) instanceOf(c incus.InstanceServer, in *api.InstanceFull) system.Instance {
	out := system.Instance{
		Name: in.Name, Type: system.InstanceType(in.Type), Description: in.Description,
		Owner: in.Config[system.InstanceOwnerKey], Config: maps.Clone(map[string]string(in.Config)),
		Devices: map[string]system.Device{}, Profiles: slices.Clone(in.Profiles), State: in.Status, CreatedAt: in.CreatedAt,
	}
	for k, d := range in.Devices {
		out.Devices[k] = maps.Clone(system.Device(d))
		if d["type"] == "disk" && d["path"] == "/" {
			out.Pool = d["pool"]
		}
	}
	out.Consoles = []system.ConsoleKind{system.ConsoleSerial}
	if out.Type == system.InstanceVM {
		out.Consoles = append(out.Consoles, system.ConsoleVGA)
	}
	if out.Pool != "" {
		out.Volumes = v.volumesOf(c, out.Pool, in.Name)
	}
	for _, s := range in.Snapshots {
		out.Snapshots = append(out.Snapshots, system.InstanceSnapshot{
			Name: s.Name, CreatedAt: s.CreatedAt, ExpiresAt: s.ExpiresAt, Stateful: s.Stateful, SizeBytes: s.Size,
		})
	}
	slices.SortFunc(out.Snapshots, func(a, b system.InstanceSnapshot) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if st := in.State; st != nil {
		out.StartedAt = st.StartedAt
		out.Usage = system.InstanceUsage{
			CPUSeconds: float64(st.CPU.Usage) / 1e9, MemoryBytes: st.Memory.Usage, Processes: int(st.Processes),
		}
		if d, ok := st.Disk["root"]; ok {
			out.Usage.DiskBytes = d.Usage
		}
		out.Addresses = instanceAddresses(st.Network)
		for name, n := range st.Network {
			if name != "lo" {
				out.Usage.RxBytes += n.Counters.BytesReceived
				out.Usage.TxBytes += n.Counters.BytesSent
			}
		}
		if st.OSInfo != nil {
			out.Guest = &system.InstanceGuestAgent{OS: st.OSInfo.OS, Version: st.OSInfo.OSVersion, Hostname: st.OSInfo.Hostname}
		}
	}
	return out
}

// instanceAddresses lists the addresses the guest reports, leaving out
// loopback and the bridges' own.
func instanceAddresses(nets map[string]api.InstanceStateNetwork) []system.InstanceAddress {
	var out []system.InstanceAddress
	for _, name := range slices.Sorted(maps.Keys(nets)) {
		if name == "lo" {
			continue
		}
		for _, a := range nets[name].Addresses {
			addr, err := netip.ParseAddr(a.Address)
			if err != nil || addr.IsLoopback() {
				continue
			}
			prefix, _ := strconv.Atoi(a.Netmask)
			out = append(out, system.InstanceAddress{NIC: name, Address: addr, Prefix: prefix, Scope: a.Scope})
		}
	}
	return out
}

// volumesOf lists the volumes made for an instance in its pool.
func (v *virt) volumesOf(c incus.InstanceServer, pool, instance string) []system.VolumeSpec {
	vols, err := c.GetStoragePoolVolumes(pool)
	if err != nil {
		return nil
	}
	var out []system.VolumeSpec
	for _, vol := range vols {
		if vol.Type == "custom" && vol.Config[incusVolumeInstanceKey] == instance {
			out = append(out, system.VolumeSpec{Name: vol.Name, Size: vol.Config["size"], Block: vol.ContentType == "block"})
		}
	}
	slices.SortFunc(out, func(a, b system.VolumeSpec) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (v *virt) Image(ctx context.Context, src system.InstanceSource, t system.InstanceType) (system.ImageInfo, error) {
	if src.Type != "image" || !slices.Contains(system.ImageServers, src.Server) {
		return system.ImageInfo{}, fmt.Errorf("%q isn't an image of a server Racksail uses: %w", src.Image, system.ErrInvalid)
	}
	key := src.Server + " " + string(t) + " " + src.Image
	v.mu.Lock()
	known, ok := v.images[key]
	v.mu.Unlock()
	if !ok || time.Since(known.at) > imageAnswerAge {
		answer, err := askImageServer(ctx, src, t)
		if err != nil {
			return system.ImageInfo{}, err
		}
		known = answer
		v.mu.Lock()
		v.images[key] = known
		v.mu.Unlock()
	}
	out := system.ImageInfo{Fingerprint: known.fingerprint, SizeBytes: known.size}
	// Before Incus is installed it keeps no image.
	if c, err := v.server(ctx); err == nil {
		if _, _, err := c.GetImage(known.fingerprint); err == nil {
			out.Cached = true
		}
	}
	return out, nil
}

// askImageServer finds an image by its alias on a simplestreams server,
// such as images.linuxcontainers.org, and what downloading it takes.
func askImageServer(ctx context.Context, src system.InstanceSource, t system.InstanceType) (imageAnswer, error) {
	client := &http.Client{Timeout: 20 * time.Second}
	if deadline, ok := ctx.Deadline(); ok {
		client.Timeout = min(client.Timeout, time.Until(deadline))
	}
	remote, err := incus.ConnectSimpleStreams(src.Server, &incus.ConnectionArgs{UserAgent: "racksail-agent", HTTPClient: client})
	if err != nil {
		return imageAnswer{}, fmt.Errorf("asking %s about %s: %w", src.Server, src.Image, err)
	}
	alias, _, err := remote.GetImageAliasType(string(t), src.Image)
	if err != nil {
		return imageAnswer{}, incusErr(src.Server+" has no image "+src.Image, err)
	}
	img, _, err := remote.GetImage(alias.Target)
	if err != nil {
		return imageAnswer{}, incusErr("image "+src.Image, err)
	}
	return imageAnswer{fingerprint: alias.Target, size: img.Size, at: time.Now()}, nil
}

func (v *virt) CreateInstance(ctx context.Context, spec system.InstanceSpec) error {
	if err := spec.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	if _, _, err := c.GetInstance(spec.Name); err == nil {
		return fmt.Errorf("instance %s: %w", spec.Name, system.ErrExists)
	}
	if spec.Source.Type == "backup" {
		return fmt.Errorf("instance %s is made from its backup, which importing it does: %w", spec.Name, system.ErrInvalid)
	}
	made, err := v.ensureVolumes(c, spec, spec.Source)
	if err != nil {
		return err
	}
	source := api.InstanceSource{Type: "none"}
	switch spec.Source.Type {
	case "image":
		source = api.InstanceSource{Type: "image", Alias: spec.Source.Image, Server: spec.Source.Server, Protocol: "simplestreams"}
	case "copy":
		source = api.InstanceSource{Type: "copy", Source: spec.Source.Instance, InstanceOnly: true}
		if spec.Source.Snapshot != "" {
			source.Source += "/" + spec.Source.Snapshot
		}
	}
	op, err := c.CreateInstance(api.InstancesPost{
		Name: spec.Name, Type: api.InstanceType(spec.Type), Source: source,
		InstancePut: api.InstancePut{Config: configOf(spec), Devices: devicesOf(spec), Profiles: []string{}, Description: spec.Description},
	})
	err = wait(ctx, "creating "+spec.Name, op, err)
	if err == nil && spec.Source.Type == "copy" {
		err = v.applyCopy(ctx, c, spec)
		if err != nil {
			if op, derr := c.DeleteInstance(spec.Name); derr == nil {
				_ = op.WaitContext(context.WithoutCancel(ctx))
			}
		}
	}
	if err != nil {
		for _, name := range made {
			_ = c.DeleteStoragePoolVolume(spec.Pool, "custom", name)
		}
		return err
	}
	return nil
}

// applyCopy gives a copy exactly spec's config and devices. Incus starts a
// copy with the source's config and devices besides those the request
// names, such as the source's passthrough devices or cloud-init, which the
// copy mustn't start with.
func (v *virt) applyCopy(ctx context.Context, c incus.InstanceServer, spec system.InstanceSpec) error {
	full, etag, err := c.GetInstanceFull(spec.Name)
	if err != nil {
		return incusErr("instance "+spec.Name, err)
	}
	put := full.Writable()
	cfg := api.ConfigMap{}
	for k, val := range put.Config {
		if system.IncusConfig(k) {
			cfg[k] = val
		}
	}
	maps.Copy(cfg, configOf(spec))
	put.Config, put.Devices, put.Profiles, put.Description = cfg, devicesOf(spec), []string{}, spec.Description
	op, err := c.UpdateInstance(spec.Name, put, etag)
	return wait(ctx, "setting up "+spec.Name, op, err)
}

// configOf is an instance's config as Incus takes it, with its owner.
func configOf(spec system.InstanceSpec) api.ConfigMap {
	cfg := api.ConfigMap{}
	maps.Copy(cfg, spec.Config)
	cfg[system.InstanceOwnerKey] = spec.Owner
	return cfg
}

func devicesOf(spec system.InstanceSpec) api.DevicesMap {
	out := api.DevicesMap{}
	for k, d := range spec.Devices {
		out[k] = maps.Clone(map[string]string(d))
	}
	return out
}

// ensureVolumes makes the volumes spec lists that aren't there, as copies
// of the source instance's when the instance is a copy, and grows those
// that are smaller than asked. It returns the volumes it made.
func (v *virt) ensureVolumes(c incus.InstanceServer, spec system.InstanceSpec, src system.InstanceSource) ([]string, error) {
	var made []string
	for _, vol := range spec.Volumes {
		cur, _, err := c.GetStoragePoolVolume(spec.Pool, "custom", vol.Name)
		switch {
		case err == nil:
			if cur.Config[incusVolumeInstanceKey] != spec.Name {
				return made, fmt.Errorf("volume %s belongs to another instance: %w", vol.Name, system.ErrExists)
			}
			if system.SizeBytes(vol.Size) > system.SizeBytes(cur.Config["size"]) {
				put := cur.Writable()
				put.Config["size"] = vol.Size
				if err := c.UpdateStoragePoolVolume(spec.Pool, "custom", vol.Name, put, ""); err != nil {
					return made, incusErr("growing "+vol.Name, err)
				}
			}
			continue
		case !api.StatusErrorCheck(err, http.StatusNotFound):
			return made, incusErr("volume "+vol.Name, err)
		}
		content := "filesystem"
		if vol.Block {
			content = "block"
		}
		post := api.StorageVolumesPost{
			Name: vol.Name, Type: "custom", ContentType: content,
			StorageVolumePut: api.StorageVolumePut{Config: api.ConfigMap{
				"size": vol.Size, system.InstanceOwnerKey: spec.Owner, incusVolumeInstanceKey: spec.Name,
			}},
		}
		if src.Type == "copy" {
			from := src.Instance + strings.TrimPrefix(vol.Name, spec.Name)
			if _, _, err := c.GetStoragePoolVolume(spec.Pool, "custom", from); err == nil {
				post.Source = api.StorageVolumeSource{Type: "copy", Name: from, Pool: spec.Pool}
			}
		}
		if err := c.CreateStoragePoolVolume(spec.Pool, post); err != nil {
			return made, incusErr("making "+vol.Name, err)
		}
		if post.Source.Type == "copy" {
			// A copy takes the source's config; it is this instance's now.
			if cur, _, err := c.GetStoragePoolVolume(spec.Pool, "custom", vol.Name); err == nil {
				put := cur.Writable()
				put.Config[system.InstanceOwnerKey], put.Config[incusVolumeInstanceKey], put.Config["size"] = spec.Owner, spec.Name, vol.Size
				_ = c.UpdateStoragePoolVolume(spec.Pool, "custom", vol.Name, put, "")
			}
		}
		made = append(made, vol.Name)
	}
	return made, nil
}

func (v *virt) UpdateInstance(ctx context.Context, spec system.InstanceSpec) error {
	if err := spec.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	full, etag, err := c.GetInstanceFull(spec.Name)
	if err != nil {
		return incusErr("instance "+spec.Name, err)
	}
	cur := v.instanceOf(c, full)
	if cur.Owner != spec.Owner {
		return fmt.Errorf("instance %s belongs to something else: %w", spec.Name, system.ErrExists)
	}
	if string(cur.Type) != string(spec.Type) {
		return fmt.Errorf("instance %s is a %s, which can't become a %s: %w", spec.Name, cur.Type, spec.Type, system.ErrInvalid)
	}
	if _, err := v.ensureVolumes(c, spec, system.InstanceSource{}); err != nil {
		return err
	}
	restart := system.UpdateNeedsRestart(cur, spec)
	if restart {
		if err := v.SetInstanceState(ctx, spec.Name, system.StateChange{Action: "stop", Timeout: 2 * time.Minute}); err != nil {
			return err
		}
		if full, etag, err = c.GetInstanceFull(spec.Name); err != nil {
			return incusErr("instance "+spec.Name, err)
		}
	}
	put := full.Writable()
	// Only Incus's own keys stay besides spec's, whatever put the others
	// there.
	for k := range put.Config {
		if !system.IncusConfig(k) {
			delete(put.Config, k)
		}
	}
	maps.Copy(put.Config, configOf(spec))
	put.Devices, put.Description, put.Profiles = devicesOf(spec), spec.Description, []string{}
	op, err := c.UpdateInstance(spec.Name, put, etag)
	if err := wait(ctx, "updating "+spec.Name, op, err); err != nil {
		return err
	}
	// Volumes the instance no longer attaches go with it.
	for _, vol := range cur.Volumes {
		if !slices.ContainsFunc(spec.Volumes, func(s system.VolumeSpec) bool { return s.Name == vol.Name }) {
			if err := c.DeleteStoragePoolVolume(spec.Pool, "custom", vol.Name); err != nil && !api.StatusErrorCheck(err, http.StatusNotFound) {
				return incusErr("removing "+vol.Name, err)
			}
		}
	}
	if restart {
		return v.SetInstanceState(ctx, spec.Name, system.StateChange{Action: "start"})
	}
	return nil
}

func (v *virt) DeleteInstance(ctx context.Context, name string) error {
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	full, _, err := c.GetInstanceFull(name)
	if err != nil {
		return incusErr("instance "+name, err)
	}
	if full.Config[system.InstanceOwnerKey] == "" {
		return fmt.Errorf("instance %s isn't one Racksail made: %w", name, system.ErrInvalid)
	}
	cur := v.instanceOf(c, full)
	if full.StatusCode != api.Stopped {
		op, err := c.UpdateInstanceState(name, api.InstanceStatePut{Action: "stop", Force: true, Timeout: -1}, "")
		if err := wait(ctx, "stopping "+name, op, err); err != nil {
			return err
		}
	}
	op, err := c.DeleteInstance(name)
	if err := wait(ctx, "deleting "+name, op, err); err != nil {
		return err
	}
	for _, vol := range cur.Volumes {
		if err := c.DeleteStoragePoolVolume(cur.Pool, "custom", vol.Name); err != nil && !api.StatusErrorCheck(err, http.StatusNotFound) {
			return incusErr("removing "+vol.Name, err)
		}
	}
	return nil
}

func (v *virt) SetInstanceState(ctx context.Context, name string, change system.StateChange) error {
	if err := change.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	if change.Action == "start" || change.Action == "restart" {
		if err := v.bridgesPresent(c, name); err != nil {
			return err
		}
	}
	put := api.InstanceStatePut{Action: change.Action, Force: change.Force, Timeout: -1}
	clean := (change.Action == "stop" || change.Action == "restart") && !change.Force
	if clean {
		put.Timeout = int(change.Timeout.Seconds())
		if put.Timeout <= 0 {
			put.Timeout = 60
		}
	}
	op, err := c.UpdateInstanceState(name, put, "")
	err = wait(ctx, change.Action+" "+name, op, err)
	if err != nil && clean && !errors.Is(err, system.ErrNotFound) {
		// The guest didn't shut down in time, so it is stopped as power
		// is cut.
		put.Force, put.Timeout = true, -1
		op, err = c.UpdateInstanceState(name, put, "")
		err = wait(ctx, change.Action+" "+name, op, err)
	}
	return err
}

// bridgesPresent refuses to start an instance whose network cards' bridges
// aren't there yet, which Incus would refuse with a message of its own.
func (v *virt) bridgesPresent(c incus.InstanceServer, name string) error {
	in, _, err := c.GetInstance(name)
	if err != nil {
		return incusErr("instance "+name, err)
	}
	for dev, d := range in.Devices {
		if d["type"] != "nic" || d["parent"] == "" {
			continue
		}
		if _, err := os.Stat(v.h.path("/sys/class/net/" + d["parent"])); err != nil {
			return fmt.Errorf("device %s: %s: %w", dev, d["parent"], system.ErrNoBridge)
		}
	}
	return nil
}

func (v *virt) CreateSnapshot(ctx context.Context, name string, req system.SnapshotRequest) error {
	if err := req.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	post := api.InstanceSnapshotsPost{Name: req.Name, Stateful: req.Stateful}
	if d := expiry(req.Expiry); d > 0 {
		at := time.Now().Add(d)
		post.ExpiresAt = &at
	}
	op, err := c.CreateInstanceSnapshot(name, post)
	if err := wait(ctx, "snapshot of "+name, op, err); err != nil {
		return err
	}
	// Incus's snapshot of an instance holds its root disk only; its
	// volumes get one each under the same name.
	pool, vols, err := v.instanceVolumes(c, name)
	if err != nil {
		return err
	}
	for _, vol := range vols {
		op, err := c.CreateStoragePoolVolumeSnapshot(pool, "custom", vol, api.StorageVolumeSnapshotsPost{Name: req.Name, ExpiresAt: post.ExpiresAt})
		if err := wait(ctx, "snapshot of "+vol, op, err); err != nil {
			return err
		}
	}
	return nil
}

// instanceVolumes returns an instance's pool and the volumes made for it.
func (v *virt) instanceVolumes(c incus.InstanceServer, name string) (string, []string, error) {
	in, _, err := c.GetInstance(name)
	if err != nil {
		return "", nil, incusErr("instance "+name, err)
	}
	pool := ""
	for _, d := range in.Devices {
		if d["type"] == "disk" && d["path"] == "/" {
			pool = d["pool"]
		}
	}
	if pool == "" {
		return "", nil, nil
	}
	var out []string
	for _, vol := range v.volumesOf(c, pool, name) {
		out = append(out, vol.Name)
	}
	return pool, out, nil
}

// expiry reads an expiry such as 7d, as Incus writes them.
func expiry(v string) time.Duration {
	if len(v) < 2 {
		return 0
	}
	n, err := strconv.Atoi(v[:len(v)-1])
	if err != nil {
		return 0
	}
	unit := map[byte]time.Duration{'M': time.Minute, 'H': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour, 'm': 30 * 24 * time.Hour, 'y': 365 * 24 * time.Hour}[v[len(v)-1]]
	return time.Duration(n) * unit
}

func (v *virt) RestoreSnapshot(ctx context.Context, name, snapshot string) error {
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	full, _, err := c.GetInstanceFull(name)
	if err != nil {
		return incusErr("instance "+name, err)
	}
	snap, _, err := c.GetInstanceSnapshot(name, snapshot)
	if err != nil {
		return incusErr("snapshot "+name+"/"+snapshot, err)
	}
	// Restoring a snapshot brings back its config and devices, so one with
	// what Racksail wouldn't give the instance isn't restored.
	view := v.instanceOf(c, full)
	view.Config, view.Devices = maps.Clone(map[string]string(snap.Config)), systemDevices(snap.Devices)
	keys, devices := system.Unmanaged(view)
	if bad := append(keys, devices...); len(bad) > 0 || len(snap.Profiles) > 0 {
		return fmt.Errorf("the snapshot %s of %s has settings Racksail doesn't give an instance (%s): %w", snapshot, name, strings.Join(append(bad, snap.Profiles...), ", "), system.ErrInvalid)
	}
	var vols []string
	for _, vol := range view.Volumes {
		names, err := c.GetStoragePoolVolumeSnapshotNames(view.Pool, "custom", vol.Name)
		if err == nil && slices.ContainsFunc(names, func(n string) bool { return path.Base(n) == snapshot }) {
			vols = append(vols, vol.Name)
		}
	}
	// Incus won't restore a custom volume a running instance uses, so a
	// running instance is stopped first, which loses nothing the restore
	// keeps, and started again afterwards, also when the restore fails
	// part way. Its volumes go back before its root disk, since a stateful
	// snapshot brings the instance back running.
	running := full.StatusCode != api.Stopped
	if running {
		op, err := c.UpdateInstanceState(name, api.InstanceStatePut{Action: "stop", Force: true, Timeout: -1}, "")
		if err := wait(ctx, "stopping "+name, op, err); err != nil {
			return err
		}
	}
	err = v.restoreAll(ctx, c, name, snapshot, view.Pool, vols)
	if !running {
		return err
	}
	in, _, gerr := c.GetInstance(name)
	if gerr != nil {
		return errors.Join(err, incusErr("instance "+name, gerr))
	}
	if in.StatusCode == api.Stopped {
		op, serr := c.UpdateInstanceState(name, api.InstanceStatePut{Action: "start", Timeout: -1}, "")
		if serr := wait(ctx, "starting "+name, op, serr); serr != nil {
			return errors.Join(err, serr)
		}
	}
	return err
}

// restoreAll restores a stopped instance's volumes and then the instance
// to the snapshot.
func (v *virt) restoreAll(ctx context.Context, c incus.InstanceServer, name, snapshot, pool string, vols []string) error {
	for _, vol := range vols {
		cur, etag, err := c.GetStoragePoolVolume(pool, "custom", vol)
		if err != nil {
			return incusErr("volume "+vol, err)
		}
		put := cur.Writable()
		put.Restore = snapshot
		if err := c.UpdateStoragePoolVolume(pool, "custom", vol, put, etag); err != nil {
			return incusErr("restoring "+vol+"/"+snapshot, err)
		}
	}
	op, err := c.UpdateInstance(name, api.InstancePut{Restore: snapshot}, "")
	return wait(ctx, "restoring "+name+"/"+snapshot, op, err)
}

func (v *virt) DeleteSnapshot(ctx context.Context, name, snapshot string) error {
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	op, err := c.DeleteInstanceSnapshot(name, snapshot)
	if err := wait(ctx, "deleting "+name+"/"+snapshot, op, err); err != nil {
		return err
	}
	pool, vols, err := v.instanceVolumes(c, name)
	if err != nil {
		return err
	}
	for _, vol := range vols {
		op, err := c.DeleteStoragePoolVolumeSnapshot(pool, "custom", vol, snapshot)
		if err := wait(ctx, "deleting "+vol+"/"+snapshot, op, err); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
	}
	return nil
}

func (v *virt) ExportInstance(ctx context.Context, req system.ExportRequest) error {
	if err := system.ValidVolumeFiles(req.Name, req.Volumes); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	in, _, err := c.GetInstance(req.Name)
	if err != nil {
		return incusErr("instance "+req.Name, err)
	}
	backup := "racksail-export-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	expires := time.Now().Add(6 * time.Hour)
	op, err := c.CreateInstanceBackup(req.Name, api.InstanceBackupsPost{
		Name: backup, InstanceOnly: true, CompressionAlgorithm: "gzip", ExpiresAt: expires,
	})
	if err := wait(ctx, "backing up "+req.Name, op, err); err != nil {
		return err
	}
	err = v.saveBackup(req.Path, func(f io.WriteSeeker) error {
		_, err := c.GetInstanceBackupFile(req.Name, backup, &incus.BackupFileRequest{BackupFile: f})
		return incusErr("downloading the backup of "+req.Name, err)
	})
	if op, err := c.DeleteInstanceBackup(req.Name, backup); err == nil {
		_ = op.Wait()
	}
	if err != nil {
		return err
	}
	pool := ""
	for _, d := range in.Devices {
		if d["type"] == "disk" && d["path"] == "/" {
			pool = d["pool"]
		}
	}
	for _, vf := range req.Volumes {
		vol, _, err := c.GetStoragePoolVolume(pool, "custom", vf.Volume)
		if err != nil {
			return incusErr("volume "+vf.Volume, err)
		}
		if vol.Config[incusVolumeInstanceKey] != req.Name {
			return fmt.Errorf("volume %s isn't one of %s's: %w", vf.Volume, req.Name, system.ErrInvalid)
		}
		op, err := c.CreateStorageVolumeBackup(pool, vf.Volume, api.StorageVolumeBackupsPost{
			Name: backup, VolumeOnly: true, CompressionAlgorithm: "gzip", ExpiresAt: expires,
		})
		if err := wait(ctx, "backing up "+vf.Volume, op, err); err != nil {
			return err
		}
		err = v.saveBackup(vf.Path, func(f io.WriteSeeker) error {
			_, err := c.GetStorageVolumeBackupFile(pool, vf.Volume, backup, &incus.BackupFileRequest{BackupFile: f})
			return incusErr("downloading the backup of "+vf.Volume, err)
		})
		if op, err := c.DeleteStorageVolumeBackup(pool, vf.Volume, backup); err == nil {
			_ = op.Wait()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// saveBackup writes a backup Incus hands out to a file only root reads,
// removing what it wrote when that fails.
func (v *virt) saveBackup(p string, download func(io.WriteSeeker) error) error {
	f, err := os.OpenFile(v.h.path(p), os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if err := download(f); err != nil {
		f.Close()
		os.Remove(v.h.path(p))
		return err
	}
	return f.Close()
}

// ImportInstance makes the volumes first, then the instance, and then
// takes from the instance whatever Racksail wouldn't have given it before
// anything can start it. A backup is anyone's file, so nothing in it is
// trusted: Incus brings back its config, devices, profiles and snapshots as
// they were, which could make a container privileged or give it the
// server's directories. Until then the instance has a name with a capital
// letter, which no operation of the agent takes, so nothing can start it
// in between; it gets its own name once it is safe.
func (v *virt) ImportInstance(ctx context.Context, req system.ImportRequest) (system.ImportResult, error) {
	if !system.ValidInstanceName(req.Name) || !system.ValidInstanceName(req.Pool) || req.Owner == "" {
		return system.ImportResult{}, fmt.Errorf("importing %q into %q for %q: %w", req.Name, req.Pool, req.Owner, system.ErrInvalid)
	}
	if err := system.ValidVolumeFiles(req.Name, req.Volumes); err != nil {
		return system.ImportResult{}, fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	c, err := v.server(ctx)
	if err != nil {
		return system.ImportResult{}, err
	}
	if _, _, err := c.GetInstance(req.Name); err == nil {
		return system.ImportResult{}, fmt.Errorf("instance %s: %w", req.Name, system.ErrExists)
	}
	var volumes []string
	tmp := importName()
	undo := func() {
		// What a failed step made goes too, even when Incus made it
		// before it failed.
		if op, err := c.DeleteInstance(tmp); err == nil {
			_ = op.WaitContext(context.WithoutCancel(ctx))
		}
		for _, name := range volumes {
			_ = c.DeleteStoragePoolVolume(req.Pool, "custom", name)
		}
	}
	for _, vf := range req.Volumes {
		made, err := v.importVolume(ctx, c, req, vf)
		if made {
			volumes = append(volumes, vf.Volume)
		}
		if err != nil {
			undo()
			return system.ImportResult{}, err
		}
	}
	f, err := os.OpenFile(v.h.path(req.Path), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		undo()
		return system.ImportResult{}, fmt.Errorf("opening %s: %w", req.Path, system.ErrNotFound)
	}
	op, err := c.CreateInstanceFromBackup(incus.InstanceBackupArgs{BackupFile: f, PoolName: req.Pool, Name: tmp})
	err = wait(ctx, "importing "+req.Name, op, err)
	f.Close()
	var out system.ImportResult
	if err == nil {
		out, err = v.claimImported(ctx, c, req, tmp, volumes)
	}
	if err == nil {
		var op incus.Operation
		op, err = c.RenameInstance(tmp, api.InstancePost{Name: req.Name})
		err = wait(ctx, "naming "+req.Name, op, err)
	}
	if err != nil {
		undo()
		return system.ImportResult{}, err
	}
	return out, nil
}

// importName is a name for an instance being imported that Incus takes but
// no operation of the agent does, since instance names Racksail gives are
// lowercase.
func importName() string {
	return "Import-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// importVolume makes one of an imported instance's volumes from its backup
// and makes it the instance's, keeping only its size of its config. It
// reports whether it made the volume, which a failed import removes.
func (v *virt) importVolume(ctx context.Context, c incus.InstanceServer, req system.ImportRequest, vf system.VolumeFile) (bool, error) {
	if _, _, err := c.GetStoragePoolVolume(req.Pool, "custom", vf.Volume); err == nil {
		return false, fmt.Errorf("volume %s: %w", vf.Volume, system.ErrExists)
	}
	f, err := os.OpenFile(v.h.path(vf.Path), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return false, fmt.Errorf("opening %s: %w", vf.Path, system.ErrNotFound)
	}
	defer f.Close()
	op, err := c.CreateStoragePoolVolumeFromBackup(req.Pool, incus.StorageVolumeBackupArgs{BackupFile: f, Name: vf.Volume})
	if err := wait(ctx, "importing "+vf.Volume, op, err); err != nil {
		_, _, there := c.GetStoragePoolVolume(req.Pool, "custom", vf.Volume)
		return there == nil, err
	}
	vol, etag, err := c.GetStoragePoolVolume(req.Pool, "custom", vf.Volume)
	if err != nil {
		return true, incusErr("volume "+vf.Volume, err)
	}
	put := vol.Writable()
	put.Config = api.ConfigMap{system.InstanceOwnerKey: req.Owner, incusVolumeInstanceKey: req.Name}
	if size := vol.Config["size"]; size != "" {
		put.Config["size"] = size
	}
	if fs := vol.Config["block.filesystem"]; fs != "" {
		put.Config["block.filesystem"] = fs
	}
	return true, incusErr("claiming "+vf.Volume, c.UpdateStoragePoolVolume(req.Pool, "custom", vf.Volume, put, etag))
}

// claimImported drops from an instance made from a backup, called tmp
// for now, what Racksail wouldn't give it, and makes it req.Owner's.
func (v *virt) claimImported(ctx context.Context, c incus.InstanceServer, req system.ImportRequest, tmp string, volumes []string) (system.ImportResult, error) {
	var out system.ImportResult
	full, etag, err := c.GetInstanceFull(tmp)
	if err != nil {
		return out, incusErr("instance "+req.Name, err)
	}
	for _, s := range full.Snapshots {
		op, err := c.DeleteInstanceSnapshot(tmp, s.Name)
		if err := wait(ctx, "deleting "+req.Name+"/"+s.Name, op, err); err != nil {
			return out, err
		}
		out.Dropped = append(out.Dropped, "snapshot "+s.Name)
	}
	if len(full.Snapshots) > 0 {
		if full, etag, err = c.GetInstanceFull(tmp); err != nil {
			return out, incusErr("instance "+req.Name, err)
		}
	}
	put := full.Writable()
	if put.Config == nil {
		put.Config = api.ConfigMap{}
	}
	put.Config[system.InstanceOwnerKey] = req.Owner
	// The backup's disks name its volumes after the instance it was taken
	// of; they are this instance's now.
	put.Devices = renameVolumeSources(put.Devices, req.Name, req.Pool, volumes)
	view := v.instanceOf(c, full)
	view.Name, view.Volumes = req.Name, v.volumesOf(c, req.Pool, req.Name)
	view.Config, view.Devices, view.Pool = maps.Clone(map[string]string(put.Config)), map[string]system.Device{}, req.Pool
	for k, d := range put.Devices {
		view.Devices[k] = system.Device(d)
	}
	keys, devices := system.LeftOut(view, req.HostDevices)
	for _, k := range keys {
		delete(put.Config, k)
		out.Dropped = append(out.Dropped, "config "+k)
	}
	for _, d := range devices {
		delete(put.Devices, d)
		out.Dropped = append(out.Dropped, "device "+d)
	}
	for _, p := range put.Profiles {
		out.Dropped = append(out.Dropped, "profile "+p)
	}
	put.Profiles = []string{}
	if !system.RootDisk(systemDevices(put.Devices), req.Pool) {
		return out, fmt.Errorf("%s holds an instance without a root disk Racksail attaches: %w", req.Path, system.ErrInvalid)
	}
	if full.Type == string(api.InstanceTypeContainer) && (system.RootMapped(put.Config["volatile.idmap.next"]) || system.RootMapped(put.Config["volatile.idmap.current"])) {
		return out, fmt.Errorf("%s holds a container that would run as the server's root: %w", req.Path, system.ErrInvalid)
	}
	op, err := c.UpdateInstance(tmp, put, etag)
	if err := wait(ctx, "claiming "+req.Name, op, err); err != nil {
		return out, err
	}
	return out, nil
}

// systemDevices is Incus's devices as the adapters say them.
func systemDevices(devs api.DevicesMap) map[string]system.Device {
	out := map[string]system.Device{}
	for k, d := range devs {
		out[k] = system.Device(d)
	}
	return out
}

// renameVolumeSources gives the instance made from a backup the disks the
// backup's instance had: a disk device that names a volume of that
// instance, in whichever pool, is pointed at the volume of this one in pool
// with the same ending, the longest when several end alike.
func renameVolumeSources(devs api.DevicesMap, name, pool string, volumes []string) api.DevicesMap {
	out := api.DevicesMap{}
	for k, d := range devs {
		d = maps.Clone(d)
		if d["type"] == "disk" && d["pool"] != "" && d["source"] != "" {
			best := ""
			for _, vol := range volumes {
				if suffix := strings.TrimPrefix(vol, name); strings.HasSuffix(d["source"], suffix) && len(vol) > len(best) {
					best = vol
				}
			}
			if best != "" {
				d["source"], d["pool"] = best, pool
			}
		}
		out[k] = d
	}
	return out
}

// diskPath is where Incus keeps one of an instance's disks in a dir or
// Btrfs pool: the root disk's image beside the instance, and a volume's in
// its own directory. It returns the pool's directory too.
func (v *virt) diskPath(c incus.InstanceServer, instance, disk, snapshot string) (string, string, error) {
	full, _, err := c.GetInstanceFull(instance)
	if err != nil {
		return "", "", incusErr("instance "+instance, err)
	}
	if full.Type != string(api.InstanceTypeVM) {
		return "", "", fmt.Errorf("instance %s is a container, whose disks aren't images: %w", instance, system.ErrInvalid)
	}
	if full.StatusCode != api.Stopped && snapshot == "" {
		return "", "", fmt.Errorf("instance %s must be stopped to reach its disks: %w", instance, system.ErrInvalid)
	}
	pool := ""
	for _, d := range full.Devices {
		if d["type"] == "disk" && d["path"] == "/" {
			pool = d["pool"]
		}
	}
	sp, _, err := c.GetStoragePool(pool)
	if err != nil {
		return "", "", incusErr("storage pool "+pool, err)
	}
	if sp.Driver != "dir" && sp.Driver != "btrfs" {
		return "", "", fmt.Errorf("the storage pool %s isn't one Racksail made: %w", pool, system.ErrInvalid)
	}
	p := path.Join(sp.Config["source"], "virtual-machines", instance, "root.img")
	switch {
	case disk != "root" && snapshot != "":
		p = path.Join(sp.Config["source"], "custom-snapshots", "default_"+disk, snapshot, "root.img")
	case disk != "root":
		p = path.Join(sp.Config["source"], "custom", "default_"+disk, "root.img")
	case snapshot != "":
		p = path.Join(sp.Config["source"], "virtual-machines-snapshots", instance, snapshot, "root.img")
	}
	return p, sp.Config["source"], nil
}

// WriteDisk converts an image into a disk. An image in a format with
// metadata may name other files, such as a backing file, an external data
// file or a VMDK's extents, which qemu-img would read into the disk: one
// that names any is refused, and it is opened without a backing file in any
// case. An image people other than root may change is copied where only
// root can first, so that it can't change between the check and the
// conversion.
func (v *virt) WriteDisk(ctx context.Context, req system.DiskWrite) error {
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	dst, poolDir, err := v.diskPath(c, req.Instance, req.Disk, "")
	if err != nil {
		return err
	}
	if _, err := os.Stat(v.h.path(dst)); err != nil {
		return fmt.Errorf("the disk %s of %s: %w", req.Disk, req.Instance, system.ErrNotFound)
	}
	src := req.Image
	if req.Format != "raw" {
		staged, cleanup, err := v.stageImage(src, poolDir)
		if err != nil {
			return err
		}
		defer cleanup()
		src = staged
		out, err := v.h.run.Run(ctx, system.Command{Path: progQemuImg, Args: []string{"info", "--output=json", "-f", req.Format, "--", src}, Timeout: time.Minute})
		if err != nil {
			return err
		}
		if err := checkImageAlone(out.Stdout, req.Format, src); err != nil {
			return fmt.Errorf("%s: %w", req.Image, err)
		}
	}
	_, err = v.h.run.Run(ctx, system.Command{Path: progQemuImg, Args: writeDiskArgs(req.Format, src, dst), Timeout: 6 * time.Hour})
	return err
}

// stageImage returns where to read an image from: where it is, when only
// root may change it, or otherwise a copy only root may change, in the
// pool's directory so that it has room for it, removed by cleanup.
func (v *virt) stageImage(p, poolDir string) (string, func(), error) {
	f, err := os.OpenFile(v.h.path(p), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", nil, fmt.Errorf("opening %s: %w", p, system.ErrNotFound)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if !fi.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%s isn't a file: %w", p, system.ErrInvalid)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid == 0 && fi.Mode().Perm()&0o022 == 0 && v.rootOnlyDirs(path.Dir(p)) {
		return p, func() {}, nil
	}
	dir := path.Join(poolDir, ".racksail-staging")
	if err := os.MkdirAll(v.h.path(dir), 0o700); err != nil {
		return "", nil, err
	}
	tmp, err := os.CreateTemp(v.h.path(dir), "import-*.img")
	if err != nil {
		return "", nil, err
	}
	staged := path.Join(dir, path.Base(tmp.Name()))
	cleanup := func() { _ = os.Remove(v.h.path(staged)) }
	if _, err := io.Copy(tmp, f); err != nil {
		tmp.Close()
		cleanup()
		return "", nil, fmt.Errorf("copying %s: %w", p, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return staged, cleanup, nil
}

// rootOnlyDirs reports whether only root may change the directories
// above a file, so that nobody else can swap it.
func (v *virt) rootOnlyDirs(dir string) bool {
	for d := dir; ; d = path.Dir(d) {
		fi, err := os.Lstat(v.h.path(d))
		if err != nil || !fi.IsDir() {
			return false
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 || (fi.Mode().Perm()&0o022 != 0 && fi.Mode()&os.ModeSticky == 0) {
			return false
		}
		if d == "/" {
			return true
		}
	}
}

// checkImageAlone refuses an image that isn't of its format, or that names
// files besides itself: a backing file, an external data file, or extents
// in other files.
func checkImageAlone(info []byte, format, self string) error {
	var img struct {
		Format          string `json:"format"`
		BackingFilename string `json:"backing-filename"`
		FullBacking     string `json:"full-backing-filename"`
		Specific        struct {
			Data struct {
				DataFile string `json:"data-file"`
				Extents  []struct {
					Filename string `json:"filename"`
				} `json:"extents"`
			} `json:"data"`
		} `json:"format-specific"`
	}
	if err := json.Unmarshal(info, &img); err != nil {
		return fmt.Errorf("reading qemu-img's answer: %v: %w", err, system.ErrInvalid)
	}
	switch {
	case img.Format != format:
		return fmt.Errorf("it is a %s image, not %s: %w", img.Format, format, system.ErrInvalid)
	case img.BackingFilename != "" || img.FullBacking != "":
		return fmt.Errorf("it has a backing file; convert it to an image of its own first: %w", system.ErrInvalid)
	case img.Specific.Data.DataFile != "":
		return fmt.Errorf("its data is in another file; convert it to an image of its own first: %w", system.ErrInvalid)
	}
	for _, e := range img.Specific.Data.Extents {
		if e.Filename != self {
			return fmt.Errorf("its data is in other files; convert it to a single-file image first: %w", system.ErrInvalid)
		}
	}
	return nil
}

// writeDiskArgs converts an image into a disk that is there already,
// keeping its size: qemu-img refuses an image larger than the disk. An
// image in a format with metadata is opened without its backing file.
func writeDiskArgs(format, src, dst string) []string {
	if format == "raw" {
		return []string{"convert", "-n", "-f", "raw", "-O", "raw", "--", src, dst}
	}
	opts, _ := json.Marshal(map[string]any{"driver": format, "backing": nil, "file": map[string]string{"driver": "file", "filename": src}})
	return []string{"convert", "-n", "-O", "raw", "--", "json:" + string(opts), dst}
}

func (v *virt) ReadDisk(ctx context.Context, req system.DiskRead) error {
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	if req.Snapshot != "" && !system.ValidSnapshotName(req.Snapshot) {
		return fmt.Errorf("%q isn't a snapshot: %w", req.Snapshot, system.ErrInvalid)
	}
	src, _, err := v.diskPath(c, req.Instance, req.Disk, req.Snapshot)
	if err != nil {
		return err
	}
	_, err = v.h.run.Run(ctx, system.Command{Path: progQemuImg, Args: readDiskArgs(src, req.Format, req.Path), Timeout: 6 * time.Hour})
	return err
}

func readDiskArgs(src, format, dst string) []string {
	return []string{"convert", "-f", "raw", "-O", format, "--", src, dst}
}

func (v *virt) DiskImage(ctx context.Context, p string) (system.DiskImageInfo, error) {
	out, err := v.h.run.Run(ctx, system.Command{Path: progQemuImg, Args: []string{"info", "--output=json", "--", p}, Timeout: time.Minute})
	if err != nil {
		return system.DiskImageInfo{}, err
	}
	return parseQemuImgInfo(out.Stdout)
}

// parseQemuImgInfo reads what qemu-img info --output=json says.
func parseQemuImgInfo(data []byte) (system.DiskImageInfo, error) {
	var info struct {
		Format      string `json:"format"`
		VirtualSize int64  `json:"virtual-size"`
		ActualSize  int64  `json:"actual-size"`
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return system.DiskImageInfo{}, fmt.Errorf("reading qemu-img's answer: %v: %w", err, system.ErrInvalid)
	}
	if !slices.Contains(system.DiskFormats, info.Format) {
		return system.DiskImageInfo{}, fmt.Errorf("the image is %q, which Racksail doesn't convert: %w", info.Format, system.ErrInvalid)
	}
	return system.DiskImageInfo{Format: info.Format, VirtualBytes: info.VirtualSize, FileBytes: info.ActualSize}, nil
}

func (v *virt) Console(ctx context.Context, name string, kind system.ConsoleKind) (system.Console, error) {
	c, err := v.server(ctx)
	if err != nil {
		return nil, err
	}
	typ := "console"
	if kind == system.ConsoleVGA {
		typ = "vga"
	} else if kind != system.ConsoleSerial {
		return nil, fmt.Errorf("console %q: %w", kind, system.ErrInvalid)
	}
	ours, theirs := net.Pipe()
	con := &incusConsole{Conn: ours, controls: make(chan *websocket.Conn, 1), disconnect: make(chan bool, 1)}
	_, err = c.ConsoleInstance(name, api.InstanceConsolePost{Type: typ, Width: 80, Height: 24}, &incus.InstanceConsoleArgs{
		Terminal: theirs, ConsoleDisconnect: con.disconnect,
		Control: func(conn *websocket.Conn) { con.controls <- conn },
	})
	if err != nil {
		ours.Close()
		theirs.Close()
		return nil, incusErr("the console of "+name, err)
	}
	return con, nil
}

// incusConsole is one end of a pipe whose other end Incus's client copies
// to and from the console's websocket.
type incusConsole struct {
	net.Conn
	controls   chan *websocket.Conn
	control    *websocket.Conn
	disconnect chan bool
	once       sync.Once
}

func (c *incusConsole) Resize(cols, rows int) error {
	if c.control == nil {
		select {
		case c.control = <-c.controls:
		case <-time.After(5 * time.Second):
			return errors.New("the console's control channel didn't open")
		}
	}
	return c.control.WriteJSON(api.InstanceExecControl{
		Command: "window-resize", Args: map[string]string{"width": strconv.Itoa(cols), "height": strconv.Itoa(rows)},
	})
}

func (c *incusConsole) Close() error {
	c.once.Do(func() { c.disconnect <- true })
	return c.Conn.Close()
}

func (v *virt) SendInstance(ctx context.Context, name string, req system.MigrationSend) (system.MigrationSource, error) {
	if err := req.Validate(); err != nil {
		return system.MigrationSource{}, fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	c, err := v.server(ctx)
	if err != nil {
		return system.MigrationSource{}, err
	}
	srv, etag, err := c.GetServer()
	if err != nil {
		return system.MigrationSource{}, incusErr("incus", err)
	}
	if srv.Config["core.https_address"] != req.Listen {
		put := srv.Writable()
		put.Config["core.https_address"] = req.Listen
		if err := c.UpdateServer(put, etag); err != nil {
			return system.MigrationSource{}, incusErr("listening on "+req.Listen, err)
		}
		if srv, _, err = c.GetServer(); err != nil {
			return system.MigrationSource{}, incusErr("incus", err)
		}
	}
	op, err := c.MigrateInstance(name, api.InstancePost{Name: name, Migration: true, Live: req.Live})
	if err != nil {
		return system.MigrationSource{}, incusErr("moving "+name, err)
	}
	secrets := map[string]string{}
	for k, val := range op.Get().Metadata {
		if s, ok := val.(string); ok {
			secrets[k] = s
		}
	}
	v.mu.Lock()
	v.sends[name] = op
	v.mu.Unlock()
	return system.MigrationSource{
		Operation: "https://" + req.Listen + "/1.0/operations/" + op.Get().ID, Certificate: srv.Environment.Certificate,
		Secrets: secrets, Live: req.Live,
	}, nil
}

func (v *virt) ReceiveInstance(ctx context.Context, spec system.InstanceSpec, src system.MigrationSource) error {
	if err := spec.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	if err := src.Validate(); err != nil {
		return fmt.Errorf("%v: %w", err, system.ErrInvalid)
	}
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	op, err := c.CreateInstance(api.InstancesPost{
		Name: spec.Name, Type: api.InstanceType(spec.Type),
		InstancePut: api.InstancePut{Config: configOf(spec), Devices: devicesOf(spec), Profiles: []string{}, Description: spec.Description},
		Source: api.InstanceSource{
			Type: "migration", Mode: "pull", Operation: src.Operation, Certificate: src.Certificate,
			Websockets: maps.Clone(src.Secrets), Live: src.Live, InstanceOnly: true,
		},
	})
	return wait(ctx, "receiving "+spec.Name, op, err)
}

func (v *virt) CompleteSend(ctx context.Context, name string) error {
	v.mu.Lock()
	op, ok := v.sends[name]
	delete(v.sends, name)
	v.mu.Unlock()
	if ok {
		if err := op.WaitContext(ctx); err != nil {
			return incusErr("moving "+name, err)
		}
	}
	// The receiving server has the instance, so the copy here goes even
	// when the agent restarted since the move began and lost track of it.
	if err := v.DeleteInstance(ctx, name); err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	return v.stopListening(ctx)
}

func (v *virt) AbortSend(ctx context.Context, name string) error {
	v.mu.Lock()
	op, ok := v.sends[name]
	delete(v.sends, name)
	v.mu.Unlock()
	if ok {
		_ = op.Cancel()
	}
	return v.stopListening(ctx)
}

// stopListening has Incus stop answering other servers once no move is
// left, when it listens on the port moves use, which only moves set.
func (v *virt) stopListening(ctx context.Context) error {
	v.mu.Lock()
	left := len(v.sends)
	v.mu.Unlock()
	if left > 0 {
		return nil
	}
	c, err := v.server(ctx)
	if err != nil {
		return err
	}
	srv, etag, err := c.GetServer()
	if err != nil {
		return incusErr("incus", err)
	}
	ap, err := netip.ParseAddrPort(srv.Config["core.https_address"])
	if err != nil || ap.Port() != system.MigrationPort {
		return nil
	}
	put := srv.Writable()
	delete(put.Config, "core.https_address")
	return incusErr("incus", c.UpdateServer(put, etag))
}

var _ io.Closer = (*incusConsole)(nil)

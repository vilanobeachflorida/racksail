package linux

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// fakeIncus answers the part of Incus's API the adapter uses for backups,
// on a unix socket under the adapter's root, keeping instances and volumes
// in memory.
type fakeIncus struct {
	mu        sync.Mutex
	config    map[string]string
	instances map[string]*api.InstanceFull
	// imported are the names instances were imported under, and
	// restored the instances and volumes restored, as name/snapshot.
	imported []string
	restored []string
	// states are the state changes asked of instances, as name/action,
	// and failRestore a volume whose restore fails.
	states      []string
	failRestore string
	// snapshots are the instances' snapshots' settings, and
	// volumeSnapshots the volumes' snapshots, by name.
	snapshots       map[string]api.InstanceSnapshot
	volumeSnapshots map[string][]string
	volumes         map[string]*api.StorageVolume
}

// fakeBackup is what a fake backup file holds: the instance as another
// server had it.
type fakeBackup struct {
	Type      string                       `json:"type"`
	Config    map[string]string            `json:"config"`
	Devices   map[string]map[string]string `json:"devices"`
	Profiles  []string                     `json:"profiles"`
	Snapshots []string                     `json:"snapshots"`
	Volume    *api.StorageVolume           `json:"volume,omitempty"`
}

// extensions are the API extensions the fake says it has.
var extensions = []string{
	"container_backup", "container_backup_override_pool", "backup_override_name", "custom_volume_backup", "instance_get_full",
	"storage", "storage_api_volume_snapshots", "snapshot_expiry", "snapshot_expiry_creation", "container_only_migration",
}

// startFakeIncus serves the fake at the adapter's Incus socket under a
// root short enough for a unix socket's path.
func startFakeIncus(t *testing.T) (*virt, *fakeIncus) {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "incus")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	h := &host{root: root}
	sock := h.path(incusSocket)
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIncus{
		config: map[string]string{}, instances: map[string]*api.InstanceFull{}, volumes: map[string]*api.StorageVolume{},
		snapshots: map[string]api.InstanceSnapshot{}, volumeSnapshots: map[string][]string{},
	}
	srv := &http.Server{Handler: f, ReadHeaderTimeout: 5 * time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return newVirt(h), f
}

// The connection to Incus is kept for the calls after the one that made it,
// which is over by then.
func TestConnectionOutlivesItsFirstCall(t *testing.T) {
	v, _ := startFakeIncus(t)
	for call := range 3 {
		ctx, cancel := context.WithCancel(context.Background())
		st, err := v.Status(ctx)
		cancel()
		if err != nil {
			t.Fatalf("call %d: %v", call+1, err)
		}
		if len(st.Pools) != 1 || st.Pools[0].Name != system.DefaultVirtPool {
			t.Errorf("call %d: pools = %+v", call+1, st.Pools)
		}
	}
}

func reply(w http.ResponseWriter, code int, body api.ResponseRaw) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func sync200(w http.ResponseWriter, v any) {
	reply(w, http.StatusOK, api.ResponseRaw{Type: api.SyncResponse, Status: "Success", StatusCode: http.StatusOK, Metadata: v})
}

// done answers with an operation that has finished already, which the
// client doesn't wait for.
func done(w http.ResponseWriter) {
	op := api.Operation{ID: "op1", Class: "task", Status: "Success", StatusCode: api.Success, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	reply(w, http.StatusAccepted, api.ResponseRaw{Type: api.AsyncResponse, Status: "Operation created", StatusCode: int(api.OperationCreated), Operation: "/1.0/operations/op1", Metadata: op})
}

func fail(w http.ResponseWriter, code int, msg string) {
	reply(w, code, api.ResponseRaw{Type: api.ErrorResponse, Error: msg, Code: code})
}

func (f *fakeIncus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/1.0")
	parts := strings.Split(strings.Trim(p, "/"), "/")
	switch {
	case (p == "" || p == "/") && r.Method == http.MethodPut:
		var put api.ServerPut
		if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		f.config = put.Config
		sync200(w, map[string]any{})
	case p == "" || p == "/":
		w.Header().Set("ETag", "s1")
		sync200(w, api.Server{APIExtensions: extensions, ServerPut: api.ServerPut{Config: maps.Clone(f.config)}, Environment: api.ServerEnvironment{ServerVersion: "6.23"}})
	case parts[0] == "instances" && len(parts) == 1 && r.Method == http.MethodPost && r.Header.Get("Content-Type") == "application/octet-stream":
		f.importInstance(w, r)
	case parts[0] == "instances" && len(parts) == 1 && r.Method == http.MethodPost:
		f.copyInstance(w, r)
	case parts[0] == "instances" && len(parts) == 2:
		in, ok := f.instances[parts[1]]
		if !ok {
			fail(w, http.StatusNotFound, "Instance not found")
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", "e1")
			if r.URL.Query().Get("recursion") == "1" {
				sync200(w, in)
			} else {
				sync200(w, in.Instance)
			}
		case http.MethodPut:
			var put api.InstancePut
			if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
				fail(w, http.StatusBadRequest, err.Error())
				return
			}
			if put.Restore != "" {
				f.restored = append(f.restored, parts[1]+"/"+put.Restore)
				done(w)
				return
			}
			in.Config, in.Devices, in.Profiles, in.Description = put.Config, put.Devices, put.Profiles, put.Description
			done(w)
		case http.MethodDelete:
			delete(f.instances, parts[1])
			done(w)
		case http.MethodPost:
			var post api.InstancePost
			if err := json.NewDecoder(r.Body).Decode(&post); err != nil || post.Name == "" {
				fail(w, http.StatusBadRequest, "only renames are faked")
				return
			}
			if _, taken := f.instances[post.Name]; taken {
				fail(w, http.StatusConflict, "Name already in use")
				return
			}
			delete(f.instances, parts[1])
			in.Name = post.Name
			f.instances[post.Name] = in
			done(w)
		}
	case parts[0] == "instances" && len(parts) == 3 && parts[2] == "state" && r.Method == http.MethodPut:
		in, ok := f.instances[parts[1]]
		if !ok {
			fail(w, http.StatusNotFound, "Instance not found")
			return
		}
		var put api.InstanceStatePut
		if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		f.states = append(f.states, parts[1]+"/"+put.Action)
		switch put.Action {
		case "stop":
			in.Status, in.StatusCode = "Stopped", api.Stopped
		case "start":
			in.Status, in.StatusCode = "Running", api.Running
		}
		done(w)
	case parts[0] == "instances" && len(parts) == 4 && parts[2] == "snapshots" && r.Method == http.MethodGet:
		s, ok := f.snapshots[parts[1]+"/"+parts[3]]
		if !ok {
			fail(w, http.StatusNotFound, "Snapshot not found")
			return
		}
		sync200(w, s)
	case parts[0] == "storage-pools" && len(parts) == 6 && parts[3] == "custom" && parts[5] == "snapshots" && r.Method == http.MethodGet:
		var urls []string
		for _, s := range f.volumeSnapshots[parts[4]] {
			urls = append(urls, "/1.0/storage-pools/"+parts[1]+"/volumes/custom/"+parts[4]+"/snapshots/"+s)
		}
		sync200(w, urls)
	case parts[0] == "instances" && len(parts) == 4 && parts[2] == "snapshots" && r.Method == http.MethodDelete:
		in := f.instances[parts[1]]
		in.Snapshots = slices.DeleteFunc(in.Snapshots, func(s api.InstanceSnapshot) bool { return s.Name == parts[3] })
		done(w)
	case p == "/storage-pools" && r.Method == http.MethodGet:
		sync200(w, []api.StoragePool{{Name: system.DefaultVirtPool, Driver: "dir", StoragePoolPut: api.StoragePoolPut{Config: map[string]string{"source": system.DefaultVirtPoolSource}}}})
	case parts[0] == "storage-pools" && len(parts) == 3 && parts[2] == "volumes" && r.Method == http.MethodGet:
		var out []api.StorageVolume
		for _, v := range f.volumes {
			out = append(out, *v)
		}
		sync200(w, out)
	case parts[0] == "storage-pools" && len(parts) == 4 && parts[3] == "custom" && r.Method == http.MethodPost:
		var b fakeBackup
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.Volume == nil {
			fail(w, http.StatusBadRequest, "not a volume backup")
			return
		}
		v := *b.Volume
		v.Name, v.Type = r.Header.Get("X-Incus-name"), "custom"
		f.volumes[v.Name] = &v
		done(w)
	case parts[0] == "storage-pools" && len(parts) == 5 && parts[3] == "custom":
		v, ok := f.volumes[parts[4]]
		if !ok {
			fail(w, http.StatusNotFound, "Storage volume not found")
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("ETag", "v1")
			sync200(w, v)
		case http.MethodPut:
			var put api.StorageVolumePut
			if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
				fail(w, http.StatusBadRequest, err.Error())
				return
			}
			if put.Restore != "" {
				if parts[4] == f.failRestore {
					fail(w, http.StatusInternalServerError, "Failed to restore the volume")
					return
				}
				if in, ok := f.instances[v.Config[incusVolumeInstanceKey]]; ok && in.StatusCode != api.Stopped {
					fail(w, http.StatusBadRequest, "Cannot restore custom volume used by running instances")
					return
				}
				f.restored = append(f.restored, parts[4]+"/"+put.Restore)
				sync200(w, map[string]any{})
				return
			}
			v.Config = put.Config
			sync200(w, map[string]any{})
		case http.MethodDelete:
			delete(f.volumes, parts[4])
			sync200(w, map[string]any{})
		}
	default:
		fail(w, http.StatusNotFound, fmt.Sprintf("%s %s isn't faked", r.Method, r.URL.Path))
	}
}

// copyInstance makes a copy of an instance as Incus does: with the
// source's config and devices besides those the request names.
func (f *fakeIncus) copyInstance(w http.ResponseWriter, r *http.Request) {
	var post api.InstancesPost
	if err := json.NewDecoder(r.Body).Decode(&post); err != nil || post.Source.Type != "copy" {
		fail(w, http.StatusBadRequest, "only copies are faked")
		return
	}
	src, ok := f.instances[post.Source.Source]
	if !ok {
		fail(w, http.StatusNotFound, "Instance not found")
		return
	}
	config, devices := maps.Clone(src.Config), maps.Clone(src.Devices)
	maps.Copy(config, post.Config)
	maps.Copy(devices, post.Devices)
	f.instances[post.Name] = &api.InstanceFull{Instance: api.Instance{
		Name: post.Name, Type: src.Type, Status: "Stopped", StatusCode: api.Stopped,
		InstancePut: api.InstancePut{Config: config, Devices: devices, Profiles: post.Profiles},
	}}
	done(w)
}

// importInstance makes an instance from a fake backup, with everything it
// holds, as Incus does.
func (f *fakeIncus) importInstance(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	var b fakeBackup
	if err := json.Unmarshal(data, &b); err != nil {
		fail(w, http.StatusBadRequest, "not a backup")
		return
	}
	name, pool := r.Header.Get("X-Incus-name"), r.Header.Get("X-Incus-pool")
	devices := api.DevicesMap{}
	for k, d := range b.Devices {
		d = maps.Clone(d)
		if d["type"] == "disk" && d["path"] == "/" {
			d["pool"] = pool
		}
		devices[k] = d
	}
	in := &api.InstanceFull{Instance: api.Instance{
		Name: name, Type: b.Type, Status: "Stopped", StatusCode: api.Stopped,
		InstancePut: api.InstancePut{Config: b.Config, Devices: devices, Profiles: b.Profiles},
	}}
	for _, s := range b.Snapshots {
		in.Snapshots = append(in.Snapshots, api.InstanceSnapshot{Name: s, CreatedAt: time.Now()})
	}
	f.instances[name] = in
	f.imported = append(f.imported, name)
	done(w)
}

// An instance made from a backup through Incus keeps only what Racksail
// gives an instance: whatever config, devices, profiles and snapshots the
// backup brought are taken from it before anything can start it, and its
// volumes, made from their own backups, become its own.
func TestImportInstanceIncus(t *testing.T) {
	v, f := startFakeIncus(t)
	write := func(name string, b fakeBackup) string {
		data, _ := json.Marshal(b)
		p := "/srv/racksail/vms/imports/" + name
		if err := os.MkdirAll(filepath.Dir(v.h.path(p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(v.h.path(p), data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	backup := write("web.tar.gz", fakeBackup{
		Type: "container",
		Config: map[string]string{
			"limits.cpu": "2", "security.privileged": "true", "raw.lxc": "lxc.apparmor.profile=unconfined",
			"volatile.idmap.next":   `[{"Isuid":true,"Isgid":true,"Hostid":1000000,"Nsid":0,"Maprange":1000000000}]`,
			system.InstanceOwnerKey: "someone-else",
		},
		Devices: map[string]map[string]string{
			"root":      {"type": "disk", "path": "/", "pool": "theirs"},
			"disk-data": {"type": "disk", "pool": "theirs", "source": "old-data", "path": "/data"},
			"hostfs":    {"type": "disk", "source": "/", "path": "/mnt/host"},
		},
		Profiles:  []string{"default"},
		Snapshots: []string{"snap0"},
	})
	vol := write("web-data.tar.gz", fakeBackup{Volume: &api.StorageVolume{ContentType: "filesystem", StorageVolumePut: api.StorageVolumePut{Config: map[string]string{"size": "4GiB", "security.shifted": "true"}}}})
	ctx := context.Background()
	out, err := v.ImportInstance(ctx, system.ImportRequest{
		Name: "web", Pool: "racksail", Path: backup, Owner: "vm_01web",
		Volumes: []system.VolumeFile{{Volume: "web-data", Path: vol}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The instance was made under a name no operation takes, and named
	// once it was safe.
	if len(f.imported) != 1 || system.ValidInstanceName(f.imported[0]) {
		t.Errorf("imported as %v", f.imported)
	}
	in := f.instances["web"]
	if in.Config[system.InstanceOwnerKey] != "vm_01web" || in.Config["limits.cpu"] != "2" || in.Config["volatile.idmap.next"] == "" {
		t.Errorf("config = %v", in.Config)
	}
	for _, k := range []string{"security.privileged", "raw.lxc"} {
		if _, ok := in.Config[k]; ok {
			t.Errorf("%s stayed", k)
		}
	}
	if _, ok := in.Devices["hostfs"]; ok || len(in.Profiles) != 0 || len(in.Snapshots) != 0 {
		t.Errorf("devices %v, profiles %v, snapshots %v", in.Devices, in.Profiles, in.Snapshots)
	}
	if d := in.Devices["disk-data"]; d["source"] != "web-data" || d["pool"] != "racksail" {
		t.Errorf("the data disk = %v", d)
	}
	if c := f.volumes["web-data"].Config; c[incusVolumeInstanceKey] != "web" || c[system.InstanceOwnerKey] != "vm_01web" || c["security.shifted"] != "" || c["size"] != "4GiB" {
		t.Errorf("the volume's config = %v", c)
	}
	for _, want := range []string{"config raw.lxc", "config security.privileged", "device hostfs", "profile default", "snapshot snap0"} {
		if !slices.Contains(out.Dropped, want) {
			t.Errorf("dropped = %v, without %s", out.Dropped, want)
		}
	}

	// A virtual machine comes without the PCI devices the server needs,
	// which the agent names, and with the free ones.
	gpus := write("gpus.tar.gz", fakeBackup{
		Type: "virtual-machine",
		Devices: map[string]map[string]string{
			"root":        {"type": "disk", "path": "/", "pool": "theirs"},
			"gpu-console": {"type": "gpu", "gputype": "physical", "pci": "0000:00:02.0"},
			"pci-nvme":    {"type": "pci", "address": "0000:02:00.0"},
			"pci-free":    {"type": "pci", "address": "0000:04:00.0"},
		},
	})
	out, err = v.ImportInstance(ctx, system.ImportRequest{Name: "gpus", Pool: "racksail", Path: gpus, Owner: "vm_01gpus", HostDevices: []string{"0000:00:02.0", "0000:02:00.0", "0000:03:00.0"}})
	if err != nil {
		t.Fatal(err)
	}
	if devs := f.instances["gpus"].Devices; devs["gpu-console"] != nil || devs["pci-nvme"] != nil || devs["pci-free"]["address"] != "0000:04:00.0" {
		t.Errorf("the virtual machine's devices = %v", devs)
	}
	if !slices.Equal(out.Dropped, []string{"device gpu-console", "device pci-nvme"}) {
		t.Errorf("dropped from the virtual machine = %v", out.Dropped)
	}
	delete(f.instances, "gpus")

	rooted := write("rooted.tar.gz", fakeBackup{
		Type:    "container",
		Config:  map[string]string{"volatile.idmap.next": `[{"Isuid":true,"Isgid":true,"Hostid":0,"Nsid":0,"Maprange":65536}]`},
		Devices: map[string]map[string]string{"root": {"type": "disk", "path": "/", "pool": "theirs"}},
	})
	if _, err := v.ImportInstance(ctx, system.ImportRequest{Name: "rooted", Pool: "racksail", Path: rooted, Owner: "vm_01rooted"}); err == nil {
		t.Error("a container that maps the server's root user was imported")
	}
	if _, ok := f.instances["rooted"]; ok {
		t.Error("the refused import left its instance")
	}
	// A refused import takes what it made with it, volumes included.
	rootless := write("rootless.tar.gz", fakeBackup{Type: "virtual-machine", Devices: map[string]map[string]string{"hostfs": {"type": "disk", "source": "/", "path": "/"}}})
	data := write("rootless-data.tar.gz", fakeBackup{Volume: &api.StorageVolume{ContentType: "block", StorageVolumePut: api.StorageVolumePut{Config: map[string]string{"size": "1GiB"}}}})
	if _, err := v.ImportInstance(ctx, system.ImportRequest{Name: "rootless", Pool: "racksail", Path: rootless, Owner: "vm_01rootless", Volumes: []system.VolumeFile{{Volume: "rootless-data", Path: data}}}); err == nil {
		t.Error("a backup without a root disk was imported")
	}
	if len(f.instances) != 1 || f.volumes["rootless-data"] != nil {
		t.Errorf("a refused import left %d instances and %v", len(f.instances), f.volumes["rootless-data"])
	}
}

// A copy has exactly the config and devices asked for, none of those of
// the instance it copies, such as its passed-through devices or its
// cloud-init.
func TestCreateInstanceCopy(t *testing.T) {
	v, f := startFakeIncus(t)
	f.instances["web"] = &api.InstanceFull{Instance: api.Instance{Name: "web", Type: "virtual-machine", Status: "Stopped", StatusCode: api.Stopped,
		InstancePut: api.InstancePut{
			Config: map[string]string{system.InstanceOwnerKey: "vm_01web", "limits.cpu": "4", "cloud-init.user-data": "#cloud-config\nhostname: web\n"},
			Devices: api.DevicesMap{
				"root": {"type": "disk", "path": "/", "pool": "racksail"},
				"gpu0": {"type": "gpu", "gputype": "physical", "pci": "0000:01:00.0"},
			},
		}}}
	spec := system.InstanceSpec{
		Name: "web-copy", Type: system.InstanceVM, Owner: "vm_01copy", Pool: "racksail",
		Config:  map[string]string{"limits.cpu": "2", "limits.memory": "2048MiB"},
		Devices: map[string]system.Device{"root": {"type": "disk", "path": "/", "pool": "racksail", "size": "20GiB"}},
		Source:  system.InstanceSource{Type: "copy", Instance: "web"},
	}
	if err := v.CreateInstance(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	in := f.instances["web-copy"]
	if in.Config[system.InstanceOwnerKey] != "vm_01copy" || in.Config["limits.cpu"] != "2" || in.Config["cloud-init.user-data"] != "" {
		t.Errorf("config = %v", in.Config)
	}
	if _, ok := in.Devices["gpu0"]; ok {
		t.Errorf("the source's graphics card came with the copy: %v", in.Devices)
	}
}

// Once no move is left, Incus stops answering other servers on the port
// moves use, and the copy of a machine that moved goes even when the
// agent no longer knew of the move.
func TestCompleteSendStopsListening(t *testing.T) {
	v, f := startFakeIncus(t)
	f.config["core.https_address"] = "10.0.0.2:8446"
	f.instances["gone"] = &api.InstanceFull{Instance: api.Instance{Name: "gone", Type: "virtual-machine", Status: "Stopped", StatusCode: api.Stopped,
		InstancePut: api.InstancePut{Config: map[string]string{system.InstanceOwnerKey: "vm_01gone"}, Devices: api.DevicesMap{"root": {"type": "disk", "path": "/", "pool": "racksail"}}}}}
	if err := v.CompleteSend(context.Background(), "gone"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.instances["gone"]; ok {
		t.Error("the copy here stayed")
	}
	if a := f.config["core.https_address"]; a != "" {
		t.Errorf("Incus still listens on %s", a)
	}
	f.config["core.https_address"] = "10.0.0.2:9443"
	if err := v.AbortSend(context.Background(), "other"); err != nil {
		t.Fatal(err)
	}
	if f.config["core.https_address"] != "10.0.0.2:9443" {
		t.Error("an address the admins set was taken away")
	}
}

// A snapshot is restored with its volumes' snapshots of its name, and one
// whose settings Racksail wouldn't give the instance isn't restored, since
// restoring it would bring them back.
func TestRestoreSnapshotIncus(t *testing.T) {
	v, f := startFakeIncus(t)
	root := api.DevicesMap{"root": {"type": "disk", "path": "/", "pool": "racksail"}, "disk-data": {"type": "disk", "pool": "racksail", "source": "web-data", "path": "/data"}}
	owner := map[string]string{system.InstanceOwnerKey: "vm_01web", "limits.cpu": "1"}
	f.instances["web"] = &api.InstanceFull{Instance: api.Instance{Name: "web", Type: "container", Status: "Stopped", StatusCode: api.Stopped,
		InstancePut: api.InstancePut{Config: owner, Devices: root}}}
	f.volumes["web-data"] = &api.StorageVolume{Name: "web-data", Type: "custom", StorageVolumePut: api.StorageVolumePut{Config: map[string]string{incusVolumeInstanceKey: "web", "size": "4GiB"}}}
	f.volumeSnapshots["web-data"] = []string{"clean"}
	f.snapshots["web/clean"] = api.InstanceSnapshot{Name: "clean", Config: owner, Devices: root}
	dirty := maps.Clone(owner)
	dirty["security.privileged"] = "true"
	f.snapshots["web/dirty"] = api.InstanceSnapshot{Name: "dirty", Config: dirty, Devices: root}
	ctx := context.Background()
	if err := v.RestoreSnapshot(ctx, "web", "dirty"); err == nil || !strings.Contains(err.Error(), "security.privileged") {
		t.Errorf("restoring a snapshot that makes the container privileged: %v", err)
	}
	if len(f.restored) != 0 {
		t.Fatalf("restored %v", f.restored)
	}
	if err := v.RestoreSnapshot(ctx, "web", "clean"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.restored, []string{"web-data/clean", "web/clean"}) || len(f.states) != 0 {
		t.Errorf("restored %v, states %v", f.restored, f.states)
	}
	// Incus won't restore the volume of a running instance, so the
	// instance is stopped for the restore and started again after it.
	f.restored = nil
	f.instances["web"].Status, f.instances["web"].StatusCode = "Running", api.Running
	if err := v.RestoreSnapshot(ctx, "web", "clean"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.restored, []string{"web-data/clean", "web/clean"}) || !slices.Equal(f.states, []string{"web/stop", "web/start"}) {
		t.Errorf("restored %v, states %v", f.restored, f.states)
	}
	if f.instances["web"].StatusCode != api.Running {
		t.Error("the instance was left stopped")
	}
	// One that fails part way is started again too.
	f.restored, f.states = nil, nil
	f.failRestore = "web-data"
	if err := v.RestoreSnapshot(ctx, "web", "clean"); err == nil {
		t.Error("a restore whose volume is gone succeeded")
	}
	if !slices.Equal(f.states, []string{"web/stop", "web/start"}) || f.instances["web"].StatusCode != api.Running {
		t.Errorf("states %v after a failed restore", f.states)
	}
}

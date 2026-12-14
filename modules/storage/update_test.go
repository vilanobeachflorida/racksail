package storage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// updatePool sends new settings for a pool, as the API's update does.
func updatePool(t *testing.T, e *modulestest.Env, id store.ID, spec map[string]any) (*changeset.ChangeSet, error) {
	t.Helper()
	return e.Submit(t, changeset.Request{Title: "Change the pool", Changes: []changeset.Change{
		{Op: changeset.OpUpdate, Kind: Pool.Name(), ID: id, Spec: jsonOf(t, spec)},
	}})
}

// diskRoles names each disk's role and name in a pool.
func diskRoles(p *store.Object[PoolSpec, PoolStatus]) map[string]string {
	out := map[string]string{}
	for _, d := range p.Spec.Disks {
		out[d.Serial] = d.Role + " " + d.Slot
	}
	return out
}

// updateLeavingOut changes only a parity pool's scrub, with the disks in
// another order, without their names or the parity disk's role, and
// without the filesystem, as a partial update from the API or the command
// line's --replace sends it. The update must change nothing else.
func updateLeavingOut(t *testing.T, e *modulestest.Env, made *store.Object[PoolSpec, PoolStatus]) {
	t.Helper()
	disk := func(serial string) map[string]any {
		return map[string]any{"serial": serial, "encrypted": made.Spec.EncryptionKey != ""}
	}
	partial := map[string]any{
		"name": made.Spec.Name, "type": TypeParity, "disks": []map[string]any{disk("H0002"), disk("P0001"), disk("H0001")},
		"scrub": map[string]any{"every": "weekly", "at": "04:00", "day": 7},
	}
	if made.Spec.EncryptionKey != "" {
		partial["encryptionKey"] = made.Spec.EncryptionKey
	}
	cs, err := updatePool(t, e, made.ID, partial)
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("the update: %+v %v", cs, err)
	}
	for _, eff := range cs.Effects {
		if eff.Destructive {
			t.Errorf("the update formats something: %+v", eff)
		}
	}
	p := getPool(t, e, made.ID)
	if p.Spec.FileSystem != made.Spec.FileSystem || p.Spec.Scrub.Every != "weekly" {
		t.Fatalf("the settings now: %+v", p.Spec)
	}
	if got, want := diskRoles(p), diskRoles(made); !maps.Equal(got, want) {
		t.Fatalf("the disks went from %v to %v", want, got)
	}
}

// An update that leaves out what an encrypted parity pool was made with
// keeps it: the filesystem its disks were formatted with, and each disk's
// name and role. After a restart, which closes the disks' containers, the
// pool opens and mounts them as they are rather than formatting what they
// hold, as it would for a filesystem it was asked for anew.
func TestPartialUpdateKeepsAnEncryptedParityPool(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	create := createPool(t, PoolSpec{Name: "media", Type: TypeParity, FileSystem: "ext4", Disks: []PoolDisk{
		{Serial: "H0001", Encrypted: true}, {Serial: "H0002", Encrypted: true}, {Serial: "P0001", Role: RoleParity, Encrypted: true},
	}})
	create.Secrets = map[string]string{"encryptionKey": base64.StdEncoding.EncodeToString([]byte("the media pool's passphrase"))}
	e.MustApply(t, changeset.Request{Title: "Media pool", Changes: []changeset.Change{create}})
	resync(t, e, create.ID)
	made := getPool(t, e, create.ID)
	if made.Status.Health != HealthHealthy {
		t.Fatalf("the new pool: %+v", made.Status)
	}
	volumes := func() map[string]string {
		out := map[string]string{}
		for _, c := range containers(t, e) {
			out[c.Device] = c.Volume.FSType + " " + c.Volume.UUID
		}
		return out
	}
	before := volumes()
	if len(before) != 3 {
		t.Fatalf("containers = %v", before)
	}
	for dev, fs := range before {
		if !strings.HasPrefix(fs, "ext4 ") {
			t.Fatalf("%s holds %s", dev, fs)
		}
	}
	updateLeavingOut(t, e, made)
	e.Machine.Reboot()
	resync(t, e, create.ID)
	if after := volumes(); !maps.Equal(after, before) {
		t.Fatalf("the disks went from %v to %v", before, after)
	}
	if p := getPool(t, e, create.ID); p.Status.Health != HealthHealthy {
		t.Fatalf("after the restart: %+v", p.Status)
	}
}

// The same holds for a parity pool whose disks aren't encrypted: a disk
// left unmounted, as one whose mount failed at boot, is mounted again by
// the pool's reconcile rather than formatted.
func TestPartialUpdateKeepsAParityPool(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	create := createPool(t, PoolSpec{Name: "media", Type: TypeParity, FileSystem: "ext4", Disks: []PoolDisk{
		{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity},
	}})
	e.MustApply(t, changeset.Request{Title: "Media pool", Changes: []changeset.Change{create}})
	resync(t, e, create.ID)
	made := getPool(t, e, create.ID)
	ctx := context.Background()
	b := e.Machine.Backend()
	filesystems := func() map[string]string {
		disks, err := b.Disks.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, d := range disks {
			if slices.Contains([]string{"H0001", "H0002", "P0001"}, d.Serial) {
				out[d.Serial] = d.FSType + " " + d.UUID
			}
		}
		return out
	}
	before := filesystems()
	if !strings.HasPrefix(before["H0001"], "ext4 ") {
		t.Fatalf("the disks hold %v", before)
	}
	updateLeavingOut(t, e, made)
	unit := system.UnitNameForPath(poolMount(memberMountName("media", "disk1"))) + ".mount"
	if err := b.Units.Stop(ctx, unit); err != nil {
		t.Fatal(err)
	}
	if _, ok := mounted(t, e.Machine, poolMount(memberMountName("media", "disk1"))); ok {
		t.Fatal("disk1 is still mounted")
	}
	resync(t, e, create.ID)
	if after := filesystems(); !maps.Equal(after, before) {
		t.Fatalf("the disks went from %v to %v", before, after)
	}
	if _, ok := mounted(t, e.Machine, poolMount(memberMountName("media", "disk1"))); !ok {
		t.Fatal("disk1 wasn't mounted again")
	}
}

// What can't change once a parity pool formatted its disks is refused when
// an update names it: another filesystem, a disk under another name and a
// disk in another role. The settings stay as they were.
func TestParityPoolKeepsItsFilesystemAndDiskNames(t *testing.T) {
	e := newEnv(t, modulestest.Options{Machine: fastMachine()})
	addDisks(t, e.Machine, hdd("sdc", "P0001", 8))
	create := createPool(t, PoolSpec{Name: "media", Type: TypeParity, FileSystem: "ext4", Disks: []PoolDisk{
		{Serial: "H0001"}, {Serial: "H0002"}, {Serial: "P0001", Role: RoleParity},
	}})
	e.MustApply(t, changeset.Request{Title: "Media pool", Changes: []changeset.Change{create}})
	made := getPool(t, e, create.ID)
	for name, tc := range map[string]struct {
		change func(*PoolSpec)
		field  string
	}{
		"another filesystem": {func(s *PoolSpec) { s.FileSystem = "xfs" }, "spec.fileSystem"},
		"swapped names": {func(s *PoolSpec) {
			s.Disks[0].Slot, s.Disks[1].Slot = s.Disks[1].Slot, s.Disks[0].Slot
		}, "spec.disks[0].slot"},
		"a parity disk holding files": {func(s *PoolSpec) { s.Disks[2].Role = RoleData }, "spec.disks[2].role"},
	} {
		t.Run(name, func(t *testing.T) {
			spec := made.Spec
			spec.Disks = slices.Clone(made.Spec.Disks)
			tc.change(&spec)
			var doc map[string]any
			if err := json.Unmarshal(jsonOf(t, spec), &doc); err != nil {
				t.Fatal(err)
			}
			_, err := updatePool(t, e, create.ID, doc)
			if err == nil || !strings.Contains(string(jsonOf(t, err)), tc.field) {
				t.Fatalf("the update was taken, or refused for something else: %v", err)
			}
		})
	}
	if p := getPool(t, e, create.ID); p.Spec.FileSystem != "ext4" || !slices.Equal(p.Spec.Disks, made.Spec.Disks) {
		t.Fatalf("the settings changed: %+v", p.Spec)
	}
}

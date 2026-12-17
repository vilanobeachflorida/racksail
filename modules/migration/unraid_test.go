package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
	"github.com/vilanobeachflorida/racksail/modules/migration/unraid"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// unraidMounts are where the storage module stand-in mounts the places of
// the synthetic Unraid server's pools once its disks are moved in.
var unraidMounts = map[string]string{
	"array": "/mnt/racksail/array", "disk1": "/mnt/racksail/array-disk1", "disk2": "/mnt/racksail/array-disk2",
	"disk3": "/mnt/racksail/array-disk3", "cache": "/mnt/racksail/cache",
}

// unraidData are the files on the old disks, by where they are once
// mounted here.
var unraidData = map[string]string{
	"/mnt/racksail/array/media/Movies/film.mkv":                  "a film",
	"/mnt/racksail/array/backups/laptop.sparsebundle/Info.plist": "a backup",
	"/mnt/racksail/cache/appdata/plex/Preferences.xml":           "<Preferences/>",
	"/mnt/racksail/cache/appdata/pihole/etc/pihole.toml":         "[dns]",
	"/mnt/racksail/cache/system/docker/docker.img":               "an image",
	"/mnt/racksail/array-disk1/media/Movies/film.mkv":            "a film",
}

// putFile writes a file of this server's, with the directories it is in.
func putFile(t *testing.T, f *flow, p string, body []byte) {
	t.Helper()
	ctx := context.Background()
	files := f.Machine.Backend().Files
	for _, dir := range ancestorsOf(path.Dir(p)) {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !isExist(err) {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, p, body, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
}

// seedUnraid puts the synthetic Unraid server's flash drive at /mnt/flash,
// as it is once racksail/ is prepared on it as the guide says, and the old
// disks' files where the storage module mounts them.
func seedUnraid(t *testing.T, f *flow) {
	t.Helper()
	ctx := context.Background()
	files := f.Machine.Backend().Files
	put := func(p string, body []byte) { putFile(t, f, p, body) }
	// Every disk is mounted, those with nothing on them too.
	for _, dir := range unraidMounts {
		for _, d := range ancestorsOf(dir) {
			if err := files.Mkdir(ctx, d, 0o755, system.Owner{}); err != nil && !isExist(err) {
				t.Fatal(err)
			}
		}
	}
	src, err := fs.Sub(fixtures.Unraid(), "files")
	if err != nil {
		t.Fatal(err)
	}
	var sizes strings.Builder
	err = fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		switch {
		case strings.HasPrefix(p, "boot/"):
			put("/mnt/flash/"+strings.TrimPrefix(p, "boot/"), body)
		case p == "var/local/emhttp/disks.ini":
			put("/mnt/flash/racksail/disks.ini", body)
		case strings.HasPrefix(p, "etc/libvirt/qemu/"):
			put("/mnt/flash/racksail/qemu/"+path.Base(p), body)
		case strings.HasPrefix(p, "mnt/") && strings.Contains(p, "/domains/"):
			fmt.Fprintf(&sizes, "%d\t/%s\n", len(body), p)
			// The VMs' disks are on the cache pool, as their share keeps
			// them there.
			put("/mnt/racksail/cache/"+strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(p, "mnt/"), "user/"), "cache/"), body)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	put("/mnt/flash/racksail/vdisks.txt", []byte(sizes.String()))
	for p, body := range unraidData {
		put(p, []byte(body))
	}
}

func createUnraidMigration(t *testing.T, f *flow, settings source.Settings, secrets map[string]string) store.ID {
	t.Helper()
	id := store.NewID("mig")
	spec := MigrationSpec{Name: "Tower", Source: unraid.Name, Settings: settings}
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: KindMigration, ID: id, Scope: store.ServerScope(), Spec: modulestest.JSON(t, spec), Secrets: secrets}}})
	return id
}

// unraidStorage is fakeStorage taking in each of the server's pools as a
// pool of its own here.
type unraidStorage struct {
	*fakeStorage
	ids map[string]store.ID
}

func newUnraidStorage() *unraidStorage {
	return &unraidStorage{fakeStorage: &fakeStorage{mounts: unraidMounts}, ids: map[string]store.ID{}}
}

func (s *unraidStorage) Adopt(ctx context.Context, rd store.Reader, req capabilities.AdoptRequest) (capabilities.AdoptPlan, error) {
	plan, err := s.fakeStorage.Adopt(ctx, rd, req)
	if err != nil || plan.Pool.ID == "" {
		return plan, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids[req.Pool.Name] == "" {
		s.ids[req.Pool.Name] = store.NewID("pool")
	}
	plan.Pool.ID = s.ids[req.Pool.Name]
	return plan, nil
}

// shareImporter stands in for the shares module, making a user of each
// share user, as an import of the server's own items alone has to make
// something.
type shareImporter struct{ *importer }

func (s shareImporter) Import(ctx context.Context, rd store.Reader, req capabilities.ArchiveImport) (capabilities.ArchivePlan, error) {
	plan, err := s.importer.Import(ctx, rd, req)
	if err != nil {
		return plan, err
	}
	for _, it := range req.Items {
		if it.ShareUser == nil {
			continue
		}
		id := store.NewID(identity.PrefixUser)
		spec, err := json.Marshal(identity.UserSpec{Username: it.ShareUser.Username, Name: it.Title})
		if err != nil {
			return plan, err
		}
		plan.Changes = append(plan.Changes, changeset.Change{Op: changeset.OpCreate, Kind: identity.KindUser, ID: id, Scope: store.ServerScope(), Spec: spec})
		plan.IDs[it.Key] = id
	}
	return plan, nil
}

// serverStagedPath is where a copy of the data of an item of the server's
// own, rather than an account's, is staged.
func serverStagedPath(t *testing.T, mig *store.Object[MigrationSpec, MigrationStatus], key, data string) string {
	t.Helper()
	for _, it := range mig.Status.Inventory.Items {
		if d, ok := it.DataNamed(data); ok && it.Key == key {
			p, _ := dataPath(mig.ID, "", key, d)
			return p
		}
	}
	t.Fatalf("no item %s with %s", key, data)
	return ""
}

// A migration from an Unraid server's flash drive, its disks moved in:
// the array and the cache pool are taken in read-only to stay, with the
// new parity disk in place of the old one, which stays out of them; the
// shares, apps' data and VMs' disks are taken where they are; and the
// old disks' files are as they were once the migration finishes.
func TestMigrationFromUnraid(t *testing.T) {
	ctx := context.Background()
	storage := newUnraidStorage()
	shares := shareImporter{&importer{types: []capabilities.ItemType{capabilities.ItemShareUser, capabilities.ItemShare}}}
	f := newFlowWith(t, "192.0.2.150", fixtures.CWP(), nil,
		modulestest.StandIn("storage", capabilities.Storage.Provide(storage)), modulestest.StandIn("shares", capabilities.Archive.Provide(shares)))
	f.TurnOn(t, "storage")
	f.TurnOn(t, "shares")
	seedUnraid(t, f)
	// Nobody measured the VMs' disks on the old server, so only the old
	// disks say how large they are.
	if err := f.Machine.Backend().Files.Remove(ctx, "/mnt/flash/racksail/vdisks.txt"); err != nil {
		t.Fatal(err)
	}
	id := createUnraidMigration(t, f, source.Settings{
		Mounted: &source.MountedSettings{Path: "/mnt/flash"}, Options: map[string]string{unraid.OptionParity: "NEWPAR01"},
	}, nil)

	f.act(t, id, ActionScan, nil)
	mig := f.get(t, id)
	inv := mig.Status.Inventory
	if inv == nil || inv.Source.Product != unraid.Name || len(inv.Accounts) != 0 {
		t.Fatalf("the inventory is %+v", inv)
	}
	countOf := func(inv *hooks.ImportInventory) map[capabilities.ItemType]int {
		count := map[capabilities.ItemType]int{}
		for _, it := range inv.Items {
			count[it.Type]++
		}
		return count
	}
	// The flash drive keeps the templates of removed containers too,
	// which come over for people to leave out.
	count := countOf(inv)
	if count[capabilities.ItemPool] != 2 || count[capabilities.ItemShareUser] != 2 || count[capabilities.ItemShare] != 5 || count[capabilities.ItemApp] != 3 || count[capabilities.ItemVM] != 0 {
		t.Fatalf("the inventory holds %v", count)
	}
	plan := mig.Status.Plan
	if plan == nil || plan.Blocked {
		t.Fatalf("the plan is %+v", plan)
	}
	if !slices.ContainsFunc(plan.Warnings, func(w Warning) bool {
		return strings.Contains(w.Message, "The VMs HomeAssistant and Windows 11 aren't among what comes over yet")
	}) {
		t.Errorf("the plan doesn't say when the VMs come: %+v", plan.Warnings)
	}
	// The storage module keeps the pools, and the copies take them in, so
	// neither the plan nor the import counts them as left behind or still
	// to bring.
	if slices.ContainsFunc(plan.Warnings, func(w Warning) bool { return w.Code == "no_importer" && w.Params["type"] == "pool" }) ||
		!slices.ContainsFunc(plan.Modules, func(n ModuleNeed) bool { return n.ID == "storage" && n.On && slices.Equal(n.Types, []string{"pool"}) }) ||
		slices.ContainsFunc(plan.Server, func(key string) bool { return strings.HasPrefix(key, "pool:") }) || len(plan.Server) != 7 {
		t.Errorf("the plan is %+v", plan)
	}
	if slices.ContainsFunc(plan.Warnings, func(w Warning) bool { return w.Code == "transfer_unsupported" }) {
		t.Errorf("the plan says data can't come over: %+v", plan.Warnings)
	}
	for _, words := range []string{"parity (VAJPAR01)", "unassigned.devices", "pcie_acs_override", "previous apps", "made writable"} {
		if !slices.ContainsFunc(plan.Warnings, func(w Warning) bool { return strings.Contains(w.Message, words) }) {
			t.Errorf("no warning says %q: %+v", words, plan.Warnings)
		}
	}

	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if len(storage.adopted) != 2 {
		t.Fatalf("the pools were taken in as %+v", storage.adopted)
	}
	for _, req := range storage.adopted {
		if !req.Keep || req.Owner.ID != id {
			t.Errorf("%s was taken in as %+v", req.Pool.Name, req)
		}
		for _, d := range req.Pool.Disks {
			if d.Serial == "VAJPAR01" {
				t.Errorf("the old parity disk is in %s", req.Pool.Name)
			}
		}
		if req.Pool.Name == "array" && !slices.ContainsFunc(req.Pool.Disks, func(d capabilities.PoolDisk) bool { return d.Serial == "NEWPAR01" && d.Role == "parity" }) {
			t.Errorf("the new parity disk isn't the array's: %+v", req.Pool.Disks)
		}
	}
	if len(mig.Status.Adopted) != 2 {
		t.Errorf("the pools kept are %+v", mig.Status.Adopted)
	}
	for key, at := range map[string]string{"pool:array": "/mnt/racksail/array", "pool:cache": "/mnt/racksail/cache"} {
		if tr := transferOf(mig, key); tr.Data != disksData || tr.Error != "" || tr.Method != string(hooks.TransferAdopt) || tr.InPlace != at {
			t.Errorf("%s was taken in as %+v", key, tr)
		}
	}
	// With the disks here the source was read again, which found the VMs'
	// on them.
	if count := countOf(mig.Status.Inventory); count[capabilities.ItemVM] != 2 || mig.Status.Plan.Items["vm"] != 2 ||
		slices.ContainsFunc(mig.Status.Plan.Warnings, func(w Warning) bool { return strings.Contains(w.Message, "comes over yet") }) {
		t.Errorf("read again, the inventory holds %v: %+v", count, mig.Status.Plan.Warnings)
	}
	for item, want := range map[string]string{
		"share:media":           "/mnt/racksail/array/media",
		"share:appdata":         "/mnt/racksail/cache/appdata",
		"app:plex-media-server": "/mnt/racksail/cache/appdata/plex",
		"vm:Windows-11":         "/mnt/racksail/cache/domains/Windows11/vdisk1.img",
		"vm:HomeAssistant":      "/mnt/racksail/cache/domains/haos/haos_ova.qcow2",
	} {
		if tr := transferOf(mig, item); tr.Error != "" || tr.Method != string(hooks.TransferAdopt) || tr.InPlace != want {
			t.Errorf("%s comes over as %+v, want in place at %s", item, tr, want)
		}
	}
	// The pools stay read-only while the migration reads them.
	for _, a := range mig.Status.Adopted {
		writable := &hooks.Context{Change: &changeset.ResourceChange{Op: changeset.OpAction, Action: "make_writable", Kind: poolKind, ID: a.Pool}}
		if err := f.m.checkWritable(ctx, writable); err == nil {
			t.Errorf("%s was made writable while the migration reads it", a.Name)
		}
	}

	f.importAll(t, id)
	var got []string
	for _, req := range shares.imports() {
		if req.Scope != store.ServerScope() {
			t.Errorf("shares were imported for %+v", req.Scope)
		}
		for _, it := range req.Items {
			got = append(got, it.Key)
		}
		for _, d := range req.Data {
			if d.Item == "share:media" && (!d.InPlace || d.Path != "/mnt/racksail/array/media") {
				t.Errorf("media is imported from %+v", d)
			}
		}
	}
	if slices.Sort(got); !slices.Contains(got, "share:media") || !slices.Contains(got, "share_user:jo") {
		t.Errorf("the shares module imported %v", got)
	}
	// Nothing is left to import: the pools came with the copy, and no
	// module here imports the apps and the VMs.
	if _, err := f.m.buildImport(ctx, f.get(t, id), nil); !ErrNothingToCopy.Is(err) {
		t.Errorf("another import: %v", err)
	}

	f.act(t, id, ActionFinish, nil)
	files := f.Machine.Backend().Files
	for p, body := range unraidData {
		data, err := files.ReadFile(ctx, p, 1<<20)
		if err != nil || string(data) != body {
			t.Errorf("%s is %q after the migration: %v", p, data, err)
		}
	}
	// Finishing hands the pools over, and only then may they be made
	// writable, which builds the new parity.
	if !slices.Equal(storage.released, []store.ID{id}) {
		t.Errorf("finishing let go of the disks of %v", storage.released)
	}
	for _, a := range mig.Status.Adopted {
		writable := &hooks.Context{Change: &changeset.ResourceChange{Op: changeset.OpAction, Action: "make_writable", Kind: poolKind, ID: a.Pool}}
		if err := f.m.checkWritable(ctx, writable); err != nil {
			t.Errorf("%s can't be made writable once the migration finished: %v", a.Name, err)
		}
	}
}

// Every pool that comes over is taken in with the first copy, also one
// nothing chosen is on, so nothing of it is forgotten; one that can't be
// is said to have failed, as a copy is, and leaving it behind goes on
// without it.
func TestEveryPoolIsTakenIn(t *testing.T) {
	storage := newUnraidStorage()
	storage.refuse = "cache"
	f := newFlowWith(t, "192.0.2.153", fixtures.CWP(), nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	seedUnraid(t, f)
	id := createUnraidMigration(t, f, source.Settings{Mounted: &source.MountedSettings{Path: "/mnt/flash"}}, nil)
	f.act(t, id, ActionScan, nil)
	var skip []string
	for _, it := range f.get(t, id).Status.Inventory.Items {
		if it.Pool == nil && it.Key != "share:media" {
			skip = append(skip, it.Key)
		}
	}
	leave := func(keys []string) {
		t.Helper()
		mig := f.get(t, id)
		mig.Spec.Selection.Skip = keys
		f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: KindMigration, ID: id, Spec: modulestest.JSON(t, mig.Spec)}}})
	}
	leave(skip)
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionSync}}})
	f.Settle(t)
	mig := waitFor(t, f, id, func(st MigrationStatus) bool { return st.Failed != "" })
	if tr := transferOf(mig, "pool:cache"); !strings.Contains(tr.Error, "the disk is away") || tr.InPlace != "" {
		t.Errorf("the pool that can't be taken in is %+v", tr)
	}
	if mig.Status.Stage != StageScanned || !strings.Contains(mig.Status.Failed, "copies failed") {
		t.Errorf("after a pool failed, the migration is %s: %s", mig.Status.Stage, mig.Status.Failed)
	}
	// Its disk is back.
	storage.refuse = ""
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if tr := transferOf(mig, "pool:cache"); tr.Error != "" || tr.InPlace != "/mnt/racksail/cache" || len(mig.Status.Adopted) != 2 || mig.Status.Stage != StageSynced {
		t.Errorf("with its disk back the cache is %+v, and the pools kept %+v", tr, mig.Status.Adopted)
	}
	// What is on it is known now, though nothing chosen is.
	if got := mig.Status.Mounts["cache"]; got != "/mnt/racksail/cache" {
		t.Errorf("the cache is mounted at %q", got)
	}
}

// Copying rather than keeping the old disks mounts them for the migration
// alone, copies every item's data off them, and lets them go when the
// migration finishes.
func TestMigrationFromUnraidCopy(t *testing.T) {
	storage := newUnraidStorage()
	f := newFlowWith(t, "192.0.2.152", fixtures.CWP(), nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	seedUnraid(t, f)
	// The containers the old server has, listed on its flash drive as the
	// guide shows, leave the template of the removed one behind.
	ctx := context.Background()
	if err := f.Machine.Backend().Files.WriteFile(ctx, "/mnt/flash/racksail/containers.txt", []byte("Plex-Media-Server\npihole\n"), 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	// emhttp's list of the shares, copied to the flash drive as the guide
	// says, names isos, made with mkdir and with no settings file.
	putFile(t, f, "/mnt/flash/racksail/shares.ini", []byte("[\"isos\"]\nname=\"isos\"\nuseCache=\"no\"\n[\"media\"]\nname=\"media\"\nuseCache=\"no\"\n"))
	putFile(t, f, "/mnt/racksail/array/isos/debian.iso", []byte("an installer"))
	// The apps' data and the shares' files are nobody's and in users, 99
	// and 100, as on Unraid; Plex's pid file is of a user this server
	// keeps for itself.
	putFile(t, f, "/mnt/racksail/cache/appdata/plex/plex.pid", []byte("42"))
	racksail, err := f.Machine.Backend().Users.LookupUser(ctx, "racksail")
	if err != nil {
		t.Fatal(err)
	}
	setDiskOwners(t, f, map[string][2]int{
		"cache/appdata/plex": {99, 100}, "cache/appdata/plex/Preferences.xml": {99, 100}, "cache/appdata/plex/plex.pid": {racksail.UID, racksail.GID},
		"array/isos": {99, 100}, "array/isos/debian.iso": {99, 100},
	})
	id := createUnraidMigration(t, f, source.Settings{Mounted: &source.MountedSettings{Path: "/mnt/flash"}, Options: map[string]string{unraid.OptionDisks: "copy"}}, nil)
	f.act(t, id, ActionScan, nil)
	inv := f.get(t, id).Status.Inventory
	if inv == nil || slices.ContainsFunc(inv.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "app:jellyfin" }) ||
		!slices.ContainsFunc(inv.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "app:pihole" }) ||
		!slices.ContainsFunc(inv.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "share:isos" && len(it.Data) == 1 }) {
		t.Fatalf("the inventory is %+v", inv)
	}
	f.act(t, id, ActionSync, nil)
	mig := f.get(t, id)
	if len(storage.adopted) != 2 || storage.adopted[0].Keep || storage.adopted[1].Keep || len(mig.Status.Adopted) != 0 {
		t.Fatalf("the pools were taken in as %+v", storage.adopted)
	}
	plex := transferOf(mig, "app:plex-media-server")
	if plex.Error != "" || plex.Method != string(hooks.TransferMounted) || plex.InPlace != "" {
		t.Errorf("Plex's data comes over as %+v", plex)
	}
	if got, err := f.Machine.Backend().Files.ReadFile(ctx, serverStagedPath(t, mig, "app:plex-media-server", "config")+"/Preferences.xml", 1<<20); err != nil || string(got) != "<Preferences/>" {
		t.Errorf("the copy of Plex's data = %q %v", got, err)
	}
	if got, err := f.Machine.Backend().Files.ReadFile(ctx, serverStagedPath(t, mig, "share:isos", "files")+"/debian.iso", 1<<20); err != nil || string(got) != "an installer" {
		t.Errorf("the copy of isos = %q %v", got, err)
	}
	// The copies of the apps' data keep the owners the disks' files have,
	// but the one this server keeps for itself, which stays the migration
	// user's; copied again by the agent as root, they keep them still. A
	// share's copy is left the migration user's, since the Shares module
	// gives every file it takes to root and the shares' group.
	migUser, err := f.Machine.Backend().Users.LookupUser(ctx, remote.User)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		config := serverStagedPath(t, mig, "app:plex-media-server", "config")
		checkOwners(t, f, map[string][2]int{
			config: {99, 100}, config + "/Preferences.xml": {99, 100}, config + "/plex.pid": {migUser.UID, migUser.GID},
			serverStagedPath(t, mig, "share:isos", "files") + "/debian.iso": {migUser.UID, migUser.GID},
		})
		owner := fmt.Sprintf("%d:%d", racksail.UID, racksail.GID)
		if plex := transferOf(mig, "app:plex-media-server"); plex.OwnersKept != 2 || plex.OwnersRefused != 1 || !slices.Equal(plex.RefusedOwners, []string{owner}) {
			t.Errorf("Plex's data kept the owners %+v", plex)
		}
		if isos := transferOf(mig, "share:isos"); isos.Error != "" || isos.OwnersKept != 0 || isos.OwnersRefused != 0 || len(isos.RefusedOwners) != 0 {
			t.Errorf("the isos share kept the owners %+v", isos)
		}
		f.act(t, id, ActionSync, nil)
		mig = f.get(t, id)
	}
	f.act(t, id, ActionFinish, nil)
	if !slices.Equal(storage.released, []store.ID{id}) {
		t.Errorf("finishing let go of the disks of %v", storage.released)
	}
}

// A running Unraid server is read over SSH, with the VMs' disk images
// sized where they are, and keeps its disks: its pools don't come over as
// pools, and every item's data is copied over the network from where the
// server serves it.
func TestMigrationFromUnraidOverSSH(t *testing.T) {
	storage := newUnraidStorage()
	// downloads was made with mkdir and its settings never saved, so it
	// has no file on the flash drive: emhttp's list of the shares and
	// /mnt/user find it.
	fixture := withFiles(t, fixtures.Unraid(), fstest.MapFS{
		"files/mnt/user/downloads/linux.iso": {Data: []byte("an installer\n")},
		"files/var/local/emhttp/shares.ini": {Data: []byte("[\"downloads\"]\nname=\"downloads\"\ncomment=\"\"\nuseCache=\"no\"\n" +
			"[\"media\"]\nname=\"media\"\ncomment=\"Movies and shows\"\nuseCache=\"no\"\n")},
	})
	f := newFlowWith(t, "192.0.2.151", fixture, nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	// Plex's data and the media share are nobody's, whom the simulated
	// server numbers 1000.
	f.src.Sim.Owners = map[string]string{"/mnt/user/appdata/plex": "nobody", "/mnt/user/media": "nobody"}
	_, keys, err := remote.LookupHostKeys(context.Background(), f.Agent, f.src.Addr.String(), 0, nil)
	if err != nil || len(keys) != 1 {
		t.Fatalf("host keys %+v: %v", keys, err)
	}
	id := createUnraidMigration(t, f, source.Settings{Reach: source.ReachSSH,
		SSH: &source.SSHSettings{Host: f.src.Addr.String(), User: "root", HostKey: keys[0].Fingerprint}},
		map[string]string{"settings.ssh.password": f.src.Info.Passwords["root"]})
	f.act(t, id, ActionScan, nil)
	inv := f.get(t, id).Status.Inventory
	if inv == nil || inv.Source.Version != "6.12.13" || inv.Source.Hostname != "Tower" {
		t.Fatalf("the inventory is %+v", inv)
	}
	vms := 0
	for _, it := range inv.Items {
		if it.Type == capabilities.ItemVM {
			vms++
			if len(it.VM.Disks) != 1 || it.VM.Disks[0].SizeBytes <= 0 {
				t.Errorf("%s has the disks %+v", it.Key, it.VM.Disks)
			}
		}
	}
	if vms != 2 {
		t.Errorf("the scan found %d VMs: %+v", vms, inv.Warnings)
	}
	// The running server's Docker says which templates are of containers
	// it still has: the removed one's stays behind.
	if slices.ContainsFunc(inv.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "app:jellyfin" }) ||
		!slices.ContainsFunc(inv.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "app:pihole" && it.App.Template != "" }) ||
		!slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
			return strings.Contains(w.Message, "jellyfin") && strings.Contains(w.Message, "no longer has")
		}) {
		t.Errorf("the apps are %+v, warned of as %+v", inv.Items, inv.Warnings)
	}
	if slices.ContainsFunc(inv.Items, func(it capabilities.ArchiveItem) bool { return it.Type == capabilities.ItemPool }) {
		t.Errorf("the old server's pools are in the inventory: %+v", inv.Items)
	}
	// What the copies bring is measured on the server, for the plan and
	// the room the copies need here.
	sizes := map[string]int64{}
	for _, it := range inv.Items {
		for _, d := range it.Data {
			sizes[it.Key+" "+d.Name] = d.SizeBytes
		}
	}
	if sizes["share:media files"] != int64(len("a film\n")) || sizes["app:plex-media-server config"] != int64(len("<Preferences/>\n")) ||
		sizes["share:downloads files"] != int64(len("an installer\n")) {
		t.Errorf("the data's sizes are %v", sizes)
	}
	if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return strings.Contains(w.Message, "No settings of the share downloads were ever saved")
	}) {
		t.Errorf("nothing says downloads was served as Unraid serves a share it has no settings of: %+v", inv.Warnings)
	}
	if slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.Contains(w.Message, "couldn't be measured") }) {
		t.Errorf("the plan says sizes couldn't be measured: %+v", inv.Warnings)
	}

	f.act(t, id, ActionSync, nil)
	mig := f.get(t, id)
	if len(storage.adopted) != 0 || len(mig.Status.Adopted) != 0 {
		t.Errorf("disks were taken in: %+v", storage.adopted)
	}
	for _, tr := range mig.Status.Transfers {
		if tr.Method != string(hooks.TransferRsync) || tr.Error != "" || tr.InPlace != "" {
			t.Errorf("%s comes over as %+v", tr.Item, tr)
		}
	}
	ctx := context.Background()
	files := f.Machine.Backend().Files
	disk, err := fs.ReadFile(fixtures.Unraid(), "files/mnt/user/domains/Windows11/vdisk1.img")
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		serverStagedPath(t, mig, "app:plex-media-server", "config") + "/Preferences.xml": "<Preferences/>\n",
		serverStagedPath(t, mig, "share:media", "files") + "/Movies/film.mkv":            "a film\n",
		serverStagedPath(t, mig, "share:downloads", "files") + "/linux.iso":              "an installer\n",
		serverStagedPath(t, mig, "vm:Windows-11", "disk0"):                               string(disk),
	} {
		if got, err := files.ReadFile(ctx, p, 1<<20); err != nil || string(got) != want {
			t.Errorf("the copy at %s is %q: %v", p, got, err)
		}
	}
	// The copy of the apps' data keeps the owners its files have on the
	// server; the shares' copies, whose files the Shares module gives to
	// root and the shares' group, and a VM's disk don't, and stay the
	// migration user's.
	migUser, err := files.Stat(ctx, serverStagedPath(t, mig, "vm:Windows-11", "disk0"))
	if err != nil {
		t.Fatal(err)
	}
	config := serverStagedPath(t, mig, "app:plex-media-server", "config")
	media := serverStagedPath(t, mig, "share:media", "files")
	checkOwners(t, f, map[string][2]int{
		config: {1000, 1000}, config + "/Preferences.xml": {1000, 1000}, media + "/Movies/film.mkv": {migUser.UID, migUser.GID},
		serverStagedPath(t, mig, "share:downloads", "files") + "/linux.iso": {migUser.UID, migUser.GID},
	})
	plex, vm, shares := transferOf(mig, "app:plex-media-server"), transferOf(mig, "vm:Windows-11"), transferOf(mig, "share:media")
	if plex.OwnersKept != 2 || vm.OwnersKept != 0 || shares.OwnersKept != 0 || shares.OwnersRefused != 0 {
		t.Errorf("the owners kept: Plex's data %+v, the VM's disk %+v, the media share %+v", plex, vm, shares)
	}
	if u, err := f.Machine.Backend().Users.LookupUser(ctx, remote.User); err != nil || u.UID != migUser.UID || migUser.UID == 0 || migUser.UID == 1000 {
		t.Errorf("the VM's disk is %d's, and the migration user is %+v: %v", migUser.UID, u, err)
	}
	// Plex wrote its database on the server: copied again, as the
	// migration's user, the copy is given back to that user first, then
	// the owners again.
	fixture["files/mnt/user/appdata/plex/Plug-in Support/Databases/library.db"] = &fstest.MapFile{Data: []byte("rows\n")}
	f.act(t, id, ActionSync, nil)
	mig = f.get(t, id)
	if plex := transferOf(mig, "app:plex-media-server"); plex.Error != "" || plex.OwnersKept != 5 {
		t.Errorf("Plex's data copied again: %+v", plex)
	}
	checkOwners(t, f, map[string][2]int{
		config + "/Plug-in Support/Databases/library.db": {1000, 1000}, config + "/Plug-in Support": {1000, 1000}, config: {1000, 1000},
	})
}

// Over SSH, a du that can't finish has its paths measured one by one, so
// a share that takes too long to measure leaves only itself unsized, and
// the plan names it alone. While the scan has the time, every path of such
// a batch is measured again, however many of them du can't finish alone.
func TestUnraidSharesMeasuredAlone(t *testing.T) {
	storage := newUnraidStorage()
	f := newFlowWith(t, "192.0.2.177", fixtures.Unraid(), nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	var slow []string
	var measured [][]string
	f.src.Sim.Exec = func(argv []string, _ []byte) (remote.SimOutput, bool) {
		if path.Base(argv[0]) != "du" {
			return remote.SimOutput{}, false
		}
		paths := slices.DeleteFunc(slices.Clone(argv[1:]), func(a string) bool { return strings.HasPrefix(a, "-") })
		measured = append(measured, paths)
		// As a share of millions of files, which du can't measure in the
		// time a command has.
		if slices.ContainsFunc(paths, func(p string) bool { return slices.Contains(slow, p) }) {
			return remote.SimOutput{Code: 255, Stderr: []byte("Timeout, server not responding.\n")}, true
		}
		return remote.SimOutput{}, false
	}
	_, keys, err := remote.LookupHostKeys(context.Background(), f.Agent, f.src.Addr.String(), 0, nil)
	if err != nil || len(keys) != 1 {
		t.Fatalf("host keys %+v: %v", keys, err)
	}
	id := createUnraidMigration(t, f, source.Settings{Reach: source.ReachSSH,
		SSH: &source.SSHSettings{Host: f.src.Addr.String(), User: "root", HostKey: keys[0].Fingerprint}},
		map[string]string{"settings.ssh.password": f.src.Info.Passwords["root"]})
	unsized := func() string {
		t.Helper()
		f.act(t, id, ActionScan, nil)
		inv := f.get(t, id).Status.Inventory
		if inv == nil {
			t.Fatal("the scan has no inventory")
		}
		for _, w := range inv.Warnings {
			if strings.Contains(w.Message, "couldn't be measured on the old server, so the copies can't check") {
				return w.Message
			}
		}
		return ""
	}

	// The shares are measured in one batch, which fails for media; the
	// others are measured alone, so the plan names media alone.
	slow = []string{"/mnt/user/media"}
	if msg := unsized(); !strings.Contains(msg, "The sizes of the share media couldn't be measured") {
		t.Fatalf("the plan says %q of what wasn't measured", msg)
	}
	if !slices.ContainsFunc(measured, func(paths []string) bool { return len(paths) > 1 && slices.Contains(paths, "/mnt/user/media") }) {
		t.Errorf("the shares weren't measured together first: %q", measured)
	}

	// With every share but backups too slow, each is measured alone, and
	// the plan names them but not backups.
	measured = nil
	slow = []string{"/mnt/user/appdata", "/mnt/user/domains", "/mnt/user/media", "/mnt/user/system"}
	if msg := unsized(); !strings.Contains(msg, "the share media") || !strings.Contains(msg, "the share system") || strings.Contains(msg, "backups") {
		t.Errorf("the plan says %q of what wasn't measured", msg)
	}
	alone := 0
	for _, paths := range measured {
		if len(paths) == 1 && slices.Contains(slow, paths[0]) {
			alone++
		}
	}
	if alone != len(slow) {
		t.Errorf("%d slow shares were measured alone, want %d: %q", alone, len(slow), measured)
	}
}

// A share kept on a pool alone is exclusive on Unraid 6.12 and later,
// which serves it from the pool itself: /mnt/user has it as a link to its
// folder there. Read over SSH, it comes over whole, measured where the
// link leads, with the apps' data and the VMs' disks in it.
func TestMigrationFromUnraidExclusiveShares(t *testing.T) {
	storage := newUnraidStorage()
	fixture := withFiles(t, fixtures.Unraid(), fstest.MapFS{
		"files/mnt/cache/appdata/plex/Preferences.xml": {Data: []byte("<Preferences/>\n")},
		"files/mnt/cache/appdata/sonarr/config.xml":    {Data: []byte("<Config/>\n")},
		"files/mnt/cache/domains/Windows11/vdisk1.img": {Data: []byte("a disk image\n")},
	})
	delete(fixture, "files/mnt/user/appdata/plex/Preferences.xml")
	delete(fixture, "files/mnt/user/domains/Windows11/vdisk1.img")
	f := newFlowWith(t, "192.0.2.178", fixture, nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	f.src.Sim.Links = map[string]string{"/mnt/user/appdata": "/mnt/cache/appdata", "/mnt/user/domains": "/mnt/cache/domains"}
	f.src.Sim.Owners = map[string]string{"/mnt/cache/appdata/plex": "nobody"}
	_, keys, err := remote.LookupHostKeys(context.Background(), f.Agent, f.src.Addr.String(), 0, nil)
	if err != nil || len(keys) != 1 {
		t.Fatalf("host keys %+v: %v", keys, err)
	}
	id := createUnraidMigration(t, f, source.Settings{Reach: source.ReachSSH,
		SSH: &source.SSHSettings{Host: f.src.Addr.String(), User: "root", HostKey: keys[0].Fingerprint}},
		map[string]string{"settings.ssh.password": f.src.Info.Passwords["root"]})
	f.act(t, id, ActionScan, nil)
	inv := f.get(t, id).Status.Inventory
	if inv == nil {
		t.Fatal("the scan has no inventory")
	}
	sizes := map[string]int64{}
	for _, it := range inv.Items {
		for _, d := range it.Data {
			sizes[it.Key+" "+d.Name] = d.SizeBytes
		}
	}
	// The appdata share brings what the apps' own data doesn't: that of
	// an app the server no longer has.
	if sizes["share:appdata files"] != int64(len("<Config/>\n")) || sizes["app:plex-media-server config"] != int64(len("<Preferences/>\n")) ||
		sizes["vm:Windows-11 disk0"] != int64(len("a disk image\n")) {
		t.Errorf("the data's sizes are %v, warned of as %+v", sizes, inv.Warnings)
	}
	if slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool {
		return strings.Contains(w.Message, "comes over empty") || strings.Contains(w.Message, "/mnt/user/appdata/plex at /config, which doesn't come over") ||
			strings.Contains(w.Message, "Windows 11 stays behind") || strings.Contains(w.Message, "is in no share")
	}) {
		t.Errorf("the plan leaves an exclusive share's files behind: %+v", inv.Warnings)
	}

	f.act(t, id, ActionSync, nil)
	mig := f.get(t, id)
	ctx := context.Background()
	files := f.Machine.Backend().Files
	config := serverStagedPath(t, mig, "app:plex-media-server", "config")
	for p, want := range map[string]string{
		config + "/Preferences.xml": "<Preferences/>\n",
		serverStagedPath(t, mig, "share:appdata", "files") + "/sonarr/config.xml": "<Config/>\n",
		serverStagedPath(t, mig, "vm:Windows-11", "disk0"):                        "a disk image\n",
	} {
		if got, err := files.ReadFile(ctx, p, 1<<20); err != nil || string(got) != want {
			t.Errorf("the copy at %s is %q: %v", p, got, err)
		}
	}
	if plex := transferOf(mig, "app:plex-media-server"); plex.Error != "" || plex.OwnersKept != 2 {
		t.Errorf("Plex's data came over as %+v", plex)
	}
	checkOwners(t, f, map[string][2]int{config: {1000, 1000}, config + "/Preferences.xml": {1000, 1000}})
}

// setDiskOwners gives the old disks' files, by their paths below where
// they are mounted, numeric owners, as Unraid's are.
func setDiskOwners(t *testing.T, f *flow, owners map[string][2]int) {
	t.Helper()
	tree, err := f.Machine.Backend().Files.OpenTree(context.Background(), "/mnt/racksail")
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	for p, ids := range owners {
		if err := tree.(system.TreeOwners).SetOwnerIDs(p, ids[0], ids[1]); err != nil {
			t.Fatal(err)
		}
	}
}

// checkOwners checks the numeric owners of files of this server's.
func checkOwners(t *testing.T, f *flow, want map[string][2]int) {
	t.Helper()
	for p, ids := range want {
		info, err := f.Machine.Backend().Files.Stat(context.Background(), p)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if got := [2]int{info.UID, info.GID}; got != ids {
			t.Errorf("%s is %v's, not %v's", p, got, ids)
		}
	}
}

// The Unraid server racksail dev reaches is read over SSH and copied from
// as a real one is, so the migration can be tried there.
func TestDemoUnraidServer(t *testing.T) {
	storage := newUnraidStorage()
	f := newFlowWith(t, "192.0.2.153", demoUnraid(), nil, modulestest.StandIn("storage", capabilities.Storage.Provide(storage)))
	f.TurnOn(t, "storage")
	_, keys, err := remote.LookupHostKeys(context.Background(), f.Agent, f.src.Addr.String(), 0, nil)
	if err != nil || len(keys) != 1 {
		t.Fatalf("host keys %+v: %v", keys, err)
	}
	id := createUnraidMigration(t, f, source.Settings{Reach: source.ReachSSH,
		SSH: &source.SSHSettings{Host: f.src.Addr.String(), User: "root", HostKey: keys[0].Fingerprint}},
		map[string]string{"settings.ssh.password": "demo-unraid-password"})
	f.act(t, id, ActionScan, nil)
	inv := f.get(t, id).Status.Inventory
	if inv == nil || inv.Source.Hostname != "Tower" || inv.Source.Version != "6.12.13" {
		t.Fatalf("the inventory is %+v", inv)
	}
	for _, key := range []string{"app:uptime-kuma", "vm:Debian", "vm:Windows-11", "vm:HomeAssistant", "share:photos", "share:appdata", "share:domains", "share:isos",
		source.Key(capabilities.ItemShareUser, "sam"), source.Key(capabilities.ItemShareUser, "jo")} {
		if !slices.ContainsFunc(inv.Items, func(it capabilities.ArchiveItem) bool { return it.Key == key }) {
			t.Errorf("the demo server brings no %s: %+v", key, inv.Items)
		}
	}
	// The harder parts are warned of: what stays behind with the old
	// server, and what comes over new.
	for _, want := range []string{
		"The plugin unassigned.devices doesn't come over",
		"The VM Windows 11 comes over with a new TPM and new UEFI settings",
		"The VM Windows 11 is given the old server's PCI 0000:01:00.0",
		"The VM Windows 11 mounts /mnt/user/isos/Win11_24H2_English_x64.iso",
		"The password of the VM Windows 11's graphical console stays behind",
		"The VM HomeAssistant is given the old server's USB 10c4:ea60",
		"The VM HomeAssistant comes over with new UEFI settings",
		"Share users come over turned off and without their passwords",
	} {
		if !slices.ContainsFunc(inv.Warnings, func(w hooks.ImportWarning) bool { return strings.HasPrefix(w.Message, want) }) {
			t.Errorf("no warning says %q: %+v", want, inv.Warnings)
		}
	}
	for _, it := range inv.Items {
		if it.Key == "vm:Windows-11" && (it.VM.Firmware != "uefi" || !it.VM.TPM || len(it.VM.Disks) != 1 || len(it.VM.Networks) != 1 || it.VM.Networks[0] != "nat") {
			t.Errorf("Windows 11 comes over as %+v", it.VM)
		}
		if it.Key == "vm:HomeAssistant" && (it.VM.Firmware != "uefi" || it.VM.TPM || len(it.VM.Networks) != 1 || it.VM.Networks[0] != "lan") {
			t.Errorf("Home Assistant comes over as %+v", it.VM)
		}
	}
	for _, it := range inv.Items {
		if it.Key == "app:uptime-kuma" && (it.App.Template == "" || len(it.Data) != 1) {
			t.Errorf("the app comes over as %+v", it.App)
		}
	}

	f.act(t, id, ActionSync, nil)
	mig := f.get(t, id)
	for _, tr := range mig.Status.Transfers {
		if tr.Error != "" {
			t.Errorf("copying %s failed: %s", tr.Item, tr.Error)
		}
	}
	files := f.Machine.Backend().Files
	for p, want := range map[string]string{
		serverStagedPath(t, mig, "app:uptime-kuma", "data") + "/kuma.db":      "the demo monitors\n",
		serverStagedPath(t, mig, "share:photos", "files") + "/2026/beach.jpg": "a demo photo\n",
		serverStagedPath(t, mig, "share:isos", "files") + "/debian-13.iso":    "a demo installer image\n",
		serverStagedPath(t, mig, "vm:Debian", "disk0"):                        "the demo VM's disk\n",
		serverStagedPath(t, mig, "vm:Windows-11", "disk0"):                    "the demo Windows disk\n",
		serverStagedPath(t, mig, "vm:HomeAssistant", "disk0"):                 string(sim.SimDiskImage("qcow2", 32<<30, []byte("the demo Home Assistant disk\n"))),
	} {
		if got, err := files.ReadFile(context.Background(), p, 1<<20); err != nil || string(got) != want {
			t.Errorf("the copy at %s is %q: %v", p, got, err)
		}
	}
}

// A share whose settings were never saved has no file on the flash drive,
// so a scan of the drive alone doesn't find it, and says so; once the
// first sync mounted the old disks, scanning again finds it by its folder
// on them, and it comes over where it is.
func TestMigrationFromUnraidFindsSharesOnTheDisks(t *testing.T) {
	storage := newUnraidStorage()
	shares := shareImporter{&importer{types: []capabilities.ItemType{capabilities.ItemShareUser, capabilities.ItemShare}}}
	f := newFlowWith(t, "192.0.2.154", fixtures.CWP(), nil,
		modulestest.StandIn("storage", capabilities.Storage.Provide(storage)), modulestest.StandIn("shares", capabilities.Archive.Provide(shares)))
	f.TurnOn(t, "storage")
	f.TurnOn(t, "shares")
	seedUnraid(t, f)
	putFile(t, f, "/mnt/racksail/array/isos/debian.iso", []byte("an installer"))
	putFile(t, f, "/mnt/racksail/array-disk2/isos/debian.iso", []byte("an installer"))
	putFile(t, f, "/mnt/racksail/cache/notes.txt", []byte("a note"))
	id := createUnraidMigration(t, f, source.Settings{
		Mounted: &source.MountedSettings{Path: "/mnt/flash"}, Options: map[string]string{unraid.OptionParity: "NEWPAR01"},
	}, nil)
	found := func() bool {
		return slices.ContainsFunc(f.get(t, id).Status.Inventory.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "share:isos" })
	}
	warned := func(words string) bool {
		return slices.ContainsFunc(f.get(t, id).Status.Plan.Warnings, func(w Warning) bool { return strings.Contains(w.Message, words) })
	}

	f.act(t, id, ActionScan, nil)
	if found() || !warned("aren't found until the old disks are mounted here") {
		t.Fatalf("before the disks are mounted the scan finds isos (%v), warned as %+v", found(), f.get(t, id).Status.Plan.Warnings)
	}
	f.act(t, id, ActionSync, nil)
	f.act(t, id, ActionScan, nil)
	if !found() || warned("aren't found until") || !warned("notes.txt on the pool cache") {
		t.Fatalf("once the disks are mounted the scan finds isos (%v), warned as %+v", found(), f.get(t, id).Status.Plan.Warnings)
	}
	f.act(t, id, ActionSync, nil)
	mig := f.get(t, id)
	if tr := transferOf(mig, "share:isos"); tr.Error != "" || tr.Method != string(hooks.TransferAdopt) || tr.InPlace != "/mnt/racksail/array/isos" {
		t.Errorf("isos comes over as %+v", tr)
	}
	f.importAll(t, id)
	var got []string
	for _, req := range shares.imports() {
		for _, it := range req.Items {
			got = append(got, it.Key)
		}
	}
	if !slices.Contains(got, "share:isos") {
		t.Errorf("the shares module imported %v", got)
	}
	f.act(t, id, ActionFinish, nil)
}

// Once the first sync mounted the old disks, a place whose disk didn't
// mount, which leaves its mount point empty, or that can't be read at all
// says nothing of the shares: scans and syncs go on, the shares come over
// where their settings keep them rather than without their files, and the
// plan says which places weren't listed and why.
func TestMigrationFromUnraidWithPlacesThatCantBeListed(t *testing.T) {
	ctx := context.Background()
	storage := newUnraidStorage()
	shares := shareImporter{&importer{types: []capabilities.ItemType{capabilities.ItemShareUser, capabilities.ItemShare}}}
	f := newFlowWith(t, "192.0.2.154", fixtures.CWP(), nil,
		modulestest.StandIn("storage", capabilities.Storage.Provide(storage)), modulestest.StandIn("shares", capabilities.Archive.Provide(shares)))
	f.TurnOn(t, "storage")
	f.TurnOn(t, "shares")
	seedUnraid(t, f)
	putFile(t, f, "/mnt/racksail/array-disk3/backups/old.tar", []byte("a backup"))
	id := createUnraidMigration(t, f, source.Settings{
		Mounted: &source.MountedSettings{Path: "/mnt/flash"}, Options: map[string]string{unraid.OptionParity: "NEWPAR01"},
	}, nil)
	warned := func(words ...string) bool {
		return slices.ContainsFunc(f.get(t, id).Status.Plan.Warnings, func(w Warning) bool {
			for _, s := range words {
				if !strings.Contains(w.Message, s) {
					return false
				}
			}
			return true
		})
	}
	f.act(t, id, ActionScan, nil)
	f.act(t, id, ActionSync, nil)

	files := f.Machine.Backend().Files
	for _, dir := range []string{"/mnt/racksail/cache", "/mnt/racksail/array-disk3"} {
		if err := files.RemoveAll(ctx, dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.Mkdir(ctx, "/mnt/racksail/cache", 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	f.act(t, id, ActionScan, nil)
	if !warned("The pool cache mounted here wasn't listed", "its disk didn't mount") || !warned("The array's disk3 mounted here wasn't listed", "couldn't be read") ||
		warned("has no folder on the old disks") {
		t.Fatalf("warned as %+v", f.get(t, id).Status.Plan.Warnings)
	}
	appdata := slices.IndexFunc(f.get(t, id).Status.Inventory.Items, func(it capabilities.ArchiveItem) bool { return it.Key == "share:appdata" })
	if appdata < 0 || len(f.get(t, id).Status.Inventory.Items[appdata].Data) == 0 {
		t.Errorf("appdata comes over without its files: %+v", f.get(t, id).Status.Inventory.Items)
	}
	// A sync then copies what it can reach and says which copies failed,
	// and once the disks are back, scanning and syncing again brings
	// everything.
	f.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpAction, Kind: KindMigration, ID: id, Action: ActionSync}}})
	f.Settle(t)
	if failed := waitFor(t, f, id, func(st MigrationStatus) bool { return st.Failed != "" }).Status.Failed; !strings.Contains(failed, "copies failed") {
		t.Errorf("the sync failed with %q", failed)
	}
	seedUnraid(t, f)
	putFile(t, f, "/mnt/racksail/array-disk3/backups/old.tar", []byte("a backup"))
	f.act(t, id, ActionScan, nil)
	if warned("The pool cache mounted here wasn't listed") || warned("The array's disk3 mounted here wasn't listed") {
		t.Errorf("warned as %+v", f.get(t, id).Status.Plan.Warnings)
	}
	f.act(t, id, ActionSync, nil)
}

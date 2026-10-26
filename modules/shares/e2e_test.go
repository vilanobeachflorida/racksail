package shares

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A family's shares, through what people do with them: users and a group,
// a share reached over SMB and WebDAV with its recycle bin and snapshots,
// NFS for a media player, a snapshot and an emptied bin, a group and a
// user gone, and the share removed with everything it brought.
func TestShareFlow(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	server := store.ServerScope()
	alice, bob, family, media := store.NewID("shuser"), store.NewID("shuser"), store.NewID("shgroup"), store.NewID("share")

	// The preview says what the first share installs and opens before
	// anything happens.
	shareSpec := ShareSpec{Name: "Media", Description: "Films and music", Protocols: Protocols{SMB: true, WebDAV: true},
		Access:     []Grant{{User: alice, Access: AccessWrite}, {Group: family, Access: AccessRead}},
		RecycleBin: RecycleBin{Enabled: true, KeepDays: 30}, Snapshots: Snapshots{Enabled: true, Keep: 5}}
	changes := []changeset.Change{
		create(t, Group.Name(), family, server, GroupSpec{Name: "family"}, nil),
		create(t, User.Name(), alice, server, UserSpec{Name: "alice", FullName: "Alice", Groups: []store.ID{family}}, map[string]string{"password": "correct horse"}),
		create(t, User.Name(), bob, server, UserSpec{Name: "bob", Groups: []store.ID{family}}, map[string]string{"password": "battery staple"}),
		create(t, Share.Name(), media, server, shareSpec, nil),
	}
	preview, err := te.Submit(t, changeset.Request{DryRun: true, Changes: changes})
	if err != nil {
		t.Fatal(err)
	}
	var installs []string
	for _, e := range preview.Effects {
		if e.Type == system.EffectPackage && e.Action == "install" {
			installs = append(installs, e.Target)
		}
	}
	if !slices.Contains(installs, "samba") || !slices.Contains(installs, "apache2") || slices.Contains(installs, "nfs-kernel-server") {
		t.Errorf("the preview installs %v; want Samba and Apache, and no NFS server", installs)
	}
	if te.installed(t, "samba") {
		t.Fatal("the preview installed Samba")
	}
	te.apply(t, "Share Media", changes...)

	if !te.installed(t, "samba") || !te.active(t, smbdUnit) || te.active(t, nmbdUnit) {
		t.Errorf("Samba: installed %v, smbd %v, nmbd %v", te.installed(t, "samba"), te.active(t, smbdUnit), te.active(t, nmbdUnit))
	}
	if te.installed(t, "nfs-kernel-server") {
		t.Error("the NFS server was installed for a share nobody mounts over NFS")
	}
	if !te.active(t, webdavUnits[0]) || te.active(t, apacheUnit) {
		t.Error("the WebDAV socket doesn't listen, or Debian's own Apache runs")
	}
	if got := te.openings(t); !slices.Equal(got, []uint16{445}) {
		t.Errorf("the firewall opens %v, want SMB's port", got)
	}
	vols, _ := te.storage.Volumes(ctx, te.Store, media)
	if len(vols) != 1 || !strings.Contains(vols[0].Path, string(media)) {
		t.Fatalf("the share's volume: %+v", vols)
	}
	dir := vols[0].Path
	if req := te.storage.Requests(); len(req) == 0 || req[0].FileOwner.Group != sharesGroup || req[0].Mode != 0o770 {
		t.Errorf("the volume was asked for as %+v", req)
	}
	conf := te.read(t, sambaConfFile)
	for _, want := range []string{"[Media]", "path = " + dir, "valid users = @" + unixGroup("family") + " " + unixUser("alice"), "vfs objects = recycle shadow_copy2"} {
		if !strings.Contains(conf, want) {
			t.Errorf("smb.conf lacks %q:\n%s", want, conf)
		}
	}
	if m := te.read(t, sambaUserMap); !strings.Contains(m, unixUser("alice")+" = alice") || !strings.Contains(m, unixUser("bob")+" = bob") {
		t.Errorf("the username map:\n%s", m)
	}
	passdb := te.read(t, simPassdb)
	if !strings.Contains(passdb, unixUser("alice")+":U:correct horse") || !strings.Contains(passdb, unixUser("bob")+":U:battery staple") {
		t.Errorf("Samba's accounts:\n%s", passdb)
	}
	if dav := te.read(t, webdavConf); !strings.Contains(dav, `Alias "/Media" "`+dir+`"`) || !strings.Contains(dav, "Require group family") {
		t.Errorf("the WebDAV server's configuration:\n%s", dav)
	}
	if groups := te.read(t, webdavGroupsFile); !strings.Contains(groups, "family: alice bob") {
		t.Errorf("the WebDAV server's groups:\n%s", groups)
	}
	if pubs, _ := te.edge.Publications(ctx, te.Store, mustResource(t, te)); len(pubs) != 1 || pubs[0].Upstream.Address != webdavSocket {
		t.Errorf("the edge publishes %+v", pubs)
	}
	s := te.share(t, media)
	if s.Status.Phase != store.PhasePending || s.Status.Path != dir {
		t.Errorf("before its volume is made the share is %s at %q: %s", s.Status.Phase, s.Status.Path, s.Status.Message)
	}
	u := te.user(t, alice)
	if u.Status.Phase != store.PhaseReady || u.Status.UnixUser != unixUser("alice") || u.Status.PasswordApplied != u.Spec.Password {
		t.Errorf("alice's status: %+v", u.Status)
	}

	te.makeVolumes(t, media)
	s = te.share(t, media)
	if s.Status.Phase != store.PhaseReady {
		t.Fatalf("with its volume the share is %s: %s", s.Status.Phase, s.Status.Message)
	}
	facts, err := te.Machine.Backend().Facts.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	host := facts.Hostname
	if s.Status.SMB != `\\`+host+`\Media` || !strings.HasPrefix(s.Status.WebDAV, "https://webdav-") || !strings.HasSuffix(s.Status.WebDAV, ".nas.example.com/Media/") {
		t.Errorf("the share's addresses: SMB %q, WebDAV %q", s.Status.SMB, s.Status.WebDAV)
	}

	// A snapshot now, as Windows' previous versions list them.
	if err := te.Machine.Backend().Files.WriteFile(ctx, dir+"/film.mkv", []byte("frames"), 0o660, shareFiles); err != nil {
		t.Fatal(err)
	}
	cs := te.apply(t, "Snapshot Media", action(Share.Name(), media, actionSnapshot, nil))
	var out SnapshotOutput
	if err := json.Unmarshal(cs.Changes[0].Output, &out); err != nil || out.Name == "" {
		t.Fatalf("the snapshot's output: %s (%v)", cs.Changes[0].Output, err)
	}
	if s = te.share(t, media); len(s.Status.Snapshots) != 1 || s.Status.Snapshots[0].Name != out.Name {
		t.Errorf("the share's snapshots: %+v", s.Status.Snapshots)
	}
	if te.read(t, path.Join(snapshotDir(dir), out.Name, "film.mkv")) != "frames" {
		t.Error("the snapshot doesn't hold the share's files")
	}

	// What alice deleted over SMB waits in the bin until it is emptied.
	bin := path.Join(dir, recycleDir, "alice")
	files := te.Machine.Backend().Files
	for _, d := range []string{path.Join(dir, recycleDir), bin} {
		if err := files.Mkdir(ctx, d, 0o770, shareFiles); err != nil {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, bin+"/old.mkv", make([]byte, 64), 0o660, shareFiles); err != nil {
		t.Fatal(err)
	}
	te.apply(t, "Empty the bin", action(Share.Name(), media, actionEmptyRecycle, EmptyRecycleInput{}))
	if te.exists(bin + "/old.mkv") {
		t.Error("emptying the recycle bin left a file in it")
	}

	// A media player mounts the share over NFS.
	shareSpec.Protocols.NFS = true
	shareSpec.NFS = NFSSettings{Clients: []NFSClient{{Network: "192.168.1.40", ReadOnly: true}}}
	te.apply(t, "Mount Media over NFS", change(t, Share.Name(), media, shareSpec, nil))
	if !te.installed(t, "nfs-kernel-server") || !te.active(t, nfsUnit) {
		t.Error("the NFS server isn't running")
	}
	if exp := te.read(t, exportFile(media)); !strings.Contains(exp, dir+" 192.168.1.40(ro,") {
		t.Errorf("the export:\n%s", exp)
	}
	if !strings.Contains(te.read(t, nfsConfFile), "vers3=n") {
		t.Error("the NFS server serves version 3")
	}
	if got := te.openings(t); !slices.Equal(got, []uint16{445, 2049}) {
		t.Errorf("the firewall opens %v, want SMB's and NFS's ports", got)
	}
	if s = te.share(t, media); s.Status.NFS != host+":"+dir {
		t.Errorf("NFS clients mount %q", s.Status.NFS)
	}

	// A new password reaches Samba and the WebDAV server.
	u = te.user(t, bob)
	te.apply(t, "New password for bob", change(t, User.Name(), bob, u.Spec, map[string]string{"password": "new secret"}))
	if !strings.Contains(te.read(t, simPassdb), unixUser("bob")+":U:new secret") {
		t.Error("Samba doesn't have bob's new password")
	}
	if !signsIn(t, te, "bob", "new secret") || signsIn(t, te, "bob", "battery staple") {
		t.Error("the WebDAV server doesn't take bob's new password alone")
	}

	// The family group goes: the share drops its grant, its members their
	// membership.
	te.apply(t, "Remove family", remove(Group.Name(), family))
	if s = te.share(t, media); slices.ContainsFunc(s.Spec.Access, func(g Grant) bool { return g.Group == family }) {
		t.Errorf("the share still lets the group in: %+v", s.Spec.Access)
	}
	if u = te.user(t, alice); len(u.Spec.Groups) != 0 {
		t.Errorf("alice is still in %v", u.Spec.Groups)
	}
	if strings.Contains(te.read(t, sambaConfFile), unixGroup("family")) {
		t.Error("smb.conf names a group that is gone")
	}
	if _, err := te.Machine.Backend().Users.LookupGroup(ctx, unixGroup("family")); err == nil {
		t.Error("the group's Linux group is still there")
	}

	// alice goes, and the share with her.
	te.apply(t, "Remove alice", remove(User.Name(), alice))
	if s = te.share(t, media); len(s.Spec.Access) != 0 {
		t.Errorf("the share still lets alice in: %+v", s.Spec.Access)
	}
	if _, err := te.Machine.Backend().Users.LookupUser(ctx, unixUser("alice")); err == nil || strings.Contains(te.read(t, simPassdb), unixUser("alice")) || signsIn(t, te, "alice", "correct horse") {
		t.Error("alice's Linux user, Samba account or WebDAV sign-in is still there")
	}

	te.apply(t, "Remove Media", remove(Share.Name(), media))
	if te.exists(snapshotDir(dir)) || te.exists(exportFile(media)) {
		t.Error("the share's snapshots or export are still there")
	}
	if vols, _ := te.storage.Volumes(ctx, te.Store, media); len(vols) != 0 {
		t.Errorf("the share's volume wasn't released: %+v", vols)
	}
	if te.active(t, smbdUnit) || te.active(t, nfsUnit) || te.exists(system.UnitDir+"/"+webdavUnits[0]) {
		t.Error("services run for shares that are gone")
	}
	if got := te.openings(t); len(got) != 0 {
		t.Errorf("the firewall still opens %v", got)
	}
	if pubs, _ := te.edge.Publications(ctx, te.Store, mustResource(t, te)); len(pubs) != 0 {
		t.Errorf("the edge still publishes %+v", pubs)
	}
}

func mustResource(t *testing.T, te *testEnv) store.ID {
	t.Helper()
	id, ok := te.Manager.Resource(moduleID)
	if !ok {
		t.Fatal("the shares module has no resource")
	}
	return id
}

// signsIn reports whether the WebDAV server takes a share user's password.
func signsIn(t *testing.T, te *testEnv, user, password string) bool {
	t.Helper()
	entries, err := readSignIns(context.Background(), te.Machine.Backend().Files)
	if err != nil {
		t.Fatal(err)
	}
	hash, ok := entries.get(user)
	return ok && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// Users made before any share is reached over SMB get their Samba accounts
// with the first one, and a user who is turned off can't sign in.
func TestUsersBeforeSamba(t *testing.T) {
	te := newEnv(t)
	server := store.ServerScope()
	ann, docs := store.NewID("shuser"), store.NewID("share")
	te.apply(t, "Add ann", create(t, User.Name(), ann, server, UserSpec{Name: "ann"}, map[string]string{"password": "first pass"}))
	if te.installed(t, "samba") {
		t.Fatal("a share user installed Samba")
	}
	if !signsIn(t, te, "ann", "first pass") {
		t.Error("ann can't sign in over WebDAV")
	}
	te.apply(t, "Share Docs", create(t, Share.Name(), docs, server, ShareSpec{Name: "Docs", Access: []Grant{{User: ann, Access: AccessWrite}}}, nil))
	if !strings.Contains(te.read(t, simPassdb), unixUser("ann")+":U:first pass") {
		t.Errorf("ann has no Samba account:\n%s", te.read(t, simPassdb))
	}
	u := te.user(t, ann)
	u.Spec.Disabled = true
	te.apply(t, "Turn ann off", change(t, User.Name(), ann, u.Spec, nil))
	if !strings.Contains(te.read(t, simPassdb), unixUser("ann")+":D:") || signsIn(t, te, "ann", "first pass") {
		t.Error("ann can still sign in")
	}
}

// An account's shares are its own people's, and never reached over NFS,
// which trusts machines rather than people.
func TestAccountShares(t *testing.T) {
	te := newEnv(t)
	acct := te.Account(t)
	theirs, ours := store.NewID("shuser"), store.NewID("shuser")
	te.apply(t, "Users",
		create(t, User.Name(), theirs, acct, UserSpec{Name: "jo"}, map[string]string{"password": "jo's password"}),
		create(t, User.Name(), ours, store.ServerScope(), UserSpec{Name: "admin2"}, map[string]string{"password": "admin password"}),
	)
	err := te.refused(t, create(t, Share.Name(), "", acct, ShareSpec{Name: "Shop", Protocols: Protocols{NFS: true},
		NFS: NFSSettings{Clients: []NFSClient{{Network: "10.0.0.0/8"}}}}, nil))
	if !hasField(err, ErrNFSAccount) {
		t.Errorf("an account's share over NFS: %v", err)
	}
	err = te.refused(t, create(t, Share.Name(), "", acct, ShareSpec{Name: "Shop", Access: []Grant{{User: ours, Access: AccessRead}}}, nil))
	if !hasField(err, ErrForeignMember) {
		t.Errorf("an account's share for the server's user: %v", err)
	}
	shop := store.NewID("share")
	te.apply(t, "Share Shop", create(t, Share.Name(), shop, acct, ShareSpec{Name: "Shop", Protocols: Protocols{SMB: true, WebDAV: true},
		Access: []Grant{{User: theirs, Access: AccessWrite}}}, nil))
	if s := te.share(t, shop); s.Scope != acct {
		t.Errorf("the share belongs to %+v", s.Scope)
	}
}

// What a share asks of its pool is checked before anything happens.
func TestPoolChecks(t *testing.T) {
	zfs := capabilities.StoragePool{ID: store.NewID("pool"), Name: "deep", Type: "zfs", Mount: "/mnt/racksail/deep",
		SizeBytes: 1 << 40, FreeBytes: 1 << 40, Default: true, Snapshots: true, Quotas: true, Healthy: true}
	parity := capabilities.StoragePool{ID: store.NewID("pool"), Name: "array", Type: "parity", Mount: "/mnt/racksail/array",
		SizeBytes: 1 << 40, FreeBytes: 1 << 40, Healthy: true}
	adopted := capabilities.StoragePool{ID: store.NewID("pool"), Name: "old", Type: "btrfs", Mount: "/mnt/racksail/old",
		SizeBytes: 1 << 40, FreeBytes: 1 << 40, Snapshots: true, Quotas: true, Healthy: true, ReadOnly: true}
	// An mdadm array formatted with Btrfs keeps volumes as subvolumes.
	md := capabilities.StoragePool{ID: store.NewID("pool"), Name: "mirror", Type: "mdadm", Mount: "/mnt/racksail/mirror",
		SizeBytes: 1 << 40, FreeBytes: 1 << 40, Snapshots: true, Quotas: true, Healthy: true}
	te := newEnv(t, zfs, parity, adopted, md)
	server := store.ServerScope()
	for _, c := range []struct {
		name string
		spec ShareSpec
		want *i18n.Def
	}{
		{"snapshots on ZFS", ShareSpec{Name: "A", Snapshots: Snapshots{Enabled: true}}, ErrNoSnapshots},
		{"a quota without quotas", ShareSpec{Name: "B", Pool: parity.ID, QuotaBytes: 1 << 30}, ErrNoQuotas},
		{"a read-only pool", ShareSpec{Name: "C", Pool: adopted.ID}, ErrPoolReadOnly},
	} {
		if err := te.refused(t, create(t, Share.Name(), "", server, c.spec, nil)); !c.want.Is(err) && !hasField(err, c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	te.apply(t, "Share on ZFS", create(t, Share.Name(), "", server, ShareSpec{Name: "D", QuotaBytes: 1 << 30}, nil))
	te.apply(t, "Snapshots on the array", create(t, Share.Name(), "", server, ShareSpec{Name: "E", Pool: md.ID,
		Snapshots: Snapshots{Enabled: true}}, nil))
}

func hasField(err error, def *i18n.Def) bool {
	if err == nil {
		return false
	}
	if def.Is(err) {
		return true
	}
	for _, f := range i18n.From(err).Fields {
		if f.Code == def.Code {
			return true
		}
	}
	return false
}

// Hooks patch Samba's settings at system.samba.global and
// system.samba.share, never past what Racksail allows.
func TestSambaPatches(t *testing.T) {
	te := newEnv(t)
	for _, h := range []hooks.Registration{
		{Point: "system.samba.global", Kind: hooks.System, Owner: "addon:hardening", OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
			p.Config["settings"] = map[string]any{"server min protocol": "SMB3", "smb encrypt": "required"}
			return nil
		}},
		{Point: "system.samba.global", Kind: hooks.System, Owner: "addon:evil", Priority: 10, OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
			settings := p.Config["settings"].(map[string]any)
			settings["root preexec"] = "/bin/sh -c id"
			return nil
		}},
		{Point: "system.samba.share", Kind: hooks.System, Owner: "addon:mac", OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
			p.Config["settings"] = map[string]any{"veto files": "/.DS_Store/"}
			return nil
		}},
		{Point: "system.samba.share", Kind: hooks.System, Owner: "addon:rename", Priority: 10, OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
			p.Config["share"] = "Other"
			return nil
		}},
	} {
		if err := te.Hooks.Registry.Register(h); err != nil {
			t.Fatal(err)
		}
	}
	te.apply(t, "Share Docs", create(t, Share.Name(), "", store.ServerScope(), ShareSpec{Name: "Docs", Guest: GuestRead}, nil))
	conf := te.read(t, sambaConfFile)
	for _, want := range []string{"server min protocol = SMB3", "smb encrypt = required", "veto files = /.DS_Store/"} {
		if !strings.Contains(conf, want) {
			t.Errorf("smb.conf lacks %q:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "preexec") || strings.Contains(conf, "[Other]") {
		t.Errorf("a patch Samba mustn't take reached smb.conf:\n%s", conf)
	}
}

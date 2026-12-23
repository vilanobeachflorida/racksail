package shares

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func newSim(t *testing.T) (*sim.Machine, *agent.Local) {
	t.Helper()
	if err := agent.Err(); err != nil {
		t.Fatal(err)
	}
	m := sim.New(sim.Options{Hostname: "nas"})
	return m, agent.NewLocal(m.Backend(), nil)
}

// install installs packages and starts their services, as Debian does.
func install(t *testing.T, c *agent.Local, packages ...string) {
	t.Helper()
	var reqs []system.PackageRequest
	for _, p := range packages {
		reqs = append(reqs, system.PackageRequest{Name: p})
	}
	if _, err := agent.InstallPackages.Call(context.Background(), c, agent.InstallPackagesInput{Packages: reqs}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
}

// installSamba installs and starts Samba and the NFS server.
func installSamba(t *testing.T, c *agent.Local) {
	t.Helper()
	install(t, c, "samba", "nfs-kernel-server")
	for _, unit := range []string{smbdUnit, nfsUnit} {
		if _, err := agent.StartUnit.Call(context.Background(), c, agent.UnitInput{Name: unit}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

// mountPool mounts a disk of its own as the pool that a directory is on,
// unless the pool is mounted already.
func mountPool(t *testing.T, m *sim.Machine, dir string) {
	t.Helper()
	ctx := context.Background()
	b := m.Backend()
	name, _, _ := strings.Cut(strings.TrimPrefix(dir, system.DataDisksDir+"/"), "/")
	at := system.DataDisksDir + "/" + name
	mounts, err := b.Mounts.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(mounts, func(mt system.Mount) bool { return mt.Target == at }) {
		return
	}
	if err := m.AddDisk(system.Disk{Name: "vd" + name, Model: "SIM DISK", Serial: "S-" + name, SizeBytes: 1 << 40}); err != nil {
		t.Fatal(err)
	}
	if err := b.Disks.Format(ctx, system.FormatSpec{Type: "btrfs", Devices: []string{"/dev/vd" + name}, Profiles: system.BtrfsProfiles{Data: "single", Metadata: "dup"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.EnsureDir.Call(ctx, agent.NewLocal(b, nil), agent.EnsureDirInput{Path: at, Mode: 0o755, Parents: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Mounts.Mount(ctx, system.Mount{Source: "/dev/vd" + name, Target: at, FSType: "btrfs"}); err != nil {
		t.Fatal(err)
	}
}

// makeShareDir makes a share's directory on the simulated server as the
// storage module would: a subvolume of the shares' group, on a pool that is
// mounted.
func makeShareDir(t *testing.T, m *sim.Machine, c *agent.Local, dir string) {
	t.Helper()
	ctx := context.Background()
	mountPool(t, m, dir)
	steps := []agent.Step{
		agent.EnsureGroup.Step(agent.EnsureGroupInput{Name: sharesGroup, System: true}),
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: dirOf(dir), Mode: 0o755, Parents: true}),
		agent.EnsureVolume.Step(agent.VolumeInput{Path: dir, Subvolume: true, Mode: 0o770, Owner: system.Owner{User: "root", Group: sharesGroup}}),
	}
	if _, err := agent.Execute(ctx, c, steps, agent.CallOptions{}, nil); err != nil {
		t.Fatal(err)
	}
}

func dirOf(p string) string { return p[:strings.LastIndexByte(p, '/')] }

func countCalls(m *sim.Machine, target string) int {
	n := 0
	for _, call := range m.Calls() {
		if call.Target == target {
			n++
		}
	}
	return n
}

func TestApplySambaIsIdempotent(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	installSamba(t, c)
	in := SambaConfigInput{Config: renderSamba(sambaConfig{Shares: []sambaShare{{Name: "Media", Path: "/mnt/racksail/tank/shares/x/data", Write: []string{unixUser("alice")}}}})}
	check, err := ApplySamba.Call(ctx, c, in, agent.CallOptions{Check: true})
	if err != nil || !check.Changed {
		t.Fatalf("check = %+v, %v; want a change", check, err)
	}
	if _, err := m.Backend().Files.ReadFile(ctx, sambaConfFile, maxConfig); err == nil {
		t.Fatal("check mode wrote smb.conf")
	}
	first, err := ApplySamba.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || !first.Changed {
		t.Fatalf("apply = %+v, %v; want a change", first, err)
	}
	got, err := m.Backend().Files.ReadFile(ctx, sambaConfFile, maxConfig)
	if err != nil || string(got) != string(in.Config) {
		t.Fatalf("smb.conf = %q, %v", got, err)
	}
	if usermap, err := m.Backend().Files.ReadFile(ctx, sambaUserMap, maxConfig); err != nil || string(usermap) != string(renderUserMap(nil)) {
		t.Errorf("the username map smb.conf names = %q, %v", usermap, err)
	}
	if n := countCalls(m, smbcontrolPath); n != 1 {
		t.Errorf("smbd reloaded %d times, want once", n)
	}
	again, err := ApplySamba.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || again.Changed {
		t.Fatalf("second apply = %+v, %v; want nothing to change", again, err)
	}
}

func TestApplySambaKeepsTheRunningConfigWhenTestparmRefuses(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	installSamba(t, c)
	good := SambaConfigInput{Config: renderSamba(sambaConfig{})}
	if _, err := ApplySamba.Call(ctx, c, good, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// Without its package testparm can't run, which it reports as any
	// other refusal would.
	if _, err := agent.RemovePackages.Call(ctx, c, agent.RemovePackagesInput{Names: []string{"samba"}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	bad := SambaConfigInput{Config: renderSamba(sambaConfig{Global: sambaGlobal{Workgroup: "OFFICE"}})}
	if _, err := ApplySamba.Call(ctx, c, bad, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "testparm") {
		t.Fatalf("err = %v, want testparm's refusal", err)
	}
	got, _ := m.Backend().Files.ReadFile(ctx, sambaConfFile, maxConfig)
	if string(got) != string(good.Config) {
		t.Error("a refused configuration replaced the running one")
	}
}

// A share's path that is a link, as an NFS client could plant one in a
// share it writes to, is never handed to Samba.
func TestApplySambaRefusesLinks(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	installSamba(t, c)
	makeShareDir(t, m, c, "/mnt/racksail/tank/shares/a/data")
	if err := m.Backend().Files.Symlink(ctx, "/", "/mnt/racksail/tank/shares/a/data/escape"); err != nil {
		t.Fatal(err)
	}
	in := SambaConfigInput{Config: renderSamba(sambaConfig{Shares: []sambaShare{{Name: "Escape", Path: "/mnt/racksail/tank/shares/a/data/escape", Write: []string{unixUser("alice")}}}})}
	if _, err := ApplySamba.Call(ctx, c, in, agent.CallOptions{}); err == nil {
		t.Fatal("a share whose path is a link was written")
	}
}

func TestApplyUserMap(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	in := UserMapInput{Content: renderUserMap([]userMapping{{Unix: unixUser("alice"), Name: "alice"}})}
	for i, want := range []bool{true, false} {
		res, err := ApplyUserMap.Call(ctx, c, in, agent.CallOptions{})
		if err != nil || res.Changed != want {
			t.Fatalf("apply %d = %+v, %v; want changed %v", i, res, err, want)
		}
	}
	if got, _ := m.Backend().Files.ReadFile(ctx, sambaUserMap, maxConfig); string(got) != string(in.Content) {
		t.Errorf("the username map = %q", got)
	}
	for name, line := range map[string]string{
		"onto root":    "root = alice\n",
		"onto system":  "www-data = alice\n",
		"someone else": unixUser("bob") + " = alice\n",
	} {
		if err := (UserMapInput{Content: []byte(line)}).Validate(); err == nil {
			t.Errorf("%s: the username map was accepted", name)
		}
	}
}

func TestApplyExport(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	installSamba(t, c)
	share := store.NewID("share")
	dir := "/mnt/racksail/tank/shares/" + string(share) + "/data"
	in := ExportInput{Share: string(share), Path: dir, Clients: []NFSClient{{Network: "192.168.1.0/24"}, {Network: "10.0.0.5", Squash: SquashNone, ReadOnly: true}}}

	// Until the storage module made the share's directory, nothing is
	// exported.
	res, err := ApplyExport.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || !res.Waiting || res.Changed || res.GroupID != 0 {
		t.Fatalf("export before the directory = %+v, %v", res, err)
	}
	makeShareDir(t, m, c, dir)
	grp, err := m.Backend().Users.LookupGroup(ctx, sharesGroup)
	if err != nil {
		t.Fatal(err)
	}
	before := countCalls(m, exportfsPath)
	res, err = ApplyExport.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || !res.Changed || res.Waiting {
		t.Fatalf("export = %+v, %v", res, err)
	}
	// Client users who keep their own IDs open the share only in a group
	// with the shares' group's ID, so the export says which that is.
	if res.GroupID != grp.GID {
		t.Errorf("the export gives the group ID %d, want the shares' group's %d", res.GroupID, grp.GID)
	}
	got, err := m.Backend().Files.ReadFile(ctx, exportFile(share), maxConfig)
	if err != nil || string(got) != string(renderExport(nfsExport{ID: string(share), Path: dir, Clients: in.Clients}, grp.GID)) {
		t.Fatalf("the exports file = %q, %v", got, err)
	}
	if !strings.Contains(string(got), "anongid="+strconv.Itoa(grp.GID)) {
		t.Errorf("squashed clients don't act in the shares' group:\n%s", got)
	}
	if n := countCalls(m, exportfsPath) - before; n != 1 {
		t.Errorf("exportfs ran %d times, want once", n)
	}
	again, err := ApplyExport.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || again.Changed || again.GroupID != grp.GID {
		t.Fatalf("exporting again = %+v, %v", again, err)
	}
	for i, want := range []bool{true, false} {
		res, err := RemoveExport.Call(ctx, c, ShareRef{Share: string(share)}, agent.CallOptions{})
		if err != nil || res.Changed != want {
			t.Fatalf("remove %d = %+v, %v", i, res, err)
		}
	}
}

// The agent renders exports itself from what a share says, and takes no
// path outside a share's place on the data disks, however it is spelled.
func TestExportInputValidate(t *testing.T) {
	share := string(store.NewID("share"))
	ok := ExportInput{Share: share, Path: "/mnt/racksail/tank/shares/media files", Clients: []NFSClient{{Network: "192.168.1.0/24"}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("a share's own export was refused: %v", err)
	}
	bad := map[string]ExportInput{
		"traversal":       {Share: share, Path: "/mnt/racksail/../..", Clients: ok.Clients},
		"dots inside":     {Share: share, Path: "/mnt/racksail/tank/../../etc", Clients: ok.Clients},
		"outside":         {Share: share, Path: "/etc", Clients: ok.Clients},
		"the disks":       {Share: share, Path: "/mnt/racksail", Clients: ok.Clients},
		"a whole pool":    {Share: share, Path: "/mnt/racksail/tank", Clients: ok.Clients},
		"server's data":   {Share: share, Path: "/mnt/racksail/tank/.racksail-20261223-051500", Clients: ok.Clients},
		"unclean":         {Share: share, Path: "/mnt/racksail/tank//a", Clients: ok.Clients},
		"variables":       {Share: share, Path: "/mnt/racksail/tank/%u", Clients: ok.Clients},
		"no clients":      {Share: share, Path: ok.Path},
		"any host":        {Share: share, Path: ok.Path, Clients: []NFSClient{{Network: "*"}}},
		"a host name":     {Share: share, Path: ok.Path, Clients: []NFSClient{{Network: "example.com"}}},
		"host bits":       {Share: share, Path: ok.Path, Clients: []NFSClient{{Network: "192.168.1.7/24"}}},
		"options":         {Share: share, Path: ok.Path, Clients: []NFSClient{{Network: "192.168.1.0/24(rw,insecure)"}}},
		"unknown squash":  {Share: share, Path: ok.Path, Clients: []NFSClient{{Network: "192.168.1.0/24", Squash: "insecure"}}},
		"not a share":     {Share: string(store.NewID("site")), Path: ok.Path, Clients: ok.Clients},
		"a name for a ID": {Share: "../../etc/passwd", Path: ok.Path, Clients: ok.Clients},
	}
	for name, in := range bad {
		if err := in.Validate(); err == nil {
			t.Errorf("%s: %+v was accepted", name, in)
		}
	}
}

func TestEnsureSambaUser(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	installSamba(t, c)
	user := unixUser("alice")
	if _, err := agent.EnsureUser.Call(ctx, c, agent.EnsureUserInput{Name: user, Home: "/nonexistent", System: true, Locked: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	passdb := func() string {
		data, _ := m.Backend().Files.ReadFile(ctx, simPassdb, maxConfig)
		return string(data)
	}
	steps := []struct {
		name    string
		in      SambaUserInput
		changed bool
		want    string
	}{
		{"made", SambaUserInput{User: user, Password: "correct horse"}, true, user + ":U:correct horse\n"},
		{"as it is", SambaUserInput{User: user, Password: "correct horse"}, false, user + ":U:correct horse\n"},
		{"new password", SambaUserInput{User: user, Password: "battery staple", SetPassword: true}, true, user + ":U:battery staple\n"},
		{"disabled", SambaUserInput{User: user, Password: "battery staple", Disabled: true}, true, user + ":D:battery staple\n"},
		{"still disabled", SambaUserInput{User: user, Disabled: true}, false, user + ":D:battery staple\n"},
		{"enabled", SambaUserInput{User: user}, true, user + ":U:battery staple\n"},
	}
	for _, s := range steps {
		res, err := EnsureSambaUser.Call(ctx, c, s.in, agent.CallOptions{})
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if res.Changed != s.changed {
			t.Errorf("%s: changed = %v, want %v", s.name, res.Changed, s.changed)
		}
		if got := passdb(); got != s.want {
			t.Errorf("%s: passdb = %q, want %q", s.name, got, s.want)
		}
	}
	for i, want := range []bool{true, false} {
		res, err := DeleteSambaUser.Call(ctx, c, SambaUserName{User: user}, agent.CallOptions{})
		if err != nil || res.Changed != want {
			t.Fatalf("delete %d = %+v, %v; want changed %v", i, res, err, want)
		}
	}
	if got := passdb(); got != "" {
		t.Errorf("passdb after the delete = %q", got)
	}
}

// Share users made before Samba is installed get their accounts when the
// first share reached over SMB installs it, and existing accounts keep
// their passwords.
func TestEnsureSambaUsersMakesTheMissingOnes(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	for _, n := range []string{"alice", "bob"} {
		if _, err := agent.EnsureUser.Call(ctx, c, agent.EnsureUserInput{Name: unixUser(n), Home: "/nonexistent", System: true, Locked: true}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	users := SambaUsersInput{Users: []SambaUserInput{{User: unixUser("alice"), Password: "first"}, {User: unixUser("bob"), Password: "second", Disabled: true}}}
	if res, err := EnsureSambaUsers.Call(ctx, c, users, agent.CallOptions{}); err != nil || res.Changed {
		t.Fatalf("before Samba is installed = %+v, %v; want nothing", res, err)
	}
	if res, err := EnsureSambaUser.Call(ctx, c, users.Users[0], agent.CallOptions{}); err != nil || res.Changed {
		t.Fatalf("one account before Samba is installed = %+v, %v; want nothing", res, err)
	}
	installSamba(t, c)
	if _, err := EnsureSambaUser.Call(ctx, c, SambaUserInput{User: unixUser("alice"), Password: "own"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := EnsureSambaUsers.Call(ctx, c, users, agent.CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("making the missing accounts = %+v, %v", res, err)
	}
	data, _ := m.Backend().Files.ReadFile(ctx, simPassdb, maxConfig)
	if got := string(data); got != unixUser("alice")+":U:own\n"+unixUser("bob")+":D:second\n" {
		t.Errorf("passdb = %q", got)
	}
	if res, err := EnsureSambaUsers.Call(ctx, c, users, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("again = %+v, %v; want nothing", res, err)
	}
}

func TestSambaUserInputs(t *testing.T) {
	for _, in := range []SambaUserInput{
		{User: "root", Password: "x"},
		{User: "alice", Password: "x"},
		{User: unixUser("a-name-much-too-long"), Password: "x"},
		{User: unixUser("alice"), Password: "line\nbreak"},
		{User: unixUser("alice"), SetPassword: true},
	} {
		if in.Validate() == nil {
			t.Errorf("%+v was accepted", in)
		}
	}
}

func TestSambaConfigInputRefusesWhatRacksailDoesNotWrite(t *testing.T) {
	base := string(renderSamba(sambaConfig{Shares: []sambaShare{{Name: "media", Path: "/mnt/racksail/tank/shares/media/data", Write: []string{unixUser("alice")}}}}))
	if err := (SambaConfigInput{Config: []byte(base)}).Validate(); err != nil {
		t.Fatalf("the module's own configuration was refused: %v", err)
	}
	patched := string(renderSamba(sambaConfig{
		Global: sambaGlobal{Extra: map[string]string{"server min protocol": "SMB3", "smb encrypt": "required", "hosts allow": "10.0.0.0/8 fd00::/8"}},
		Shares: []sambaShare{{Name: "media", Path: "/mnt/racksail/tank/shares/media/data", Write: []string{unixUser("alice")},
			Extra: map[string]string{"veto files": "/.DS_Store/Thumbs.db/", "max connections": "10"}}},
	}))
	if err := (SambaConfigInput{Config: []byte(patched)}).Validate(); err != nil {
		t.Fatalf("a configuration hooks patched was refused: %v\n%s", err, patched)
	}
	for name, extra := range map[string]string{
		"root preexec":     "   root preexec = /bin/sh -c id\n",
		"preexec":          "   preexec = /usr/bin/touch /tmp/x\n",
		"force user":       "   force user = root\n",
		"add user script":  "   add user script = /usr/sbin/useradd %u\n",
		"second global":    "[global]\n   workgroup = OTHER\n",
		"root path":        "[root]\n   path = /\n",
		"traversal":        "[up]\n   path = /mnt/racksail/../../etc\n",
		"root in a list":   "[admins]\n   path = /mnt/racksail/tank/a\n   valid users = root\n",
		"system user":      "[admins]\n   path = /mnt/racksail/tank/a\n   valid users = www-data\n",
		"guest as root":    "   guest account = root\n",
		"continued line":   "   comment = Scans\\\n",
		"homes":            "[homes]\n   path = /mnt/racksail/tank/a\n",
		"bad vfs module":   "   vfs objects = fruit audit\n",
		"variable in path": "[vars]\n   path = /mnt/racksail/tank/%U\n",
		"set twice":        "   read only = no\n",
		"old protocol":     "[old]\n   path = /mnt/racksail/tank/old\n   valid users = " + unixUser("alice") + "\n   smb encrypt = off\n",
		"veto variables":   "[veto]\n   path = /mnt/racksail/tank/v\n   valid users = " + unixUser("alice") + "\n   veto files = /%U/\n",
		"a whole pool":     "[pool]\n   path = /mnt/racksail/tank\n   valid users = " + unixUser("alice") + "\n",
		"server's data":    "[pool]\n   path = /mnt/racksail/tank/.racksail/srv-racksail\n   valid users = " + unixUser("alice") + "\n",
		"another share's snapshots": "[peek]\n   path = /mnt/racksail/tank/shares/p/data\n   valid users = " + unixUser("alice") +
			"\n   vfs objects = shadow_copy2\n   shadow:mountpoint = /mnt/racksail/tank/shares/p/data\n   shadow:snapdir = /mnt/racksail/tank/shares/q/data.snapshots\n",
		"snapshots of elsewhere": "[peek]\n   path = /mnt/racksail/tank/shares/p/data\n   valid users = " + unixUser("alice") +
			"\n   vfs objects = shadow_copy2\n   shadow:mountpoint = /mnt/racksail/tank/shares/q/data\n   shadow:snapdir = /mnt/racksail/tank/shares/q/data.snapshots\n",
		"a pool's snapshots": "[peek]\n   path = /mnt/racksail/tank/shares/p/data\n   valid users = " + unixUser("alice") +
			"\n   vfs objects = shadow_copy2\n   shadow:mountpoint = /mnt/racksail/tank/shares/p/data\n   shadow:snapdir = /mnt/racksail/tank\n",
	} {
		if err := (SambaConfigInput{Config: []byte(base + extra)}).Validate(); err == nil {
			t.Errorf("%s: the configuration was accepted", name)
		}
	}
	lowered := strings.Replace(base, "server min protocol = SMB2_10", "server min protocol = NT1", 1)
	if err := (SambaConfigInput{Config: []byte(lowered)}).Validate(); err == nil {
		t.Error("a configuration taking SMB1 was accepted")
	}
	// Samba logs the sign-ins it refuses for the brute-force watchers, and
	// nothing of them beyond that.
	if !strings.Contains(base, "   log level = 1 "+sambaAuthAudit+"\n") {
		t.Errorf("the configuration doesn't log refused sign-ins:\n%s", base)
	}
	verbose := strings.Replace(base, "log level = 1 "+sambaAuthAudit, "log level = 1 auth:10", 1)
	if err := (SambaConfigInput{Config: []byte(verbose)}).Validate(); err == nil {
		t.Error("a configuration logging sign-ins in full was accepted")
	}
}

// A hook may ask for another log level, but the file always logs the
// sign-ins Samba refuses, so the watchers keep seeing them, and logs the
// sessions it sets up only where guests are let in.
func TestSambaConfigInputKeepsTheAuditOfSignIns(t *testing.T) {
	media := sambaShare{Name: "media", Path: "/mnt/racksail/tank/shares/media/data", Write: []string{unixUser("alice")}}
	base := string(renderSamba(sambaConfig{Shares: []sambaShare{media}}))
	guests := string(renderSamba(sambaConfig{Global: sambaGlobal{Guests: true}, Shares: []sambaShare{media}}))
	if !strings.Contains(guests, "   log level = 1 "+sambaGuestAudit+"\n") {
		t.Fatalf("a configuration letting guests in doesn't log their sessions:\n%s", guests)
	}
	for name, conf := range map[string]string{"without guests": base, "with guests": guests} {
		if err := (SambaConfigInput{Config: []byte(conf)}).Validate(); err != nil {
			t.Errorf("%s: the module's own configuration was refused: %v", name, err)
		}
	}
	for name, conf := range map[string]string{
		"a level alone":         strings.Replace(base, "log level = 1 "+sambaAuthAudit, "log level = 2", 1),
		"a level alone, guests": strings.Replace(guests, "log level = 1 "+sambaGuestAudit, "log level = 3", 1),
		"no level":              strings.Replace(base, "   log level = 1 "+sambaAuthAudit+"\n", "", 1),
		"sessions, no guests":   strings.Replace(base, sambaAuthAudit, sambaGuestAudit, 1),
		"a level too verbose":   strings.Replace(base, "log level = 1 ", "log level = 10 ", 1),
		"another class":         strings.Replace(base, sambaAuthAudit, "auth_json_audit:2 auth:10", 1),
	} {
		if err := (SambaConfigInput{Config: []byte(conf)}).Validate(); err == nil {
			t.Errorf("%s: the configuration was accepted:\n%s", name, conf)
		}
	}
}

// Every share's section Racksail writes names its path, so one that names
// none isn't Racksail's, wherever it is in the file.
func TestSambaConfigInputRefusesSharesWithoutAPath(t *testing.T) {
	base := string(renderSamba(sambaConfig{Shares: []sambaShare{{Name: "media", Path: "/mnt/racksail/tank/shares/media/data", Write: []string{unixUser("alice")}}}}))
	pathless := "[scans]\n   valid users = " + unixUser("alice") + "\n   read only = no\n"
	for name, conf := range map[string]string{
		"last":  base + pathless,
		"first": strings.Replace(base, "[media]", pathless+"\n[media]", 1),
	} {
		err := (SambaConfigInput{Config: []byte(conf)}).Validate()
		if err == nil || !strings.Contains(err.Error(), "[scans] shares no path") {
			t.Errorf("a share without a path, %s: %v\n%s", name, err, conf)
		}
	}
}

func TestStopServices(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	// Nothing to stop before the packages are there.
	if res, err := StopServices.Call(ctx, c, UnitsInput{Units: []string{nmbdUnit, apacheUnit}}, agent.CallOptions{}); err != nil || res.Changed {
		t.Fatalf("before the packages = %+v, %v", res, err)
	}
	install(t, c, "samba")
	if st, _ := m.Backend().Units.Status(ctx, nmbdUnit); !st.Active() {
		t.Fatal("the simulated package didn't start nmbd")
	}
	res, err := StopServices.Call(ctx, c, UnitsInput{Units: []string{nmbdUnit}}, agent.CallOptions{})
	if err != nil || !res.Changed {
		t.Fatalf("stopping nmbd = %+v, %v", res, err)
	}
	if st, _ := m.Backend().Units.Status(ctx, nmbdUnit); st.Active() || st.UnitFileState == "enabled" {
		t.Errorf("nmbd is %s and %s", st.ActiveState, st.UnitFileState)
	}
	if res, err := StopServices.Call(ctx, c, UnitsInput{Units: []string{nmbdUnit}}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("again = %+v, %v", res, err)
	}
	if (UnitsInput{Units: []string{"ssh.service"}}).Validate() == nil {
		t.Error("a service the module doesn't run was accepted")
	}
}

func TestConfigureNFS(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	if res, err := ConfigureNFS.Call(ctx, c, agent.Empty{}, agent.CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("before the NFS server = %+v, %v", res, err)
	}
	if got, _ := m.Backend().Files.ReadFile(ctx, nfsConfFile, maxConfig); string(got) != nfsServerConf || !strings.Contains(string(got), "vers3=n") {
		t.Fatalf("nfs.conf = %q", got)
	}
	if res, err := ConfigureNFS.Call(ctx, c, agent.Empty{}, agent.CallOptions{}); err != nil || res.Changed {
		t.Errorf("again = %+v, %v", res, err)
	}
}

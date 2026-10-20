package shares

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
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

// installSamba installs and starts Samba and the NFS server.
func installSamba(t *testing.T, c *agent.Local) {
	t.Helper()
	ctx := context.Background()
	if _, err := agent.InstallPackages.Call(ctx, c, agent.InstallPackagesInput{Packages: []system.PackageRequest{{Name: "samba"}, {Name: "nfs-kernel-server"}}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, unit := range []string{smbdUnit, nfsUnit} {
		if _, err := agent.StartUnit.Call(ctx, c, agent.UnitInput{Name: unit}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestApplySambaIsIdempotent(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	installSamba(t, c)
	in := SambaConfigInput{
		Config:  renderSamba(sambaConfig{Shares: []sambaShare{{Name: "Media", Path: "/mnt/racksail/tank/shares/x/data", Write: []string{unixUser("alice")}}}}),
		UserMap: renderUserMap([]userMapping{{Unix: unixUser("alice"), Name: "alice"}}),
	}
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
	reloads := 0
	for _, call := range m.Calls() {
		if call.Target == smbcontrolPath {
			reloads++
		}
	}
	if reloads != 1 {
		t.Errorf("smbd reloaded %d times, want once", reloads)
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
	good := SambaConfigInput{Config: renderSamba(sambaConfig{}), UserMap: renderUserMap(nil)}
	if _, err := ApplySamba.Call(ctx, c, good, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// Without its package testparm can't run, which it reports as any
	// other refusal would.
	if _, err := agent.RemovePackages.Call(ctx, c, agent.RemovePackagesInput{Names: []string{"samba"}}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	bad := SambaConfigInput{Config: renderSamba(sambaConfig{Global: sambaGlobal{Workgroup: "OFFICE"}}), UserMap: good.UserMap}
	if _, err := ApplySamba.Call(ctx, c, bad, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "testparm") {
		t.Fatalf("err = %v, want testparm's refusal", err)
	}
	got, _ := m.Backend().Files.ReadFile(ctx, sambaConfFile, maxConfig)
	if string(got) != string(good.Config) {
		t.Error("a refused configuration replaced the running one")
	}
}

func TestApplySambaRefusesForeignConfigs(t *testing.T) {
	_, c := newSim(t)
	_, err := ApplySamba.Call(context.Background(), c, SambaConfigInput{Config: []byte("[global]\n")}, agent.CallOptions{})
	if err == nil {
		t.Fatal("a configuration without Racksail's username map was accepted")
	}
}

func TestApplyExports(t *testing.T) {
	ctx := context.Background()
	m, c := newSim(t)
	installSamba(t, c)
	in := ExportsInput{Content: renderExports([]nfsExport{{ID: "share_1", Path: "/mnt/racksail/tank/shares/x/data", Clients: []NFSClient{{Network: "192.168.1.0/24"}}}})}
	first, err := ApplyExports.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || !first.Changed {
		t.Fatalf("apply = %+v, %v", first, err)
	}
	if got, _ := m.Backend().Files.ReadFile(ctx, exportsFile, maxConfig); string(got) != string(in.Content) {
		t.Fatalf("exports = %q", got)
	}
	again, err := ApplyExports.Call(ctx, c, in, agent.CallOptions{})
	if err != nil || again.Changed {
		t.Fatalf("second apply = %+v, %v", again, err)
	}
	if _, err := ApplyExports.Call(ctx, c, ExportsInput{Content: []byte("/etc 0.0.0.0/0(rw)\n")}, agent.CallOptions{}); err == nil {
		t.Fatal("an export outside the data disks was accepted")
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

func TestEnsureSambaUserBeforeSambaIsInstalled(t *testing.T) {
	_, c := newSim(t)
	res, err := EnsureSambaUser.Call(context.Background(), c, SambaUserInput{User: unixUser("bob"), Password: "pw"}, agent.CallOptions{Check: true})
	if err != nil || !res.Changed {
		t.Fatalf("check before Samba is installed = %+v, %v; want a change to come", res, err)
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

func TestExportsInputValidate(t *testing.T) {
	rendered := renderExports([]nfsExport{{ID: "shr_1", Path: "/mnt/racksail/pool/shares/media files",
		Clients: []NFSClient{{Network: "192.168.1.0/24"}, {Network: "10.0.0.5", ReadOnly: true}}}})
	if err := (ExportsInput{Content: rendered}).Validate(); err != nil {
		t.Fatalf("the module's own exports were refused: %v\n%s", err, rendered)
	}
	fsid := exportFSID("shr_1")
	for name, line := range map[string]string{
		"traversal":      "/mnt/racksail/../.. 192.168.1.0/24(rw,sync,no_subtree_check,sec=sys,root_squash,fsid=" + fsid + ")",
		"escaped dots":   `/mnt/racksail/\056\056/etc 192.168.1.0/24(rw,sync,no_subtree_check,sec=sys,root_squash,fsid=` + fsid + ")",
		"outside":        "/etc 192.168.1.0/24(rw,sync,no_subtree_check,sec=sys,root_squash,fsid=" + fsid + ")",
		"insecure":       "/mnt/racksail/pool/a 192.168.1.0/24(rw,insecure,sync,no_subtree_check,sec=sys,root_squash,fsid=" + fsid + ")",
		"any host":       "/mnt/racksail/pool/a *(rw,sync,no_subtree_check,sec=sys,root_squash,fsid=" + fsid + ")",
		"hostname":       "/mnt/racksail/pool/a example.com(rw,sync,no_subtree_check,sec=sys,root_squash,fsid=" + fsid + ")",
		"no fsid":        "/mnt/racksail/pool/a 192.168.1.0/24(rw,sync,no_subtree_check,sec=sys,root_squash)",
		"no clients":     "/mnt/racksail/pool/a",
		"broken escape":  `/mnt/racksail/pool/a\04 192.168.1.0/24(rw,sync,no_subtree_check,sec=sys,root_squash,fsid=` + fsid + ")",
		"host bits":      "/mnt/racksail/pool/a 192.168.1.7/24(rw,sync,no_subtree_check,sec=sys,root_squash,fsid=" + fsid + ")",
		"unclean path":   "/mnt/racksail/pool//a 192.168.1.0/24(rw,sync,no_subtree_check,sec=sys,root_squash,fsid=" + fsid + ")",
		"bare data root": "/mnt/racksail 192.168.1.0/24(rw,sync,no_subtree_check,sec=sys,root_squash,fsid=" + fsid + ")",
	} {
		if err := (ExportsInput{Content: []byte(line + "\n")}).Validate(); err == nil {
			t.Errorf("%s: %q was accepted", name, line)
		}
	}
}

func TestSambaConfigInputRefusesWhatRacksailDoesNotWrite(t *testing.T) {
	base := string(renderSamba(sambaConfig{Shares: []sambaShare{{Name: "media", Path: "/mnt/racksail/tank/shares/media/data", Write: []string{"alice"}}}}))
	if err := (SambaConfigInput{Config: []byte(base), UserMap: renderUserMap([]userMapping{{Unix: unixUser("alice"), Name: "alice"}})}).Validate(); err != nil {
		t.Fatalf("the module's own configuration was refused: %v", err)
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
		"guest as root":    "   guest account = root\n",
		"continued line":   "   comment = Scans\\\n",
		"homes":            "[homes]\n   path = /mnt/racksail/tank/a\n",
		"bad vfs module":   "   vfs objects = fruit audit\n",
		"variable in path": "[vars]\n   path = /mnt/racksail/tank/%U\n",
	} {
		if err := (SambaConfigInput{Config: []byte(base + extra), UserMap: nil}).Validate(); err == nil {
			t.Errorf("%s: the configuration was accepted", name)
		}
	}
	for name, m := range map[string]string{
		"onto root":    "root = alice\n",
		"onto system":  "www-data = alice\n",
		"someone else": unixUser("bob") + " = alice\n",
	} {
		if err := (SambaConfigInput{Config: []byte(base), UserMap: []byte(m)}).Validate(); err == nil {
			t.Errorf("%s: the username map was accepted", name)
		}
	}
}

package files

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// On a server the installer, install.sh or a cloud image set up, the
// racksail executable is in /usr/local/bin, not where its package puts
// it: the shell host runs it from there, and SSH sign-ins join the shell
// with it there. Without it anywhere, no login is set up to join with
// nothing.
func TestShellsRunRacksailWhereItIs(t *testing.T) {
	e := newEnv(t)
	if err := e.Machine.MoveRacksail(system.InstalledRacksail); err != nil {
		t.Fatal(err)
	}
	ada := e.person(t, "ada", auth.RoleOwner, testKey)
	cs := e.apply(t, changeset.Change{Op: changeset.OpCreate, Kind: kindShell, Scope: e.scope, Spec: modulestest.JSON(t, ShellSpec{SSH: true, People: []store.ID{ada}})})
	sh, err := Shell.Get(ctx, e.Store, cs.Changes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if sh.Status.Phase != store.PhaseReady {
		t.Fatalf("status = %+v", sh.Status)
	}
	login := e.slug + "-shell"
	if conf := e.file(t, system.SSHConfigFile(login)); !strings.Contains(conf, "ForceCommand exec /usr/local/bin/racksail shell join "+e.slug) {
		t.Errorf("settings = %s", conf)
	}
	if unit := e.file(t, system.UnitDir+"/"+shellServiceUnit(e.slug)); !strings.Contains(unit, "ExecStart=/usr/local/bin/racksail shell host --account "+e.slug) {
		t.Errorf("the shell host:\n%s", unit)
	}

	if err := e.Machine.Backend().Files.Remove(ctx, system.InstalledRacksail); err != nil {
		t.Fatal(err)
	}
	_, err = EnsureLogin.Call(ctx, e.Agent, LoginInput{Account: e.slug, Login: login, Kind: LoginShell, Keys: []string{testKey}}, agent.CallOptions{})
	if err == nil || !strings.Contains(err.Error(), "racksail executable") {
		t.Errorf("a shell login without the racksail executable: %v", err)
	}
}

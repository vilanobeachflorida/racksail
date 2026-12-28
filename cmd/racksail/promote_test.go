package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/modules/cluster"
)

var (
	panelKey = bytes.Repeat([]byte{1}, 32)
	ownKey   = bytes.Repeat([]byte{2}, 32)
)

// aside is what promoting at 2026-11-16 23:00 adds to the names of what
// it keeps aside.
const aside = ".before-promote-20261116T230000Z"

// standby lays out a simulated standby panel's server: its own panel's
// database, secrets and key file, the replica and the panel's secrets
// shipped there, Litestream, and both keys sealed.
func standby(t *testing.T) (promotion, *sim.Machine) {
	t.Helper()
	machine := sim.New(sim.Options{Hostname: "web2"})
	files := machine.Backend().Files
	panelUser := system.Owner{User: "racksail", Group: "racksail"}
	state := system.StateDir
	for _, d := range []struct {
		dir   string
		owner system.Owner
	}{
		{cluster.ReplicaDir + "/ltx", system.Owner{}}, {cluster.SecretsDir + "/acct_1", system.Owner{}},
		{state + "/secrets/acct_9", panelUser}, {cluster.LitestreamDir(), system.Owner{}},
	} {
		mkdirAllSim(t, files, d.dir, d.owner)
	}
	for f, content := range map[string]string{
		cluster.LitestreamBinary(): "litestream",
		state + "/state.db":        "own", state + "/state.db-wal": "own", state + "/secrets.key": "own key",
		state + "/secrets/key-check": "own", state + "/secrets/acct_9/password": "own secret",
		cluster.SecretsDir + "/key-check": "panel", cluster.SecretsDir + "/acct_1/password": "panel secret",
		cluster.ReplicaDir + "/ltx/0001.ltx": "older", cluster.ReplicaDir + "/ltx/0002.ltx": "restored",
	} {
		owner := system.Owner{}
		if strings.HasPrefix(f, state+"/") {
			owner = panelUser
		}
		if err := files.WriteFile(t.Context(), f, []byte(content), 0o600, owner); err != nil {
			t.Fatal(err)
		}
	}
	p := promotion{State: state, Agent: agent.NewLocal(machine.Backend(), nil), Now: time.Date(2026, 11, 16, 23, 0, 0, 0, time.UTC)}
	for name, key := range map[string][]byte{cluster.KeyCredential: panelKey, system.SecretsCredential: ownKey} {
		if _, err := agent.SealCredential.Call(t.Context(), p.Agent, agent.SealCredentialInput{Name: name, Value: key}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	machine.ResetCalls()
	return p, machine
}

func mkdirAllSim(t *testing.T, files system.Files, dir string, owner system.Owner) {
	t.Helper()
	if _, err := files.Stat(t.Context(), dir); err == nil {
		return
	}
	mkdirAllSim(t, files, path.Dir(dir), system.Owner{})
	if err := files.Mkdir(t.Context(), dir, 0o700, owner); err != nil && !errors.Is(err, system.ErrExists) {
		t.Fatal(err)
	}
}

func readSim(t *testing.T, m *sim.Machine, name string) string {
	t.Helper()
	b, err := m.Backend().Files.ReadFile(t.Context(), name, 1<<20)
	if err != nil {
		t.Errorf("%s: %v", name, err)
	}
	return string(b)
}

func there(t *testing.T, m *sim.Machine, name string) bool {
	t.Helper()
	_, err := m.Backend().Files.Stat(t.Context(), name)
	return err == nil
}

func credential(t *testing.T, c agent.Client, name string) []byte {
	t.Helper()
	v, err := agent.UnsealCredential.Call(t.Context(), c, agent.CredentialInput{Name: name}, agent.CallOptions{})
	if err != nil {
		t.Fatalf("credential %s: %v", name, err)
	}
	return v.Value
}

// ran is what promoting did to the panel, with the sockets that start it, and
// when it ran Litestream, in order.
func ran(m *sim.Machine) []string {
	var out []string
	for _, c := range m.Calls() {
		switch {
		case c.Area == "units" && (c.Op == "start" || c.Op == "stop") && slices.Contains([]string{system.PanelSocketUnit, system.AddonsSocketUnit, system.PanelUnit}, c.Target),
			c.Area == "exec" && c.Op == "run" && path.Base(c.Target) == "litestream":
			out = append(out, c.Op+" "+path.Base(c.Target))
		}
	}
	return out
}

// panelActive reports whether the panel runs, with its sockets.
func panelActive(t *testing.T, m *sim.Machine) bool {
	t.Helper()
	for _, unit := range []string{system.PanelSocketUnit, system.AddonsSocketUnit, system.PanelUnit} {
		if st, err := m.Backend().Units.Status(t.Context(), unit); err != nil {
			t.Fatal(err)
		} else if !st.Active() {
			return false
		}
	}
	return true
}

// ownPanel fails the test unless the server's own panel's database,
// secrets, key file and key are where they were, with nothing left aside.
func ownPanel(t *testing.T, p promotion, m *sim.Machine) {
	t.Helper()
	state := p.State
	if got := readSim(t, m, state+"/state.db"); got != "own" {
		t.Errorf("the database holds %q, want the server's own", got)
	}
	if got := readSim(t, m, state+"/state.db-wal"); got != "own" {
		t.Errorf("the database's log holds %q, want the server's own", got)
	}
	if got := readSim(t, m, state+"/secrets/acct_9/password"); got != "own secret" {
		t.Errorf("the secrets hold %q, want the server's own", got)
	}
	if there(t, m, state+"/secrets/acct_1") {
		t.Error("the panel's secrets were left beside the server's own")
	}
	if got := readSim(t, m, state+"/secrets.key"); got != "own key" {
		t.Errorf("the key file holds %q, want the server's own", got)
	}
	if got := credential(t, p.Agent, system.SecretsCredential); !bytes.Equal(got, ownKey) {
		t.Errorf("the panel's credential holds %x, want the server's own key", got)
	}
	if there(t, m, state+"/"+cluster.PromotedFile) {
		t.Error("the server's own panel would take itself for a promoted one")
	}
	for _, f := range []string{"state.db" + aside, "secrets" + aside, "secrets.key" + aside} {
		if there(t, m, state+"/"+f) {
			t.Errorf("%s is still kept aside", f)
		}
	}
}

// TestPromote has the agent restore the database from the replica and put
// the panel's secrets and key in place between stopping and starting the
// panel, keeping the server's own aside.
func TestPromote(t *testing.T) {
	p, m := standby(t)
	var out bytes.Buffer
	if err := promote(t.Context(), &out, p); err != nil {
		t.Fatal(err)
	}
	if got, want := ran(m), []string{
		"stop racksail-panel.socket", "stop racksail-addons.socket", "stop racksail-panel.service", "run litestream",
		"start racksail-panel.socket", "start racksail-addons.socket", "start racksail-panel.service",
	}; !slices.Equal(got, want) {
		t.Errorf("ran %q, want %q", got, want)
	}
	if !panelActive(t, m) {
		t.Error("the panel doesn't run")
	}
	state := p.State
	if got := readSim(t, m, state+"/state.db"); got != "restored" {
		t.Errorf("the database holds %q, want the newest of the replica", got)
	}
	files := m.Backend().Files
	if info, err := files.Stat(t.Context(), state+"/state.db"); err != nil || info.Owner != "racksail" {
		t.Errorf("the restored database: %+v, %v; want it the panel's user's", info, err)
	}
	if got := readSim(t, m, state+"/secrets/acct_1/password"); got != "panel secret" {
		t.Errorf("the secrets hold %q, want the panel's", got)
	}
	if info, err := files.Stat(t.Context(), state+"/secrets/acct_1/password"); err != nil || info.Mode.Perm() != 0o600 || info.Owner != "racksail" {
		t.Errorf("a secret's file: %+v, %v; want it readable by the panel's user alone", info, err)
	}
	if info, err := files.Stat(t.Context(), state+"/secrets/acct_1"); err != nil || info.Mode.Perm() != fs.FileMode(0o700) || info.Owner != "racksail" {
		t.Errorf("a secret's directory: %+v, %v; want it the panel's user's alone", info, err)
	}
	if there(t, m, state+"/secrets/acct_9") {
		t.Error("the server's own secrets were left beside the panel's")
	}
	if got := credential(t, p.Agent, system.SecretsCredential); !bytes.Equal(got, panelKey) {
		t.Errorf("the panel's credential holds %x, want the lost panel's key", got)
	}
	if got := readSim(t, m, state+"/"+cluster.PromotedFile); got != "2026-11-16T23:00:00Z\n" {
		t.Errorf("the note for the restored panel holds %q", got)
	}
	if info, err := files.Stat(t.Context(), state+"/"+cluster.PromotedFile); err != nil || info.Owner != "racksail" {
		t.Errorf("the note for the restored panel: %+v, %v; want the panel to be able to remove it", info, err)
	}

	for f, want := range map[string]string{
		"state.db" + aside: "own", "state.db" + aside + "-wal": "own", "secrets.key" + aside: "own key",
		"secrets" + aside + "/acct_9/password": "own secret",
	} {
		if got := readSim(t, m, state+"/"+f); got != want {
			t.Errorf("%s holds %q, want the server's own %q", f, got, want)
		}
	}
	if got := credential(t, p.Agent, "racksail-secrets-key-before-promote-20261116t230000z"); !bytes.Equal(got, ownKey) {
		t.Errorf("the credential kept aside holds %x, want the server's own key", got)
	}
	// What the person reads names each step.
	for _, step := range []string{"Stopping this server's panel", "Restoring the panel's database", "Starting the panel"} {
		if !strings.Contains(out.String(), step) {
			t.Errorf("the output doesn't say %q:\n%s", step, out.String())
		}
	}
}

// A failed restore gives the server its own panel back, and leaves it
// stopped.
func TestPromoteFailedRestore(t *testing.T) {
	p, m := standby(t)
	m.SetProgram(cluster.LitestreamBinary(), func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		return system.Output{Stderr: []byte("no snapshots available\n"), ExitCode: 1}, nil
	})
	var out bytes.Buffer
	if err := promote(t.Context(), &out, p); err == nil || !strings.Contains(err.Error(), "no snapshots") || !strings.Contains(err.Error(), "systemctl start "+system.PanelUnit) {
		t.Fatalf("a failed restore: %v", err)
	}
	ownPanel(t, p, m)
	if got, want := ran(m), []string{"stop racksail-panel.socket", "stop racksail-addons.socket", "stop racksail-panel.service", "run litestream"}; !slices.Equal(got, want) {
		t.Errorf("after a failed restore ran %q, want %q: the panel stays stopped", got, want)
	}
	if panelActive(t, m) {
		t.Error("the panel started after a failed restore")
	}
}

// A panel that can't be stopped goes on as it was.
func TestPromoteWhenThePanelDoesntStop(t *testing.T) {
	p, m := standby(t)
	for range 10 {
		m.FailNext("units.stop", system.PanelUnit, errors.New("the job timed out"))
	}
	var out bytes.Buffer
	if err := promote(t.Context(), &out, p); err == nil || !strings.Contains(err.Error(), "the job timed out") {
		t.Fatalf("a panel that can't be stopped: %v", err)
	}
	ownPanel(t, p, m)
	if slices.Contains(ran(m), "run litestream") || !panelActive(t, m) {
		t.Errorf("ran %q, and the panel runs with its sockets: %v", ran(m), panelActive(t, m))
	}
}

// failingSeal is an agent that can't seal the lost panel's key.
type failingSeal struct{ agent.Client }

func (f failingSeal) Call(ctx context.Context, op string, input json.RawMessage, opts agent.CallOptions) (json.RawMessage, error) {
	var in agent.SealCredentialInput
	if op == agent.SealCredential.Name() && json.Unmarshal(input, &in) == nil && in.Name == system.SecretsCredential && bytes.Equal(in.Value, panelKey) {
		return nil, errors.New("the TPM is busy")
	}
	return f.Client.Call(ctx, op, input, opts)
}

// A key that can't be sealed puts everything back once the database was
// already restored and the secrets copied.
func TestPromoteFailedSeal(t *testing.T) {
	p, m := standby(t)
	p.Agent = failingSeal{p.Agent}
	var out bytes.Buffer
	if err := promote(t.Context(), &out, p); err == nil || !strings.Contains(err.Error(), "TPM is busy") {
		t.Fatalf("a key that can't be sealed: %v", err)
	}
	ownPanel(t, p, m)
	if slices.Contains(ran(m), "start racksail-panel.service") || panelActive(t, m) {
		t.Errorf("ran %q: the panel started with half of what it needs", ran(m))
	}
}

// Nothing changes, the panel isn't even stopped, on a server that isn't
// the standby, doesn't have the panel's key or lacks Litestream.
func TestPromoteRefuses(t *testing.T) {
	ctx := t.Context()
	var out bytes.Buffer
	p, m := standby(t)
	files := m.Backend().Files
	if _, err := agent.RemoveCredential.Call(ctx, p.Agent, agent.CredentialInput{Name: cluster.KeyCredential}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := promote(ctx, &out, p); err == nil || !strings.Contains(err.Error(), cluster.KeyCredential) {
		t.Errorf("without the panel's key: %v", err)
	}
	if err := files.RemoveAll(ctx, cluster.LitestreamDir()); err != nil {
		t.Fatal(err)
	}
	if err := promote(ctx, &out, p); err == nil || !strings.Contains(err.Error(), "no Litestream") {
		t.Errorf("without Litestream: %v", err)
	}
	if err := files.RemoveAll(ctx, cluster.SecretsDir); err != nil {
		t.Fatal(err)
	}
	if err := promote(ctx, &out, p); err == nil || !strings.Contains(err.Error(), "never reached") {
		t.Errorf("without the panel's secrets: %v", err)
	}
	if err := files.RemoveAll(ctx, cluster.ReplicaDir); err != nil {
		t.Fatal(err)
	}
	if err := promote(ctx, &out, p); err == nil || !strings.Contains(err.Error(), "no replica") {
		t.Errorf("without a replica: %v", err)
	}
	if got := ran(m); len(got) != 0 {
		t.Errorf("ran %q", got)
	}
	if !panelActive(t, m) {
		t.Error("the panel was stopped")
	}
	ownPanel(t, p, m)
}

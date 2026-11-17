package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

// standby lays out a standby panel's server: its own panel's database,
// secrets and key file, the replica and the panel's secrets shipped
// there, and both keys sealed.
func standby(t *testing.T) (promotion, *[]string) {
	t.Helper()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	p := promotion{
		Database: filepath.Join(state, "state.db"), Replica: filepath.Join(dir, "replica"), Litestream: filepath.Join(dir, "litestream"),
		Secrets: filepath.Join(state, "secrets"), KeyFile: filepath.Join(state, "secrets.key"), Shipped: filepath.Join(dir, "shipped"),
		Promoted: filepath.Join(state, cluster.PromotedFile), Now: time.Date(2026, 11, 16, 23, 0, 0, 0, time.UTC),
	}
	for _, d := range []string{p.Replica, filepath.Join(p.Shipped, "acct_1"), filepath.Join(p.Secrets, "acct_9")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for f, content := range map[string]string{
		p.Litestream: "", p.Database: "own", p.Database + "-wal": "own", p.KeyFile: "own key",
		filepath.Join(p.Secrets, "key-check"): "own", filepath.Join(p.Secrets, "acct_9", "password"): "own secret",
		filepath.Join(p.Shipped, "key-check"): "panel", filepath.Join(p.Shipped, "acct_1", "password"): "panel secret",
	} {
		if err := os.WriteFile(f, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p.Agent = agent.NewLocal(sim.New(sim.Options{Hostname: "web2"}).Backend(), nil)
	for name, key := range map[string][]byte{cluster.KeyCredential: panelKey, system.SecretsCredential: ownKey} {
		if _, err := agent.SealCredential.Call(t.Context(), p.Agent, agent.SealCredentialInput{Name: name, Value: key}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	ran := &[]string{}
	p.Run = func(ctx context.Context, name string, args ...string) error {
		*ran = append(*ran, filepath.Base(name)+" "+strings.Join(args, " "))
		if filepath.Base(name) == "litestream" {
			return os.WriteFile(p.Database, []byte("restored"), 0o600)
		}
		return nil
	}
	return p, ran
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Errorf("%s: %v", name, err)
	}
	return string(b)
}

func credential(t *testing.T, c agent.Client, name string) []byte {
	t.Helper()
	v, err := agent.UnsealCredential.Call(t.Context(), c, agent.CredentialInput{Name: name}, agent.CallOptions{})
	if err != nil {
		t.Fatalf("credential %s: %v", name, err)
	}
	return v.Value
}

// ownPanel fails the test unless the server's own panel's database,
// secrets, key file and key are where they were.
func ownPanel(t *testing.T, p promotion) {
	t.Helper()
	if got := readFile(t, p.Database); got != "own" {
		t.Errorf("the database holds %q, want the server's own", got)
	}
	if got := readFile(t, filepath.Join(p.Secrets, "acct_9", "password")); got != "own secret" {
		t.Errorf("the secrets hold %q, want the server's own", got)
	}
	if _, err := os.Stat(filepath.Join(p.Secrets, "acct_1")); err == nil {
		t.Error("the panel's secrets were left beside the server's own")
	}
	if got := readFile(t, p.KeyFile); got != "own key" {
		t.Errorf("the key file holds %q, want the server's own", got)
	}
	if got := credential(t, p.Agent, system.SecretsCredential); !bytes.Equal(got, ownKey) {
		t.Errorf("the panel's credential holds %x, want the server's own key", got)
	}
	if _, err := os.Stat(p.Promoted); err == nil {
		t.Error("the server's own panel would take itself for a promoted one")
	}
}

// TestPromote restores the database from the replica and puts the panel's
// secrets and key in place between stopping and starting the panel,
// keeping the server's own aside.
func TestPromote(t *testing.T) {
	p, ran := standby(t)
	var out bytes.Buffer
	if err := promote(t.Context(), &out, p); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"systemctl stop racksail-panel.service",
		"litestream restore -o " + p.Database + " file://" + p.Replica,
		"systemctl start racksail-panel.service",
	}
	if !slices.Equal(*ran, want) {
		t.Errorf("ran %q, want %q", *ran, want)
	}
	if got := readFile(t, p.Database); got != "restored" {
		t.Errorf("the database holds %q, want the restored one", got)
	}
	if got := readFile(t, filepath.Join(p.Secrets, "acct_1", "password")); got != "panel secret" {
		t.Errorf("the secrets hold %q, want the panel's", got)
	}
	if info, err := os.Stat(filepath.Join(p.Secrets, "acct_1", "password")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("a secret's file: %v, %v; want it readable by the panel's user alone", info, err)
	}
	if _, err := os.Stat(filepath.Join(p.Secrets, "acct_9")); err == nil {
		t.Error("the server's own secrets were left beside the panel's")
	}
	if got := credential(t, p.Agent, system.SecretsCredential); !bytes.Equal(got, panelKey) {
		t.Errorf("the panel's credential holds %x, want the lost panel's key", got)
	}
	if got := readFile(t, p.Promoted); got != "2026-11-16T23:00:00Z\n" {
		t.Errorf("the note for the restored panel holds %q", got)
	}

	stamp := ".before-promote-20261116T230000Z"
	for f, want := range map[string]string{
		p.Database + stamp: "own", p.Database + stamp + "-wal": "own", p.KeyFile + stamp: "own key",
		filepath.Join(p.Secrets+stamp, "acct_9", "password"): "own secret",
	} {
		if got := readFile(t, f); got != want {
			t.Errorf("%s holds %q, want the server's own %q", f, got, want)
		}
	}
	if got := credential(t, p.Agent, "racksail-secrets-key-before-promote-20261116t230000z"); !bytes.Equal(got, ownKey) {
		t.Errorf("the credential kept aside holds %x, want the server's own key", got)
	}
}

// A failed restore gives the server its own panel back, and leaves it
// stopped.
func TestPromoteFailedRestore(t *testing.T) {
	p, ran := standby(t)
	p.Run = func(ctx context.Context, name string, args ...string) error {
		*ran = append(*ran, filepath.Base(name))
		if filepath.Base(name) == "litestream" {
			return errors.New("no snapshots")
		}
		return nil
	}
	var out bytes.Buffer
	if err := promote(t.Context(), &out, p); err == nil || !strings.Contains(err.Error(), "no snapshots") {
		t.Fatalf("a failed restore: %v", err)
	}
	ownPanel(t, p)
	if want := []string{"systemctl", "litestream"}; !slices.Equal(*ran, want) {
		t.Errorf("after a failed restore ran %q, want %q: the panel stays stopped", *ran, want)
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
	p, ran := standby(t)
	p.Agent = failingSeal{p.Agent}
	var out bytes.Buffer
	if err := promote(t.Context(), &out, p); err == nil || !strings.Contains(err.Error(), "TPM is busy") {
		t.Fatalf("a key that can't be sealed: %v", err)
	}
	ownPanel(t, p)
	if _, err := os.Stat(p.Database + "-wal"); err != nil {
		t.Errorf("the server's own database lost what was beside it: %v", err)
	}
	if slices.Contains(*ran, "systemctl start racksail-panel.service") {
		t.Errorf("ran %q: the panel started with half of what it needs", *ran)
	}
}

// Nothing changes, the panel isn't even stopped, on a server that isn't
// the standby or doesn't have the panel's key.
func TestPromoteRefuses(t *testing.T) {
	var out bytes.Buffer
	p, ran := standby(t)
	if _, err := agent.RemoveCredential.Call(t.Context(), p.Agent, agent.CredentialInput{Name: cluster.KeyCredential}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := promote(t.Context(), &out, p); err == nil || !strings.Contains(err.Error(), cluster.KeyCredential) {
		t.Errorf("without the panel's key: %v", err)
	}
	p.Shipped = filepath.Join(filepath.Dir(p.Shipped), "missing")
	if err := promote(t.Context(), &out, p); err == nil || !strings.Contains(err.Error(), "never reached") {
		t.Errorf("without the panel's secrets: %v", err)
	}
	p.Replica = filepath.Join(filepath.Dir(p.Replica), "missing")
	if err := promote(t.Context(), &out, p); err == nil || !strings.Contains(err.Error(), "no replica") {
		t.Errorf("without a replica: %v", err)
	}
	if len(*ran) != 0 {
		t.Errorf("ran %q", *ran)
	}
	ownPanel(t, p)
}

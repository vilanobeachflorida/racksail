package cluster

import (
	"bytes"
	"path"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The standby panel ships the replica and the panel's secrets to web2
// every time, and the panel's key once, sealed there under a name of its
// own beside web2's own panel's key; removing the standby panel takes all
// of it off web2.
func TestShipPanel(t *testing.T) {
	ctx := t.Context()
	e, m, web2, machine := clusterOfTwo(t)
	panel, standby := e.Machine.Backend().Files, machine.Backend().Files
	web2Agent := agent.NewLocal(machine.Backend(), nil)
	seal := func(c agent.Client, name string, key []byte) {
		t.Helper()
		if _, err := agent.SealCredential.Call(ctx, c, agent.SealCredentialInput{Name: name, Value: key}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	unseal := func(c agent.Client, name string) []byte {
		t.Helper()
		v, err := agent.UnsealCredential.Call(ctx, c, agent.CredentialInput{Name: name}, agent.CallOptions{})
		if err != nil {
			t.Fatalf("credential %s: %v", name, err)
		}
		return v.Value
	}

	key, ownKey, staleKey := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{3}, 32)
	seal(e.Services.Agent, system.SecretsCredential, key)
	seal(web2Agent, system.SecretsCredential, ownKey)
	// web2 stood by for another panel before.
	seal(web2Agent, KeyCredential, staleKey)
	secrets := system.StateDir + "/secrets"
	mkdirs(t, panel, ReplicaDir+"/ltx", system.Owner{})
	mkdirs(t, panel, secrets+"/acct_1", system.Owner{})
	write(t, panel, ReplicaDir+"/ltx/0001.ltx", "replica", 0o600, system.Owner{})
	write(t, panel, secrets+"/key-check", "check", 0o600, system.Owner{})
	write(t, panel, secrets+"/acct_1/password", "v1", 0o600, system.Owner{})
	mkdirs(t, standby, secrets, system.Owner{})
	write(t, standby, secrets+"/key-check", "web2's own", 0o600, system.Owner{})
	// Litestream is already on web2, so shipping doesn't download it.
	mkdirs(t, standby, LitestreamDir(), system.Owner{})
	write(t, standby, LitestreamBinary(), "litestream", 0o755, system.Owner{})

	id := store.NewID(PanelStandby.Info().Prefix)
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{
			Meta: store.Meta{ID: id, Kind: PanelStandby.Name(), Scope: store.ServerScope()}, Spec: modulestest.JSON(t, PanelStandbySpec{Server: web2}),
		})
	}); err != nil {
		t.Fatal(err)
	}

	m.shipPanel(ctx)
	ps, err := PanelStandby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if ps.Status.Error != "" || ps.Status.Shipped == nil || ps.Status.Bytes == 0 || !ps.Status.KeyCopied || ps.Status.KeyServer != web2 {
		t.Fatalf("after shipping: %+v", ps.Status)
	}
	if got := read(t, standby, ReplicaDir+"/ltx/0001.ltx"); got != "replica" {
		t.Errorf("the replica on web2 holds %q", got)
	}
	if got := read(t, standby, SecretsDir+"/acct_1/password"); got != "v1" {
		t.Errorf("the secrets on web2 hold %q", got)
	}
	if got := read(t, standby, secrets+"/key-check"); got != "web2's own" {
		t.Errorf("web2's own panel's secrets were overwritten: %q", got)
	}
	if got := unseal(web2Agent, KeyCredential); !bytes.Equal(got, key) {
		t.Errorf("web2 keeps %x for the panel's key, want the panel's", got)
	}
	if got := unseal(web2Agent, system.SecretsCredential); !bytes.Equal(got, ownKey) {
		t.Errorf("web2's own panel's key became %x", got)
	}

	// A secret that changes reaches web2 with the next shipment.
	write(t, panel, secrets+"/acct_1/password", "v2", 0o600, system.Owner{})
	m.shipPanel(ctx)
	if got := read(t, standby, SecretsDir+"/acct_1/password"); got != "v2" {
		t.Errorf("after the secret changed web2 holds %q", got)
	}

	ps, err = PanelStandby.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	e.MustApply(t, changeset.Request{Title: "Remove the standby panel", Changes: []changeset.Change{{
		Op: changeset.OpDelete, Kind: PanelStandby.Name(), ID: id, Revision: ps.Revision,
	}}})
	if _, err := standby.Stat(ctx, path.Dir(ReplicaDir)); err == nil {
		t.Error("the replica and the secrets stayed on web2")
	}
	if _, err := agent.UnsealCredential.Call(ctx, web2Agent, agent.CredentialInput{Name: KeyCredential}, agent.CallOptions{}); !agent.ErrNotFound.Is(err) {
		t.Errorf("the panel's key on web2 after removing the standby panel: %v", err)
	}
	if got := unseal(web2Agent, system.SecretsCredential); !bytes.Equal(got, ownKey) {
		t.Errorf("web2's own panel's key became %x", got)
	}
}

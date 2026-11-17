package cluster

import (
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A join token works only before it expires, and only one the cluster
// made does.
func TestRedeemRefusesExpiredTokens(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	token, kept, _, err := newToken(time.Hour, time.Now().Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	id := store.NewID(Server.Info().Prefix)
	applyGranted(t, e, changeset.Request{Title: "Add web9", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Server.Name(), ID: id, Scope: store.ServerScope(),
		Spec: modulestest.JSON(t, ServerSpec{Name: "web9"}), Secrets: map[string]string{"joinToken": kept},
	}}})
	if _, err := m.redeem(ctx, token, "web9.example.net"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("redeeming an expired token = %v", err)
	}
	if _, err := m.redeem(ctx, strings.Repeat("0", 64), "web9.example.net"); err == nil {
		t.Error("a token the cluster didn't make was redeemed")
	}
	s, err := Server.Get(ctx, e.Store, id)
	if err != nil || s.Status.JoinedAt != nil {
		t.Errorf("web9 = %+v, %v; want it still waiting to join", s.Status, err)
	}
}

// The health report says nothing while the cluster has no servers, and
// names each joined server whose agent isn't connected.
func TestHealthChecks(t *testing.T) {
	ctx := t.Context()
	e, m := apiEnv(t)
	checks := map[string]func() error{}
	for _, c := range m.HealthChecks() {
		check := c.Check
		checks[c.Name] = func() error { return check(ctx, e.Services) }
	}
	for name, check := range checks {
		if err := check(); err != nil {
			t.Errorf("%s with no servers = %v", name, err)
		}
	}
	storeServer(t, e, ServerSpec{Name: "web2", Address: "10.0.0.12"}, true)
	storeServer(t, e, ServerSpec{Name: "web3", Address: "10.0.0.13"}, false)
	err := checks["servers"]()
	if !ErrServerOffline.Is(err) || !strings.Contains(err.Error(), "web2") || strings.Contains(err.Error(), "web3") {
		t.Errorf("servers with web2 disconnected = %v", err)
	}
}

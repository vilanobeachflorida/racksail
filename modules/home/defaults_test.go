package home

import (
	"context"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// New settings that leave out what was chosen once keep it: a peer its
// address, which its device is set up with, and an app its client ID,
// even when its name changes.
func TestUpdatesKeepWhatWasChosen(t *testing.T) {
	te := newEnv(t)
	ctx := context.Background()
	vpn := store.NewID(VPN.Info().Prefix)
	te.apply(t, "Set up the VPN", create(t, VPN.Name(), vpn, VPNSpec{Interface: "wg0", Endpoint: "home.example.com"}, nil))
	peer := func(name string) (store.ID, VPNPeerSpec) {
		key, _ := NewWireGuardPrivateKey()
		pub, _ := key.PublicKey()
		id := store.NewID(VPNPeer.Info().Prefix)
		spec := VPNPeerSpec{VPN: vpn, Name: name, PublicKey: pub.String()}
		te.apply(t, "Add "+name, create(t, VPNPeer.Name(), id, spec, nil))
		return id, spec
	}
	phone, _ := peer("Phone")
	laptop, spec := peer("Laptop")
	was, err := VPNPeer.Get(ctx, te.Store, laptop)
	if err != nil {
		t.Fatal(err)
	}
	te.apply(t, "Remove the phone", remove(VPNPeer.Name(), phone))
	spec.Name = "Work laptop"
	te.apply(t, "Rename the laptop", changeset.Change{Op: changeset.OpUpdate, Kind: VPNPeer.Name(), ID: laptop, Spec: mustJSON(spec)})
	if got, err := VPNPeer.Get(ctx, te.Store, laptop); err != nil || got.Spec.Address != was.Spec.Address {
		t.Errorf("the laptop's address went from %s to %+v (%v)", was.Spec.Address, got, err)
	}

	wiki := store.NewID(OIDCClient.Info().Prefix)
	te.apply(t, "Let the wiki sign in", create(t, OIDCClient.Name(), wiki, OIDCClientSpec{Name: "Wiki", RedirectURIs: []string{"https://wiki.example.com/callback"}},
		map[string]string{"secret": "wiki-client-secret-0123456789abcdef"}))
	made, err := OIDCClient.Get(ctx, te.Store, wiki)
	if err != nil || made.Spec.ClientID != "wiki" {
		t.Fatalf("the wiki as made = %+v (%v)", made, err)
	}
	app := made.Spec
	app.Name, app.ClientID = "Team wiki", ""
	te.apply(t, "Rename the wiki", changeset.Change{Op: changeset.OpUpdate, Kind: OIDCClient.Name(), ID: wiki, Spec: mustJSON(app)})
	if got, err := OIDCClient.Get(ctx, te.Store, wiki); err != nil || got.Spec.ClientID != "wiki" {
		t.Errorf("the renamed wiki's client ID = %+v (%v)", got, err)
	}
}

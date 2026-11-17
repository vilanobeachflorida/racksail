// Command addon is the OpenID Connect sign-in add-on. It signs people in
// on an OpenID Connect provider's own page, such as Keycloak, Authentik,
// Microsoft Entra ID, Google or Okta, with the authorization code flow and
// PKCE, and tells the panel who they are there.
//
// The panel starts it from its racksail-addon@ socket and calls the
// auth-provider capability's describe, begin and complete methods with the
// provider's settings. Run by hand, it listens on the socket --socket
// names, and "manifest" prints its addon.yaml.
package main

import (
	"context"
	"encoding/json"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// version is the add-on's version, as in its addon.yaml in the catalog;
// releases set it from there.
var version = "1.0.0"

func main() { oidcSignIn(newProvider()).Main() }

// oidcSignIn returns the add-on, signing people in with p.
func oidcSignIn(p *provider) *addon.Addon {
	a := addon.New(addon.Manifest{
		ID:      "oidc-sign-in",
		Name:    "OpenID Connect sign-in",
		Version: version,
		License: "AGPL-3.0-or-later",
		Source:  "https://github.com/vilanobeachflorida/racksail/tree/main/addons/oidc-sign-in",
		Author:  "Racksail maintainers",
		Description: "Signs people in on an OpenID Connect provider's own page, such as Keycloak, Authentik, " +
			"Microsoft Entra ID, Google or Okta, with the authorization code flow and PKCE.",
		Permissions: addon.Permissions{
			// Which provider it connects to is the admin's choice when they
			// connect it, so it may reach any address.
			Network:   []string{"0.0.0.0/0", "::/0"},
			Resources: &addon.Resources{CPU: "10%", MemoryMB: 64},
		},
	})
	a.ProvideSignIn(func(ctx context.Context, settings json.RawMessage) (any, error) {
		s, err := load(settings)
		if err != nil {
			return nil, err
		}
		return &signIn{p: p, s: s}, nil
	})
	return a
}

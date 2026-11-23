// Command addon is the LDAP sign-in add-on. It checks the usernames and
// passwords people type on the panel's sign-in screen with an LDAP
// directory, such as OpenLDAP, 389 Directory Server or Active Directory,
// and tells the panel who they are there.
//
// The panel starts it from its racksail-addon@ socket and calls the
// auth-provider capability's describe and check-password methods with the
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

func main() { ldapSignIn().Main() }

// ldapSignIn returns the add-on.
func ldapSignIn() *addon.Addon {
	a := addon.New(addon.Manifest{
		ID:      "ldap-sign-in",
		Name:    "LDAP sign-in",
		Version: version,
		License: "AGPL-3.0-or-later",
		Source:  "https://github.com/vilanobeachflorida/racksail/tree/main/addons/ldap-sign-in",
		Author:  "Racksail maintainers",
		Description: "Signs people in with the username and password they have in an LDAP directory, such as OpenLDAP, " +
			"389 Directory Server or Active Directory, over ldaps:// or StartTLS.",
		Permissions: addon.Permissions{
			// Which directory it connects to is the admin's choice when
			// they connect the provider, so it may reach any address.
			Network:   []string{"0.0.0.0/0", "::/0"},
			Resources: &addon.Resources{CPU: "10%", MemoryMB: 64},
		},
	})
	a.ProvideSignIn(func(ctx context.Context, settings json.RawMessage) (any, error) {
		s, err := load(settings)
		if err != nil {
			return nil, err
		}
		return s, nil
	})
	return a
}

// Command addon is the deploy guard, a small example of a validate hook
// built with the Go SDK. It refuses deploys of a site labelled
// deploy-freeze: with true, or no value, until the label is taken off, and
// with a date such as 2026-12-24 until the end of that day in UTC.
//
// The panel starts it from its racksail-addon@ socket and calls its hook
// at web.site.deploy.validate with the site's labels, which is all it may
// read. Run by hand, it listens on the socket --socket names, and
// "manifest" prints its addon.yaml.
package main

import (
	"context"
	"time"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

// version is the add-on's version, as in its addon.yaml in the catalog;
// releases set it from there.
var version = "1.0.0"

// FreezeLabel is the label that freezes a site's deploys.
const FreezeLabel = "deploy-freeze"

func main() { guard(time.Now).Main() }

// guard returns the add-on, telling the time with now.
func guard(now func() time.Time) *addon.Addon {
	a := addon.New(addon.Manifest{
		ID:      "deploy-guard",
		Name:    "Deploy guard",
		Version: version,
		License: "AGPL-3.0-or-later",
		Source:  "https://github.com/vilanobeachflorida/racksail/tree/main/addons/deploy-guard",
		Author:  "Racksail maintainers",
		Description: "Refuses deploys of sites labelled deploy-freeze, until the label is taken off or until the date it names. " +
			"A small example of a validate hook.",
		Permissions: addon.Permissions{
			Read:      []addon.DataScope{{Kind: "web.site", Labels: true}},
			Resources: &addon.Resources{CPU: "5%", MemoryMB: 32},
		},
	})
	a.Validate(addon.Hook{Point: "web.site.deploy.validate"}, func(_ context.Context, c *addon.ValidateCall) error {
		if c.Change == nil {
			return nil
		}
		value, ok := c.Change.Labels[FreezeLabel]
		if !ok {
			return nil
		}
		return frozen(value, now())
	})
	return a
}

// frozen says why a deploy can't run while a site's freeze label has
// value, or nothing when it can.
func frozen(value string, now time.Time) error {
	switch value {
	case "", "true":
		return addon.Deny("Deploys of this site are frozen: it is labelled %s. Take the label off to deploy.", FreezeLabel)
	case "false":
		return nil
	}
	day, err := time.Parse(time.DateOnly, value)
	if err != nil {
		return addon.Deny("Deploys of this site are frozen: it is labelled %s=%s, which is neither true nor a date such as 2026-12-24.", FreezeLabel, value)
	}
	if now.UTC().Before(day.AddDate(0, 0, 1)) {
		return addon.Deny("Deploys of this site are frozen until the end of %s (UTC), as its %s label says.", day.Format("2 January 2006"), FreezeLabel)
	}
	return nil
}

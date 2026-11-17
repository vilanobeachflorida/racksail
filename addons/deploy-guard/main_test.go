package main

import (
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/addons/internal/catalogtest"
	addon "github.com/vilanobeachflorida/racksail/sdk/go"
	"github.com/vilanobeachflorida/racksail/sdk/go/addontest"
)

func TestFrozenSites(t *testing.T) {
	now := time.Date(2026, 12, 24, 23, 30, 0, 0, time.UTC)
	p := addontest.New(t, guard(func() time.Time { return now }))
	for _, tc := range []struct {
		labels map[string]string
		denied string
	}{
		{labels: nil},
		{labels: map[string]string{"team": "web"}},
		{labels: map[string]string{FreezeLabel: "true"}, denied: "Take the label off"},
		{labels: map[string]string{FreezeLabel: ""}, denied: "Take the label off"},
		{labels: map[string]string{FreezeLabel: "false"}},
		{labels: map[string]string{FreezeLabel: "2026-12-24"}, denied: "until the end of 24 December 2026"},
		{labels: map[string]string{FreezeLabel: "2027-01-02"}, denied: "until the end of 2 January 2027"},
		{labels: map[string]string{FreezeLabel: "2026-12-23"}},
		{labels: map[string]string{FreezeLabel: "christmas"}, denied: "neither true nor a date"},
	} {
		change := addon.ResourceChange{Op: addon.OpAction, Action: "deploy", Kind: "web.site", ID: "site_01", Labels: tc.labels}
		d, err := p.Validate("web.site.deploy.validate", change)
		switch {
		case err != nil:
			t.Errorf("%v: %v", tc.labels, err)
		case d.Denied != (tc.denied != ""):
			t.Errorf("%v: denied %v, %q", tc.labels, d.Denied, d.Reason)
		case !strings.Contains(d.Reason, tc.denied):
			t.Errorf("%v: refused with %q, which doesn't say %q", tc.labels, d.Reason, tc.denied)
		}
	}
}

func TestCatalogManifest(t *testing.T) {
	catalogtest.Manifest(t, guard(time.Now))
}

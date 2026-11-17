package addon

import (
	"context"
	"testing"
	"time"
)

func TestManifestYAML(t *testing.T) {
	a := New(Manifest{
		ID: "deploy-guard", Name: "Deploy guard", Version: "1.0.0", License: "AGPL-3.0-or-later",
		Source: "https://example.com/deploy-guard", Author: "Example: Hosting",
		Description: "Refuses deploys: of sites # under maintenance.",
		Permissions: Permissions{
			Read:      []DataScope{{Kind: "web.site", Fields: []string{"domains"}, Labels: true}},
			Network:   []string{"hooks.example.com", "::/0"},
			Resources: &Resources{CPU: "10%", MemoryMB: 32},
		},
		UI: []UIExtension{{Type: "nav", Label: "yes", Icon: "shield"}},
	})
	a.Validate(Hook{Point: "web.site.*.validate", Security: true, Deadline: 1500 * time.Millisecond}, func(context.Context, *ValidateCall) error { return nil })
	a.Kind(KindDecl{
		Name: "guard.window", Prefix: "gwin", Scope: "server", Title: "Window", Plural: "windows", Description: "When deploys may run.",
		Schema: map[string]any{"type": "object", "properties": map[string]any{"days": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}, "required": []string{"days"}},
	}, nil)
	got, err := a.ManifestYAML()
	if err != nil {
		t.Fatal(err)
	}
	want := `format: 1
id: deploy-guard
name: Deploy guard
version: 1.0.0
license: AGPL-3.0-or-later
source: https://example.com/deploy-guard
author: "Example: Hosting"
description: "Refuses deploys: of sites # under maintenance."
apiVersions: [v1]
hooks:
  - point: web.site.*.validate
    kind: validate
    deadline: 1500ms
    security: true
permissions:
  hooks: [validate, system]
  read:
    - kind: web.site
      fields: [domains]
      labels: true
  network: [hooks.example.com, "::/0"]
  resources:
    cpu: 10%
    memoryMB: 32
ui:
  - type: nav
    label: "yes"
    icon: shield
kinds:
  - name: guard.window
    prefix: gwin
    scope: server
    title: Window
    plural: windows
    description: When deploys may run.
    schema:
      properties:
        days:
          items:
            type: string
          type: array
      required: [days]
      type: object
`
	if string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestPlainStrings(t *testing.T) {
	for s, plain := range map[string]bool{
		"Cloudflare DNS": true, "1.0.0": true, "10%": true, "web.site.*.validate": true, "https://x.example/a": true,
		"": false, "true": false, "No": false, "12": false, "1e3": false, "0x1f": false, "*.failed": false,
		"a: b": false, "a #b": false, "- x": false, " x": false, "null": false, "a\nb": false, "@x": false,
	} {
		if got := plainSafe(s, false); got != plain {
			t.Errorf("plainSafe(%q) = %v", s, got)
		}
	}
	if plainSafe("a,b", true) {
		t.Error("a comma is plain in a flow sequence")
	}
}

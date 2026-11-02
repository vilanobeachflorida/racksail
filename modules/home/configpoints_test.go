package home

import (
	"context"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// System hooks patch the configuration the module renders, within what it
// keeps: a patch that moves Headscale, that NUT couldn't read or that
// changes which UPSes there are goes no further.
func TestHooksPatchTheGeneratedConfiguration(t *testing.T) {
	te := newEnv(t)
	register := func(point hooks.Point, patch func(doc map[string]any)) {
		t.Helper()
		err := te.Services.Hooks.Registry.Register(hooks.Registration{
			Point: point, Kind: hooks.System, Owner: "addon:test", Deadline: time.Second,
			OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
				patch(p.Config)
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	register(headscalePoint, func(doc map[string]any) { doc["magicDns"], doc["expiryDays"] = false, 30 })
	register(headscalePoint, func(doc map[string]any) { doc["host"] = "elsewhere.example.com" })
	register(headscalePoint, func(doc map[string]any) { doc["prefix4"] = "10.0.0.0/8" })
	register(headscalePoint, func(doc map[string]any) { doc["prefix4"] = "100.100.0.0/16" })
	eachUPS := func(set func(u map[string]any)) func(doc map[string]any) {
		return func(doc map[string]any) {
			for _, u := range doc["ups"].([]any) {
				set(u.(map[string]any))
			}
		}
	}
	register(nutPoint, eachUPS(func(u map[string]any) { u["shutdownAfter"], u["description"] = 120, "Under the desk" }))
	register(nutPoint, eachUPS(func(u map[string]any) { u["shutdownAfter"] = -5 }))

	mesh, rack := store.NewID(Mesh.Info().Prefix), store.NewID(UPS.Info().Prefix)
	cs := te.apply(t, "Set up the UPS and the mesh network",
		create(t, UPS.Name(), rack, UPSSpec{Name: "rack", Connection: "usb"}, nil),
		create(t, Mesh.Name(), mesh, MeshSpec{Host: "mesh.example.com"}, nil),
	)
	conf := te.readFile(t, headscaleConfig)
	for _, want := range []string{`server_url: "https://mesh.example.com"`, "magic_dns: false", `expiry: "720h"`, `v4: "100.100.0.0/16"`} {
		if !strings.Contains(conf, want) {
			t.Errorf("config.yaml lacks %q:\n%s", want, conf)
		}
	}
	// Other services hear of the networks Headscale gives addresses in,
	// as the hooks left them.
	nets, err := (&vpnProvider{m: te.m}).Networks(context.Background(), te.Store)
	if err != nil || len(nets) != 1 || len(nets[0].Prefixes) != 2 ||
		nets[0].Prefixes[0] != netip.MustParsePrefix("100.100.0.0/16") || nets[0].Prefixes[1] != netip.MustParsePrefix("fd7a:115c:a1e0::/48") {
		t.Errorf("home.vpn says %+v, %v", nets, err)
	}
	sched := te.readFile(t, nutDir+"/"+upsschedConf)
	if !strings.Contains(sched, "START-TIMER rack.deadline 120") {
		t.Errorf("upssched.conf:\n%s", sched)
	}
	if ups := te.readFile(t, nutDir+"/"+upsConf); !strings.Contains(ups, `desc = "Under the desk"`) {
		t.Errorf("ups.conf:\n%s", ups)
	}
	// The preview says whose patches the files carry.
	patched := map[string]bool{}
	for _, e := range cs.Effects {
		if e.Action == "patch" && e.Contributor == "addon:test" {
			patched[e.Target] = true
		}
	}
	if !patched[headscaleConfig] || !patched[nutDir] {
		t.Errorf("the patches' effects: %+v", cs.Effects)
	}

	// A patch that changes which UPSes NUT watches stops the change.
	register(nutPoint, func(doc map[string]any) { doc["ups"] = []any{} })
	_, err = te.Submit(t, changeset.Request{DryRun: true, Changes: []changeset.Change{
		create(t, UPS.Name(), "", UPSSpec{Name: "spare", Connection: "usb"}, nil),
	}})
	if err == nil || !strings.Contains(err.Error(), "which UPSes NUT watches") {
		t.Errorf("a patch that drops the UPSes: %v", err)
	}
}

// What hooks get of NUT's configuration never holds a password, and reads
// back as it was offered.
func TestNUTDocument(t *testing.T) {
	c := NUTConfig{
		UPS:      []UPSDevice{{Name: "rack", Driver: "usbhid-ups", Port: "auto", Powers: true, ShutdownAfter: 300, SharePassword: "share-secret"}},
		Remote:   []RemoteUPS{{Name: "nas", RemoteName: "ups", Host: "192.168.1.5", Port: 3493, User: "monuser", Password: "remote-secret"}},
		Password: "upsmon-secret",
	}
	doc := nutDoc(c)
	if s := string(mustJSON(doc)); strings.Contains(s, "secret") {
		t.Errorf("the document holds a password: %s", s)
	}
	back, err := fromNUTDoc(viaJSON(t, doc), c)
	if err != nil {
		t.Fatal(err)
	}
	if back.UPS[0].SharePassword != "share-secret" || back.Remote[0].Password != "remote-secret" || back.Password != "upsmon-secret" || back.UPS[0].ShutdownAfter != 300 {
		t.Errorf("read back as %+v", back)
	}
	if err := checkNUTDoc(context.Background(), viaJSON(t, doc)); err != nil {
		t.Errorf("the offered document fails its check: %v", err)
	}
	moved := viaJSON(t, doc)
	moved["remote"].([]any)[0].(map[string]any)["host"] = "198.51.100.9"
	if _, err := fromNUTDoc(moved, c); err == nil {
		t.Error("a patch moved a UPS to another server")
	}
}

// viaJSON is a document as a hook that speaks JSON sends it back.
func viaJSON(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(mustJSON(doc), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

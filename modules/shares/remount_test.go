package shares

import (
	"context"
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The servers that serve a share on a pool stop while the pool is mounted
// another way, and only those.
func TestFileServersLetGoOfAPool(t *testing.T) {
	te := newEnv(t, capabilities.StoragePool{ID: store.NewID("pool"), Name: "tank", Type: "btrfs", Mount: "/mnt/racksail/tank", SizeBytes: 8e12, FreeBytes: 7e12, Default: true, Healthy: true})
	ctx := context.Background()
	b := te.Machine.Backend()
	env := &agent.Env{System: b}
	scope, media, docs := store.ServerScope(), store.NewID("share"), store.NewID("share")
	te.apply(t, "Shares",
		create(t, Share.Name(), media, scope, ShareSpec{Name: "Media", Protocols: Protocols{SMB: true, NFS: true}, Guest: GuestRead,
			NFS: NFSSettings{Clients: []NFSClient{{Network: "192.0.2.0/24"}}}}, nil),
		create(t, Share.Name(), docs, scope, ShareSpec{Name: "Docs", Protocols: Protocols{WebDAV: true}, Guest: GuestRead}, nil))
	te.makeVolumes(t, media, docs)
	films, papers := te.share(t, media).Status.Path, te.share(t, docs).Status.Path
	if films == "" || papers == "" || !te.active(t, smbdUnit) || !te.active(t, nfsUnit) || !te.active(t, webdavUnits[0]) {
		t.Fatalf("the shares are at %q and %q", films, papers)
	}
	for _, c := range []struct {
		mounts, want []string
	}{
		{[]string{"/mnt/racksail/tank"}, []string{smbdUnit, nfsUnit, webdavUnits[0]}},
		{[]string{"/mnt/racksail/other", films}, []string{smbdUnit, nfsUnit}},
		{[]string{papers}, []string{webdavUnits[0]}},
		{[]string{"/mnt/racksail/tan", "/mnt/racksail/tank2", films + "/films"}, nil},
	} {
		hold, err := holdOn(ctx, env, c.mounts)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		if hold != nil {
			for _, eff := range hold.Effects {
				if eff.Type != system.EffectService || eff.Action != "restart" {
					t.Errorf("effect %+v", eff)
				}
				got = append(got, eff.Target)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("for %v %v restart, want %v", c.mounts, got, c.want)
		}
	}

	te.Machine.Open("smbd", smbdUnit, films)
	proxy, server := webdavUnits[1], webdavUnits[2]
	for _, u := range []string{proxy, server} {
		if err := b.Units.Start(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	hold, err := holdOn(ctx, env, []string{"/mnt/racksail/tank"})
	if err != nil || hold == nil {
		t.Fatalf("hold = %+v, %v", hold, err)
	}
	if err := hold.LetGo(ctx); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{smbdUnit, nfsUnit, webdavUnits[0], proxy, server} {
		if te.active(t, u) || !slices.Contains(hold.Units, u) {
			t.Errorf("%s holds on", u)
		}
	}
	if users, err := b.Mounts.Users(ctx, "/mnt/racksail/tank"); err != nil || len(users) != 0 {
		t.Errorf("the pool is used by %+v, %v", users, err)
	}
	if err := hold.Again(ctx); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{smbdUnit, nfsUnit, webdavUnits[0]} {
		if !te.active(t, u) {
			t.Errorf("%s didn't start again", u)
		}
	}
}

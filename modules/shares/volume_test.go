package shares

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

func TestVolumeRequest(t *testing.T) {
	owner := capabilities.Owner{ID: "share_01k7000000000000000000000001", Kind: Share.Name(), Scope: store.ServerScope()}
	pool := store.ID("pool_01k7000000000000000000000001")
	req := volumeRequest(owner, ShareSpec{Name: "Media", Pool: pool, QuotaBytes: 2 << 40})
	if req.Purpose != capabilities.VolumeShare || req.Name != volumeName || req.Pool != pool || req.QuotaBytes != 2<<40 {
		t.Errorf("request = %+v", req)
	}
	if req.FileOwner.Group != sharesGroup || req.Mode != 0o770 {
		t.Errorf("the share's directory = %+v %o; it must keep what is made in it the shares group's, and nobody else's", req.FileOwner, req.Mode)
	}
	if req.KeepOwner {
		t.Error("the share's directory keeps its owner, so the shares' group can't open it")
	}
	open := volumeRequest(owner, ShareSpec{Name: "Media", Pool: pool, OpenFiles: true})
	if open.FileOwner.Group != openGroup || open.Mode != 0o777 || !open.KeepOwner {
		t.Errorf("an open share's directory = %+v %o, kept as it is when taken in place: %v", open.FileOwner, open.Mode, open.KeepOwner)
	}
}

func TestShareAddresses(t *testing.T) {
	s := ShareSpec{Name: "Media", Protocols: Protocols{SMB: true, NFS: true, WebDAV: true}}
	got := shareAddresses(s, "nas", "/mnt/racksail/tank/shares/x/data", "https://nas.example.com/dav/")
	want := addresses{SMB: `\\nas\Media`, NFS: "nas:/mnt/racksail/tank/shares/x/data", WebDAV: "https://nas.example.com/dav/Media/"}
	if got != want {
		t.Errorf("addresses = %+v, want %+v", got, want)
	}
	if got := shareAddresses(s, "nas", "", ""); got.NFS != "" || got.WebDAV != "" {
		t.Errorf("addresses before the volume and the edge = %+v", got)
	}
}

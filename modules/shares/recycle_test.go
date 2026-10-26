package shares

import (
	"context"
	"errors"
	"path"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

func TestPurgeRecycleBin(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	m := sim.New(sim.Options{Hostname: "nas", Clock: func() time.Time { return now }})
	c := agent.NewLocal(m.Backend(), nil)
	files := m.Backend().Files
	dir := "/mnt/racksail/tank/shares/share_media/data"
	bin := path.Join(dir, recycleDir, unixUser("alice"))
	for _, d := range []string{"/mnt/racksail/tank", "/mnt/racksail/tank/shares", "/mnt/racksail/tank/shares/share_media",
		dir, path.Join(dir, recycleDir), bin, bin + "/old", bin + "/new"} {
		if err := files.Mkdir(ctx, d, 0o775, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	write := func(p string, size int) {
		if err := files.WriteFile(ctx, p, make([]byte, size), 0o660, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	write(bin+"/old/report.docx", 100)
	write(bin+"/old/notes.txt", 20)
	now = now.Add(30 * 24 * time.Hour)
	write(bin+"/new/photo.jpg", 1000)
	keep := PurgeRecycleInput{Dir: dir, OlderThanDays: 7}

	info, err := InspectShare.Call(ctx, c, SharePathInput{Path: dir}, agent.CallOptions{})
	if err != nil || info.RecycleFiles != 3 || info.RecycleBytes != 1120 {
		t.Fatalf("the bin holds %+v, %v", info, err)
	}
	check, err := PurgeRecycleBin.Call(ctx, c, keep, agent.CallOptions{Check: true})
	if err != nil || !check.Changed || check.Files != 2 || check.Bytes != 120 {
		t.Fatalf("check = %+v, %v; want the two old files", check, err)
	}
	if _, err := files.Stat(ctx, bin+"/old/report.docx"); err != nil {
		t.Fatal("check mode removed a file")
	}
	res, err := PurgeRecycleBin.Call(ctx, c, keep, agent.CallOptions{})
	if err != nil || res.Files != 2 {
		t.Fatalf("purge = %+v, %v", res, err)
	}
	if _, err := files.Stat(ctx, bin+"/old"); err == nil {
		t.Error("a folder left empty is still there")
	}
	if _, err := files.Stat(ctx, bin+"/new/photo.jpg"); err != nil {
		t.Error("a file deleted since the cutoff was removed")
	}
	again, err := PurgeRecycleBin.Call(ctx, c, keep, agent.CallOptions{})
	if err != nil || again.Changed {
		t.Fatalf("second purge = %+v, %v; want nothing to do", again, err)
	}
	all, err := PurgeRecycleBin.Call(ctx, c, PurgeRecycleInput{Dir: dir}, agent.CallOptions{})
	if err != nil || all.Files != 1 || all.Bytes != 1000 {
		t.Fatalf("emptying = %+v, %v", all, err)
	}
	if none, err := PurgeRecycleBin.Call(ctx, c, PurgeRecycleInput{Dir: "/mnt/racksail/tank/shares/other/data"}, agent.CallOptions{}); err != nil || none.Changed {
		t.Fatalf("a share without a bin = %+v, %v", none, err)
	}
	if _, err := PurgeRecycleBin.Call(ctx, c, PurgeRecycleInput{Dir: "/etc"}, agent.CallOptions{}); err == nil {
		t.Fatal("a directory outside the data disks was accepted")
	}
}

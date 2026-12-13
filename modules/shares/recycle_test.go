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

	info, err := InspectShare.Call(ctx, c, InspectInput{Path: dir}, agent.CallOptions{})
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

// Samba moves a deleted file into the bin with a rename and keeps its
// modification time, so the bin keeps a file as long from when it was
// deleted, however long ago it last changed.
func TestPurgeRecycleBinKeepsByDeletion(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 1, 12, 1, 0, 0, time.UTC)
	m := sim.New(sim.Options{Hostname: "nas", Clock: func() time.Time { return now }})
	c := agent.NewLocal(m.Backend(), nil)
	files := m.Backend().Files
	dir := "/mnt/racksail/tank/shares/share_docs/data"
	bin := path.Join(dir, recycleDir, unixUser("alice"))
	for _, d := range []string{"/mnt/racksail/tank", "/mnt/racksail/tank/shares", "/mnt/racksail/tank/shares/share_docs",
		dir, dir + "/2025", path.Join(dir, recycleDir), bin, bin + "/2025"} {
		if err := files.Mkdir(ctx, d, 0o775, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	for name, age := range map[string]time.Duration{"2025/taxes.pdf": 400 * 24 * time.Hour, "fresh.txt": 24 * time.Hour} {
		p := path.Join(dir, name)
		if err := files.WriteFile(ctx, p, make([]byte, 100), 0o660, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		if err := m.SetModTime(p, now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	// Both are deleted over SMB at 12:01.
	now = now.Add(time.Second)
	for _, name := range []string{"2025/taxes.pdf", "fresh.txt"} {
		if err := files.Rename(ctx, path.Join(dir, name), path.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	info, err := files.Stat(ctx, path.Join(bin, "2025/taxes.pdf"))
	if err != nil || !info.ModTime.Before(now.Add(-365*24*time.Hour)) || !info.ChangeTime.Equal(now) {
		t.Fatalf("the deleted file = %+v, %v; it keeps its modification time and changed when it moved", info, err)
	}
	keep := PurgeRecycleInput{Dir: dir, OlderThanDays: 30}
	now = now.Add(6 * time.Hour)
	if res, err := PurgeRecycleBin.Call(ctx, c, keep, agent.CallOptions{}); err != nil || res.Changed || res.Files != 0 {
		t.Fatalf("hours after the delete, the purge = %+v, %v; want nothing removed", res, err)
	}
	for _, name := range []string{"2025/taxes.pdf", "fresh.txt"} {
		if _, err := files.Stat(ctx, path.Join(bin, name)); err != nil {
			t.Errorf("%s went hours after it was deleted: %v", name, err)
		}
	}
	now = now.Add(29 * 24 * time.Hour)
	if res, err := PurgeRecycleBin.Call(ctx, c, keep, agent.CallOptions{}); err != nil || res.Files != 0 {
		t.Fatalf("a day short of 30, the purge = %+v, %v", res, err)
	}
	now = now.Add(24 * time.Hour)
	res, err := PurgeRecycleBin.Call(ctx, c, keep, agent.CallOptions{})
	if err != nil || res.Files != 2 || res.Bytes != 200 {
		t.Fatalf("30 days after the delete, the purge = %+v, %v; want both files", res, err)
	}
	if _, err := files.Stat(ctx, bin+"/2025"); err == nil {
		t.Error("a folder left empty is still there")
	}
}

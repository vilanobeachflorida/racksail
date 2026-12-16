package agent

import (
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

func TestMakeSpareStick(t *testing.T) {
	ctx := t.Context()
	m, c := newStick(t)
	if err := m.AddDisk(system.Disk{Name: "sdx", Model: "SIM USB 32GB", Serial: "U0002", SizeBytes: 32e9, Transport: "usb", Removable: true, ByID: "/dev/disk/by-id/usb-SIM_USB_32GB_U0002-0:0"}); err != nil {
		t.Fatal(err)
	}
	in := SpareStickInput{Disk: "/dev/disk/by-id/usb-SIM_USB_32GB_U0002-0:0"}
	refused := func(what string, in SpareStickInput, why string) {
		t.Helper()
		if _, err := MakeSpareStick.Call(ctx, c, in, CallOptions{Check: true}); !ErrConflict.Is(err) || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", what, err)
		}
	}
	refused("a server that keeps nothing", in, "no pool")
	pool := makePool(t, c)
	must(t, MoveServerData, c, MoveServerDataInput{ServerDataInput: ServerDataInput{Pool: pool.Name}})
	disks, err := m.Backend().Disks.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	refused("the stick the server runs from", SpareStickInput{Disk: "/dev/disk/by-id/usb-SIM_USB_16GB_U0001-0:0"}, "runs from that stick")
	refused("a disk of the pool", SpareStickInput{Disk: disks[0].ByID}, "isn't a USB stick")
	refused("a stick that isn't there", SpareStickInput{Disk: "/dev/disk/by-id/usb-SIM_USB_32GB_U0003-0:0"}, "isn't plugged in")
	m.PullStick(true)
	refused("without the server's own stick", in, "isn't plugged in")
	m.PullStick(false)
	if _, err := MakeSpareStick.Call(ctx, c, SpareStickInput{Disk: "/dev/sdx"}, CallOptions{Check: true}); err == nil {
		t.Error("took a name that another disk may have tomorrow")
	}

	// Twice, as after an update.
	for range 2 {
		plan, err := MakeSpareStick.Call(ctx, c, in, CallOptions{Check: true})
		if err != nil || len(plan.Effects) != 1 || !plan.Effects[0].Destructive {
			t.Fatalf("the plan is %+v (%v)", plan, err)
		}
		must(t, MakeSpareStick, c, in)
	}
	b := m.Backend()
	if err := b.Files.Mkdir(ctx, "/mnt/spare", 0o700, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Mounts.Mount(ctx, system.Mount{Source: "/dev/sdx2", Target: "/mnt/spare", FSType: "vfat"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{usb.ChoiceFile, "images/1.0.0+20261215/" + usb.InitrdFile, "EFI/BOOT/BOOTX64.EFI"} {
		if _, err := b.Files.Stat(ctx, "/mnt/spare/"+name); err != nil {
			t.Errorf("the spare stick lacks %s: %v", name, err)
		}
	}
}

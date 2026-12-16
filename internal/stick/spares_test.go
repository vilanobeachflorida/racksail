package stick_test

import (
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/stick"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// A second stick starts the server when its own one breaks.
func TestMakeSpare(t *testing.T) {
	ctx := t.Context()
	p := newPanel(t, sim.Options{Stick: true})
	const spare = "usb-SIM_USB_32GB_U0002-0:0"
	plug := func(d system.Disk) {
		t.Helper()
		d.Transport, d.Removable = "usb", true
		if err := p.Machine.AddDisk(d); err != nil {
			t.Fatal(err)
		}
	}
	if list, err := p.service.Spares(ctx); err != nil || len(list) != 0 {
		t.Errorf("with only its own stick the server could use %+v (%v)", list, err)
	}
	plug(system.Disk{Name: "sdw", Model: "SIM USB 32GB", Serial: "U0002", SizeBytes: 32e9, ByID: system.DiskByIDDir + "/" + spare,
		Partitions: []system.Partition{{Number: 1, SizeBytes: 31e9, FSType: "exfat", Label: "PHOTOS"}}})
	plug(system.Disk{Name: "sdx", Model: "SIM USB 1GB", Serial: "U0003", SizeBytes: 1e9, ByID: system.DiskByIDDir + "/usb-SIM_USB_1GB_U0003-0:0"})
	plug(system.Disk{Name: "sdy", Model: "SIM USB 8GB", Serial: "U0004", SizeBytes: 8e9, ByID: system.DiskByIDDir + "/usb-SIM_USB_8GB_U0004-0:0",
		Partitions: []system.Partition{{Number: 1, SizeBytes: 7e9, FSType: "vfat", Label: system.UnraidStickLabel}}})
	plug(system.Disk{Name: "sdz", Serial: "U0005", SizeBytes: 8e12, ByID: system.DiskByIDDir + "/usb-WD_Elements_U0005-0:0", FSType: "crypto_LUKS"})
	list, err := p.service.Spares(ctx)
	if err != nil || len(list) != 4 {
		t.Fatalf("the server could use %+v (%v)", list, err)
	}
	if c := list[0]; c.ID != spare || !c.Usable || c.Problem != nil || !slices.Equal(c.Labels, []string{"PHOTOS"}) || c.SizeBytes != 32e9 {
		t.Errorf("the empty stick is %+v", c)
	}
	for i, want := range []*i18n.Error{nil, stick.ErrSpareSmall.New(), stick.ErrSpareUnraid.New(), stick.ErrSpareOfPool.New()} {
		if c := list[i]; want != nil && (c.Usable || c.Problem == nil || c.Problem.Code != want.Code) {
			t.Errorf("the stick %s is %+v, not %s", c.ID, c, want.Code)
		}
	}

	in := stick.MakeSpareInput{Stick: spare}
	if _, err := p.act("make_spare", in); !stick.ErrNotKept.Is(err) {
		t.Errorf("made a spare of a server that keeps nothing: %v", err)
	}
	p.keep()
	for _, tt := range []struct {
		stick string
		is    func(error) bool
	}{
		{"", i18n.ErrInvalid.Is}, {"../sda", i18n.ErrInvalid.Is}, {"usb-SIM_USB_16GB_U0001-0:0", stick.ErrNoSpare.Is}, {"usb-gone", stick.ErrNoSpare.Is},
		{"usb-SIM_USB_1GB_U0003-0:0", stick.ErrSpareSmall.Is}, {"usb-WD_Elements_U0005-0:0", stick.ErrSpareOfPool.Is},
	} {
		if _, err := p.act("make_spare", stick.MakeSpareInput{Stick: tt.stick}); !tt.is(err) {
			t.Errorf("%q: %v", tt.stick, err)
		}
	}
	cs, err := p.act("make_spare", in)
	if err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("the change ended %+v (%v)", cs, err)
	}
	disks, err := p.Machine.Backend().Disks.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(disks, func(d system.Disk) bool { return d.Serial == "U0002" })
	if parts := disks[i].Partitions; len(parts) != 2 || parts[1].Label != system.StickLabel {
		t.Errorf("the spare stick is %+v", disks[i])
	}
	// It can be made again, and the server still runs from its own.
	if list, err := p.service.Spares(ctx); err != nil || len(list) != 4 || !list[0].Usable || !slices.Equal(list[0].Labels, []string{system.StickLabel}) {
		t.Errorf("after that the server could use %+v (%v)", list, err)
	}
	if p.look(); !p.status().Present {
		t.Errorf("the server's own stick is %+v", p.status())
	}
	p.Machine.PullStick(true)
	p.look()
	if _, err := p.act("make_spare", in); !stick.ErrAway.Is(err) {
		t.Errorf("made a spare without the server's stick: %v", err)
	}
}

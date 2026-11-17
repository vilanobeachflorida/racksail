package system

import (
	"errors"
	"strings"
	"testing"
)

func TestFstabGolden(t *testing.T) {
	f := Fstab{RootUUID: "0b7c4f0e-6a43-4f58-9c1e-2d1f5a7c9e10", ESPUUID: "a1b2-c3d4", Subvolumes: SystemSubvolumes}
	got, err := f.Render()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "fstab.golden", got)
	if !strings.Contains(string(got), "/var/lib/racksail-db\tbtrfs\tnoatime,subvol=/@db") {
		t.Error("the database subvolume must not be compressed")
	}

	f.ESPUUID = ""
	got, err = f.Render()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "/boot/efi") {
		t.Error("a BIOS-only system has no ESP to mount")
	}

	for name, bad := range map[string]Fstab{
		"root uuid":     {RootUUID: "not-a-uuid", Subvolumes: SystemSubvolumes},
		"esp uuid":      {RootUUID: f.RootUUID, ESPUUID: "x", Subvolumes: SystemSubvolumes},
		"no subvolumes": {RootUUID: f.RootUUID},
		"root last":     {RootUUID: f.RootUUID, Subvolumes: []SystemSubvolume{{Name: "@log", Mount: "/var/log"}, {Name: "@", Mount: "/"}}},
		"relative":      {RootUUID: f.RootUUID, Subvolumes: []SystemSubvolume{{Name: "@", Mount: "/"}, {Name: "@log", Mount: "var/log"}}},
		"newline":       {RootUUID: f.RootUUID, Subvolumes: []SystemSubvolume{{Name: "@", Mount: "/"}, {Name: "@x\nUUID=y / btrfs", Mount: "/x"}}},
	} {
		if _, err := bad.Render(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestHosts(t *testing.T) {
	if got := string(Hosts("web1.example.com")); !strings.Contains(got, "127.0.1.1\tweb1.example.com web1\n") {
		t.Errorf("hosts = %q", got)
	}
	if got := string(Hosts("web1")); !strings.Contains(got, "127.0.1.1\tweb1\n") {
		t.Errorf("hosts = %q", got)
	}
}

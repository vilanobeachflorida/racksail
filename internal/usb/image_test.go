package usb

import (
	"slices"
	"strings"
	"testing"
)

func TestImage(t *testing.T) {
	i := testImage("1.2.3-beta.1+20261215", "debian")
	data, err := i.Encode()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseImage(data)
	if err != nil || back.Version != i.Version || !slices.Equal(back.Layers, i.Layers) {
		t.Errorf("read back %+v, %v", back, err)
	}
	if RacksailVersion(i.Version) != "1.2.3-beta.1" || DebianDate(i.Version) != "20261215" {
		t.Errorf("%s is Racksail %s on Debian of %s", i.Version, RacksailVersion(i.Version), DebianDate(i.Version))
	}
	// Layers stay in their order, and one takes the place of its kind.
	zfs := Layer{Kind: LayerZFS, SHA256: sum("zfs"), Size: 3}
	newer := Layer{Kind: LayerRacksail, SHA256: sum("racksail 2"), Size: 10}
	firmware := Layer{Kind: LayerFirmware, SHA256: sum("firmware"), Size: 8}
	with := i.With(zfs).With(newer).With(firmware)
	if err := with.Validate(); err != nil {
		t.Error(err)
	}
	var kinds []string
	for _, l := range with.Layers {
		kinds = append(kinds, l.Kind)
	}
	if !slices.Equal(kinds, layerKinds) || with.Layers[2] != newer || len(i.Layers) != 2 {
		t.Errorf("the layers are %+v", with.Layers)
	}
	want := sum("debian") + " debian-" + sum("debian")[:12] + ".squashfs\n"
	if list := string(with.LayersList()); !strings.HasPrefix(list, want) || strings.Count(list, "\n") != 4 {
		t.Errorf("the boot script reads:\n%s", list)
	}
}

func TestImageRefused(t *testing.T) {
	for name, change := range map[string]func(*Image){
		"a version that goes up": func(i *Image) { i.Version = "../1.2.3" },
		"no day":                 func(i *Image) { i.Version = "1.2.3" },
		"no kernel":              func(i *Image) { i.Boot = i.Boot[1:] },
		"another file":           func(i *Image) { i.Boot = append(i.Boot, File{Name: "../x", SHA256: sum("x"), Size: 1}) },
		"no system":              func(i *Image) { i.Layers = i.Layers[1:] },
		"layers out of order":    func(i *Image) { slices.Reverse(i.Layers) },
		"an unknown layer":       func(i *Image) { i.Layers[1].Kind = "extra" },
		"no checksum":            func(i *Image) { i.Layers[0].SHA256 = "abc" },
		"a huge layer":           func(i *Image) { i.Layers[0].Size = 1 << 40 },
	} {
		i := testImage("1.2.3+20261215", "debian")
		change(&i)
		if err := i.Validate(); err == nil {
			t.Errorf("an image with %s was taken", name)
		}
	}
}

func TestChoice(t *testing.T) {
	c := Choice{Image: "1.2.4+20261220", Previous: "1.2.3+20261215"}
	data, err := c.Render()
	if err != nil {
		t.Fatal(err)
	}
	if back, err := ParseChoice(data); err != nil || back != c {
		t.Errorf("read back %+v, %v", back, err)
	}
	if _, err := (Choice{Image: "1.2.4; reboot"}).Render(); err == nil {
		t.Error("a command for GRUB was taken for an image")
	}
	if _, err := ParseChoice([]byte("# nothing\n")); err == nil {
		t.Error("a stick that starts nothing was read")
	}
}

func TestTrial(t *testing.T) {
	tr := Trial{Trying: "1.2.4+20261220", Tried: "1.2.4+20261220"}
	data, err := tr.Render()
	if err != nil {
		t.Fatal(err)
	}
	// GRUB only reads and writes blocks of exactly this shape.
	if len(data) != 1024 || !strings.HasPrefix(string(data), "# GRUB Environment Block\ntrying=1.2.4+20261220\n") || data[1023] != '#' {
		t.Errorf("GRUB would read %q", data)
	}
	if back := ParseTrial(data); back != tr {
		t.Errorf("read back %+v", back)
	}
	// What GRUB notes after a start that didn't prove itself.
	block := "# GRUB Environment Block\nfailed=1.2.4+20261220\n"
	if got := ParseTrial([]byte(block + strings.Repeat("#", 1024-len(block)))); got != (Trial{Failed: "1.2.4+20261220"}) {
		t.Errorf("read %+v", got)
	}
	if got := ParseTrial([]byte("nonsense")); got != (Trial{}) {
		t.Errorf("read %+v from a damaged block", got)
	}
}

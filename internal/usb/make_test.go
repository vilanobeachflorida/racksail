package usb

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// download puts the files of an image in a folder and describes them.
func download(t *testing.T, m *machine, dir, version, debian, racksail string) Image {
	t.Helper()
	for name, data := range map[string]string{
		KernelFile: "kernel of " + debian, InitrdFile: "start of " + debian, HeadersFile: "headers of " + debian, "debian.squashfs": debian, "racksail.squashfs": racksail,
	} {
		m.write(dir+"/"+name, data)
	}
	i, err := Describe(t.Context(), m.sys.Files, dir, version, "6.12.57+deb13-amd64", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	again, err := ReadImage(t.Context(), m.sys.Files, dir)
	if err != nil || again.Version != i.Version || len(again.Layers) != 2 {
		t.Fatalf("the image's description reads as %+v, %v", again, err)
	}
	return i
}

func TestPutImage(t *testing.T) {
	m, s := newStick(t)
	ctx := t.Context()
	on := func() OnStick {
		t.Helper()
		on, err := s.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return on
	}
	// A new Racksail on the same Debian only brings its own layer along.
	next := download(t, m, "/srv/next", "1.2.4+20261215", "debian", "racksail 1.2.4")
	if err := s.PutImage(ctx, next, "/srv/next"); err != nil {
		t.Fatal(err)
	}
	if o := on(); o.Choice != (Choice{Image: "1.2.3+20261215"}) || o.Trial != (Trial{Trying: "1.2.4+20261215"}) || len(o.Images) != 2 || len(o.layers) != 3 {
		t.Errorf("with a new image the stick holds %+v", o)
	}
	if got := m.read(testDevice + "/images/1.2.4+20261215/layers"); got != string(next.LayersList()) {
		t.Errorf("the boot script reads %q", got)
	}
	// The image that runs says it works.
	if err := s.Keep(ctx, next.Version); err != nil {
		t.Fatal(err)
	}
	if o := on(); o.Choice != (Choice{Image: "1.2.4+20261215", Previous: "1.2.3+20261215"}) || o.Trial != (Trial{}) || len(o.Images) != 2 {
		t.Errorf("after keeping the new image the stick holds %+v", o)
	}
	before := len(m.ran)
	if err := s.Keep(ctx, next.Version); err != nil {
		t.Fatal(err)
	}
	if n := len(m.ran) - before; n != 2 {
		t.Errorf("keeping the same image again took %d commands", n)
	}
	// Two images back is one too many, and so are its layers.
	third := download(t, m, "/srv/third", "1.2.4+20261220", "debian fixed", "racksail 1.2.4")
	if err := errors.Join(s.PutImage(ctx, third, "/srv/third"), s.Keep(ctx, third.Version)); err != nil {
		t.Fatal(err)
	}
	o := on()
	if o.Choice != (Choice{Image: "1.2.4+20261220", Previous: "1.2.4+20261215"}) || len(o.Images) != 2 || !slices.Equal(o.folders, []string{"1.2.4+20261215", "1.2.4+20261220"}) {
		t.Errorf("after a second update the stick holds %+v", o)
	}
	want := []string{next.Layers[0].Name(), third.Layers[0].Name(), next.Layers[1].Name()}
	slices.Sort(want)
	if !slices.Equal(o.layers, want) {
		t.Errorf("the stick has the layers %v, not %v", o.layers, want)
	}
	if err := s.PutImage(ctx, third, "/srv/third"); !errors.Is(err, system.ErrExists) {
		t.Errorf("the image the stick starts was written again: %v", err)
	}
	if err := s.Forget(ctx, third.Version); err != nil {
		t.Fatal(err)
	}
	if o := on(); o.Choice != (Choice{Image: third.Version}) || len(o.Images) != 1 || len(o.layers) != 2 {
		t.Errorf("with one image left the stick holds %+v", o)
	}
	if err := s.Keep(ctx, "9.9.9+20270101"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("an image the stick lacks was kept: %v", err)
	}
}

// An image that doesn't come back from the stick as it was written is never
// started.
func TestPutImageOnAFailingStick(t *testing.T) {
	m, s := newStick(t)
	next := download(t, m, "/srv/next", "1.2.4+20261215", "debian", "racksail 1.2.4")
	before := m.list(testDevice)
	m.onUnmount = func(_, dir string) {
		name := filepath.Join(dir, "images/1.2.4+20261215", InitrdFile+half)
		if _, err := os.Stat(name); err == nil {
			if err := os.WriteFile(name, []byte("start of something else"), 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	if err := s.PutImage(t.Context(), next, "/srv/next"); !errors.Is(err, errDamaged) {
		t.Fatalf("a damaged image was written: %v", err)
	}
	if after := m.list(testDevice); !slices.Equal(before, after) {
		t.Errorf("the stick holds %v, not %v as before", after, before)
	}
}

func TestMake(t *testing.T) {
	m := newMachine(t)
	for _, f := range slices.Concat(efiFiles, memtestFiles) {
		m.write(f.from, "Debian's "+filepath.Base(f.from))
	}
	i := download(t, m, "/srv/image", "1.2.3+20261215", "debian", "racksail")
	m.reply = func(line string) (string, error) {
		if strings.HasPrefix(line, "/usr/sbin/mkfs.vfat ") {
			return "", os.MkdirAll(m.path("/dev/sdb2"), 0o755)
		}
		return "", nil
	}
	settings := testSettings(t, "nas")
	s, err := Make(t.Context(), m.sys, NewStick{Disk: "/dev/sdb", Image: i, From: []string{"/srv/image"}, Settings: settings})
	if err != nil {
		t.Fatal(err)
	}
	on, err := s.Read(t.Context())
	if err != nil || on.Choice != (Choice{Image: i.Version}) || on.Trial != (Trial{}) || on.Settings != Named(1, settings) {
		t.Errorf("a new stick holds %+v, %v", on, err)
	}
	if got := m.read("/dev/sdb2/EFI/BOOT/BOOTX64.EFI"); got != "Debian's shimx64.efi.signed" {
		t.Errorf("UEFI starts %q", got)
	}
	if got := m.read("/dev/sdb2/boot/memtest.efi") + ", " + m.read("/dev/sdb2/boot/memtest.bin"); got != "Debian's memtest86+x64.efi, Debian's memtest86+x64.bin" {
		t.Errorf("the memory test is %s", got)
	}
	var steps []string
	for _, l := range m.ran {
		if prog, _, _ := strings.Cut(l, " "); !strings.HasSuffix(prog, "mount") && !strings.HasSuffix(prog, "udevadm") {
			steps = append(steps, l)
		}
	}
	want := []string{
		"/usr/sbin/sgdisk --zap-all --new=1:0:+1024K --typecode=1:EF02 --change-name=1:BIOS --new=2:0:0 --typecode=2:EF00 --change-name=2:Racksail -- /dev/sdb",
		"/usr/sbin/mkfs.vfat -n RACKSAILUSB -- /dev/sdb2",
		"/usr/sbin/grub-install --target=i386-pc --boot-directory=/run/racksail-usb/new/boot --modules=part_gpt fat loadenv probe regexp --force-file-id -- /dev/sdb",
	}
	if !slices.Equal(steps, want) {
		t.Errorf("ran\n%s\nnot\n%s", strings.Join(steps, "\n"), strings.Join(want, "\n"))
	}
	for _, disk := range []string{"sdb", "/dev/../sdb", "/dev/sdb2x", "/dev/disk/by-id/usb"} {
		if _, err := Make(t.Context(), m.sys, NewStick{Disk: disk, Image: i, From: []string{"/srv/image"}}); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("a stick was made of %q: %v", disk, err)
		}
	}
}

// GRUB reads the menu, so a mistake in it only shows when a server starts.
func TestGrubConfig(t *testing.T) {
	if check, err := exec.LookPath("grub-script-check"); err == nil {
		if out, err := exec.Command(check, "grub.cfg").CombinedOutput(); err != nil {
			t.Errorf("GRUB can't read the menu: %v\n%s", err, out)
		}
	}
	text := string(grubConfig)
	for _, entry := range strings.Split(text, "menuentry ")[1:] {
		if !strings.Contains(entry, "linux ") || strings.Contains(entry, "--id=memtest ") {
			continue
		}
		if !strings.Contains(entry, " boot=racksail racksail.stick=$stick racksail.image=$") || !strings.Contains(entry, " panic=30 ") {
			t.Errorf("a start without the boot script, or that waits forever when it fails:\n%s", entry)
		}
		if !strings.Contains(entry, " ahci.mobile_lpm_policy=1 ") {
			t.Errorf("a start that doesn't notice disks connected later:\n%s", entry)
		}
	}
	for _, name := range []string{"/image.cfg", "/local.cfg"} {
		if !strings.Contains(text, "source $prefix"+name) {
			t.Errorf("the menu doesn't read %s", name)
		}
	}
	for _, f := range memtestFiles {
		if !strings.Contains(text, "set memtest=/"+f.name+"\n") {
			t.Errorf("the menu doesn't start %s", f.name)
		}
	}
}

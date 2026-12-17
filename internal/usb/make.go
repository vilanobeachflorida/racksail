package usb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

const progGrubInstall = "/usr/sbin/grub-install"

// What starts a stick with UEFI: Debian's shim, which Microsoft signed,
// with the GRUB and the tool that enrolls keys that shim accepts. All come
// with the image, so a stick is made from a server that runs one.
var efiFiles = []struct{ name, from string }{
	{efiDir + "/BOOTX64.EFI", "/usr/lib/shim/shimx64.efi.signed"},
	{efiDir + "/mmx64.efi", "/usr/lib/shim/mmx64.efi.signed"},
	{efiDir + "/grubx64.efi", "/usr/lib/grub/x86_64-efi-signed/gcdx64.efi.signed"},
}

// The memory test in the stick's menu, Debian's memtest86+, for UEFI and for
// BIOS. The first images came without it. A stick that a server running one
// of those makes has none, and its menu leaves it out.
var memtestFiles = []struct{ name, from string }{
	{"boot/memtest.efi", "/usr/lib/memtest86+/memtest86+x64.efi"},
	{"boot/memtest.bin", "/usr/lib/memtest86+/memtest86+x64.bin"},
}

// StartFiles are the files of the system that go on a stick for a machine to
// start: what starts it with UEFI, and the memory test.
func StartFiles() []string {
	var out []string
	for _, f := range slices.Concat(efiFiles, memtestFiles) {
		out = append(out, f.from)
	}
	return out
}

// biosSize is the partition GRUB for BIOS machines is in.
const biosSize = 1 << 20

// LeastStick is the smallest stick there is room on for the current image,
// the one before it and a new one.
const LeastStick = 3 << 30

// ReadImage reads the description of an image in a folder that holds all
// of its files, as a download or the data pool's copy does.
func ReadImage(ctx context.Context, files system.Files, dir string) (Image, error) {
	data, err := files.ReadFile(ctx, path.Join(dir, ManifestFile), 1<<20)
	if err != nil {
		return Image{}, fmt.Errorf("finding an image in %s: %w", dir, err)
	}
	return ParseImage(data)
}

// Describe makes an image of the files in a folder: the kernel, its start
// files, its headers and one squashfs for each kind of layer, such as
// debian.squashfs.
// It names the layers after their checksums and writes the description
// beside them.
func Describe(ctx context.Context, files system.Files, dir, version, kernel string, built time.Time) (Image, error) {
	i := Image{Version: version, Kernel: kernel, Built: built.UTC().Truncate(time.Second)}
	for _, name := range []string{KernelFile, InitrdFile, HeadersFile} {
		sum, size, err := sumFile(ctx, files, path.Join(dir, name))
		if err != nil {
			return Image{}, err
		}
		i.Boot = append(i.Boot, File{Name: name, SHA256: sum, Size: size})
	}
	for _, kind := range layerKinds {
		from := path.Join(dir, kind+".squashfs")
		sum, size, err := sumFile(ctx, files, from)
		if errors.Is(err, system.ErrNotFound) {
			continue
		}
		if err != nil {
			return Image{}, err
		}
		l := Layer{Kind: kind, SHA256: sum, Size: size}
		if err := files.Rename(ctx, from, path.Join(dir, l.Name())); err != nil {
			return Image{}, err
		}
		i.Layers = append(i.Layers, l)
	}
	data, err := i.Encode()
	if err != nil {
		return Image{}, err
	}
	return i, files.WriteFile(ctx, path.Join(dir, ManifestFile), data, 0o644, system.Owner{})
}

func sumFile(ctx context.Context, files system.Files, name string) (string, int64, error) {
	in, err := files.Open(ctx, name)
	if err != nil {
		return "", 0, err
	}
	defer in.Close()
	h := sha256.New()
	n, err := io.Copy(h, in)
	if err != nil {
		return "", 0, fmt.Errorf("reading %s: %w", name, err)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// file is a put of a file whose checksum is known.
func (s *Stick) file(name, from, sum string, size int64) put {
	return put{name: name, sha256: sum, size: size, open: func(ctx context.Context) (io.ReadCloser, error) {
		return s.sys.Files.Open(ctx, from)
	}}
}

var stickDisk = lazyregexp.New(`^/dev/[a-z]+[0-9]*(n[0-9]+)?$`)

// NewStick is what a new stick gets.
type NewStick struct {
	// Disk is the stick as a whole, such as /dev/sdb. Everything on it is
	// lost.
	Disk string
	// Image is the image it starts, whose files are in the folders From.
	Image Image
	From  []string
	// Settings are the server's, packed. A stick without any starts as a
	// new server.
	Settings []byte
	// SizeBytes is the size of its file system; the whole stick when zero.
	SizeBytes int64
}

// Make writes a new stick, which starts on machines with UEFI, Secure Boot
// included, and with BIOS.
func Make(ctx context.Context, sys *system.Backend, n NewStick) (*Stick, error) {
	if !stickDisk.MatchString(n.Disk) {
		return nil, fmt.Errorf("the stick %q: %w", n.Disk, system.ErrInvalid)
	}
	if err := n.Image.Validate(); err != nil {
		return nil, err
	}
	name := strings.TrimPrefix(n.Disk, "/dev/")
	parts := []system.PartitionSpec{
		{Number: 1, SizeBytes: biosSize, Type: "bios", Name: "BIOS"},
		{Number: 2, SizeBytes: n.SizeBytes, Type: "efi", Name: "Racksail"},
	}
	if err := sys.Disks.Partition(ctx, name, parts); err != nil {
		return nil, err
	}
	device := partition(n.Disk, 2)
	if err := sys.Disks.Format(ctx, system.FormatSpec{Type: "vfat", Devices: []string{device}, Label: system.StickLabel}); err != nil {
		return nil, err
	}
	// Nothing else writes to a stick that isn't done, so it needs no lock.
	s := &Stick{sys: sys, device: device, dir: RunDir + "/new"}
	if err := s.PutStart(ctx); err != nil {
		return nil, err
	}
	if err := s.PutImage(ctx, n.Image, n.From...); err != nil {
		return nil, err
	}
	if len(n.Settings) > 0 {
		if err := s.PutSettings(ctx, Named(1, n.Settings), n.Settings); err != nil {
			return nil, err
		}
	}
	err := s.with(ctx, "rw", func() error {
		// A BIOS machine's GRUB finds the stick by its file system, since
		// the machine may number its disks in any order.
		_, err := run(ctx, sys, progGrubInstall, "--target=i386-pc", "--boot-directory="+s.path("boot"),
			"--modules=part_gpt fat loadenv probe regexp", "--force-file-id", "--", n.Disk)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("making the stick start on machines with BIOS: %w", err)
	}
	return s, nil
}

// partition names a disk's partition as the kernel does: /dev/nvme0n1p1,
// but /dev/sda1.
func partition(disk string, n int) string {
	if c := disk[len(disk)-1]; c >= '0' && c <= '9' {
		return fmt.Sprintf("%sp%d", disk, n)
	}
	return fmt.Sprintf("%s%d", disk, n)
}

// PutStart writes what starts the stick's images, GRUB's menu, the files for
// UEFI and the memory test, where the stick has other versions of them.
func (s *Stick) PutStart(ctx context.Context) error {
	puts := []put{content(grubConfigFile, grubConfig)}
	for i, f := range slices.Concat(efiFiles, memtestFiles) {
		sum, size, err := sumFile(ctx, s.sys.Files, f.from)
		if i >= len(efiFiles) && errors.Is(err, system.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading what starts a stick: %w", err)
		}
		puts = append(puts, s.file(f.name, f.from, sum, size))
	}
	return s.change(ctx, func(on OnStick) ([]put, []string, error) {
		var out []put
		for _, p := range puts {
			if have, _, err := sumFile(ctx, s.sys.Files, s.path(p.name)); err != nil || have != p.sha256 {
				out = append(out, p)
			}
		}
		return out, nil, nil
	})
}

// PutImage writes an image beside the ones the stick has. Each of its files
// is in one of the folders from, but for those another image on the stick
// has too. It is what a stick without any starts from then on; otherwise
// the stick tries it once at its next start, and goes back to the one before
// unless Keep says that it works.
//
// Without room for it, the image before the current one goes first.
func (s *Stick) PutImage(ctx context.Context, i Image, from ...string) error {
	desc, err := i.Encode()
	if err != nil {
		return err
	}
	on, err := s.Read(ctx)
	if err != nil {
		return err
	}
	if i.Version == on.Choice.Image {
		return fmt.Errorf("the stick starts image %s already: %w", i.Version, system.ErrExists)
	}
	if on.full(i) {
		if err := s.Forget(ctx, on.Choice.Image); err != nil {
			return err
		}
	}
	find := func(name string) string {
		for _, dir := range from {
			if _, err := s.sys.Files.Stat(ctx, path.Join(dir, name)); err == nil {
				return path.Join(dir, name)
			}
		}
		return name
	}
	return s.change(ctx, func(on OnStick) ([]put, []string, error) {
		var puts []put
		for _, l := range i.Layers {
			if !on.has(l) {
				puts = append(puts, s.file(path.Join(layersDir, l.Name()), find(l.Name()), l.SHA256, l.Size))
			}
		}
		for _, f := range i.Boot {
			file := ""
			if dir, ok := on.bootFile(f); ok {
				file = s.path(path.Join(dir, f.Name))
			} else {
				file = find(f.Name)
			}
			puts = append(puts, s.file(path.Join(imageDir(i.Version), f.Name), file, f.SHA256, f.Size))
		}
		puts = append(puts, content(path.Join(imageDir(i.Version), LayersFile), i.LayersList()),
			content(path.Join(imageDir(i.Version), ManifestFile), desc))
		// What GRUB reads comes last, when all it may start is in place.
		trial, choice := Trial{}, on.Choice
		if choice.Image == "" {
			choice.Image = i.Version
		} else {
			trial.Trying = i.Version
		}
		more, err := starts(choice, trial)
		return append(puts, more...), nil, err
	})
}

// addZFS adds the ZFS layer that was built for an image, whose file is in
// the folder from, to every image on the stick with the same Debian system,
// so that the way back has ZFS too.
func (s *Stick) addZFS(ctx context.Context, i Image, l Layer, from string) error {
	return s.change(ctx, func(on OnStick) ([]put, []string, error) {
		puts := []put{s.file(path.Join(layersDir, l.Name()), path.Join(from, l.Name()), l.SHA256, l.Size)}
		for _, have := range on.Images {
			if !sameSystem(have, i) {
				continue
			}
			have = have.With(l)
			desc, err := have.Encode()
			if err != nil {
				return nil, nil, err
			}
			puts = append(puts, content(path.Join(imageDir(have.Version), LayersFile), have.LayersList()),
				content(path.Join(imageDir(have.Version), ManifestFile), desc))
		}
		return puts, nil, nil
	})
}

// room is what is left free on a stick beside an image, for its settings.
const room = 16 << 20

// full reports whether an image only fits on the stick once the one before
// the current one is gone.
func (o OnStick) full(i Image) bool {
	need := int64(room)
	for _, f := range i.Boot {
		need += f.Size
	}
	for _, l := range i.Layers {
		if !o.has(l) {
			need += l.Size
		}
	}
	return o.Choice.Image != "" && o.FreeBytes > 0 && o.FreeBytes < need
}

// has reports whether the stick has a layer. Its name is its checksum, and
// nothing gets that name without having been compared.
func (o OnStick) has(l Layer) bool { return slices.Contains(o.layers, l.Name()) }

// bootFile finds the folder of an image on the stick that starts from the
// same file.
func (o OnStick) bootFile(f File) (string, bool) {
	for _, i := range o.Images {
		if slices.Contains(i.Boot, f) {
			return imageDir(i.Version), true
		}
	}
	return "", false
}

// Lacks lists the files of an image that PutImage needs from elsewhere, by
// the names it looks for them under.
func (o OnStick) Lacks(i Image) []File {
	if current, ok := o.Image(o.Choice.Image); ok && o.full(i) {
		// What only the image before has goes to make room.
		o.Images, o.layers = []Image{current}, nil
		for _, l := range current.Layers {
			o.layers = append(o.layers, l.Name())
		}
	}
	var out []File
	for _, f := range i.Boot {
		if _, ok := o.bootFile(f); !ok {
			out = append(out, f)
		}
	}
	for _, l := range i.Layers {
		if !o.has(l) {
			out = append(out, File{Name: l.Name(), SHA256: l.SHA256, Size: l.Size})
		}
	}
	return out
}

func starts(c Choice, t Trial) ([]put, error) {
	choice, err := c.Render()
	if err != nil {
		return nil, err
	}
	trial, err := t.Render()
	if err != nil {
		return nil, err
	}
	return []put{content(ChoiceFile, choice), content(TrialFile, trial)}, nil
}

// Keep says that an image works, so the stick starts it from now on, with
// the one that was current before it as the way back. Older ones go.
func (s *Stick) Keep(ctx context.Context, version string) error {
	return s.change(ctx, func(on OnStick) ([]put, []string, error) {
		if _, ok := on.Image(version); !ok {
			return nil, nil, fmt.Errorf("image %s on the stick: %w", version, system.ErrNotFound)
		}
		c := on.Choice
		if c.Image != version {
			c = Choice{Image: version, Previous: c.Image}
		} else if on.Trial == (Trial{}) {
			return nil, nil, nil
		}
		puts, err := starts(c, Trial{})
		return puts, on.others(c.Image, c.Previous), err
	})
}

// Forget takes every image off the stick but the one given, which it
// starts.
func (s *Stick) Forget(ctx context.Context, version string) error {
	return s.change(ctx, func(on OnStick) ([]put, []string, error) {
		if _, ok := on.Image(version); !ok {
			return nil, nil, fmt.Errorf("image %s on the stick: %w", version, system.ErrNotFound)
		}
		puts, err := starts(Choice{Image: version}, Trial{})
		return puts, on.others(version), err
	})
}

// others lists what is on the stick for images other than these.
func (o OnStick) others(versions ...string) []string {
	var out, layers []string
	for _, v := range versions {
		if i, ok := o.Image(v); ok {
			for _, l := range i.Layers {
				layers = append(layers, l.Name())
			}
		}
	}
	for _, name := range o.folders {
		if !slices.Contains(versions, name) {
			out = append(out, imageDir(name))
		}
	}
	for _, name := range o.layers {
		if layerNamePattern.MatchString(name) && !slices.Contains(layers, name) {
			out = append(out, path.Join(layersDir, name))
		}
	}
	return out
}

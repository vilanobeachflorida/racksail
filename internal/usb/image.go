package usb

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The kinds of layers an image is made of, from the bottom up. An update
// of Racksail only writes its own.
const (
	LayerDebian   = "debian"
	LayerFirmware = "firmware"
	LayerRacksail = "racksail"
	LayerZFS      = "zfs"
)

var layerKinds = []string{LayerDebian, LayerFirmware, LayerRacksail, LayerZFS}

// The files an image has in its own folder, and the file that describes it.
const (
	KernelFile = "vmlinuz"
	InitrdFile = "initrd"
	// HeadersFile has Debian's packages of the kernel's headers, which a
	// server that uses ZFS compiles its module with. It takes no memory,
	// since it stays on the stick.
	HeadersFile  = "headers"
	ManifestFile = "image.json"
	// LayersFile lists the layers for the boot script, which reads no JSON:
	// a checksum and a name a line, from the bottom up.
	LayersFile = "layers"
)

// Image is a system a stick starts.
type Image struct {
	// Version is Racksail's version and the day the Debian system was
	// built, such as 1.2.3+20261215.
	Version string `json:"version"`
	// Kernel is the release of its kernel, which a ZFS module is built for.
	Kernel string `json:"kernel"`
	// Built is when the Debian system was built.
	Built time.Time `json:"built"`
	// Boot are the kernel, its start files and its headers.
	Boot []File `json:"boot"`
	// Layers are the file systems the system is made of, from the bottom up.
	Layers []Layer `json:"layers"`
}

// File is a file of an image with what it holds.
type File struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Layer is one file system of an image. Images share the layers they have
// in common, so each is kept under its checksum.
type Layer struct {
	Kind   string `json:"kind"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Name is the layer's file name, such as debian-0123456789ab.squashfs.
func (l Layer) Name() string {
	if len(l.SHA256) < 12 {
		return ""
	}
	return l.Kind + "-" + l.SHA256[:12] + ".squashfs"
}

var (
	sha256Pattern    = lazyregexp.New(`^[0-9a-f]{64}$`)
	kernelPattern    = lazyregexp.New(`^[0-9][0-9A-Za-z.+~_-]{1,63}$`)
	layerNamePattern = lazyregexp.New(`^(debian|firmware|racksail|zfs)-[0-9a-f]{12}\.squashfs$`)
)

// maxLayer is more than any layer or start file of an image holds.
const maxLayer = 4<<30 - 1

// Validate checks that the image is one a stick can start, and that
// nothing in it names a file outside its place.
func (i Image) Validate() error {
	if !system.ValidImageVersion(i.Version) || !strings.Contains(i.Version, "+") {
		return fmt.Errorf("image version %q: %w", i.Version, system.ErrInvalid)
	}
	if !kernelPattern.MatchString(i.Kernel) {
		return fmt.Errorf("the kernel %q of image %s: %w", i.Kernel, i.Version, system.ErrInvalid)
	}
	var names []string
	for _, f := range i.Boot {
		if !sha256Pattern.MatchString(f.SHA256) || f.Size <= 0 || f.Size > maxLayer {
			return fmt.Errorf("%s of image %s has no checksum or size: %w", f.Name, i.Version, system.ErrInvalid)
		}
		names = append(names, f.Name)
	}
	if !slices.Equal(names, []string{KernelFile, InitrdFile, HeadersFile}) {
		return fmt.Errorf("image %s has the files %v, not %s, %s and %s: %w", i.Version, names, KernelFile, InitrdFile, HeadersFile, system.ErrInvalid)
	}
	last := -1
	for _, l := range i.Layers {
		at := slices.Index(layerKinds, l.Kind)
		if at <= last {
			return fmt.Errorf("image %s has the layer %q out of order: %w", i.Version, l.Kind, system.ErrInvalid)
		}
		last = at
		if !sha256Pattern.MatchString(l.SHA256) || l.Size <= 0 || l.Size > maxLayer {
			return fmt.Errorf("the layer %s of image %s has no checksum or size: %w", l.Kind, i.Version, system.ErrInvalid)
		}
	}
	for _, kind := range []string{LayerDebian, LayerRacksail} {
		if _, ok := i.Layer(kind); !ok {
			return fmt.Errorf("image %s has no %s layer: %w", i.Version, kind, system.ErrInvalid)
		}
	}
	return nil
}

// Layer returns the image's layer of a kind.
func (i Image) Layer(kind string) (Layer, bool) {
	at := slices.IndexFunc(i.Layers, func(l Layer) bool { return l.Kind == kind })
	if at < 0 {
		return Layer{}, false
	}
	return i.Layers[at], true
}

// With returns the image with a layer added, or put in the place of the
// one of its kind.
func (i Image) With(l Layer) Image {
	layers := slices.DeleteFunc(slices.Clone(i.Layers), func(have Layer) bool { return have.Kind == l.Kind })
	layers = append(layers, l)
	slices.SortFunc(layers, func(a, b Layer) int { return slices.Index(layerKinds, a.Kind) - slices.Index(layerKinds, b.Kind) })
	i.Layers = layers
	return i
}

// Size is what the image takes on a stick that has none of it yet.
func (i Image) Size() int64 {
	var n int64
	for _, f := range i.Boot {
		n += f.Size
	}
	for _, l := range i.Layers {
		n += l.Size
	}
	return n
}

// LayersList renders the list the boot script reads.
func (i Image) LayersList() []byte {
	var b bytes.Buffer
	for _, l := range i.Layers {
		fmt.Fprintf(&b, "%s %s\n", l.SHA256, l.Name())
	}
	return b.Bytes()
}

// ParseImage reads an image's description, which a later version may have
// added to: after a step back, an older one reads it.
func ParseImage(data []byte) (Image, error) {
	var i Image
	if err := json.Unmarshal(data, &i); err != nil {
		return Image{}, fmt.Errorf("reading the image's description: %w", err)
	}
	return i, i.Validate()
}

// Encode renders the image's description.
func (i Image) Encode() ([]byte, error) {
	if err := i.Validate(); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(i, "", "  ")
	return append(data, '\n'), err
}

// RacksailVersion is the version of Racksail in an image.
func RacksailVersion(image string) string {
	v, _, _ := strings.Cut(image, "+")
	return v
}

// DebianDate is the day an image's Debian system was built, as yyyymmdd.
func DebianDate(image string) string {
	_, date, _ := strings.Cut(image, "+")
	return date
}

// The stick's folders. One FAT32 file system holds everything, so any
// computer can read it.
const (
	imagesDir   = "images"
	layersDir   = "layers"
	settingsDir = "settings"
	grubDir     = "boot/grub"
	efiDir      = "EFI/BOOT"
)

func imageDir(version string) string { return path.Join(imagesDir, version) }

// The files GRUB reads: what it starts, which Racksail writes, and the
// block both write, which says whether a new image was tried. It also reads
// local.cfg beside them, a person's own for a serial console or for kernel
// settings their machine needs, which Racksail never writes.
const (
	grubConfigFile = grubDir + "/grub.cfg"
	ChoiceFile     = grubDir + "/image.cfg"
	TrialFile      = grubDir + "/grubenv"
)

// Choice is what GRUB starts: the current image, and the one before it,
// which its menu offers and which it goes back to.
type Choice struct {
	Image    string `json:"image"`
	Previous string `json:"previous,omitempty"`
}

// Render writes the choice as GRUB reads it.
func (c Choice) Render() ([]byte, error) {
	if !system.ValidImageVersion(c.Image) || c.Previous != "" && !system.ValidImageVersion(c.Previous) {
		return nil, fmt.Errorf("starting image %q with %q before it: %w", c.Image, c.Previous, system.ErrInvalid)
	}
	return fmt.Appendf(nil, "# Written by Racksail: the image this stick starts, and the one before it.\nset image=%s\nset previous=%s\n", c.Image, c.Previous), nil
}

// ParseChoice reads what Render wrote.
func ParseChoice(data []byte) (Choice, error) {
	var c Choice
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "set image="); ok {
			c.Image = v
		}
		if v, ok := strings.CutPrefix(sc.Text(), "set previous="); ok {
			c.Previous = v
		}
	}
	if _, err := c.Render(); err != nil {
		return Choice{}, err
	}
	return c, sc.Err()
}

// Start is what grub.cfg does when nobody touches its menu: the image it
// starts, and what it writes back.
func (c Choice) Start(t Trial) (image string, after Trial) {
	switch {
	case t.Trying == "":
		return c.Image, t
	case t.Tried == t.Trying:
		return c.Image, Trial{Failed: t.Trying}
	}
	t.Tried = t.Trying
	return t.Trying, t
}

// GRUB's environment block: a fixed 1024 bytes that GRUB itself changes in
// place, before any system runs.
const (
	grubEnvSize   = 1024
	grubEnvHeader = "# GRUB Environment Block\n"
)

// Trial is how the start of a new image went, as GRUB and Racksail note it
// in GRUB's environment block. GRUB starts the image in Trying once and
// notes it in Tried first; when it comes by again and nobody took Trying
// out, the image didn't prove itself, so it goes in Failed and GRUB starts
// the one it started before.
type Trial struct {
	Trying string
	Tried  string
	Failed string
}

// Render writes the block.
func (t Trial) Render() ([]byte, error) {
	b := []byte(grubEnvHeader)
	for _, kv := range [][2]string{{"trying", t.Trying}, {"tried", t.Tried}, {"failed", t.Failed}} {
		if kv[1] == "" {
			continue
		}
		if !system.ValidImageVersion(kv[1]) {
			return nil, fmt.Errorf("GRUB's %s is %q: %w", kv[0], kv[1], system.ErrInvalid)
		}
		b = fmt.Appendf(b, "%s=%s\n", kv[0], kv[1])
	}
	if len(b) > grubEnvSize {
		return nil, errors.New("GRUB's environment block is full")
	}
	return append(b, bytes.Repeat([]byte{'#'}, grubEnvSize-len(b))...), nil
}

// ParseTrial reads the block. One GRUB can't read either holds nothing.
func ParseTrial(data []byte) Trial {
	var t Trial
	rest, ok := bytes.CutPrefix(data, []byte(grubEnvHeader))
	if len(data) != grubEnvSize || !ok {
		return t
	}
	for line := range strings.SplitSeq(string(rest), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || !system.ValidImageVersion(v) {
			continue
		}
		switch k {
		case "trying":
			t.Trying = v
		case "tried":
			t.Tried = v
		case "failed":
			t.Failed = v
		}
	}
	return t
}

// Named is the name settings are kept under: their number, which grows with
// every change, and the start of their checksum, which the boot script
// compares before it uses them. Where the stick and the data pool disagree,
// the higher number is the newer.
func Named(number int, packed []byte) string {
	return fmt.Sprintf("%06d-%s.tar", number, checksum(packed)[:16])
}

var settingsPattern = lazyregexp.New(`^([0-9]{6})-([0-9a-f]{16})\.tar$`)

// settingsNumber reads a settings file's number and the start of its
// checksum off its name.
func settingsNumber(name string) (int, string, bool) {
	m := settingsPattern.FindStringSubmatch(name)
	if m == nil {
		return 0, "", false
	}
	n, err := strconv.Atoi(m[1])
	return n, m[2], err == nil
}

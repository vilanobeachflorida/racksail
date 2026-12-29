package usb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// RunDir holds what a server that runs from a stick has mounted, and what
// its start found. Everything in it is gone with the memory it is in.
const (
	RunDir = "/run/racksail-usb"
	// StickDir is where the stick is mounted while something uses it.
	StickDir = RunDir + "/stick"
	lockFile = RunDir + "/stick.lock"
)

// lockAt is lockFile, unless a test has no /run.
var lockAt = lockFile

// stickOptions mount the stick for root alone. FAT has no owners, so
// changes of them are passed over in silence.
var stickOptions = []string{"noatime", "nosuid", "nodev", "noexec", "umask=0077", "quiet", "errors=remount-ro"}

// ErrNoStick says the stick isn't plugged in.
var ErrNoStick = errors.New("the USB stick isn't plugged in")

// Stick is the stick a server runs from, or one being made. It is only
// mounted while something reads or writes it, so that it can be pulled out
// at any other time.
type Stick struct {
	sys *system.Backend
	// device is the stick's file system, dir where it is mounted and lock
	// the file that keeps two programs from writing at once.
	device, dir, lock string
}

// Open returns the stick whose file system has the UUID.
func Open(sys *system.Backend, uuid string) (*Stick, error) {
	if !system.ValidStickUUID(uuid) {
		return nil, fmt.Errorf("the stick %q: %w", uuid, system.ErrInvalid)
	}
	return &Stick{sys: sys, device: path.Join(system.DiskByUUIDDir, uuid), dir: StickDir, lock: lockAt}, nil
}

// Present reports whether the stick is plugged in. A look that fails, or
// is cut short, doesn't make it one that was pulled out.
func (s *Stick) Present(ctx context.Context) bool {
	_, err := s.sys.Files.Stat(ctx, s.device)
	return !errors.Is(err, system.ErrNotFound)
}

// OnStick is what a stick holds.
type OnStick struct {
	Choice Choice
	Trial  Trial
	// Images are the images it can start, the newest first.
	Images []Image
	// Settings is the name of the newest settings, empty on a new stick.
	Settings string
	// Free is the room left on it.
	FreeBytes int64
	SizeBytes int64

	settings []string
	layers   []string
	// folders are the images' folders, those of images that were only half
	// written included, and leftovers are files whose writing was cut off.
	folders   []string
	leftovers []string
}

// Image returns an image the stick has.
func (o OnStick) Image(version string) (Image, bool) {
	i := slices.IndexFunc(o.Images, func(i Image) bool { return i.Version == version })
	if i < 0 {
		return Image{}, false
	}
	return o.Images[i], true
}

// with mounts the stick for as long as do runs.
func (s *Stick) with(ctx context.Context, option string, do func() error) error {
	// A stick that something wouldn't let go of last time is still mounted,
	// even if it was pulled out since, and nothing else can be mounted there.
	mounts, err := s.sys.Mounts.List(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(mounts, func(m system.Mount) bool { return m.Target == s.dir }) {
		if err := s.letGo(ctx); err != nil {
			return err
		}
	}
	if _, err := s.sys.Files.Stat(ctx, s.device); errors.Is(err, system.ErrNotFound) {
		return ErrNoStick
	}
	if err := mkdirAll(ctx, s.sys.Files, s.dir); err != nil {
		return err
	}
	mount := system.Mount{Source: s.device, Target: s.dir, FSType: "vfat", Options: append([]string{option}, stickOptions...)}
	if err := s.sys.Mounts.Mount(ctx, mount); err != nil {
		return fmt.Errorf("reading the USB stick: %w", err)
	}
	err = do()
	// Unmounting writes everything out, so it matters as much as the rest,
	// and has to happen even when the caller has given up.
	return errors.Join(err, s.letGo(context.WithoutCancel(ctx)))
}

func (s *Stick) letGo(ctx context.Context) error {
	if err := s.sys.Mounts.Unmount(ctx, s.dir); err != nil {
		return fmt.Errorf("letting go of the USB stick: %w", err)
	}
	return nil
}

// locked runs do while no other program uses the stick.
func (s *Stick) locked(ctx context.Context, do func() error) error {
	return locked(ctx, s.sys, s.lock, "the USB stick", do)
}

// simulated has a channel with room for one for each lock file that a
// simulated machine would have, since nothing but this process uses those.
var simulated sync.Map

// locked runs do while no other program has the lock file, which stands for
// what it names. An empty one is for nothing anyone else could use.
func locked(ctx context.Context, sys *system.Backend, lock, what string, do func() error) error {
	if lock == "" {
		return do()
	}
	if sys.Name == "sim" {
		turn, _ := simulated.LoadOrStore(lock, make(chan struct{}, 1))
		turns := turn.(chan struct{})
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", what, ctx.Err())
		case turns <- struct{}{}:
		}
		defer func() { <-turns }()
		return do()
	}
	if err := mkdirAll(ctx, sys.Files, path.Dir(lock)); err != nil {
		return err
	}
	fd, err := syscall.Open(lock, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("opening %s: %w", lock, err)
	}
	defer syscall.Close(fd)
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return fmt.Errorf("waiting for %s: %w", what, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", what, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	return do()
}

func (s *Stick) path(name string) string { return path.Join(s.dir, name) }

// Read says what the stick holds.
func (s *Stick) Read(ctx context.Context) (OnStick, error) {
	var on OnStick
	err := s.locked(ctx, func() error {
		return s.with(ctx, "ro", func() error {
			var err error
			on, err = s.read(ctx)
			return err
		})
	})
	return on, err
}

func (s *Stick) read(ctx context.Context) (OnStick, error) {
	var on OnStick
	files := s.sys.Files
	// A new stick has none yet.
	data, err := files.ReadFile(ctx, s.path(ChoiceFile), 64<<10)
	if err == nil {
		on.Choice, err = ParseChoice(data)
	}
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return on, fmt.Errorf("finding what the stick starts: %w", err)
	}
	if data, err = files.ReadFile(ctx, s.path(TrialFile), 64<<10); err == nil {
		on.Trial = ParseTrial(data)
	} else if !errors.Is(err, system.ErrNotFound) {
		return on, err
	}
	if on.folders, err = s.names(ctx, imagesDir); err != nil {
		return on, err
	}
	for _, name := range on.folders {
		// An image that was only half written has no description.
		data, err := files.ReadFile(ctx, s.path(path.Join(imageDir(name), ManifestFile)), 1<<20)
		if errors.Is(err, system.ErrNotFound) {
			continue
		}
		if err != nil {
			return on, err
		}
		if i, err := ParseImage(data); err == nil && i.Version == name {
			on.Images = append(on.Images, i)
		}
	}
	slices.SortFunc(on.Images, func(a, b Image) int { return b.Built.Compare(a.Built) })
	if on.layers, err = s.names(ctx, layersDir); err != nil {
		return on, err
	}
	found, err := s.names(ctx, settingsDir)
	if err != nil {
		return on, err
	}
	for _, name := range found {
		if _, _, ok := settingsNumber(name); ok {
			on.settings = append(on.settings, name)
		}
	}
	slices.Sort(on.settings)
	slices.Reverse(on.settings)
	if len(on.settings) > 0 {
		on.Settings = on.settings[0]
	}
	for _, dir := range append([]string{grubDir, efiDir, layersDir, settingsDir}, prefixed(imagesDir, on.folders)...) {
		names, err := s.names(ctx, dir)
		if err != nil {
			return on, err
		}
		for _, name := range names {
			if strings.HasSuffix(name, half) {
				on.leftovers = append(on.leftovers, path.Join(dir, name))
			}
		}
	}
	if u, err := s.sys.Mounts.Usage(ctx, s.dir); err == nil {
		on.FreeBytes, on.SizeBytes = u.FreeBytes, u.SizeBytes
	}
	return on, nil
}

func prefixed(dir string, names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = path.Join(dir, name)
	}
	return out
}

// names lists a folder of the stick, which may not be there yet.
func (s *Stick) names(ctx context.Context, dir string) ([]string, error) {
	list, err := s.sys.Files.ReadDir(ctx, s.path(dir))
	if errors.Is(err, system.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing %s on the stick: %w", dir, err)
	}
	out := make([]string, 0, len(list))
	for _, f := range list {
		out = append(out, path.Base(f.Path))
	}
	slices.Sort(out)
	return out, nil
}

// put is a file to put on the stick.
type put struct {
	name   string
	sha256 string
	size   int64
	open   func(ctx context.Context) (io.ReadCloser, error)
}

// content is a put of data.
func content(name string, data []byte) put {
	return put{name: name, sha256: checksum(data), size: int64(len(data)), open: func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(string(data))), nil
	}}
}

// half ends the names of files that aren't checked yet.
const half = ".new"

// change puts files on the stick and takes others off, as one step of plan
// that has seen what is on it. Each file is written under another name
// first. Then the stick is mounted anew, so that reading back reads the
// stick and not the memory the files were written from, and only files that
// hold what they should take their places, in their order. Whatever goes
// wrong before that leaves the stick as it was.
func (s *Stick) change(ctx context.Context, plan func(on OnStick) (puts []put, remove []string, err error)) error {
	return s.locked(ctx, func() error {
		var puts []put
		var remove []string
		err := s.with(ctx, "rw", func() error {
			on, err := s.read(ctx)
			if err != nil {
				return err
			}
			if puts, remove, err = plan(on); err != nil || len(puts) == 0 {
				return err
			}
			for _, name := range on.leftovers {
				if err := s.sys.Files.Remove(ctx, s.path(name)); err != nil {
					return fmt.Errorf("clearing %s off the stick: %w", name, err)
				}
			}
			if err := s.write(ctx, puts); err != nil {
				s.drop(ctx, puts)
				return err
			}
			return nil
		})
		if err != nil || len(puts)+len(remove) == 0 {
			return err
		}
		return s.with(ctx, "rw", func() error {
			for _, p := range puts {
				if err := s.compare(ctx, p); err != nil {
					s.drop(ctx, puts)
					return err
				}
			}
			for _, p := range puts {
				if err := s.sys.Files.Rename(ctx, s.path(p.name+half), s.path(p.name)); err != nil {
					return fmt.Errorf("putting %s in its place on the stick: %w", p.name, err)
				}
			}
			for _, name := range remove {
				if err := s.sys.Files.RemoveAll(ctx, s.path(name)); err != nil && !errors.Is(err, system.ErrNotFound) {
					return fmt.Errorf("taking %s off the stick: %w", name, err)
				}
			}
			return nil
		})
	})
}

func (s *Stick) write(ctx context.Context, puts []put) error {
	var need int64
	for _, p := range puts {
		need += p.size
	}
	// What the file system needs for itself is a small part of a file.
	if u, err := s.sys.Mounts.Usage(ctx, s.dir); err == nil && u.FreeBytes < need+need/64+1<<20 {
		return fmt.Errorf("the stick has %d MB free, and %d MB are needed", u.FreeBytes>>20, need>>20)
	}
	for _, p := range puts {
		if err := mkdirAll(ctx, s.sys.Files, path.Dir(s.path(p.name))); err != nil {
			return err
		}
		in, err := p.open(ctx)
		if err != nil {
			return fmt.Errorf("reading %s to put it on the stick: %w", p.name, err)
		}
		err = s.sys.Files.WriteFrom(ctx, s.path(p.name+half), in, 0o600, system.Owner{})
		in.Close()
		if err != nil {
			return fmt.Errorf("writing %s to the stick: %w", p.name, err)
		}
	}
	return nil
}

// compare checks that a file just written can be read back as it was.
func (s *Stick) compare(ctx context.Context, p put) error {
	in, err := s.sys.Files.Open(ctx, s.path(p.name+half))
	if err != nil {
		return fmt.Errorf("reading %s back from the stick: %w", p.name, err)
	}
	defer in.Close()
	h := sha256.New()
	if _, err := io.Copy(h, in); err != nil {
		return fmt.Errorf("reading %s back from the stick: %w", p.name, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != p.sha256 {
		return fmt.Errorf("%s came back from the stick as something else, so the stick may be failing: %w", p.name, errDamaged)
	}
	return nil
}

// errDamaged marks files that don't hold what they should.
var errDamaged = errors.New("the checksum doesn't match")

// take copies a file of one of the stick's images off it, and checks it.
func (s *Stick) take(ctx context.Context, f File, to string) error {
	return s.locked(ctx, func() error {
		return s.with(ctx, "ro", func() error {
			from := path.Join(layersDir, f.Name)
			if !layerNamePattern.MatchString(f.Name) {
				on, err := s.read(ctx)
				if err != nil {
					return err
				}
				dir, ok := on.bootFile(f)
				if !ok {
					return fmt.Errorf("%s on the stick: %w", f.Name, system.ErrNotFound)
				}
				from = path.Join(dir, f.Name)
			}
			in, err := s.sys.Files.Open(ctx, s.path(from))
			if err != nil {
				return fmt.Errorf("reading %s off the stick: %w", f.Name, err)
			}
			defer in.Close()
			h := sha256.New()
			if err := s.sys.Files.WriteFrom(ctx, to, io.TeeReader(in, h), 0o600, system.Owner{}); err != nil {
				return fmt.Errorf("copying %s off the stick: %w", f.Name, err)
			}
			if got := hex.EncodeToString(h.Sum(nil)); got != f.SHA256 {
				return fmt.Errorf("%s on the stick isn't what was written there, so the stick may be failing: %w", f.Name, errDamaged)
			}
			return nil
		})
	})
}

// drop removes what a change that failed wrote.
func (s *Stick) drop(ctx context.Context, puts []put) {
	ctx = context.WithoutCancel(ctx)
	for _, p := range puts {
		_ = s.sys.Files.Remove(ctx, s.path(p.name+half))
	}
}

// PutSettings writes settings to the stick under the name Named gave them,
// and keeps the ones before them.
func (s *Stick) PutSettings(ctx context.Context, name string, packed []byte) error {
	if _, sum, ok := settingsNumber(name); !ok || !strings.HasPrefix(checksum(packed), sum) {
		return fmt.Errorf("the settings %q: %w", name, system.ErrInvalid)
	}
	return s.change(ctx, func(on OnStick) ([]put, []string, error) {
		var remove []string
		kept := false
		for _, have := range on.settings {
			switch {
			case have == name && s.holds(ctx, name, packed):
				return nil, nil, nil
			case have == name:
			case !kept:
				kept = true
			default:
				remove = append(remove, path.Join(settingsDir, have))
			}
		}
		return []put{content(path.Join(settingsDir, name), packed)}, remove, nil
	})
}

// holds reports whether a settings file on the stick is still whole.
func (s *Stick) holds(ctx context.Context, name string, packed []byte) bool {
	data, err := s.sys.Files.ReadFile(ctx, s.path(path.Join(settingsDir, name)), maxSettings)
	return err == nil && bytes.Equal(data, packed)
}

// Settings reads the newest settings on the stick that are whole, with
// their name.
func (s *Stick) Settings(ctx context.Context) (name string, packed []byte, err error) {
	err = s.locked(ctx, func() error {
		return s.with(ctx, "ro", func() error {
			name, packed, err = newestSettings(ctx, s.sys.Files, s.path(settingsDir))
			return err
		})
	})
	return name, packed, err
}

// newestSettings finds the newest settings in a folder that are whole; with
// none, the name is empty.
func newestSettings(ctx context.Context, files system.Files, dir string) (name string, packed []byte, err error) {
	list, err := files.ReadDir(ctx, dir)
	if errors.Is(err, system.ErrNotFound) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	var names []string
	for _, f := range list {
		if _, _, ok := settingsNumber(path.Base(f.Path)); ok {
			names = append(names, path.Base(f.Path))
		}
	}
	slices.Sort(names)
	for _, name := range slices.Backward(names) {
		data, err := files.ReadFile(ctx, path.Join(dir, name), maxSettings)
		if _, sum, _ := settingsNumber(name); err == nil && strings.HasPrefix(checksum(data), sum) {
			return name, data, nil
		}
	}
	return "", nil, nil
}

// mkdirAll makes a folder and those above it.
func mkdirAll(ctx context.Context, files system.Files, dir string) error {
	// Only what is missing is made: any other error, such as that of a call
	// that is over, is as true of the folder above.
	if _, err := files.Stat(ctx, dir); !errors.Is(err, system.ErrNotFound) {
		return err
	}
	if err := mkdirAll(ctx, files, path.Dir(dir)); err != nil {
		return err
	}
	if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

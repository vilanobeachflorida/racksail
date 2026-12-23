package usb

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

const progMksquashfs = "/usr/bin/mksquashfs"

// squashOptions are those the image's own layers are packed with, and
// limits that leave a small server room for its work meanwhile.
var squashOptions = []string{"-comp", "zstd", "-Xcompression-level", "19", "-b", "1M", "-noappend", "-no-progress", "-quiet", "-xattrs-exclude", "^system.", "-all-root", "-processors", "2", "-mem", "256M"}

// keepImageFile is there while the stick doesn't know yet that the image
// the server runs has proved itself.
const keepImageFile = RunDir + "/keep-image"

// ProveImage says that the image the server tries works: the stick starts
// it from now on, with the one before it as the way back. The stick also
// gets the GRUB and shim that came with it. While the stick is pulled out
// the data pool knows, and Keep tells the stick once it is back; the error
// is ErrNoStick then.
func ProveImage(ctx context.Context, sys *system.Backend) error {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	if !ok || !st.Trial {
		return nil
	}
	if st.Phase != PhaseReady {
		return ErrNoData
	}
	rec, err := ReadRecord(ctx, sys.Files)
	if err != nil {
		return err
	}
	rec.Works, rec.WentBack = st.Image, nil
	// The program that stood in for the Racksail of the image before isn't
	// needed any more when this one has it.
	if rec.Program != nil && !rec.Program.standsIn(st) {
		rec.Program = nil
	}
	if err := writeRecord(ctx, sys.Files, rec); err != nil {
		return err
	}
	if err := dropPrograms(ctx, sys, rec); err != nil {
		return err
	}
	if err := sys.Files.WriteFile(ctx, keepImageFile, nil, 0o644, system.Owner{}); err != nil {
		return err
	}
	st.Trial = false
	if err := writeState(ctx, sys.Files, st); err != nil {
		return err
	}
	if err := removeAll(ctx, sys.Files, ProvingFile); err != nil {
		return err
	}
	return lacking(ctx, sys.Files, keepImage(ctx, sys, st))
}

// keepImage tells the stick what ProveImage couldn't.
func keepImage(ctx context.Context, sys *system.Backend, st State) error {
	if _, err := sys.Files.Stat(ctx, keepImageFile); errors.Is(err, system.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	if err := stick.Keep(ctx, st.Image); err != nil {
		return err
	}
	// What starts the images is the one thing on the stick that can't be
	// tried first, so it only comes from an image that works.
	if err := stick.PutStart(ctx); err != nil {
		return err
	}
	return removeAll(ctx, sys.Files, keepImageFile)
}

// NoteProblem keeps what still speaks against the image the server tries,
// for RejectImage.
func NoteProblem(ctx context.Context, files system.Files, problem string) error {
	if _, err := files.Stat(ctx, ProvingFile); errors.Is(err, system.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	return files.WriteFile(ctx, ProvingFile, []byte(problem+"\n"), 0o644, system.Owner{})
}

// RejectImage gives up on the image the server tries, for the reason given
// and whatever NoteProblem was told last. The server has to restart, and
// starts the image before.
func RejectImage(ctx context.Context, sys *system.Backend, reason string) error {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil || !ok || !st.Trial || st.Phase != PhaseReady {
		return err
	}
	if raw, err := sys.Files.ReadFile(ctx, ProvingFile, 64<<10); err == nil {
		if problem := strings.TrimSpace(string(raw)); problem != "" {
			reason += ": " + problem
		}
	}
	return note(ctx, sys.Files, func(r *Record) { r.WentBack = &WentBack{Image: st.Image, Reason: reason} })
}

// GoBack has the stick start the image before the one the server runs, and
// returns its version. The server has to restart for it.
func GoBack(ctx context.Context, sys *system.Backend) (string, error) {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil {
		return "", err
	}
	if !ok || st.Phase != PhaseReady {
		return "", ErrNoData
	}
	if st.Previous == "" {
		return "", fmt.Errorf("an image before %s: %w", st.Image, system.ErrNotFound)
	}
	if st.Chosen {
		// The next start does that by itself.
		return st.Previous, nil
	}
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return "", err
	}
	if err := canRead(ctx, stick, *st.Pool, st.Previous); err != nil {
		return "", err
	}
	if err := stick.Start(ctx, st.Previous); err != nil {
		return "", err
	}
	// A Racksail that was updated without a restart goes with the image.
	return st.Previous, note(ctx, sys.Files, func(r *Record) {
		r.Works, r.Program, r.WentBack = st.Previous, nil, &WentBack{Image: st.Image, ByHand: true}
	})
}

// ErrNoZFS says that an image can't bring up the pool with the server's
// data.
var ErrNoZFS = errors.New("the server's data is on a ZFS pool, and the image has no ZFS")

// canRead refuses an image that can't read the pool with the server's data.
func canRead(ctx context.Context, stick *Stick, p Pool, image string) error {
	if p.Type != PoolZFS {
		return nil
	}
	on, err := stick.Read(ctx)
	if err != nil {
		return err
	}
	if i, ok := on.Image(image); ok {
		if _, ok := i.Layer(LayerZFS); !ok {
			return fmt.Errorf("going back to the image %s: %w", image, ErrNoZFS)
		}
	}
	return nil
}

// Stay has the stick start the image the server runs from now on, which
// someone picked in its menu. The panel goes on with the settings it has.
func Stay(ctx context.Context, sys *system.Backend) error {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	if !ok || st.Phase != PhaseReady {
		return ErrNoData
	}
	if !st.Chosen {
		return nil
	}
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	if err := stick.Start(ctx, st.Image); err != nil {
		return err
	}
	if err := note(ctx, sys.Files, func(r *Record) {
		r.Works, r.Resume, r.Program, r.WentBack = st.Image, "", nil, &WentBack{Image: st.Previous, ByHand: true}
	}); err != nil {
		return err
	}
	st.Chosen = false
	return errors.Join(writeState(ctx, sys.Files, st), removeAll(ctx, sys.Files, nextFile))
}

// Start has the stick start an image it has from now on, with the one it
// started until now as the way back.
func (s *Stick) Start(ctx context.Context, version string) error {
	return s.change(ctx, func(on OnStick) ([]put, []string, error) {
		if _, ok := on.Image(version); !ok {
			return nil, nil, fmt.Errorf("image %s on the stick: %w", version, system.ErrNotFound)
		}
		c := on.Choice
		if c.Image != version {
			c = Choice{Image: version, Previous: c.Image}
		}
		puts, err := starts(c, Trial{})
		return puts, nil, err
	})
}

// Try has the stick try an image it has at its next start.
func (s *Stick) Try(ctx context.Context, version string) error {
	return s.change(ctx, func(on OnStick) ([]put, []string, error) {
		if _, ok := on.Image(version); !ok {
			return nil, nil, fmt.Errorf("image %s on the stick: %w", version, system.ErrNotFound)
		}
		puts, err := starts(on.Choice, Trial{Trying: version})
		return puts, nil, err
	})
}

// Leave has the stick not try an image after all, and takes it off again.
func (s *Stick) Leave(ctx context.Context, version string) error {
	return s.change(ctx, func(on OnStick) ([]put, []string, error) {
		if on.Trial.Trying != version {
			return nil, nil, nil
		}
		others := make([]string, 0, len(on.Images))
		for _, i := range on.Images {
			if i.Version != version {
				others = append(others, i.Version)
			}
		}
		puts, err := starts(on.Choice, Trial{})
		return puts, on.others(others...), err
	})
}

// keepProgram puts the Racksail that a server was updated to without a
// restart on the stick, as an image to try at the next start: the newest
// one the stick has, with another Racksail in it.
func keepProgram(ctx context.Context, sys *system.Backend, st State) error {
	rec, err := ReadRecord(ctx, sys.Files)
	if err != nil {
		return err
	}
	p := rec.Program
	if p == nil || !p.Proved || !p.standsIn(st) {
		return nil
	}
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	on, err := stick.Read(ctx)
	if err != nil {
		return err
	}
	base, ok := on.Image(on.Trial.Trying)
	if !ok {
		if base, ok = on.Image(st.Image); !ok {
			return fmt.Errorf("image %s on the stick: %w", st.Image, system.ErrNotFound)
		}
	}
	if olderThan(p.Version, RacksailVersion(base.Version)) {
		// The image that waits has a newer one still.
		return nil
	}
	version := p.Version + "+" + DebianDate(base.Version)
	if version == base.Version || version == on.Choice.Image || rec.WentBack != nil && rec.WentBack.Image == version {
		return nil
	}
	if _, ok := on.Image(version); ok {
		err = stick.Try(ctx, version)
	} else {
		err = putProgram(ctx, sys, stick, *p, base, version)
	}
	if err != nil {
		return err
	}
	if err := noteNext(ctx, sys, stick, version); err != nil {
		return err
	}
	// It may have been rolled back while it was packed.
	if rec, err = ReadRecord(ctx, sys.Files); err != nil || rec.WentBack == nil || rec.WentBack.Image != version {
		return err
	}
	return errors.Join(stick.Leave(ctx, version), removeAll(ctx, sys.Files, nextFile))
}

// putProgram makes an image of another one with a program in the place of
// its Racksail, and puts it on the stick.
func putProgram(ctx context.Context, sys *system.Backend, stick *Stick, p Program, base Image, version string) error {
	dir := path.Join(DataDir, programsName, "layer")
	if err := removeAll(ctx, sys.Files, dir); err != nil {
		return err
	}
	defer func() { _ = removeAll(context.WithoutCancel(ctx), sys.Files, dir) }()
	if err := sys.Files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil {
		return err
	}
	root, packed := path.Join(dir, "root"), path.Join(dir, LayerRacksail+".squashfs")
	if _, err := run(ctx, sys, p.path(), "usb", "layer", root); err != nil {
		return fmt.Errorf("writing out what Racksail %s is made of: %w", p.Version, err)
	}
	if _, err := run(ctx, sys, progMksquashfs, append([]string{root, packed}, squashOptions...)...); err != nil {
		return fmt.Errorf("packing Racksail %s for the stick: %w", p.Version, err)
	}
	sum, size, err := sumFile(ctx, sys.Files, packed)
	if err != nil {
		return err
	}
	l := Layer{Kind: LayerRacksail, SHA256: sum, Size: size}
	if err := sys.Files.Rename(ctx, packed, path.Join(dir, l.Name())); err != nil {
		return err
	}
	next := base.With(l)
	next.Version = version
	return stick.PutImage(ctx, next, dir)
}

// nextFile names the image the next start tries.
const nextFile = RunDir + "/next"

// Next returns the image the next start tries, empty when it starts the
// same one. A server needs that start when the image has a newer Debian
// system: a newer Racksail runs already.
func Next(ctx context.Context, files system.Files) (version string, needed bool, err error) {
	raw, err := files.ReadFile(ctx, nextFile, 256)
	if errors.Is(err, system.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	version = strings.TrimSpace(string(raw))
	st, ok, err := ReadState(ctx, files)
	return version, ok && DebianDate(st.Image) != DebianDate(version), err
}

// leaveImageFile names an image the stick has, or is about to get, and
// doesn't know yet that it isn't to be tried.
const leaveImageFile = RunDir + "/leave-image"

// RollBack says that a Racksail the server was updated to without a restart
// goes again, so the stick isn't to try it at the next start either. While
// the stick is pulled out the data pool knows, and Keep tells the stick once
// it is back; the error is ErrNoStick then.
func RollBack(ctx context.Context, sys *system.Backend, version string) error {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil || !ok || st.Phase != PhaseReady {
		return err
	}
	image, err := imageWith(ctx, sys.Files, st, version)
	if err != nil || image == st.Image {
		return err
	}
	if err := note(ctx, sys.Files, func(r *Record) { r.WentBack = &WentBack{Image: image, ByHand: true} }); err != nil {
		return err
	}
	if err := sys.Files.WriteFile(ctx, leaveImageFile, []byte(image+"\n"), 0o644, system.Owner{}); err != nil {
		return err
	}
	return lacking(ctx, sys.Files, leaveImage(ctx, sys, st))
}

// imageWith is the image the stick gets once a version of Racksail that the
// server was updated to works: the one that waits for the next start, or
// the one that runs, with that Racksail in it.
func imageWith(ctx context.Context, files system.Files, st State, version string) (string, error) {
	next, _, err := Next(ctx, files)
	return version + "+" + DebianDate(cmp.Or(next, st.Image)), err
}

// leaveImage tells the stick what RollBack couldn't.
func leaveImage(ctx context.Context, sys *system.Backend, st State) error {
	raw, err := sys.Files.ReadFile(ctx, leaveImageFile, 256)
	if errors.Is(err, system.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	image := strings.TrimSpace(string(raw))
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	if err := stick.Leave(ctx, image); err != nil {
		return err
	}
	if next, _, err := Next(ctx, sys.Files); err != nil {
		return err
	} else if next == image {
		if err := removeAll(ctx, sys.Files, nextFile); err != nil {
			return err
		}
	}
	return removeAll(ctx, sys.Files, leaveImageFile)
}

// Offer puts an image on the stick, whose files are in from as far as the
// stick lacks them, and has the next start try it, whatever became of it
// before. On a server with ZFS the image gets that first, compiled for its
// kernel, which takes a few minutes.
func Offer(ctx context.Context, sys *system.Backend, i Image, from string, log func(string)) error {
	st, ok, err := ReadState(ctx, sys.Files)
	switch {
	case err != nil:
		return err
	case !ok || st.Phase != PhaseReady:
		return ErrNoData
	case st.Trial:
		return fmt.Errorf("the server is still trying the image %s", st.Image)
	}
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	// Someone may want the very image that the stick was to leave while it
	// was away.
	if err := leaveImage(ctx, sys, st); err != nil {
		return err
	}
	err = withZFS(ctx, sys, stick, st, i, from, log, func(i Image, from ...string) error {
		log("writing the image " + i.Version + " to the stick")
		if err := stick.PutImage(ctx, i, from...); err != nil {
			return fmt.Errorf("writing the image %s to the stick: %w", i.Version, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Someone wants the one that the server went back from once more.
	err = note(ctx, sys.Files, func(r *Record) {
		if r.WentBack != nil && r.WentBack.Image == i.Version {
			r.WentBack = nil
		}
	})
	return errors.Join(err, noteNext(ctx, sys, stick, i.Version))
}

// noteNext notes which image the next start tries, and whether the one
// before had to make room for it on the stick.
func noteNext(ctx context.Context, sys *system.Backend, stick *Stick, version string) error {
	if err := sys.Files.WriteFile(ctx, nextFile, []byte(version+"\n"), 0o644, system.Owner{}); err != nil {
		return err
	}
	on, err := stick.Read(ctx)
	if err != nil {
		return err
	}
	st, _, err := ReadState(ctx, sys.Files)
	if _, ok := on.Image(st.Previous); err != nil || ok || st.Previous == "" {
		return err
	}
	st.Previous = ""
	return writeState(ctx, sys.Files, st)
}

// Downloads is the folder on the data pool for the files of an image on
// their way to the stick.
const Downloads = DataDir + "/images"

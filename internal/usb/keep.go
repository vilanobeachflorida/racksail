package usb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// onStickFile names the settings the stick has: the ones the server was
// started with, as the boot script notes, or the ones written since.
const onStickFile = RunDir + "/on-stick"

// pendingFile is there while the stick lacks something the server has.
const pendingFile = RunDir + "/pending"

// Keep brings the stick up to date with the server: its users and settings,
// which go to the data pool too, the image that proved itself, the one that
// isn't to be tried any more, and the Racksail the server was updated to
// without a restart. The stick is left alone unless it lacks something. On a
// server whose data has no place yet there is nothing to keep, since it
// forgets everything when it stops.
//
// With the stick pulled out, ErrNoStick says so and Pending too, until Keep
// runs again with the stick back.
func Keep(ctx context.Context, sys *system.Backend) error {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil || !ok {
		return err
	}
	// Without the data pool, the users here are only those the stick knows,
	// so its settings are as good as they get.
	if st.Phase == PhaseWaiting {
		return nil
	}
	steps := []func(context.Context, *system.Backend, State) error{keepServer}
	if st.Phase == PhaseReady {
		// Packing a program takes a while. Nothing says what changed
		// meanwhile once this is done, so it looks again.
		steps = append(steps, keepImage, leaveImage, keepProgram, keepServer)
	}
	for _, step := range steps {
		if err = step(ctx, sys, st); err != nil {
			break
		}
	}
	return lacking(ctx, sys.Files, err)
}

// lacking notes whether the stick lacks something, which the error of
// writing to it says.
func lacking(ctx context.Context, files system.Files, err error) error {
	if err != nil {
		return errors.Join(err, files.WriteFile(ctx, pendingFile, nil, 0o644, system.Owner{}))
	}
	return removeAll(ctx, files, pendingFile)
}

// keepServer keeps the server's users and settings.
func keepServer(ctx context.Context, sys *system.Backend, st State) error {
	if _, err := sys.Files.Stat(ctx, ConfigFile); errors.Is(err, system.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if st.Phase == PhaseReady {
		if err := keepAccounts(ctx, sys, DataDir); err != nil {
			return err
		}
	}
	onStick, err := readName(ctx, sys.Files)
	if err != nil {
		return err
	}
	entries, err := Collect(ctx, sys.Files)
	if err != nil {
		return err
	}
	packed, err := Pack(entries)
	if err != nil {
		return err
	}
	newest, _, _ := settingsNumber(onStick)
	name := Named(newest, packed)
	if st.Phase == PhaseReady {
		if name, err = keepSettings(ctx, sys, path.Join(DataDir, keptSettings), newest, packed); err != nil {
			return err
		}
	} else if name != onStick {
		name = Named(newest+1, packed)
	}
	if name == onStick {
		return nil
	}
	stick, err := Open(sys, st.Stick)
	if err != nil {
		return err
	}
	if err := stick.PutSettings(ctx, name, packed); err != nil {
		return err
	}
	return sys.Files.WriteFile(ctx, onStickFile, []byte(name+"\n"), 0o644, system.Owner{})
}

// readName returns the name of the settings the stick has, empty when it
// has none.
func readName(ctx context.Context, files system.Files) (string, error) {
	data, err := files.ReadFile(ctx, onStickFile, 256)
	if errors.Is(err, system.ErrNotFound) {
		return "", nil
	}
	return strings.TrimSpace(string(data)), err
}

// keepSettings writes settings to the data pool when they changed, under a
// number above both the stick's and the pool's last, and returns their
// name.
func keepSettings(ctx context.Context, sys *system.Backend, dir string, onStick int, packed []byte) (string, error) {
	if err := sys.Files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return "", err
	}
	last, have, err := newestSettings(ctx, sys.Files, dir)
	if err != nil {
		return "", err
	}
	number, _, _ := settingsNumber(last)
	if last != "" && number >= onStick && bytes.Equal(have, packed) {
		return last, nil
	}
	name := Named(max(number, onStick)+1, packed)
	if err := sys.Files.WriteFile(ctx, path.Join(dir, name), packed, 0o600, system.Owner{}); err != nil {
		return "", err
	}
	list, err := sys.Files.ReadDir(ctx, dir)
	if err != nil {
		return "", err
	}
	for _, f := range list {
		if base := path.Base(f.Path); base != name && base != last {
			if err := sys.Files.Remove(ctx, f.Path); err != nil {
				return "", err
			}
		}
	}
	return name, nil
}

// Pending reports whether the stick lacks something the server has, since
// it was pulled out or doesn't take it.
func Pending(ctx context.Context, files system.Files) bool {
	_, err := files.Stat(ctx, pendingFile)
	return err == nil
}

// catchUp applies the settings on the data pool when they are newer than
// the ones the server was started with: the stick was away when they
// changed, or lost them.
func catchUp(ctx context.Context, sys *system.Backend, data string) error {
	onStick, err := readName(ctx, sys.Files)
	if err != nil {
		return err
	}
	name, packed, err := newestSettings(ctx, sys.Files, path.Join(data, keptSettings))
	if err != nil || name == "" {
		return err
	}
	have, _, _ := settingsNumber(onStick)
	if number, _, _ := settingsNumber(name); number <= have {
		return nil
	}
	entries, _, err := Unpack(packed)
	if err != nil {
		return err
	}
	for _, e := range entries {
		// The machine's ID is in use already, and is the same; and the
		// accounts and whatever is on the pool come from the pool itself.
		if e.Path == "/etc/machine-id" || strings.HasPrefix(e.Path, accountsDir) || OnPool(e.Path) {
			continue
		}
		if err := putBack(ctx, sys, e); err != nil {
			return err
		}
	}
	return nil
}

// putBack applies one entry of the settings to a server that runs.
func putBack(ctx context.Context, sys *system.Backend, e Entry) error {
	if err := apply(ctx, sys, e); err != nil {
		return fmt.Errorf("putting %s back: %w", e.Path, err)
	}
	if e.Path == "/etc/hostname" {
		_, err := run(ctx, sys, progHostname, "--file", e.Path)
		return err
	}
	return nil
}

// apply puts one entry of the settings in its place.
func apply(ctx context.Context, sys *system.Backend, e Entry) error {
	if err := mkdirAll(ctx, sys.Files, path.Dir(e.Path)); err != nil {
		return err
	}
	switch {
	case e.Mode.IsDir():
		return mkdirAll(ctx, sys.Files, e.Path)
	case e.Mode&fs.ModeSymlink != 0:
		if err := sys.Files.Remove(ctx, e.Path); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
		return sys.Files.Symlink(ctx, e.Target, e.Path)
	}
	return sys.Files.WriteFile(ctx, e.Path, e.Data, e.Mode.Perm(), system.Owner{})
}

// keepAccounts writes the server's users and groups to the data pool.
func keepAccounts(ctx context.Context, sys *system.Backend, data string) error {
	dir := path.Join(data, accountsName)
	if err := sys.Files.Mkdir(ctx, dir, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	accounts, err := readAccounts(ctx, sys.Files, "")
	if err != nil {
		return err
	}
	for _, f := range accountFiles {
		if err := keepFile(ctx, sys, path.Join(dir, path.Base(f.Path)), *f.of(&accounts), 0o600, system.Owner{}); err != nil {
			return err
		}
	}
	return nil
}

// keepFile writes a file that changed.
func keepFile(ctx context.Context, sys *system.Backend, p string, data []byte, mode uint32, owner system.Owner) error {
	have, err := sys.Files.ReadFile(ctx, p, maxSettings)
	if err == nil && bytes.Equal(have, data) {
		return nil
	}
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	return sys.Files.WriteFile(ctx, p, data, fileMode(mode), owner)
}

package usb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// PanelCopy is a copy of the panel's settings on a stick: its database, with
// the shares, users and apps in it, and the secrets that go with it. It
// brings them back when the data pool is lost. Whoever finds the stick can't
// read it, since the backup key that opens it isn't there.
type PanelCopy struct {
	Name      string    `json:"name" doc:"The copy's name on the stick"`
	Time      time.Time `json:"time" doc:"When it was made"`
	SizeBytes int64     `json:"sizeBytes" doc:"Its size, in bytes"`
}

const (
	// keptCopies is how many copies a stick keeps.
	keptCopies = 2
	// imageRoom is what has to stay free on the stick beside a copy: the
	// next system image goes there before the oldest one is taken off.
	imageRoom = 700 << 20
	// ageHeader starts every file that age encrypted.
	ageHeader = "age-encryption.org/v1\n"
	copyStamp = "20060102T150405"
)

var copyPattern = lazyregexp.New(`^panel-([0-9]{8}T[0-9]{6})\.age$`)

// copyTime returns when the copy with that name was made.
func copyTime(name string) (time.Time, bool) {
	m := copyPattern.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.Parse(copyStamp, m[1])
	return t, err == nil
}

// Copies lists the copies of the panel's settings on the stick, the newest
// first.
func (s *Stick) Copies(ctx context.Context) ([]PanelCopy, error) {
	var out []PanelCopy
	err := s.locked(ctx, func() error {
		return s.with(ctx, "ro", func() (err error) {
			out, err = s.copies(ctx)
			return err
		})
	})
	return out, err
}

func (s *Stick) copies(ctx context.Context) ([]PanelCopy, error) {
	list, err := s.sys.Files.ReadDir(ctx, s.path(settingsDir))
	if errors.Is(err, system.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing %s on the stick: %w", settingsDir, err)
	}
	var out []PanelCopy
	for _, f := range list {
		if made, ok := copyTime(path.Base(f.Path)); ok && f.Mode.IsRegular() {
			out = append(out, PanelCopy{Name: path.Base(f.Path), Time: made, SizeBytes: f.Size})
		}
	}
	slices.SortFunc(out, func(a, b PanelCopy) int { return b.Time.Compare(a.Time) })
	return out, nil
}

// PutCopy writes a copy of the panel's settings to the stick, from a file
// opened with files, and keeps the one before it.
func (s *Stick) PutCopy(ctx context.Context, files system.Files, file string, made time.Time) error {
	p := put{name: path.Join(settingsDir, "panel-"+made.UTC().Format(copyStamp)+".age"), open: func(ctx context.Context) (io.ReadCloser, error) {
		return files.Open(ctx, file)
	}}
	in, err := p.open(ctx)
	if err != nil {
		return err
	}
	defer in.Close()
	head := make([]byte, len(ageHeader))
	if _, err := io.ReadFull(in, head); err != nil || string(head) != ageHeader {
		return fmt.Errorf("the copy of the panel's settings isn't encrypted: %w", system.ErrInvalid)
	}
	h := sha256.New()
	h.Write(head)
	rest, err := io.Copy(h, in)
	if err != nil {
		return err
	}
	p.sha256, p.size = hex.EncodeToString(h.Sum(nil)), int64(len(head))+rest
	return s.change(ctx, func(OnStick) ([]put, []string, error) {
		if u, err := s.sys.Mounts.Usage(ctx, s.dir); err == nil && u.FreeBytes < p.size+imageRoom {
			return nil, nil, fmt.Errorf("the stick has %d MB free, and beside the copy the next system image needs %d: %w", u.FreeBytes>>20, int64(imageRoom)>>20, system.ErrTooLarge)
		}
		have, err := s.copies(ctx)
		if err != nil {
			return nil, nil, err
		}
		var remove []string
		for i, c := range have {
			if i >= keptCopies-1 {
				remove = append(remove, path.Join(settingsDir, c.Name))
			}
		}
		return []put{p}, slices.DeleteFunc(remove, func(name string) bool { return name == p.name }), nil
	})
}

// TakeCopy copies the newest copy of the panel's settings off the stick, to
// a file written with files.
func (s *Stick) TakeCopy(ctx context.Context, files system.Files, to string) error {
	return s.locked(ctx, func() error {
		return s.with(ctx, "ro", func() error {
			have, err := s.copies(ctx)
			if err != nil {
				return err
			}
			if len(have) == 0 {
				return fmt.Errorf("a copy of the panel's settings on the stick: %w", system.ErrNotFound)
			}
			in, err := s.sys.Files.Open(ctx, s.path(path.Join(settingsDir, have[0].Name)))
			if err != nil {
				return err
			}
			defer in.Close()
			return files.WriteFrom(ctx, to, in, 0o600, system.Owner{})
		})
	})
}

// NoteRestored keeps that the panel of a new server has the settings of
// another one now, and reports whether this is a new server: on any other
// it does nothing.
func NoteRestored(ctx context.Context, files system.Files) (bool, error) {
	st, ok, err := ReadState(ctx, files)
	if err != nil || !ok || st.Phase != PhaseNew {
		return false, err
	}
	st.Restored = true
	return true, writeState(ctx, files, st)
}

// TakeSettings gives a new server the name, network, keys and login another
// one had, from the settings that came with a copy of that one's panel. The
// data pool in them stays out, since this server has yet to choose one. So
// do the panel's address and certificate: whoever brings the settings back
// goes on in the panel, which the firewall and their browser let through as
// it is now.
func TakeSettings(ctx context.Context, sys *system.Backend, packed []byte, log func(string)) error {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	if !ok || st.Phase != PhaseNew {
		return ErrNotNew
	}
	entries, cfg, err := Unpack(packed)
	if err != nil {
		return err
	}
	var home []Entry
	for _, e := range entries {
		if cfg.Admin != "" && slices.Contains(adminHome(cfg.Admin), e.Path) {
			home = append(home, e)
			continue
		}
		// The server has an ID already, which programs use.
		if slices.Contains([]string{ConfigFile, system.ConfigFile, panelCert, panelKey, "/etc/machine-id"}, e.Path) {
			continue
		}
		if err := putBack(ctx, sys, e); err != nil {
			return err
		}
	}
	login, err := readAccounts(ctx, sys.Files, accountsDir)
	if err != nil {
		return err
	}
	if err := giveKept(ctx, sys, login, log); err != nil {
		return err
	}
	// Only now is there someone these belong to.
	for _, e := range home {
		if err := putBack(ctx, sys, e); err != nil {
			return err
		}
		if e.Mode&fs.ModeSymlink != 0 {
			continue
		}
		if err := errors.Join(sys.Files.Chmod(ctx, e.Path, e.Mode.Perm()), sys.Files.Chown(ctx, e.Path, system.Owner{User: cfg.Admin, Group: cfg.Admin})); err != nil {
			return err
		}
	}
	return SetAdmin(ctx, sys.Files, cfg.Admin)
}

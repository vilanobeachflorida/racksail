package usb

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// FoundServer is a server whose data is on a pool that a new server has
// taken in: one whose stick broke, or that was written anew.
type FoundServer struct {
	Name string `json:"name" doc:"The server's host name"`
	// Racksail is what used its database last.
	Racksail string    `json:"racksail,omitempty" doc:"The version of Racksail it ran last" example:"1.2.3"`
	LastUsed time.Time `json:"lastUsed,omitzero" doc:"When its panel ran last"`
	// Newer and Damaged say that this stick can't start it.
	Newer   bool `json:"newer,omitempty" doc:"Whether its data needs a newer Racksail than the one on this stick"`
	Damaged bool `json:"damaged,omitempty" doc:"Whether its settings are missing or can't be read, so that it can't be brought back"`
}

// ErrNotNew says a server has its data, or waits for it, so that no other
// takes its place.
var ErrNotNew = errors.New("only a server that keeps nothing yet can become another")

// FindServer looks on a pool that the storage module has mounted at at for
// the data of a server that ran from a stick. Without any it returns nil.
func FindServer(ctx context.Context, sys *system.Backend, p Pool, at string) (*FoundServer, error) {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil || !ok {
		return nil, err
	}
	var found *FoundServer
	err = withData(ctx, sys, p, at, func(data string) error {
		found, _, err = readServer(ctx, sys, st, data)
		return err
	})
	switch {
	case errors.Is(err, errNoData):
		return nil, nil
	case errors.Is(err, system.ErrInvalid):
		return &FoundServer{Damaged: true}, nil
	}
	return found, err
}

// withData calls do with where the data folder of a mounted pool is.
func withData(ctx context.Context, sys *system.Backend, p Pool, at string, do func(data string) error) (err error) {
	if err := hasData(ctx, sys, p, at); err != nil {
		return err
	}
	if p.Type != PoolZFS {
		return do(path.Join(at, DataFolder))
	}
	// The dataset is mounted nowhere by itself.
	if err := mkdirAll(ctx, sys.Files, next.data); err != nil {
		return err
	}
	if err := mountAlone(ctx, sys, system.Mount{Source: p.Name + zfsData, Target: next.data, FSType: "zfs", Options: []string{"ro"}}); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, sys.Mounts.Unmount(context.WithoutCancel(ctx), next.data)) }()
	return do(next.data)
}

// readServer reads what a data folder says of its server, and the newest
// settings in it.
func readServer(ctx context.Context, sys *system.Backend, st State, data string) (*FoundServer, []Entry, error) {
	name, packed, err := newestSettings(ctx, sys.Files, path.Join(data, keptSettings))
	if err != nil {
		return nil, nil, err
	}
	if name == "" {
		return nil, nil, fmt.Errorf("the settings in %s are missing or damaged: %w", path.Join(data, keptSettings), system.ErrInvalid)
	}
	entries, _, err := Unpack(packed)
	if err != nil {
		return nil, nil, err
	}
	out := &FoundServer{}
	for _, e := range entries {
		if e.Path == "/etc/hostname" {
			out.Name = strings.TrimSpace(string(e.Data))
		}
	}
	database := path.Join(data, folder{Path: system.StateDir}.name(), path.Base(panelDatabase))
	for _, suffix := range []string{"", "-wal"} {
		if info, err := sys.Files.Stat(ctx, database+suffix); err == nil && info.ModTime.After(out.LastUsed) {
			out.LastUsed = info.ModTime.UTC()
		}
	}
	rec, err := readRecordIn(ctx, sys.Files, data)
	if err != nil {
		return nil, nil, err
	}
	out.Racksail = rec.Database
	own := RacksailVersion(st.Image)
	if rec.Program != nil && rec.Program.standsIn(st) {
		own = rec.Program.Version
	}
	if olderThan(own, rec.Database) {
		_, err := sys.Files.Stat(ctx, path.Join(data, databasesName, own))
		out.Newer = err != nil
	}
	return out, entries, nil
}

// BringBack gives the stick of a new server the settings of the one whose
// data is on a pool that the storage module has mounted at at: the next
// start is that server's. What the new one has in memory is gone then.
func BringBack(ctx context.Context, sys *system.Backend, p Pool, at string) (err error) {
	st, ok, err := ReadState(ctx, sys.Files)
	if err != nil {
		return err
	}
	if !ok || st.Phase != PhaseNew {
		return ErrNotNew
	}
	if p.Type == PoolZFS && !st.Has(LayerZFS) {
		return ErrNoZFS
	}
	return withData(ctx, sys, p, at, func(data string) error {
		found, entries, err := readServer(ctx, sys, st, data)
		if err != nil {
			return err
		}
		if found.Newer {
			return fmt.Errorf("%w: it was used with %s last, and the stick starts %s", ErrNewer, found.Racksail, RacksailVersion(st.Image))
		}
		if entries, err = onThisPool(entries, p); err != nil {
			return err
		}
		packed, err := Pack(entries)
		if err != nil {
			return err
		}
		stick, err := Open(sys, st.Stick)
		if err != nil {
			return err
		}
		// What this server has must not be kept any more: as the newer one
		// it would be the next start's.
		keepers := []string{keepPath, keepTimer, KeepUnit}
		if _, err := run(ctx, sys, progSystemctl, append([]string{"stop", "--"}, keepers...)...); err != nil {
			return err
		}
		onStick, _, err := stick.Settings(ctx)
		if err == nil {
			kept, _, _ := newestSettings(ctx, sys.Files, path.Join(data, keptSettings))
			a, _, _ := settingsNumber(onStick)
			b, _, _ := settingsNumber(kept)
			err = stick.PutSettings(ctx, Named(max(a, b)+1, packed), packed)
		}
		if err != nil {
			_, serr := run(context.WithoutCancel(ctx), sys, progSystemctl, append([]string{"start", "--"}, keepers[:2]...)...)
			return errors.Join(err, serr)
		}
		return nil
	})
}

// onThisPool has settings name a pool as the one with the server's data. Its
// disks may have changed since they were kept. The server's panel knows the
// pool by the name it had there, and not by the one it was taken in with
// here; only a ZFS pool has its name on its disks.
func onThisPool(entries []Entry, p Pool) ([]Entry, error) {
	for i, e := range entries {
		if e.Path != ConfigFile {
			continue
		}
		cfg, err := ParseConfig(e.Data)
		if err != nil {
			return nil, err
		}
		if was := cfg.Pool; was != nil && p.Type != PoolZFS && was.UUID == p.UUID {
			p.Name, p.Mount, p.Options = was.Name, was.Mount, was.Options
		}
		cfg.Pool = &p
		if entries[i].Data, err = cfg.Encode(); err != nil {
			return nil, err
		}
		return entries, nil
	}
	return nil, fmt.Errorf("the settings don't say what server they are of: %w", system.ErrInvalid)
}

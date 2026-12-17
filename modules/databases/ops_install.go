package databases

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// maxKeyBytes bounds a vendor key's download.
const maxKeyBytes = 64 << 10

// keyPath is where a vendor key is kept once it was checked.
func keyPath(name string) string { return keyDir + "/" + name + ".asc" }

// keyOf reads the one public key an armored key ring holds.
func keyOf(armored []byte) (*openpgp.Entity, error) {
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil {
		return nil, fmt.Errorf("reading the key: %w", err)
	}
	if len(ring) != 1 || ring[0].PrimaryKey == nil {
		return nil, fmt.Errorf("the file holds %d keys, not one", len(ring))
	}
	if ring[0].PrivateKey != nil {
		return nil, errors.New("the file holds a private key")
	}
	return ring[0], nil
}

// fingerprintOf returns the fingerprint of the one public key an armored
// key ring holds.
func fingerprintOf(armored []byte) (string, error) {
	key, err := keyOf(armored)
	if err != nil {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(key.PrimaryKey.Fingerprint)), nil
}

// outdated reports whether a kept copy of a vendor's key expires before the
// copy the vendor publishes now.
func (k vendorKey) outdated(kept []byte) bool {
	if k.Until.IsZero() {
		return false
	}
	key, err := keyOf(kept)
	if err != nil {
		return true
	}
	self, _ := key.PrimarySelfSignature()
	expires := self != nil && self.KeyLifetimeSecs != nil && *self.KeyLifetimeSecs != 0
	return expires && key.PrimaryKey.KeyExpired(self, k.Until)
}

// trusted reports whether a key is the vendor's pinned one. A simulated
// server has no network: its vendors publish the simulation's own key,
// which a simulated server takes in their place, and no other.
func trusted(env *agent.Env, key vendorKey, fingerprint string) bool {
	if fingerprint == key.Fingerprint {
		return true
	}
	return env.System.Name == "sim" && simVendor.fingerprint != "" && fingerprint == simVendor.fingerprint
}

// errUnpinned is a kept vendor key that isn't the pinned one, or no key
// at all, which InstallVendorKey replaces when it runs again.
var errUnpinned = errors.New("the kept key isn't the one Racksail pins")

// pinnedKey reads a vendor key InstallVendorKey kept and checks it against
// the pin again: the file is among the panel's settings, which the panel
// can write, and only the binary says what the key must be.
func pinnedKey(ctx context.Context, env *agent.Env, name string) ([]byte, error) {
	k := vendorKeys[name]
	key, err := env.System.Files.ReadFile(ctx, keyPath(name), maxKeyBytes)
	if err != nil {
		return nil, err
	}
	fp, err := fingerprintOf(key)
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", keyPath(name), errUnpinned, err)
	}
	if !trusted(env, k, fp) {
		return nil, fmt.Errorf("%w: %w", errUnpinned, ErrVendorKey.New("key", keyPath(name), "vendor", k.Title, "fingerprint", fp))
	}
	return key, nil
}

// VendorKeyInput names a vendor key.
type VendorKeyInput struct {
	Key string `json:"key" enum:"pgdg,mysql" doc:"The vendor key"`
}

// Validate implements agent.Input.
func (in VendorKeyInput) Validate() error {
	if _, ok := vendorKeys[in.Key]; !ok {
		return fmt.Errorf("%q isn't a vendor key Racksail pins", in.Key)
	}
	return nil
}

// InstallVendorKey fetches a vendor's key from where the vendor publishes
// it and keeps it once its fingerprint is the one pinned in the binary. A
// key the vendor has renewed since it was kept is fetched again.
var InstallVendorKey = agent.Register(agent.Def[VendorKeyInput, agent.Result]{
	Name:    "databases.InstallVendorKey",
	Summary: "Fetch a database vendor's signing key",
	Description: "Downloads the key a database vendor signs its repository or archives with, from the vendor's own site, and keeps it " +
		"only when its fingerprint is the one Racksail pins for the vendor.",
	Effects: func(in VendorKeyInput) []system.Effect {
		k := vendorKeys[in.Key]
		return []system.Effect{{Type: system.EffectDownload, Action: "download", Target: k.Title + " key", Source: k.URL}}
	},
	Run: func(ctx context.Context, env *agent.Env, in VendorKeyInput) (agent.Result, error) {
		k := vendorKeys[in.Key]
		if kept, err := pinnedKey(ctx, env, in.Key); err == nil && !k.outdated(kept) {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectDownload, Action: "download", Target: k.Title + " key", Source: k.URL}
		if env.Check {
			return agent.Changed(effect), nil
		}
		r, err := env.System.Packages.Fetch(ctx, k.URL)
		if err != nil {
			return agent.Result{}, err
		}
		defer r.Close()
		data, err := io.ReadAll(io.LimitReader(r, maxKeyBytes+1))
		if err != nil {
			return agent.Result{}, fmt.Errorf("downloading %s: %w", k.URL, err)
		}
		if len(data) > maxKeyBytes {
			return agent.Result{}, fmt.Errorf("%s is larger than a key: %w", k.URL, system.ErrTooLarge)
		}
		fp, err := fingerprintOf(data)
		if err != nil {
			return agent.Result{}, fmt.Errorf("%s: %w", k.URL, err)
		}
		if !trusted(env, k, fp) {
			return agent.Result{}, ErrVendorKey.New("key", k.URL, "vendor", k.Title, "fingerprint", fp)
		}
		if err := ensureDirs(ctx, env.System.Files.Beneath(system.ConfigDir), system.ConfigDir, keyDir, 0o755); err != nil {
			return agent.Result{}, err
		}
		// The key is checked, so it goes in as a guarded file: root's
		// alone, through no link, and remembered for drift.
		res, err := agent.WriteGuarded(ctx, env, agent.WriteFileInput{Path: keyPath(in.Key), Content: data, Mode: 0o644})
		if err != nil || !res.Changed {
			return res, err
		}
		return agent.Changed(effect), nil
	},
})

// pgdgSource is the PostgreSQL repository as an apt source, signed by the
// key InstallVendorKey kept. It is named after the software's id in the
// manifest, which removing the module takes away.
func pgdgSource(key []byte) system.AptSource {
	return system.AptSource{
		Name: "postgresql", URIs: []string{pgdg.URI}, Suites: []string{pgdg.Suite}, Components: []string{pgdg.Component},
		Key: key, Packages: pgdg.Packages,
	}
}

// AptSources are the repositories beside Debian's that engines come from,
// without their keys. packaging/debcheck checks that what servers take from
// them can be installed.
func AptSources() []system.AptSource { return []system.AptSource{pgdgSource(nil)} }

// RepositoryInput takes nothing.
type RepositoryInput struct{}

// Validate implements agent.Input.
func (RepositoryInput) Validate() error { return nil }

// EnsurePostgresRepository adds the PostgreSQL project's repository,
// pinned to PostgreSQL's packages, and keeps its packages from making
// clusters of their own.
var EnsurePostgresRepository = agent.Register(agent.Def[RepositoryInput, agent.Result]{
	Name:    "databases.EnsurePostgresRepository",
	Summary: "Add the PostgreSQL package repository",
	Description: "Adds apt.postgresql.org for Debian 13, signed by the key InstallVendorKey checked and pinned so it can only provide " +
		"PostgreSQL and its client library, and tells PostgreSQL's packages not to make clusters of their own.",
	Effects: func(RepositoryInput) []system.Effect {
		return []system.Effect{{Type: system.EffectPackage, Action: "add-source", Target: "postgresql", Source: pgdg.URI}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ RepositoryInput) (agent.Result, error) {
		files := env.System.Files
		effect := system.Effect{Type: system.EffectPackage, Action: "add-source", Target: "postgresql", Source: pgdg.URI}
		key, err := pinnedKey(ctx, env, "pgdg")
		if env.Check && (errors.Is(err, system.ErrNotFound) || errors.Is(err, errUnpinned)) {
			// InstallVendorKey, which runs first, fetches the key.
			return agent.Changed(effect), nil
		}
		if err != nil {
			return agent.Result{}, fmt.Errorf("the PostgreSQL repository's key: %w", err)
		}
		rendered, err := pgdgSource(key).Render()
		if err != nil {
			return agent.Result{}, err
		}
		var effects []system.Effect
		if have, err := files.ReadFile(ctx, clusterConfigPath, 1<<16); err != nil || !bytes.Equal(have, clusterConfig) {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: clusterConfigPath})
		}
		haveSource, err1 := files.ReadFile(ctx, rendered.SourcesPath, 1<<16)
		haveKey, err2 := files.ReadFile(ctx, rendered.KeyPath, 1<<16)
		source := err1 != nil || err2 != nil || !bytes.Equal(haveSource, rendered.Sources) || !bytes.Equal(haveKey, rendered.Key)
		if source {
			effects = append(effects, effect)
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if err := ensureDirs(ctx, files, "/etc", path.Dir(clusterConfigPath), 0o755); err != nil {
			return agent.Result{}, err
		}
		if err := files.WriteFile(ctx, clusterConfigPath, clusterConfig, 0o644, system.Owner{}); err != nil {
			return agent.Result{}, err
		}
		if source {
			if err := env.System.Packages.AddSource(ctx, pgdgSource(key)); err != nil {
				return agent.Result{}, err
			}
			if err := env.System.Packages.UpdateIndex(ctx); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effects...), nil
	},
})

// RemoveClusterConfig removes what EnsurePostgresRepository tells
// PostgreSQL's packages.
var RemoveClusterConfig = agent.Register(agent.Def[RepositoryInput, agent.Result]{
	Name:        "databases.RemoveClusterConfig",
	Summary:     "Let PostgreSQL's packages make clusters again",
	Description: "Removes the file EnsurePostgresRepository wrote to tell PostgreSQL's packages not to make clusters of their own.",
	Effects: func(RepositoryInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "remove", Target: clusterConfigPath}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ RepositoryInput) (agent.Result, error) {
		files := env.System.Files.Beneath("/etc")
		if _, err := files.Stat(ctx, clusterConfigPath); errors.Is(err, system.ErrNotFound) {
			return agent.Unchanged(), nil
		} else if err != nil {
			return agent.Result{}, err
		}
		if !env.Check {
			if err := files.Remove(ctx, clusterConfigPath); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(system.Effect{Type: system.EffectFile, Action: "remove", Target: clusterConfigPath}), nil
	},
})

// ReleaseInput names an engine version that comes as a vendor archive.
type ReleaseInput struct {
	Engine  string `json:"engine" enum:"mariadb,mysql,percona" doc:"The engine"`
	Version string `json:"version" doc:"The engine's version, such as 8.4"`
}

// Validate implements agent.Input.
func (in ReleaseInput) Validate() error {
	r := releaseOf(in.Engine, in.Version)
	if r == nil {
		return fmt.Errorf("%s %s doesn't come as a vendor archive", in.Engine, in.Version)
	}
	return r.check()
}

// releaseDirs are the directory a release unpacks into and the link its
// servers run it from, which a newer release of the same version moves.
func releaseDirs(r release) (dir, link string) {
	return modules.RuntimeDir(r.Upstream, r.Version), modules.RuntimeDir(r.Upstream, r.Series)
}

func releaseEffects(r release, f releaseFile) []system.Effect {
	dir, link := releaseDirs(r)
	return []system.Effect{
		{Type: system.EffectDownload, Action: "download", Target: engineTitle(r.Engine, r.Version), Source: f.URL, DownloadBytes: f.Size},
		{Type: system.EffectFile, Action: "unpack", Target: dir},
		{Type: system.EffectFile, Action: "link", Target: link, Detail: path.Base(dir)},
	}
}

// compatLink is a link a vendor's build finds a library by, under the name
// it asks for.
type compatLink struct{ Path, Target string }

// compatLinks returns the links an upstream's builds need on this machine
// that aren't in place: one for each library its system has under a new
// name only.
func compatLinks(ctx context.Context, files system.Files, upstream, arch string) ([]compatLink, error) {
	sys, ok := systemLibraryDirs[arch]
	if !ok {
		return nil, nil
	}
	var out []compatLink
	for _, name := range slices.Sorted(maps.Keys(compatLibraries)) {
		if _, err := files.Stat(ctx, sys+"/"+name); err == nil {
			continue
		} else if !errors.Is(err, system.ErrNotFound) {
			return nil, err
		}
		link := compatLink{Path: libraryDir(upstream) + "/" + name, Target: sys + "/" + compatLibraries[name]}
		info, err := files.Stat(ctx, link.Path)
		if err == nil && info.IsSymlink() && info.Target == link.Target {
			continue
		}
		if err != nil && !errors.Is(err, system.ErrNotFound) {
			return nil, err
		}
		out = append(out, link)
	}
	return out, nil
}

// makeCompatLinks puts the links in place, replacing whatever has their
// names.
func makeCompatLinks(ctx context.Context, files system.Files, upstream string, links []compatLink) error {
	if len(links) == 0 {
		return nil
	}
	if err := ensureDirs(ctx, files, system.RuntimesDir, libraryDir(upstream), 0o755); err != nil {
		return err
	}
	lib := files.Beneath(libraryDir(upstream))
	for _, l := range links {
		if err := lib.Remove(ctx, l.Path); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
		if err := lib.Symlink(ctx, l.Target, l.Path); err != nil {
			return err
		}
	}
	return nil
}

// InstallRelease installs an engine version from its vendor's archive,
// checked against the vendor's signature or published checksum, into a
// directory of its release, and points the version's link at it.
var InstallRelease = agent.Register(agent.Def[ReleaseInput, agent.Result]{
	Name:    "databases.InstallRelease",
	Summary: "Install a database engine from its vendor's archive",
	Description: "Downloads the vendor's archive of an engine version for this machine's architecture, checks it against the vendor's " +
		"signature or the SHA-256 pinned for it, unpacks it into a directory of its own under /opt/racksail/runtimes and points the version's link at it. " +
		"Libraries Debian renamed, which the vendor's build asks for by their old names, get links of those names beside the release.",
	Effects: func(in ReleaseInput) []system.Effect {
		r := releaseOf(in.Engine, in.Version)
		return releaseEffects(*r, r.Files[slices.Sorted(maps.Keys(r.Files))[0]])
	},
	Run: func(ctx context.Context, env *agent.Env, in ReleaseInput) (agent.Result, error) {
		r := *releaseOf(in.Engine, in.Version)
		facts, err := env.System.Facts.Facts(ctx)
		if err != nil {
			return agent.Result{}, err
		}
		f, ok := r.Files[facts.Arch]
		if !ok {
			return agent.Result{}, ErrNoBuild.New("engine", engineTitle(r.Engine, r.Series), "arch", facts.Arch)
		}
		dir, link := releaseDirs(r)
		files := env.System.Files
		_, statErr := files.Stat(ctx, dir)
		target, linkErr := files.Stat(ctx, link)
		installed := statErr == nil
		linked := linkErr == nil && target.IsSymlink() && target.Target == path.Base(dir)
		compat, err := compatLinks(ctx, files, r.Upstream, facts.Arch)
		if err != nil {
			return agent.Result{}, err
		}
		if installed && linked && len(compat) == 0 {
			return agent.Unchanged(), nil
		}
		var effects []system.Effect
		switch {
		case !installed:
			effects = releaseEffects(r, f)
		case !linked:
			effects = releaseEffects(r, f)[2:]
		}
		for _, l := range compat {
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "link", Target: l.Path, Detail: l.Target})
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if err := makeCompatLinks(ctx, files, r.Upstream, compat); err != nil {
			return agent.Result{}, err
		}
		if installed && linked {
			return agent.Changed(effects...), nil
		}
		if !installed {
			a := system.Archive{URL: f.URL, Size: f.Size, Format: r.Format, Dest: dir, StripComponents: r.Strip}
			switch r.Verify {
			case verifySignature:
				// Checked again as it is used: only the vendor's key may
				// vouch for what root runs.
				key, err := pinnedKey(ctx, env, r.Key)
				if err != nil {
					return agent.Result{}, fmt.Errorf("the %s key: %w", vendorKeys[r.Key].Title, err)
				}
				a.Signature = &system.ArchiveSignature{Key: r.Key, URL: f.Signature, PublicKey: key}
			case verifyChecksum:
				a.SHA256 = f.SHA256
			}
			err := env.System.Packages.InstallArchive(ctx, a)
			if err != nil && f.Moved != "" {
				// It may have moved since it was pinned, and is checked the
				// same way wherever it comes from.
				a.URL = f.Moved
				if a.Signature != nil {
					a.Signature.URL = f.signatureAt(f.Moved)
				}
				if again := env.System.Packages.InstallArchive(ctx, a); again != nil {
					err = errors.Join(err, again)
				} else {
					err = nil
				}
			}
			if err != nil {
				return agent.Result{}, err
			}
		}
		if linkErr == nil {
			if err := files.Remove(ctx, link); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effects...), files.Symlink(ctx, path.Base(dir), link)
	},
})

// distroUnits are the units Debian's packages start a server of their own
// with, which Racksail keeps stopped: every server is one of its units.
var distroUnits = []string{"mariadb.service", "memcached.service", "valkey-server.service"}

// DistroUnitInput names one of them.
type DistroUnitInput struct {
	Unit string `json:"unit" enum:"mariadb.service,memcached.service,valkey-server.service" doc:"The unit the package started"`
}

// Validate implements agent.Input.
func (in DistroUnitInput) Validate() error {
	if !slices.Contains(distroUnits, in.Unit) {
		return fmt.Errorf("%s isn't a unit a database package starts", in.Unit)
	}
	return nil
}

// StopDistroUnit stops and disables the server a package started of its
// own, when it is there.
var StopDistroUnit = agent.Register(agent.Def[DistroUnitInput, agent.Result]{
	Name:        "databases.StopDistroUnit",
	Summary:     "Stop the server a database package started",
	Description: "Stops and disables the server Debian's package of an engine starts when it is installed, since Racksail runs every server as a unit of its own.",
	Effects: func(in DistroUnitInput) []system.Effect {
		return []system.Effect{{Type: system.EffectService, Action: "stop", Target: in.Unit}}
	},
	Run: func(ctx context.Context, env *agent.Env, in DistroUnitInput) (agent.Result, error) {
		units := env.System.Units
		st, err := units.Status(ctx, in.Unit)
		if err != nil {
			return agent.Result{}, err
		}
		if st.LoadState == "not-found" || (!st.Active() && st.UnitFileState != "enabled") {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectService, Action: "stop", Target: in.Unit, MemoryBytes: -st.MemoryBytes}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if st.Active() {
			if err := units.Stop(ctx, in.Unit); err != nil {
				return agent.Result{}, err
			}
		}
		if st.UnitFileState == "enabled" {
			if err := units.Disable(ctx, in.Unit); err != nil {
				return agent.Result{}, err
			}
		}
		return agent.Changed(effect), nil
	},
})

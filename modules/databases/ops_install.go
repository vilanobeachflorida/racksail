package databases

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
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

// fingerprintOf returns the fingerprint of the one public key an armored
// key ring holds.
func fingerprintOf(armored []byte) (string, error) {
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil {
		return "", fmt.Errorf("reading the key: %w", err)
	}
	if len(ring) != 1 || ring[0].PrimaryKey == nil {
		return "", fmt.Errorf("the file holds %d keys, not one", len(ring))
	}
	if ring[0].PrivateKey != nil {
		return "", errors.New("the file holds a private key")
	}
	return strings.ToUpper(hex.EncodeToString(ring[0].PrimaryKey.Fingerprint)), nil
}

// trusted reports whether a key is the vendor's pinned one. A simulated
// server has no network: what its vendors serve is the simulation's own
// key, which it vouches for itself.
func trusted(env *agent.Env, key vendorKey, fingerprint string) bool {
	return fingerprint == key.Fingerprint || env.System.Name == "sim"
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
// it and keeps it once its fingerprint is the one pinned in the binary.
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
		files := env.System.Files
		if have, err := files.ReadFile(ctx, keyPath(in.Key), maxKeyBytes); err == nil {
			if fp, err := fingerprintOf(have); err == nil && trusted(env, k, fp) {
				return agent.Unchanged(), nil
			}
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
		if err := ensureDirs(ctx, files, system.ConfigDir, keyDir, 0o755); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), files.WriteFile(ctx, keyPath(in.Key), data, 0o644, system.Owner{})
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
		key, err := files.ReadFile(ctx, keyPath("pgdg"), maxKeyBytes)
		if errors.Is(err, system.ErrNotFound) && env.Check {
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

// ReleaseInput names an engine version that comes as a vendor archive.
type ReleaseInput struct {
	Engine  string `json:"engine" enum:"mysql,percona" doc:"The engine"`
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
	e, _ := engineByID(r.Engine)
	return modules.RuntimeDir(e.Upstream, r.Version), modules.RuntimeDir(e.Upstream, r.Series)
}

func releaseEffects(r release, f releaseFile) []system.Effect {
	dir, link := releaseDirs(r)
	return []system.Effect{
		{Type: system.EffectDownload, Action: "download", Target: engineTitle(r.Engine, r.Version), Source: f.URL, DownloadBytes: r.MaxBytes / 2},
		{Type: system.EffectFile, Action: "unpack", Target: dir},
		{Type: system.EffectFile, Action: "link", Target: link, Detail: path.Base(dir)},
	}
}

// InstallRelease installs an engine version from its vendor's archive,
// checked against the vendor's signature or published checksum, into a
// directory of its release, and points the version's link at it.
var InstallRelease = agent.Register(agent.Def[ReleaseInput, agent.Result]{
	Name:    "databases.InstallRelease",
	Summary: "Install a database engine from its vendor's archive",
	Description: "Downloads the vendor's archive of an engine version for this machine's architecture, checks it against the vendor's " +
		"signature or published SHA-256, unpacks it into a directory of its own under /opt/racksail/runtimes and points the version's link at it.",
	Effects: func(in ReleaseInput) []system.Effect {
		r := releaseOf(in.Engine, in.Version)
		return releaseEffects(*r, r.Files["amd64"])
	},
	Run: func(ctx context.Context, env *agent.Env, in ReleaseInput) (agent.Result, error) {
		r := *releaseOf(in.Engine, in.Version)
		facts, err := env.System.Facts.Facts(ctx)
		if err != nil {
			return agent.Result{}, err
		}
		f, ok := r.Files[facts.Arch]
		if !ok {
			return agent.Result{}, fmt.Errorf("%s has no build for %s: %w", engineTitle(r.Engine, r.Version), facts.Arch, system.ErrNotFound)
		}
		dir, link := releaseDirs(r)
		files := env.System.Files
		_, statErr := files.Stat(ctx, dir)
		target, linkErr := files.Stat(ctx, link)
		installed := statErr == nil
		linked := linkErr == nil && target.IsSymlink() && target.Target == path.Base(dir)
		if installed && linked {
			return agent.Unchanged(), nil
		}
		effects := releaseEffects(r, f)
		if installed {
			effects = effects[2:]
		}
		if env.Check {
			return agent.Changed(effects...), nil
		}
		if !installed {
			a := system.Archive{URL: f.URL, Size: r.MaxBytes, Format: r.Format, Dest: dir, StripComponents: r.Strip}
			switch r.Verify {
			case verifySignature:
				key, err := files.ReadFile(ctx, keyPath(r.Key), maxKeyBytes)
				if err != nil {
					return agent.Result{}, fmt.Errorf("the %s key: %w", vendorKeys[r.Key].Title, err)
				}
				a.Signature = &system.ArchiveSignature{Key: r.Key, URL: f.Signature, PublicKey: key}
			case verifyChecksum:
				sum, err := publishedChecksum(ctx, env, f)
				if err != nil {
					return agent.Result{}, err
				}
				a.SHA256 = sum
			}
			if err := env.System.Packages.InstallArchive(ctx, a); err != nil {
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
var distroUnits = []string{"mariadb.service", "memcached.service"}

// DistroUnitInput names one of them.
type DistroUnitInput struct {
	Unit string `json:"unit" enum:"mariadb.service,memcached.service" doc:"The unit the package started"`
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

// publishedChecksum fetches the SHA-256 a vendor publishes beside an
// archive.
func publishedChecksum(ctx context.Context, env *agent.Env, f releaseFile) (string, error) {
	r, err := env.System.Packages.Fetch(ctx, f.Checksum)
	if err != nil {
		return "", err
	}
	defer r.Close()
	list, err := io.ReadAll(io.LimitReader(r, system.MaxChecksumsBytes))
	if err != nil {
		return "", fmt.Errorf("downloading %s: %w", f.Checksum, err)
	}
	return system.ChecksumFor(list, path.Base(f.URL))
}

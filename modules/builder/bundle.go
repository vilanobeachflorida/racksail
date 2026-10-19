package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
)

// The registry prebuilt bundles are published to, and who signs them.
const (
	DefaultRegistry = "ghcr.io/vilanobeachflorida/racksail/runtimes"
	// BuildsWorkflow signs prebuilt bundles keyless with Sigstore, from
	// main, as GitHub Actions vouches.
	BuildsWorkflow = "https://github.com/" + updates.Repository + "/.github/workflows/builds.yml"
)

// BuildsIdentity is who must have signed a prebuilt bundle.
var BuildsIdentity = sigstore.Identity{Subject: BuildsWorkflow + "@refs/heads/main", Issuer: updates.Issuer}

// Media types of bundles in the registry.
const (
	ArtifactType      = "application/vnd.racksail.runtime.bundle.v1"
	MediaTypeBundle   = "application/vnd.racksail.runtime.bundle.v1.tar+gzip"
	MediaTypeSigstore = "application/vnd.dev.sigstore.bundle.v0.3+json"
	// AnnotationHash is the recipe hash a manifest holds the bundle of.
	AnnotationHash = "com.racksail.recipe.hash"
)

// bundleFile describes an installed bundle, at the top of its directory.
const bundleFile = "racksail-bundle.json"

// BundleManifest is what an installed bundle is.
type BundleManifest struct {
	Format    int           `json:"format" doc:"The bundle format"`
	Hash      string        `json:"hash" doc:"The recipe hash"`
	Recipe    RecipeContent `json:"recipe" doc:"What was built"`
	Arch      string        `json:"arch" doc:"The architecture it was built for"`
	Debian    string        `json:"debian,omitempty" doc:"The Debian release of the build root"`
	Source    string        `json:"source" doc:"prebuilt, local or cache"`
	Digest    string        `json:"digest,omitempty" doc:"The digest of the layer it was unpacked from"`
	Size      int64         `json:"size" doc:"The bundle's size on disk, in bytes"`
	Installed time.Time     `json:"installed" doc:"When it was installed"`
}

// readBundle reads the manifest of an installed bundle; ok is false when
// the directory holds no complete bundle of the hash.
func readBundle(ctx context.Context, files system.Files, dir, hash string) (BundleManifest, bool) {
	data, err := files.ReadFile(ctx, path.Join(dir, bundleFile), 1<<20)
	if err != nil {
		return BundleManifest{}, false
	}
	var m BundleManifest
	if json.Unmarshal(data, &m) != nil || m.Hash != hash || m.Format != bundleFormat {
		return BundleManifest{}, false
	}
	return m, true
}

// bundleSize walks a tree opened at a bundle's directory, refusing what a
// bundle can't hold: links that lead out of it, devices, pipes and
// sockets. It returns the bytes of its files.
func bundleSize(t system.Tree, dir string) (int64, error) {
	entries, err := t.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, e := range entries {
		switch {
		case e.IsSymlink():
			if !system.LinkStaysInside(e.Path, e.Target) {
				return 0, fmt.Errorf("%s links to %s, outside the bundle: %w", e.Path, e.Target, system.ErrInvalid)
			}
		case e.IsDir():
			n, err := bundleSize(t, e.Path)
			if err != nil {
				return 0, err
			}
			total += n
		case e.Mode.IsRegular():
			total += e.Size
		default:
			return 0, fmt.Errorf("%s isn't a file, directory or link: %w", e.Path, system.ErrInvalid)
		}
	}
	return total, nil
}

// checkBundle opens a bundle's directory as a tree and returns its size,
// refusing a bundle with anything bundleSize refuses.
func checkBundle(ctx context.Context, files system.Files, dir string) (int64, error) {
	t, err := files.OpenTree(ctx, dir)
	if err != nil {
		return 0, err
	}
	defer t.Close()
	return bundleSize(t, ".")
}

// copyFile copies a file through files, replacing dest atomically.
func copyFile(ctx context.Context, files system.Files, src, dest string, perm fs.FileMode, owner system.Owner) error {
	r, err := files.Open(ctx, src)
	if err != nil {
		return err
	}
	defer r.Close()
	return files.WriteFrom(ctx, dest, r, perm, owner)
}

// mkdirAll creates a directory and the missing ones above it, below a
// root that exists.
func mkdirAll(ctx context.Context, files system.Files, dir string, perm fs.FileMode, owner system.Owner) error {
	if _, err := files.Stat(ctx, dir); err == nil {
		return nil
	} else if !errors.Is(err, system.ErrNotFound) {
		return err
	}
	if parent := path.Dir(dir); parent != dir {
		if err := mkdirAll(ctx, files, parent, 0o755, system.Owner{}); err != nil {
			return err
		}
	}
	if err := files.Mkdir(ctx, dir, perm, owner); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

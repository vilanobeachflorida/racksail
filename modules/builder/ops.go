package builder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
	"github.com/vilanobeachflorida/racksail/modules/builder/oci"
)

// The builder's agent operations run as root, so they take what to build
// as a recipe and work everything else out from the data tables compiled
// into the binary: sources, checksums, build roots and scripts. The panel
// can only ask for what the tables describe.

// Programs the operations run.
const (
	programMmdebstrap = "/usr/bin/mmdebstrap"
	programSystemdRun = "/usr/bin/systemd-run"
)

// Errors the operations report.
var (
	ErrBuildFailed  = i18n.Define("builder.build_failed", 500, "The build of {what} failed: {reason}. Its log says what went wrong.")
	ErrRootFailed   = i18n.Define("builder.root_failed", 500, "Making the Debian {debian} build root failed: {reason}.")
	ErrNoRoot       = i18n.Define("builder.no_root", 409, "The Debian {debian} build root isn't there yet; it is made before a build starts.")
	ErrSourceFailed = i18n.Define("builder.source_failed", 502, "{url} couldn't be downloaded and checked: {reason}.")
	ErrUnsigned     = i18n.Define("builder.unsigned", 502, "The prebuilt bundle {hash} isn't signed by Racksail's builds workflow: {reason}.")
	ErrNoRequests   = i18n.Define("builder.no_requests", 500, "This server's packages adapter can't talk to registries.")
)

var (
	idNamePattern = regexp.MustCompile(`^[a-z]{1,8}_[0-9a-z]{26}$`)
	unitPattern   = regexp.MustCompile(`^racksail-[A-Za-z0-9:_.@-]{1,200}\.service$`)
)

// InstallBundleInput asks for the bundle of a recipe, from where it can
// be had without compiling.
type InstallBundleInput struct {
	Recipe RecipeContent `json:"recipe" doc:"What is built"`
	Arch   string        `json:"arch" enum:"amd64,arm64" doc:"The server's architecture"`
	// Registry is where prebuilt bundles are looked for; none when empty.
	Registry string `json:"registry,omitempty" doc:"The OCI repository prebuilt bundles are looked for in"`
	// TrustedRoot names the Sigstore trusted root signatures are checked
	// against by its SHA-256; it must be one the binary pins.
	TrustedRoot string `json:"trustedRoot,omitempty" pattern:"^[0-9a-f]{64}$" doc:"The SHA-256 of the Sigstore trusted root signatures are checked against; the one Racksail pins when empty"`
}

// Validate implements agent.Input.
func (in InstallBundleInput) Validate() error {
	if _, err := planBuild(in.Recipe, in.Arch); err != nil {
		return err
	}
	if in.Registry != "" {
		if _, err := oci.ParseRepository(in.Registry); err != nil {
			return err
		}
	}
	return nil
}

// Bundle states InstallBundle reports.
const (
	BundlePresent   = "present"
	BundleInstalled = "installed"
	BundleBuild     = "build"
)

// InstallBundleOutput says where the bundle is.
type InstallBundleOutput struct {
	agent.Result
	State  string `json:"state" enum:"present,installed,build" doc:"present when it was there already, installed when it was unpacked from the cache or the registry, build when it has to be compiled here"`
	Source string `json:"source,omitempty" doc:"Where an installed bundle came from: cache or prebuilt"`
	Size   int64  `json:"size,omitempty" doc:"The bundle's size on disk, in bytes"`
	Digest string `json:"digest,omitempty" doc:"The digest of the layer it was unpacked from"`
	// RegistryProblem says why the registry couldn't be asked, when it
	// couldn't; the bundle is then compiled here.
	RegistryProblem string `json:"registryProblem,omitempty" doc:"Why the registry couldn't be asked, when it couldn't"`
}

// InstallBundle installs a recipe's bundle when it can be had without
// compiling: unpacked from the cache, or downloaded from the registry and
// checked against its Sigstore signature. Otherwise it reports that the
// recipe has to be built, and in check mode what building it takes.
var InstallBundle = agent.Register(agent.Def[InstallBundleInput, InstallBundleOutput]{
	Name:    "builder.InstallBundle",
	Summary: "Install a runtime build",
	Description: "Installs the bundle of a recipe under /opt/racksail/runtimes when it is in the build cache or in the registry, whose " +
		"bundles must be signed by Racksail's builds workflow. When neither has it, it reports that the recipe has to be built here, " +
		"and in check mode what that downloads and takes.",
	Effects: func(in InstallBundleInput) []system.Effect {
		p, _ := planBuild(in.Recipe, in.Arch)
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: p.Prefix, Detail: "the build of recipe " + shortHash(p.Hash)}}
	},
	Run: runInstallBundle,
})

func runInstallBundle(ctx context.Context, env *agent.Env, in InstallBundleInput) (InstallBundleOutput, error) {
	p, err := planBuild(in.Recipe, in.Arch)
	if err != nil {
		return InstallBundleOutput{}, err
	}
	runtimes := env.System.Files.Beneath(system.RuntimesDir)
	cache := env.System.Files.Beneath(cacheDir)
	if m, ok := readBundle(ctx, runtimes, p.Prefix, p.Hash); ok {
		if !env.Check {
			touchUsed(ctx, cache, p.Hash)
		}
		return InstallBundleOutput{State: BundlePresent, Source: m.Source, Size: m.Size, Digest: m.Digest}, nil
	}
	install := system.Effect{Type: system.EffectFile, Action: "write", Target: p.Prefix, Detail: "the build of recipe " + shortHash(p.Hash)}
	if ref, ok := readRef(ctx, cache, p.Hash, p.Arch); ok {
		if _, err := cache.Stat(ctx, blobPath(ref.Layer.Digest)); err == nil {
			if env.Check {
				return InstallBundleOutput{Result: agent.Changed(install), State: BundleInstalled, Source: "cache", Size: ref.Layer.Size, Digest: ref.Layer.Digest}, nil
			}
			if err := ensureDirs(ctx, env); err != nil {
				return InstallBundleOutput{}, err
			}
			size, err := unpackBundle(ctx, env, p, ref.Layer.Digest, "cache")
			if err != nil {
				return InstallBundleOutput{}, err
			}
			touchUsed(ctx, cache, p.Hash)
			return InstallBundleOutput{Result: agent.Changed(install), State: BundleInstalled, Source: "cache", Size: size, Digest: ref.Layer.Digest}, nil
		}
	}
	out := InstallBundleOutput{State: BundleBuild}
	if in.Registry != "" {
		found, err := findPrebuilt(ctx, env, in.Registry, p)
		switch {
		case err != nil:
			out.RegistryProblem = err.Error()
			if env.Log != nil {
				env.Log.Warn("asking the registry for a prebuilt bundle", "registry", in.Registry, "hash", p.Hash, "error", err)
			}
		case found != nil:
			download := system.Effect{
				Type: system.EffectDownload, Action: "download", Target: path.Base(p.Prefix), Source: in.Registry + "@" + found.manifest,
				DownloadBytes: found.layer.Size, Detail: "a prebuilt bundle signed by Racksail's builds workflow",
			}
			if env.Check {
				return InstallBundleOutput{Result: agent.Changed(download, install), State: BundleInstalled, Source: "prebuilt", Size: found.layer.Size, Digest: found.layer.Digest}, nil
			}
			if err := ensureDirs(ctx, env); err != nil {
				return InstallBundleOutput{}, err
			}
			if err := pullPrebuilt(ctx, env, in, p, found); err != nil {
				return InstallBundleOutput{}, err
			}
			size, err := unpackBundle(ctx, env, p, found.layer.Digest, "prebuilt")
			if err != nil {
				return InstallBundleOutput{}, err
			}
			touchUsed(ctx, cache, p.Hash)
			return InstallBundleOutput{Result: agent.Changed(download, install), State: BundleInstalled, Source: "prebuilt", Size: size, Digest: found.layer.Digest}, nil
		}
	}
	if env.Check {
		out.Result = agent.Changed(buildEffects(ctx, env, p)...)
	}
	return out, nil
}

// buildEffects describes what compiling a recipe here takes: the build
// root when it isn't made yet, the sources the cache lacks, the build
// itself and its bundle.
func buildEffects(ctx context.Context, env *agent.Env, p BuildPlan) []system.Effect {
	cache := env.System.Files.Beneath(cacheDir)
	var out []system.Effect
	if _, err := cache.Stat(ctx, rootStamp(p.Root)); err != nil {
		deb, _ := Debian(p.Debian)
		out = append(out, system.Effect{
			Type: system.EffectDownload, Action: "download", Target: "the Debian " + deb.Version + " build root",
			Source: snapshotURL("debian", deb.Snapshot), DownloadBytes: rootDownloadEstimate, DiskBytes: rootDiskEstimate,
			Detail: "packages for building, from snapshot.debian.org as they were on " + snapshotDay(deb.Snapshot),
		})
	}
	for _, s := range p.Sources {
		if _, err := cache.Stat(ctx, sourcePath(s.SHA256)); err == nil {
			continue
		}
		out = append(out, system.Effect{Type: system.EffectDownload, Action: "download", Target: s.Name, Source: s.URL, DownloadBytes: s.Size})
	}
	verb := "compile"
	if p.Binary {
		verb = "unpack"
	}
	out = append(out,
		system.Effect{Type: system.EffectProcess, Action: verb, Target: buildUnit(p.Hash), MemoryBytes: defaultBuildMemoryMB << 20,
			Detail: fmt.Sprintf("%s %s at low priority, in a sandbox without network", runtimeTitles[p.Recipe.Runtime], p.Recipe.Version)},
		system.Effect{Type: system.EffectFile, Action: "write", Target: p.Prefix, DiskBytes: bundleDiskEstimate(p)},
	)
	return out
}

// Estimates for previews of what a build takes.
const (
	rootDownloadEstimate = 350 << 20
	rootDiskEstimate     = 1500 << 20
	defaultBuildMemoryMB = 2048
)

func bundleDiskEstimate(p BuildPlan) int64 {
	switch p.Recipe.Runtime {
	case PHP:
		return int64(60+8*len(p.Extensions)) << 20
	case Node:
		return 190 << 20
	case Python:
		return 280 << 20
	}
	return 120 << 20
}

func snapshotURL(archive, ts string) string {
	return "https://snapshot.debian.org/archive/" + archive + "/" + ts + "/"
}

// snapshotDay writes a snapshot's moment as a day, 2018-07-01.
func snapshotDay(ts string) string {
	if len(ts) < 8 {
		return ts
	}
	return ts[:4] + "-" + ts[4:6] + "-" + ts[6:8]
}

// Where the cache keeps things.
func rootDir(name string) string       { return path.Join(rootsDir, name) }
func rootStamp(name string) string     { return path.Join(rootsDir, name+".json") }
func sourcePath(sha string) string     { return path.Join(sourcesDir, sha) }
func blobPath(digest string) string    { return path.Join(blobsDir, oci.DigestHex(digest)) }
func usedStamp(hash string) string     { return path.Join(cacheDir, "used", hash) }
func refPath(hash, arch string) string { return path.Join(refsDir, hash+"-"+arch+".json") }
func workPath(hash string) string      { return path.Join(workDir, shortHash(hash)) }

// cachedRef is what the cache keeps of a pulled bundle.
type cachedRef struct {
	Registry string         `json:"registry"`
	Manifest string         `json:"manifest"`
	Layer    oci.Descriptor `json:"layer"`
}

func readRef(ctx context.Context, cache system.Files, hash, arch string) (cachedRef, bool) {
	data, err := cache.ReadFile(ctx, refPath(hash, arch), 64<<10)
	if err != nil {
		return cachedRef{}, false
	}
	var r cachedRef
	if json.Unmarshal(data, &r) != nil || !oci.ValidDigest(r.Layer.Digest) {
		return cachedRef{}, false
	}
	return r, true
}

// touchUsed records that a build is in use now, for the cleanup.
func touchUsed(ctx context.Context, cache system.Files, hash string) {
	if mkdirAll(ctx, cache, path.Dir(usedStamp(hash)), 0o755, system.Owner{}) == nil {
		_ = cache.WriteFile(ctx, usedStamp(hash), []byte(time.Now().UTC().Format(time.RFC3339)), 0o644, system.Owner{})
	}
}

// prebuilt is a bundle the registry has for a recipe.
type prebuilt struct {
	repo     oci.Repository
	manifest string
	layer    oci.Descriptor
	sig      oci.Descriptor
}

func registryClient(env *agent.Env) (*oci.Client, error) {
	r, ok := env.System.Packages.(system.Requester)
	if !ok {
		return nil, ErrNoRequests.New()
	}
	return &oci.Client{HTTP: r}, nil
}

// findPrebuilt looks for a recipe's bundle in the registry: an index
// tagged with the recipe hash, its entry for the architecture, and a
// manifest with the bundle and its signature. It returns nil when the
// registry has none.
func findPrebuilt(ctx context.Context, env *agent.Env, registry string, p BuildPlan) (*prebuilt, error) {
	repo, err := oci.ParseRepository(registry)
	if err != nil {
		return nil, err
	}
	c, err := registryClient(env)
	if err != nil {
		return nil, err
	}
	mt, data, _, err := c.Manifest(ctx, repo, p.Hash)
	if oci.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if mt != oci.MediaTypeIndex {
		return nil, fmt.Errorf("the registry's %s is a %s, not an index", shortHash(p.Hash), mt)
	}
	var ix oci.Index
	if err := json.Unmarshal(data, &ix); err != nil {
		return nil, err
	}
	entry, ok := ix.ForPlatform(p.Arch)
	if !ok {
		return nil, nil
	}
	_, data, digest, err := c.Manifest(ctx, repo, entry.Digest)
	if err != nil {
		return nil, err
	}
	var m oci.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m.ArtifactType != ArtifactType || m.Annotations[AnnotationHash] != p.Hash {
		return nil, fmt.Errorf("the registry's manifest for %s isn't a bundle of that recipe", shortHash(p.Hash))
	}
	layer, ok := m.Layer(MediaTypeBundle)
	if !ok {
		return nil, fmt.Errorf("the registry's manifest for %s has no bundle", shortHash(p.Hash))
	}
	sig, ok := m.Layer(MediaTypeSigstore)
	if !ok {
		return nil, ErrUnsigned.New("hash", shortHash(p.Hash), "reason", "it has no signature")
	}
	if layer.Size <= 0 || layer.Size > maxBundleBytes {
		return nil, fmt.Errorf("the registry's bundle for %s has %d bytes", shortHash(p.Hash), layer.Size)
	}
	return &prebuilt{repo: repo, manifest: digest, layer: layer, sig: sig}, nil
}

// maxBundleBytes bounds what a bundle may weigh, packed.
const maxBundleBytes = 2 << 30

// pullPrebuilt downloads a prebuilt bundle into the cache's blobs and
// checks its signature: a Sigstore bundle, published next to it, that
// signs the layer's digest as Racksail's builds workflow, against the
// trusted root the binary pins.
func pullPrebuilt(ctx context.Context, env *agent.Env, in InstallBundleInput, p BuildPlan, found *prebuilt) error {
	cache := env.System.Files.Beneath(cacheDir)
	c, err := registryClient(env)
	if err != nil {
		return err
	}
	root, err := trustedRoot(ctx, env, in.TrustedRoot)
	if err != nil {
		return ErrUnsigned.Wrap(err, "hash", shortHash(p.Hash), "reason", err.Error())
	}
	sig, err := c.ReadBlob(ctx, found.repo, found.sig, 1<<20)
	if err != nil {
		return err
	}
	sum, _ := hex.DecodeString(oci.DigestHex(found.layer.Digest))
	if _, err := sigstore.Verify(root, sig, sum, BuildsIdentity); err != nil {
		return ErrUnsigned.Wrap(err, "hash", shortHash(p.Hash), "reason", err.Error())
	}
	if err := mkdirAll(ctx, cache, blobsDir, 0o755, system.Owner{}); err != nil {
		return err
	}
	r, err := c.Blob(ctx, found.repo, found.layer)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := cache.WriteFrom(ctx, blobPath(found.layer.Digest), r, 0o644, system.Owner{}); err != nil {
		cache.Remove(ctx, blobPath(found.layer.Digest))
		return fmt.Errorf("downloading the bundle of %s: %w", shortHash(p.Hash), err)
	}
	ref, _ := json.Marshal(cachedRef{Registry: in.Registry, Manifest: found.manifest, Layer: found.layer})
	if err := mkdirAll(ctx, cache, refsDir, 0o755, system.Owner{}); err != nil {
		return err
	}
	return cache.WriteFile(ctx, refPath(p.Hash, p.Arch), ref, 0o644, system.Owner{})
}

// trustedRoot returns the Sigstore trusted root: the one the binary pins,
// from the cache when it was fetched before, otherwise from Sigstore's
// TUF repository, checked against the pin either way.
func trustedRoot(ctx context.Context, env *agent.Env, sha string) (*sigstore.TrustedRoot, error) {
	if sha == "" {
		sha = updates.SigstoreRootSHA256
	}
	cache := env.System.Files.Beneath(cacheDir)
	cached := path.Join(cacheDir, "sigstore", sha+".trusted_root.json")
	if data, err := cache.ReadFile(ctx, cached, 4<<20); err == nil {
		if root, err := updates.PinnedRoot(data); err == nil && sha256Hex(data) == sha {
			return root, nil
		}
	}
	url := updates.SigstoreTUF + "/targets/" + sha + ".trusted_root.json"
	r, err := env.System.Packages.Fetch(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("fetching Sigstore's trusted root: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(r, 4<<20))
	r.Close()
	if err != nil {
		return nil, err
	}
	if sha256Hex(data) != sha {
		return nil, errors.New("the trusted root fetched from Sigstore isn't the one asked for")
	}
	root, err := updates.PinnedRoot(data)
	if err != nil {
		return nil, err
	}
	if mkdirAll(ctx, cache, path.Dir(cached), 0o755, system.Owner{}) == nil {
		_ = cache.WriteFile(ctx, cached, data, 0o644, system.Owner{})
	}
	return root, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// unpackBundle unpacks a cached layer into the recipe's bundle directory:
// into a staging directory first, which is checked and renamed into place,
// so the directory is complete or not there at all.
func unpackBundle(ctx context.Context, env *agent.Env, p BuildPlan, digest, source string) (int64, error) {
	runtimes := env.System.Files.Beneath(system.RuntimesDir)
	cache := env.System.Files.Beneath(cacheDir)
	parent := path.Dir(p.Prefix)
	if err := mkdirAll(ctx, runtimes, parent, 0o755, system.Owner{}); err != nil {
		return 0, err
	}
	staging := path.Join(parent, system.TreeTempPrefix+"unpack-"+shortHash(p.Hash))
	_ = runtimes.RemoveAll(ctx, staging)
	archive := path.Join(parent, system.TreeTempPrefix+"bundle-"+shortHash(p.Hash)+".tar.gz")
	if err := copyFile(ctx, env.System.Files, blobPath(digest), archive, 0o600, system.Owner{}); err != nil {
		return 0, err
	}
	defer runtimes.Remove(ctx, archive)
	t, err := runtimes.OpenTree(ctx, parent)
	if err != nil {
		return 0, err
	}
	_, err = system.Unpack(ctx, t, system.UnpackSpec{Archive: path.Base(archive), Dest: path.Base(staging), Format: system.FormatTarGz, MaxBytes: 8 << 30})
	t.Close()
	if err != nil {
		runtimes.RemoveAll(ctx, staging)
		cache.Remove(ctx, blobPath(digest))
		return 0, fmt.Errorf("unpacking the bundle of %s: %w", shortHash(p.Hash), err)
	}
	return finishBundle(ctx, env, p, staging, source, digest, false)
}

// finishBundle checks a staged bundle, records what it is and renames it
// into place, replacing an older copy only when asked.
func finishBundle(ctx context.Context, env *agent.Env, p BuildPlan, staging, source, digest string, replace bool) (int64, error) {
	runtimes := env.System.Files.Beneath(system.RuntimesDir)
	size, err := checkBundle(ctx, env.System.Files, staging)
	if err != nil {
		runtimes.RemoveAll(ctx, staging)
		return 0, fmt.Errorf("the bundle of %s: %w", shortHash(p.Hash), err)
	}
	if _, err := runtimes.Stat(ctx, path.Join(staging, bundleBinary(p.Recipe.Runtime))); err != nil {
		runtimes.RemoveAll(ctx, staging)
		return 0, fmt.Errorf("the bundle of %s has no %s", shortHash(p.Hash), bundleBinary(p.Recipe.Runtime))
	}
	m, _ := json.MarshalIndent(BundleManifest{
		Format: bundleFormat, Hash: p.Hash, Recipe: p.Recipe, Arch: p.Arch, Debian: p.Debian, Source: source, Digest: digest,
		Size: size, Installed: time.Now().UTC(),
	}, "", "  ")
	if err := runtimes.WriteFile(ctx, path.Join(staging, bundleFile), append(m, '\n'), 0o644, system.Owner{}); err != nil {
		return 0, err
	}
	if err := runtimes.Chmod(ctx, staging, 0o755); err != nil {
		return 0, err
	}
	var old string
	if _, err := runtimes.Stat(ctx, p.Prefix); err == nil {
		if !replace {
			runtimes.RemoveAll(ctx, staging)
			return size, nil
		}
		old = path.Join(path.Dir(p.Prefix), system.TreeTempPrefix+"old-"+shortHash(p.Hash))
		_ = runtimes.RemoveAll(ctx, old)
		if err := env.System.Files.Rename(ctx, p.Prefix, old); err != nil {
			return 0, err
		}
	}
	if err := env.System.Files.Rename(ctx, staging, p.Prefix); err != nil {
		if old != "" {
			env.System.Files.Rename(ctx, old, p.Prefix)
		}
		return 0, err
	}
	if old != "" {
		_ = runtimes.RemoveAll(ctx, old)
	}
	return size, nil
}

// EnsureRootInput asks for a build root.
type EnsureRootInput struct {
	Debian string `json:"debian" doc:"The codename of the Debian release, such as bookworm"`
	Arch   string `json:"arch" enum:"amd64,arm64" doc:"The architecture"`
}

// Validate implements agent.Input.
func (in EnsureRootInput) Validate() error {
	if _, ok := Debian(in.Debian); !ok {
		return fmt.Errorf("the builder makes no build root of Debian %q", in.Debian)
	}
	if !archNames[in.Arch] {
		return fmt.Errorf("the builder doesn't build for %s", in.Arch)
	}
	return nil
}

// RootStamp records a build root.
type RootStamp struct {
	Name     string    `json:"name" doc:"The root's directory name"`
	Debian   string    `json:"debian" doc:"The Debian release's codename"`
	Arch     string    `json:"arch" doc:"The architecture"`
	Snapshot string    `json:"snapshot" doc:"The moment of snapshot.debian.org it was made from"`
	Packages []string  `json:"packages" doc:"The packages installed in it"`
	Created  time.Time `json:"created" doc:"When it was made"`
}

// EnsureRootOutput says what the root is.
type EnsureRootOutput struct {
	agent.Result
	Name string `json:"name" doc:"The root's directory name"`
	// Log is the end of mmdebstrap's output.
	Log string `json:"log,omitempty" doc:"The end of what mmdebstrap printed"`
}

// EnsureRoot makes a build root with mmdebstrap, from snapshot.debian.org
// as it was on the day the data tables name for the release, so every root
// of a release has the same packages. Old releases' archive keys are
// among Debian's removed ones, which apt is given too.
var EnsureRoot = agent.Register(agent.Def[EnsureRootInput, EnsureRootOutput]{
	Name:    "builder.EnsureRoot",
	Summary: "Make a build root",
	Description: "Makes a Debian build root with mmdebstrap from snapshot.debian.org, as the builder's tables say for the release, " +
		"under /var/cache/racksail/builder/roots. A root that is there already is left alone.",
	Effects: func(in EnsureRootInput) []system.Effect {
		deb, _ := Debian(in.Debian)
		return []system.Effect{{Type: system.EffectDownload, Action: "download", Target: "the Debian " + deb.Version + " build root",
			Source: snapshotURL("debian", deb.Snapshot), DownloadBytes: rootDownloadEstimate, DiskBytes: rootDiskEstimate}}
	},
	Run: func(ctx context.Context, env *agent.Env, in EnsureRootInput) (EnsureRootOutput, error) {
		deb, _ := Debian(in.Debian)
		name := rootName(deb, in.Arch)
		cache := env.System.Files.Beneath(cacheDir)
		if _, err := cache.Stat(ctx, rootStamp(name)); err == nil {
			return EnsureRootOutput{Name: name}, nil
		}
		effect := system.Effect{Type: system.EffectDownload, Action: "download", Target: "the Debian " + deb.Version + " build root",
			Source: snapshotURL("debian", deb.Snapshot), DownloadBytes: rootDownloadEstimate, DiskBytes: rootDiskEstimate}
		if env.Check {
			return EnsureRootOutput{Result: agent.Changed(effect), Name: name}, nil
		}
		if err := ensureDirs(ctx, env); err != nil {
			return EnsureRootOutput{}, err
		}
		if err := mkdirAll(ctx, cache, rootsDir, 0o755, system.Owner{}); err != nil {
			return EnsureRootOutput{}, err
		}
		staging := path.Join(rootsDir, system.TreeTempPrefix+name)
		if err := cache.RemoveAll(ctx, staging); err != nil {
			return EnsureRootOutput{}, err
		}
		out, err := env.System.Exec.Run(ctx, mmdebstrapCommand(deb, in.Arch, staging))
		log := tail(string(out.Stdout)+string(out.Stderr), 4096)
		if err != nil {
			cache.RemoveAll(ctx, staging)
			return EnsureRootOutput{Log: log}, ErrRootFailed.Wrap(err, "debian", deb.Version, "reason", err.Error())
		}
		if err := env.System.Files.Rename(ctx, staging, rootDir(name)); err != nil {
			return EnsureRootOutput{}, err
		}
		stamp, _ := json.MarshalIndent(RootStamp{Name: name, Debian: deb.Codename, Arch: in.Arch, Snapshot: deb.Snapshot, Packages: rootPackagesFor(deb), Created: time.Now().UTC()}, "", "  ")
		if err := cache.WriteFile(ctx, rootStamp(name), stamp, 0o644, system.Owner{}); err != nil {
			return EnsureRootOutput{}, err
		}
		return EnsureRootOutput{Result: agent.Changed(effect), Name: name, Log: log}, nil
	},
})

// mmdebstrapCommand makes a build root: the buildd variant with the
// release's build packages, from its snapshot and its security updates of
// the same day, whose Release files expired long ago.
func mmdebstrapCommand(deb *DebianRelease, arch, target string) system.Command {
	args := []string{
		"--mode=root", "--variant=buildd", "--format=directory", "--architectures=" + arch,
		"--include=" + strings.Join(rootPackagesFor(deb), ","),
		`--aptopt=Acquire::Check-Valid-Until "false"`, `--aptopt=Acquire::Retries "5"`,
	}
	if deb.OldKeys {
		args = append(args, "--keyring=/usr/share/keyrings/debian-archive-keyring.gpg", "--keyring=/usr/share/keyrings/debian-archive-removed-keys.gpg")
	}
	args = append(args, deb.Codename, target,
		"deb [check-valid-until=no] "+snapshotURL("debian", deb.Snapshot)+" "+deb.Codename+" main",
		"deb [check-valid-until=no] "+snapshotURL("debian-security", deb.Snapshot)+" "+deb.Security+" main")
	return system.Command{Path: programMmdebstrap, Args: args, Timeout: 2 * time.Hour, MaxOutput: 1 << 20}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

// BuildInput asks for a recipe to be compiled here.
type BuildInput struct {
	Recipe RecipeContent `json:"recipe" doc:"What is built"`
	Arch   string        `json:"arch" enum:"amd64,arm64" doc:"The server's architecture"`
	// Jobs, MemoryMB and Minutes bound the build.
	Jobs     int `json:"jobs" minimum:"1" maximum:"64" doc:"How many compile jobs run at once"`
	MemoryMB int `json:"memoryMB" minimum:"512" maximum:"262144" doc:"The most memory the build may use, in MB"`
	Minutes  int `json:"minutes" minimum:"10" maximum:"1440" doc:"How long the build may take, in minutes"`
	// Replace builds again a bundle that is installed, and swaps it in.
	Replace bool `json:"replace,omitempty" doc:"Build again even when the bundle is installed, and swap the new one in"`
}

// Validate implements agent.Input.
func (in BuildInput) Validate() error {
	if _, err := planBuild(in.Recipe, in.Arch); err != nil {
		return err
	}
	switch {
	case in.Jobs < 1 || in.Jobs > 64:
		return fmt.Errorf("jobs must be between 1 and 64")
	case in.MemoryMB < 512 || in.MemoryMB > 262144:
		return fmt.Errorf("memoryMB must be between 512 and 262144")
	case in.Minutes < 10 || in.Minutes > 1440:
		return fmt.Errorf("minutes must be between 10 and 1440")
	}
	return nil
}

// BuildOutput says how a build went.
type BuildOutput struct {
	agent.Result
	Size int64 `json:"size,omitempty" doc:"The bundle's size on disk, in bytes"`
	// Seconds is how long the build itself ran.
	Seconds int64 `json:"seconds,omitempty" doc:"How long the build ran, in seconds"`
}

// Build compiles a recipe in its build root: it downloads the sources,
// checking each against the checksum the tables pin, writes the build
// script, and runs it as a transient unit as racksail-builder, chrooted
// into the root, without network, at idle priority and within the limits
// given, whose output goes to the journal. The finished bundle is checked,
// recorded and renamed into place.
var Build = agent.Register(agent.Def[BuildInput, BuildOutput]{
	Name:    "builder.Build",
	Summary: "Compile a runtime build",
	Description: "Compiles a recipe in its Debian build root as a sandboxed transient unit, racksail-build-<hash>.service, run as " +
		"racksail-builder without network and at idle priority, after downloading the sources the builder's tables pin. The build " +
		"logs to the journal; the finished bundle is installed under /opt/racksail/runtimes.",
	Effects: func(in BuildInput) []system.Effect {
		p, _ := planBuild(in.Recipe, in.Arch)
		return []system.Effect{
			{Type: system.EffectProcess, Action: "compile", Target: buildUnit(p.Hash), MemoryBytes: int64(in.MemoryMB) << 20},
			{Type: system.EffectFile, Action: "write", Target: p.Prefix},
		}
	},
	Run: runBuild,
})

func runBuild(ctx context.Context, env *agent.Env, in BuildInput) (BuildOutput, error) {
	p, err := planBuild(in.Recipe, in.Arch)
	if err != nil {
		return BuildOutput{}, err
	}
	runtimes := env.System.Files.Beneath(system.RuntimesDir)
	cache := env.System.Files.Beneath(cacheDir)
	if _, ok := readBundle(ctx, runtimes, p.Prefix, p.Hash); ok && !in.Replace {
		return BuildOutput{}, nil
	}
	effects := []system.Effect{
		{Type: system.EffectProcess, Action: "compile", Target: buildUnit(p.Hash), MemoryBytes: int64(in.MemoryMB) << 20},
		{Type: system.EffectFile, Action: "write", Target: p.Prefix},
	}
	if env.Check {
		return BuildOutput{Result: agent.Changed(effects...)}, nil
	}
	if err := ensureDirs(ctx, env); err != nil {
		return BuildOutput{}, err
	}
	deb, _ := Debian(p.Debian)
	if _, err := cache.Stat(ctx, rootStamp(p.Root)); err != nil {
		return BuildOutput{}, ErrNoRoot.New("debian", deb.Version)
	}
	work := workPath(p.Hash)
	unit := buildUnit(p.Hash)
	// A build an earlier call left running is stopped: this one starts over.
	if st, err := env.System.Units.Status(ctx, unit); err == nil && (st.Active() || st.ActiveState == "activating") {
		if err := env.System.Units.Stop(ctx, unit); err != nil {
			return BuildOutput{}, err
		}
	}
	if err := cache.RemoveAll(ctx, work); err != nil {
		return BuildOutput{}, err
	}
	builder := system.Owner{User: builderUser, Group: builderUser}
	if err := mkdirAll(ctx, cache, work, 0o755, system.Owner{}); err != nil {
		return BuildOutput{}, err
	}
	for _, dir := range []string{work + "/tmp", work + "/prefix"} {
		if err := cache.Mkdir(ctx, dir, 0o755, builder); err != nil {
			return BuildOutput{}, err
		}
	}
	for _, s := range p.Sources {
		if err := fetchSource(ctx, env, s); err != nil {
			cache.RemoveAll(ctx, work)
			return BuildOutput{}, err
		}
	}
	planJSON, _ := json.MarshalIndent(p, "", "  ")
	if err := cache.WriteFile(ctx, path.Join(work, "build.json"), planJSON, 0o644, system.Owner{}); err != nil {
		return BuildOutput{}, err
	}
	if err := cache.WriteFile(ctx, path.Join(work, "build.sh"), []byte(RenderScript(p)), 0o644, system.Owner{}); err != nil {
		return BuildOutput{}, err
	}
	start := time.Now()
	cmd := BuildCommand(p, in.Jobs, in.MemoryMB, in.Minutes)
	_, err = env.System.Exec.Run(ctx, cmd)
	seconds := int64(time.Since(start).Seconds())
	if err != nil {
		if ctx.Err() != nil {
			// The panel stopped waiting, as when the build's job is canceled:
			// the unit stops with it rather than build on unwatched.
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			_ = env.System.Units.Stop(stop, unit)
			cancel()
		}
		cache.RemoveAll(context.WithoutCancel(ctx), work)
		return BuildOutput{Seconds: seconds}, ErrBuildFailed.Wrap(err, "what", runtimeTitles[p.Recipe.Runtime]+" "+p.Recipe.Version, "reason", buildFailure(err))
	}
	touchRoot(ctx, cache, p.Root)
	staging := path.Join(path.Dir(p.Prefix), system.TreeTempPrefix+"build-"+shortHash(p.Hash))
	if err := mkdirAll(ctx, runtimes, path.Dir(p.Prefix), 0o755, system.Owner{}); err != nil {
		return BuildOutput{}, err
	}
	_ = runtimes.RemoveAll(ctx, staging)
	if err := env.System.Files.Rename(ctx, path.Join(work, "prefix"), staging); err != nil {
		return BuildOutput{}, err
	}
	if err := chownTree(ctx, env.System.Files, staging); err != nil {
		return BuildOutput{}, err
	}
	size, err := finishBundle(ctx, env, p, staging, "local", "", true)
	cache.RemoveAll(ctx, work)
	if err != nil {
		return BuildOutput{Seconds: seconds}, ErrBuildFailed.Wrap(err, "what", runtimeTitles[p.Recipe.Runtime]+" "+p.Recipe.Version, "reason", err.Error())
	}
	touchUsed(ctx, cache, p.Hash)
	return BuildOutput{Result: agent.Changed(effects...), Size: size, Seconds: seconds}, nil
}

// buildFailure says why a build's unit failed, for its error.
func buildFailure(err error) string {
	var exit *system.ExitError
	if errors.As(err, &exit) {
		return "it exited with status " + strconv.Itoa(exit.ExitCode)
	}
	return err.Error()
}

// chownTree gives root what the build user built, so the bundle can't be
// changed by the user that runs builds.
func chownTree(ctx context.Context, files system.Files, dir string) error {
	view := files.Beneath(dir)
	var walk func(string) error
	walk = func(p string) error {
		info, err := view.Stat(ctx, p)
		if err != nil {
			return err
		}
		if info.IsSymlink() {
			return nil
		}
		if err := view.Chown(ctx, p, system.Owner{}); err != nil {
			return err
		}
		if !info.IsDir() {
			return view.Chmod(ctx, p, info.Mode.Perm()&^0o022)
		}
		entries, err := view.ReadDir(ctx, p)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := walk(e.Path); err != nil {
				return err
			}
		}
		return view.Chmod(ctx, p, 0o755)
	}
	return walk(dir)
}

// fetchSource downloads a source into the cache, keyed by its checksum,
// unless it is there already, and checks it against the checksum.
func fetchSource(ctx context.Context, env *agent.Env, s SourceFile) error {
	cache := env.System.Files.Beneath(cacheDir)
	if err := mkdirAll(ctx, cache, sourcesDir, 0o755, system.Owner{}); err != nil {
		return err
	}
	// A vendor archive is checked against its checksum and size before it
	// is unpacked, and a directory that is there already is kept.
	err := env.System.Packages.InstallArchive(ctx, system.Archive{
		URL: s.URL, SHA256: s.SHA256, Size: s.Size, Format: string(s.Format), Dest: sourcePath(s.SHA256), StripComponents: s.Strip,
	})
	if err != nil {
		return ErrSourceFailed.Wrap(err, "url", s.URL, "reason", err.Error())
	}
	return nil
}

// touchRoot records that a build root was used now, for the cleanup.
func touchRoot(ctx context.Context, cache system.Files, name string) {
	_ = cache.WriteFile(ctx, path.Join(rootsDir, name+".used"), []byte(time.Now().UTC().Format(time.RFC3339)), 0o644, system.Owner{})
}

// BuildCommand runs a build: a transient unit, chrooted into the build
// root, as the build user, with the sources read-only, a scratch directory
// and the bundle's prefix writable, no network and no way to gain
// privileges, at idle CPU and I/O priority and within the limits given.
// systemd-run waits for it and exits with its status; its output goes to
// the journal under the unit's name.
func BuildCommand(p BuildPlan, jobs, memoryMB, minutes int) system.Command {
	work := workPath(p.Hash)
	props := []string{"RootDirectory=" + rootDir(p.Root)}
	for _, s := range p.Sources {
		props = append(props, "BindReadOnlyPaths="+sourcePath(s.SHA256)+":/build/src/"+s.Name)
	}
	props = append(props,
		"BindReadOnlyPaths="+work+"/build.sh:/build/build.sh",
		"BindPaths="+work+"/tmp:/build/tmp",
		"BindPaths="+work+"/prefix:"+p.Prefix,
		"WorkingDirectory=/build/tmp",
		"Environment=RACKSAIL_JOBS="+strconv.Itoa(jobs),
		"PrivateNetwork=yes", "PrivateTmp=yes", "PrivateDevices=yes", "ProtectHome=yes", "ProtectSystem=strict",
		"NoNewPrivileges=yes", "ProtectKernelTunables=yes", "ProtectKernelModules=yes", "ProtectKernelLogs=yes",
		"ProtectControlGroups=yes", "ProtectClock=yes", "RestrictSUIDSGID=yes", "LockPersonality=yes",
		"RestrictRealtime=yes", "RestrictNamespaces=yes", "CapabilityBoundingSet=", "SystemCallArchitectures=native",
		"CPUSchedulingPolicy=idle", "IOSchedulingClass=idle", "CPUWeight=idle", "Nice=19",
		"MemoryMax="+strconv.Itoa(memoryMB)+"M", "MemorySwapMax=0", "TasksMax=4096",
		"RuntimeMaxSec="+strconv.Itoa(minutes*60),
	)
	args := []string{
		"--wait", "--collect", "--quiet", "--service-type=exec",
		"--unit=" + buildUnit(p.Hash),
		"--description=Racksail build of " + runtimeTitles[p.Recipe.Runtime] + " " + p.Recipe.Version + " (" + shortHash(p.Hash) + ")",
		"--slice=" + buildSlice,
		"--uid=" + builderUser, "--gid=" + builderUser,
	}
	for _, prop := range props {
		args = append(args, "--property="+prop)
	}
	args = append(args, "--", "/bin/sh", "/build/build.sh")
	return system.Command{Path: programSystemdRun, Args: args, Timeout: time.Duration(minutes+5) * time.Minute, MaxOutput: 64 << 10}
}

// SwitchBuildInput points a recipe's link at one of its builds.
type SwitchBuildInput struct {
	Link    string `json:"link" doc:"The recipe's link, under /opt/racksail/runtimes/current"`
	Runtime string `json:"runtime" enum:"php,node,python,ruby" doc:"The runtime"`
	Version string `json:"version" doc:"The runtime version"`
	Hash    string `json:"hash" pattern:"^[0-9a-f]{64}$" doc:"The recipe hash of the build to switch to"`
	// Restart are racksail-* services restarted once the link changed.
	Restart []string `json:"restart,omitempty" maxItems:"16" doc:"Racksail services restarted when the link changes"`
}

// Validate implements agent.Input.
func (in SwitchBuildInput) Validate() error {
	if path.Dir(in.Link) != linksDir || !idNamePattern.MatchString(path.Base(in.Link)) {
		return fmt.Errorf("%s isn't a recipe's link", in.Link)
	}
	if !slices.Contains(runtimeNames, in.Runtime) || !versionPattern.MatchString(in.Version) {
		return fmt.Errorf("%s %s isn't a runtime version", in.Runtime, in.Version)
	}
	if !ValidHash(in.Hash) {
		return fmt.Errorf("%q isn't a recipe hash", in.Hash)
	}
	for _, u := range in.Restart {
		if !unitPattern.MatchString(u) || !system.ValidUnitName(u) {
			return fmt.Errorf("%s isn't a Racksail service", u)
		}
	}
	return nil
}

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// SwitchBuildOutput says what the link pointed at before.
type SwitchBuildOutput struct {
	agent.Result
	// Pending says the build isn't installed yet, so nothing changed.
	Pending  bool   `json:"pending,omitempty" doc:"Whether the build isn't installed yet"`
	Previous string `json:"previous,omitempty" doc:"What the link pointed at before"`
}

// SwitchBuild points a recipe's link at a build, replacing the link in one
// rename so whatever follows it sees the old build or the new one, then
// restarts the services that run on it. A build that isn't installed yet
// leaves the link as it is.
var SwitchBuild = agent.Register(agent.Def[SwitchBuildInput, SwitchBuildOutput]{
	Name:    "builder.SwitchBuild",
	Summary: "Switch to a runtime build",
	Description: "Points a recipe's link under /opt/racksail/runtimes/current at one of its installed builds in a single rename, " +
		"then restarts the racksail-* services that run on it.",
	Effects: func(in SwitchBuildInput) []system.Effect {
		out := []system.Effect{{Type: system.EffectFile, Action: "link", Target: in.Link, Detail: BundlePath(in.Runtime, in.Version, in.Hash)}}
		for _, u := range in.Restart {
			out = append(out, system.Effect{Type: system.EffectService, Action: "restart", Target: u})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in SwitchBuildInput) (SwitchBuildOutput, error) {
		runtimes := env.System.Files.Beneath(system.RuntimesDir)
		target := BundlePath(in.Runtime, in.Version, in.Hash)
		if _, ok := readBundle(ctx, runtimes, target, in.Hash); !ok {
			return SwitchBuildOutput{Pending: true}, nil
		}
		var previous string
		if info, err := runtimes.Stat(ctx, in.Link); err == nil {
			if !info.IsSymlink() {
				return SwitchBuildOutput{}, fmt.Errorf("%s isn't a link: %w", in.Link, system.ErrInvalid)
			}
			previous = info.Target
		}
		if previous == target {
			return SwitchBuildOutput{Previous: previous}, nil
		}
		effects := []system.Effect{{Type: system.EffectFile, Action: "link", Target: in.Link, Detail: target}}
		for _, u := range in.Restart {
			effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: u})
		}
		if env.Check {
			return SwitchBuildOutput{Result: agent.Changed(effects...), Previous: previous}, nil
		}
		if err := ensureDirs(ctx, env); err != nil {
			return SwitchBuildOutput{}, err
		}
		if err := mkdirAll(ctx, runtimes, linksDir, 0o755, system.Owner{}); err != nil {
			return SwitchBuildOutput{}, err
		}
		staged := path.Join(linksDir, system.TreeTempPrefix+path.Base(in.Link))
		_ = runtimes.Remove(ctx, staged)
		if err := runtimes.Symlink(ctx, target, staged); err != nil {
			return SwitchBuildOutput{}, err
		}
		if err := runtimes.Rename(ctx, staged, in.Link); err != nil {
			runtimes.Remove(ctx, staged)
			return SwitchBuildOutput{}, err
		}
		touchUsed(ctx, env.System.Files.Beneath(cacheDir), in.Hash)
		for _, u := range in.Restart {
			st, err := env.System.Units.Status(ctx, u)
			if err != nil || st.LoadState == "not-found" {
				continue
			}
			if err := env.System.Units.Restart(ctx, u); err != nil {
				return SwitchBuildOutput{Result: agent.Changed(effects...), Previous: previous}, fmt.Errorf("restarting %s on the new build: %w", u, err)
			}
		}
		return SwitchBuildOutput{Result: agent.Changed(effects...), Previous: previous}, nil
	},
})

// CacheInput says what the cleanup keeps.
type CacheInput struct {
	// Keep are the recipe hashes recipes use, whose builds stay.
	Keep []string `json:"keep,omitempty" maxItems:"10000" doc:"Recipe hashes whose builds stay, as recipes use them"`
	// KeepUnusedDays is how long a build no recipe uses stays.
	KeepUnusedDays int `json:"keepUnusedDays" minimum:"0" maximum:"3650" doc:"How many days a build no recipe uses stays"`
	// KeepRootsDays is how long a build root no build used stays.
	KeepRootsDays int `json:"keepRootsDays" minimum:"0" maximum:"3650" doc:"How many days a build root no build used stays"`
	// MaxBytes caps the cache; the unused builds used longest ago go first.
	MaxBytes int64 `json:"maxBytes,omitempty" minimum:"0" doc:"The most the cache may hold, in bytes; 0 for no limit"`
	// All removes every unused build and root now, whatever their age.
	All bool `json:"all,omitempty" doc:"Remove every unused build and build root now"`
	// Purge removes everything the builder put on the server, in use or
	// not, as removing the module does.
	Purge bool `json:"purge,omitempty" doc:"Remove everything the builder put on the server, builds in use included"`
}

// Validate implements agent.Input.
func (in CacheInput) Validate() error {
	for _, h := range in.Keep {
		if !ValidHash(h) {
			return fmt.Errorf("%q isn't a recipe hash", h)
		}
	}
	if in.KeepUnusedDays < 0 || in.KeepRootsDays < 0 || in.MaxBytes < 0 {
		return fmt.Errorf("retention can't be negative")
	}
	return nil
}

// CachedBundle is a build in the cache.
type CachedBundle struct {
	Hash     string    `json:"hash" doc:"The recipe hash"`
	Runtime  string    `json:"runtime" doc:"The runtime"`
	Version  string    `json:"version" doc:"The runtime version"`
	Path     string    `json:"path" doc:"Where it is installed"`
	Size     int64     `json:"size" doc:"Its size on disk, in bytes"`
	Source   string    `json:"source,omitempty" doc:"prebuilt, local or cache"`
	LastUsed time.Time `json:"lastUsed,omitzero" doc:"When a recipe last used it"`
	InUse    bool      `json:"inUse" doc:"Whether a recipe uses it"`
}

// CachedRoot is a build root.
type CachedRoot struct {
	Name     string    `json:"name" doc:"The root's directory name"`
	Debian   string    `json:"debian" doc:"The Debian release's codename"`
	Arch     string    `json:"arch" doc:"The architecture"`
	Created  time.Time `json:"created" doc:"When it was made"`
	LastUsed time.Time `json:"lastUsed,omitzero" doc:"When a build last used it"`
}

// CacheOutput is what the cache holds, and what a cleanup removed.
type CacheOutput struct {
	agent.Result
	Bundles []CachedBundle `json:"bundles" doc:"The builds in the cache"`
	Roots   []CachedRoot   `json:"roots" doc:"The build roots"`
	// Bytes counts the builds' sizes and the cache's blobs and sources.
	Bytes   int64    `json:"bytes" doc:"What the builds, blobs and sources take, in bytes"`
	Removed []string `json:"removed,omitempty" doc:"What a cleanup removed, or would remove"`
	Freed   int64    `json:"freed,omitempty" doc:"What a cleanup freed, or would free, in bytes"`
}

// CacheInventory lists the build cache.
var CacheInventory = agent.Register(agent.Def[CacheInput, CacheOutput]{
	Name:     "builder.CacheInventory",
	Summary:  "List the build cache",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, in CacheInput) (CacheOutput, error) {
		return inventory(ctx, env, in.Keep)
	},
})

// CleanCache removes what the build cache no longer needs: builds no
// recipe uses that weren't used for the days kept, or every unused one, the
// least recently used first while the cache is over its size, and build
// roots no build used for their days. In check mode it reports what it
// would remove. Purge removes everything the builder put on the server.
var CleanCache = agent.Register(agent.Def[CacheInput, CacheOutput]{
	Name:    "builder.CleanCache",
	Summary: "Clean up the build cache",
	Description: "Removes builds under /opt/racksail/runtimes that no recipe uses once their days are up, with their cached " +
		"downloads, and build roots no build used for theirs; with purge, everything the builder put on the server.",
	Effects: func(in CacheInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "delete", Target: cacheDir, Detail: "builds and build roots nothing uses"}}
	},
	Run: runCleanCache,
})

func inventory(ctx context.Context, env *agent.Env, keep []string) (CacheOutput, error) {
	runtimes := env.System.Files.Beneath(system.RuntimesDir)
	cache := env.System.Files.Beneath(cacheDir)
	out := CacheOutput{Bundles: []CachedBundle{}, Roots: []CachedRoot{}}
	for _, rt := range runtimeNames {
		dir := path.Join(system.RuntimesDir, rt)
		entries, err := runtimes.ReadDir(ctx, dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := path.Base(e.Path)
			if !e.IsDir() || strings.HasPrefix(name, ".") {
				continue
			}
			data, err := runtimes.ReadFile(ctx, path.Join(dir, name, bundleFile), 1<<20)
			if err != nil {
				continue
			}
			var m BundleManifest
			if json.Unmarshal(data, &m) != nil || !ValidHash(m.Hash) || path.Join(dir, name) != BundlePath(rt, m.Recipe.Version, m.Hash) {
				continue
			}
			b := CachedBundle{Hash: m.Hash, Runtime: rt, Version: m.Recipe.Version, Path: path.Join(dir, name), Size: m.Size, Source: m.Source, InUse: slices.Contains(keep, m.Hash)}
			b.LastUsed = m.Installed
			if used, err := cache.ReadFile(ctx, usedStamp(m.Hash), 128); err == nil {
				if t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(used))); err == nil && t.After(b.LastUsed) {
					b.LastUsed = t
				}
			}
			out.Bundles = append(out.Bundles, b)
			out.Bytes += m.Size
		}
	}
	if entries, err := cache.ReadDir(ctx, rootsDir); err == nil {
		for _, e := range entries {
			name := path.Base(e.Path)
			if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
				continue
			}
			data, err := cache.ReadFile(ctx, e.Path, 1<<20)
			if err != nil {
				continue
			}
			var s RootStamp
			if json.Unmarshal(data, &s) != nil || s.Name+".json" != name {
				continue
			}
			r := CachedRoot{Name: s.Name, Debian: s.Debian, Arch: s.Arch, Created: s.Created, LastUsed: s.Created}
			if used, err := cache.ReadFile(ctx, path.Join(rootsDir, s.Name+".used"), 128); err == nil {
				if t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(used))); err == nil {
					r.LastUsed = t
				}
			}
			out.Roots = append(out.Roots, r)
		}
	}
	for _, dir := range []string{blobsDir, sourcesDir} {
		if entries, err := cache.ReadDir(ctx, dir); err == nil {
			for _, e := range entries {
				out.Bytes += e.Size
			}
		}
	}
	slices.SortFunc(out.Bundles, func(a, b CachedBundle) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(out.Roots, func(a, b CachedRoot) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func runCleanCache(ctx context.Context, env *agent.Env, in CacheInput) (CacheOutput, error) {
	inv, err := inventory(ctx, env, in.Keep)
	if err != nil {
		return CacheOutput{}, err
	}
	runtimes := env.System.Files.Beneath(system.RuntimesDir)
	cache := env.System.Files.Beneath(cacheDir)
	now := time.Now()
	var removeBundles []CachedBundle
	var keptUnused []CachedBundle
	for _, b := range inv.Bundles {
		switch {
		case in.Purge:
			removeBundles = append(removeBundles, b)
		case b.InUse:
		case in.All || now.Sub(b.LastUsed) >= time.Duration(in.KeepUnusedDays)*24*time.Hour:
			removeBundles = append(removeBundles, b)
		default:
			keptUnused = append(keptUnused, b)
		}
	}
	if in.MaxBytes > 0 {
		total := inv.Bytes
		for _, b := range removeBundles {
			total -= b.Size
		}
		slices.SortFunc(keptUnused, func(a, b CachedBundle) int { return a.LastUsed.Compare(b.LastUsed) })
		for _, b := range keptUnused {
			if total <= in.MaxBytes {
				break
			}
			removeBundles = append(removeBundles, b)
			total -= b.Size
		}
	}
	var removeRoots []CachedRoot
	for _, r := range inv.Roots {
		if in.Purge || in.All || now.Sub(r.LastUsed) >= time.Duration(in.KeepRootsDays)*24*time.Hour {
			removeRoots = append(removeRoots, r)
		}
	}
	out := inv
	var effects []system.Effect
	for _, b := range removeBundles {
		out.Removed = append(out.Removed, b.Path)
		out.Freed += b.Size
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: b.Path, DiskBytes: -b.Size})
	}
	for _, r := range removeRoots {
		out.Removed = append(out.Removed, rootDir(r.Name))
		effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: rootDir(r.Name)})
	}
	purgeTargets := []string{}
	if in.Purge {
		for _, p := range []string{cacheDir, linksDir} {
			if _, err := env.System.Files.Stat(ctx, p); err == nil {
				purgeTargets = append(purgeTargets, p)
				effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: p})
			}
		}
	}
	if len(effects) == 0 {
		return out, nil
	}
	out.Result = agent.Changed(effects...)
	if env.Check {
		return out, nil
	}
	for _, b := range removeBundles {
		if err := runtimes.RemoveAll(ctx, b.Path); err != nil {
			return out, err
		}
		cache.Remove(ctx, usedStamp(b.Hash))
		for _, arch := range []string{AMD64, ARM64} {
			if ref, ok := readRef(ctx, cache, b.Hash, arch); ok {
				cache.Remove(ctx, blobPath(ref.Layer.Digest))
				cache.Remove(ctx, refPath(b.Hash, arch))
			}
		}
		// A runtime's directory goes once its last build has.
		parent := path.Dir(b.Path)
		if entries, err := runtimes.ReadDir(ctx, parent); err == nil && len(entries) == 0 {
			runtimes.Remove(ctx, parent)
		}
	}
	for _, r := range removeRoots {
		if err := cache.RemoveAll(ctx, rootDir(r.Name)); err != nil {
			return out, err
		}
		cache.Remove(ctx, rootStamp(r.Name))
		cache.Remove(ctx, path.Join(rootsDir, r.Name+".used"))
	}
	// Sources are kept as long as the roots they were built in.
	if entries, err := cache.ReadDir(ctx, sourcesDir); err == nil {
		for _, e := range entries {
			if in.All || now.Sub(e.ModTime) >= time.Duration(in.KeepRootsDays)*24*time.Hour {
				cache.Remove(ctx, e.Path)
			}
		}
	}
	for _, p := range purgeTargets {
		if err := env.System.Files.RemoveAll(ctx, p); err != nil {
			return out, err
		}
	}
	if in.Purge {
		// The runtimes directory goes too when the builder was all it held.
		if entries, err := env.System.Files.ReadDir(ctx, system.RuntimesDir); err == nil && len(entries) == 0 {
			env.System.Files.Remove(ctx, system.RuntimesDir)
		}
		// The parent of the cache holds nothing else of Racksail's.
		if entries, err := env.System.Files.ReadDir(ctx, path.Dir(cacheDir)); err == nil && len(entries) == 0 {
			env.System.Files.Remove(ctx, path.Dir(cacheDir))
		}
	}
	return out, nil
}

// ensureDirs creates the builder's two roots, the build cache and the
// runtimes directory, whose parents belong to the system; everything
// below them is reached through views that follow no links.
func ensureDirs(ctx context.Context, env *agent.Env) error {
	for _, dir := range []string{cacheDir, system.RuntimesDir} {
		if err := mkdirAll(ctx, env.System.Files, dir, 0o755, system.Owner{}); err != nil {
			return err
		}
	}
	return nil
}

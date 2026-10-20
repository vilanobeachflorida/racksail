package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
	"github.com/vilanobeachflorida/racksail/modules/builder"
	"github.com/vilanobeachflorida/racksail/modules/builder/oci"
)

// runners are the GitHub-hosted runners that build each architecture,
// natively, as a server of it would.
var runners = map[string]string{builder.AMD64: "ubuntu-24.04", builder.ARM64: "ubuntu-24.04-arm"}

var archs = []string{builder.AMD64, builder.ARM64}

// perJob is how many recipes a job builds, one after the other, in the
// build root it makes once: few enough that a job ends well within the
// six hours GitHub allows it.
const perJob = 4

// maxJobs is the most jobs a matrix may have; the rest wait for the next
// run.
const maxJobs = 256

// target is a recipe to prebuild for an architecture.
type target struct {
	Recipe builder.RecipeContent
	Hash   string
	Arch   string
	Debian string
}

// job is one job of the workflow's build matrix: recipes that build in the
// same root on one architecture.
type job struct {
	Name   string `json:"name"`
	Arch   string `json:"arch"`
	Runner string `json:"runner"`
	// Recipes are the hashes to build, separated by spaces.
	Recipes string `json:"recipes"`
}

// popular maps the hashes of the popular recipes to their content.
func popular() map[string]builder.RecipeContent {
	out := map[string]builder.RecipeContent{}
	for _, c := range builder.PopularRecipes() {
		out[c.Hash()] = c
	}
	return out
}

// platforms returns the manifests the registry's index of a recipe hash
// lists, by architecture; none when it has no index of the hash.
func platforms(ctx context.Context, c *oci.Client, repo oci.Repository, hash string) (map[string]oci.Descriptor, error) {
	mt, data, _, err := c.Manifest(ctx, repo, hash)
	if oci.IsNotFound(err) {
		return map[string]oci.Descriptor{}, nil
	}
	if err != nil {
		return nil, err
	}
	if mt != oci.MediaTypeIndex {
		return nil, fmt.Errorf("the registry's %s is a %s, not an index", hash, mt)
	}
	var ix oci.Index
	if err := json.Unmarshal(data, &ix); err != nil {
		return nil, fmt.Errorf("reading the index of %s: %w", hash, err)
	}
	out := map[string]oci.Descriptor{}
	for _, m := range ix.Manifests {
		if m.Platform != nil && m.Platform.OS == "linux" && slices.Contains(archs, m.Platform.Architecture) {
			out[m.Platform.Architecture] = m
		}
	}
	return out, nil
}

// missing returns the recipes, on each architecture, that the registry
// has no bundle of.
func missing(ctx context.Context, c *oci.Client, repo oci.Repository, recipes []builder.RecipeContent) ([]target, error) {
	var out []target
	for _, r := range recipes {
		rel, ok := builder.LookupRelease(r.Runtime, r.Version)
		if !ok {
			return nil, fmt.Errorf("the builder doesn't know %s", r.Title())
		}
		hash := r.Hash()
		have, err := platforms(ctx, c, repo, hash)
		if err != nil {
			return nil, err
		}
		for _, arch := range archs {
			if _, ok := have[arch]; !ok {
				out = append(out, target{Recipe: r, Hash: hash, Arch: arch, Debian: rel.Debian})
			}
		}
	}
	return out, nil
}

// plan groups targets into the jobs of the build matrix, by architecture
// and build root, perJob recipes at most to a job.
func plan(targets []target) []job {
	type key struct{ arch, debian string }
	groups := map[key][]target{}
	var keys []key
	for _, t := range targets {
		k := key{t.Arch, t.Debian}
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], t)
	}
	sort.SliceStable(keys, func(i, j int) bool {
		if keys[i].arch != keys[j].arch {
			return keys[i].arch < keys[j].arch
		}
		return debianOrder(keys[i].debian) < debianOrder(keys[j].debian)
	})
	var out []job
	for _, k := range keys {
		ts := groups[k]
		n := (len(ts) + perJob - 1) / perJob
		deb, _ := builder.Debian(k.debian)
		for i := range n {
			chunk := ts[i*perJob : min((i+1)*perJob, len(ts))]
			hashes := make([]string, len(chunk))
			for j, t := range chunk {
				hashes[j] = t.Hash
			}
			name := fmt.Sprintf("Debian %s, %s", deb.Version, k.arch)
			if n > 1 {
				name += fmt.Sprintf(", %d of %d", i+1, n)
			}
			out = append(out, job{Name: name, Arch: k.arch, Runner: runners[k.arch], Recipes: strings.Join(hashes, " ")})
		}
	}
	if len(out) > maxJobs {
		out = out[:maxJobs]
	}
	return out
}

// debianOrder orders Debian releases by their version.
func debianOrder(codename string) int {
	d, ok := builder.Debian(codename)
	if !ok {
		return 0
	}
	n, _ := strconv.Atoi(d.Version)
	return n
}

// buildOptions bound the builds on a runner.
type buildOptions struct {
	Arch                    string
	Jobs, MemoryMB, Minutes int
	// Open opens the directory of an installed bundle: on a runner, the
	// directory itself, and in tests a simulated server's copy of it.
	Open func(dir string) (fs.FS, error)
	// Out is where the layers are written.
	Out string
	// Every is how often a build's journal is read.
	Every time.Duration
}

// openDir opens a directory of this machine.
func openDir(dir string) (fs.FS, error) { return os.DirFS(dir), nil }

// layerFile is the layer of a recipe's bundle for an architecture.
func layerFile(dir, hash, arch string) string {
	return filepath.Join(dir, hash+"-"+arch+".tar.gz")
}

// roots makes the build roots of recipes on an architecture, each once,
// and returns their names.
func roots(ctx context.Context, client agent.Client, recipes []builder.RecipeContent, arch string, log io.Writer) ([]string, error) {
	var names []string
	seen := map[string]bool{}
	for _, c := range recipes {
		rel, ok := builder.LookupRelease(c.Runtime, c.Version)
		if !ok {
			return names, fmt.Errorf("the builder doesn't know %s", c.Title())
		}
		if seen[rel.Debian] {
			continue
		}
		seen[rel.Debian] = true
		deb, _ := builder.Debian(rel.Debian)
		fmt.Fprintf(log, "::group::The Debian %s build root, %s\n", deb.Version, arch)
		out, err := builder.EnsureRoot.Call(ctx, client, builder.EnsureRootInput{Debian: rel.Debian, Arch: arch}, agent.CallOptions{})
		if out.Log != "" {
			fmt.Fprintln(log, out.Log)
		}
		fmt.Fprintln(log, "::endgroup::")
		if err != nil {
			return names, fmt.Errorf("the Debian %s build root: %w", deb.Version, err)
		}
		names = append(names, out.Name)
	}
	return names, nil
}

// build compiles recipes on this machine through the agent's operations,
// as a server does, and packs each bundle as its layer. A build that fails
// doesn't stop the others; build returns the layers it wrote and what
// failed.
func build(ctx context.Context, client agent.Client, recipes []builder.RecipeContent, o buildOptions, log io.Writer) ([]string, error) {
	if _, err := agent.Execute(ctx, client, []agent.Step{builder.BuildUser()}, agent.CallOptions{}, nil); err != nil {
		return nil, err
	}
	var files []string
	var errs []error
	for _, c := range recipes {
		file, err := buildOne(ctx, client, c, o, log)
		if err != nil {
			fmt.Fprintf(log, "::error::%s: %v\n", c.Title(), err)
			errs = append(errs, fmt.Errorf("%s: %w", c.Title(), err))
			continue
		}
		files = append(files, file)
	}
	return files, errors.Join(errs...)
}

func buildOne(ctx context.Context, client agent.Client, c builder.RecipeContent, o buildOptions, log io.Writer) (string, error) {
	rel, ok := builder.LookupRelease(c.Runtime, c.Version)
	if !ok {
		return "", fmt.Errorf("the builder doesn't know %s", c.Title())
	}
	hash := c.Hash()
	fmt.Fprintf(log, "::group::%s, %s\n", c.Title(), hash)
	root, err := builder.EnsureRoot.Call(ctx, client, builder.EnsureRootInput{Debian: rel.Debian, Arch: o.Arch}, agent.CallOptions{})
	if root.Log != "" {
		fmt.Fprintln(log, root.Log)
	}
	if err != nil {
		fmt.Fprintln(log, "::endgroup::")
		return "", err
	}
	in := builder.BuildInput{Recipe: c, Arch: o.Arch, Jobs: o.Jobs, MemoryMB: o.MemoryMB, Minutes: o.Minutes}
	out, err := builder.FollowBuild(ctx, client, in, agent.CallOptions{}, o.Every, func(_ slog.Level, msg string) { fmt.Fprintln(log, msg) })
	fmt.Fprintln(log, "::endgroup::")
	if err != nil {
		return "", err
	}
	fsys, err := o.Open(builder.BundlePath(c.Runtime, c.Version, hash))
	if err != nil {
		return "", err
	}
	layer, err := builder.PackBundle(fsys)
	if err != nil {
		return "", fmt.Errorf("packing the bundle: %w", err)
	}
	file := layerFile(o.Out, hash, o.Arch)
	if err := os.WriteFile(file, layer, 0o644); err != nil {
		return "", err
	}
	fmt.Fprintf(log, "built %s in %s: %d bytes installed, %d packed, %s\n", c.Title(), time.Duration(out.Seconds)*time.Second, out.Size, len(layer), file)
	return file, nil
}

var (
	layerName    = regexp.MustCompile(`^([0-9a-f]{64})-(amd64|arm64)\.tar\.gz$`)
	manifestName = regexp.MustCompile(`^([0-9a-f]{64})-(amd64|arm64)\.manifest\.json$`)
)

// signatureSuffix names the Sigstore bundle cosign writes beside a layer.
const signatureSuffix = ".sigstore.json"

// pushed is a manifest pushed for an architecture's bundle of a recipe,
// which the index job tags the recipe hash with.
type pushed struct {
	Hash     string         `json:"hash"`
	Manifest oci.Descriptor `json:"manifest"`
}

// push uploads the signed layers in dir, each with its signature as its
// manifest's second layer, after checking the signature as a server will,
// and writes beside each layer the descriptor of its manifest.
func push(ctx context.Context, c *oci.Client, repo oci.Repository, dir string, root *sigstore.TrustedRoot, identity sigstore.Identity, log io.Writer) ([]pushed, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	recipes := popular()
	var out []pushed
	for _, e := range entries {
		m := layerName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		hash, arch := m[1], m[2]
		recipe, ok := recipes[hash]
		if !ok {
			return out, fmt.Errorf("%s isn't the hash of a popular recipe", hash)
		}
		file := filepath.Join(dir, e.Name())
		layer, err := os.ReadFile(file)
		if err != nil {
			return out, err
		}
		sig, err := os.ReadFile(file + signatureSuffix)
		if err != nil {
			return out, fmt.Errorf("%s has no signature: %w", e.Name(), err)
		}
		sum := sha256.Sum256(layer)
		if _, err := sigstore.Verify(root, sig, sum[:], identity); err != nil {
			return out, fmt.Errorf("servers would refuse the signature of %s: %w", e.Name(), err)
		}
		a, err := builder.NewArtifact(recipe, arch, layer, sig)
		if err != nil {
			return out, err
		}
		for _, blob := range [][]byte{oci.EmptyConfig, layer, sig} {
			if _, err := c.PushBlob(ctx, repo, blob); err != nil {
				return out, fmt.Errorf("pushing %s: %w", e.Name(), err)
			}
		}
		if _, err := c.PushManifest(ctx, repo, "", oci.MediaTypeManifest, a.Manifest); err != nil {
			return out, fmt.Errorf("pushing the manifest of %s: %w", e.Name(), err)
		}
		p := pushed{Hash: hash, Manifest: a.Descriptor}
		data, _ := json.MarshalIndent(p, "", "  ")
		if err := os.WriteFile(filepath.Join(dir, hash+"-"+arch+".manifest.json"), append(data, '\n'), 0o644); err != nil {
			return out, err
		}
		fmt.Fprintf(log, "pushed %s for %s as %s\n", recipe.Title(), arch, a.Descriptor.Digest)
		out = append(out, p)
	}
	return out, nil
}

// index tags each recipe hash that dir has manifests of with an index of
// its architectures: those pushed, and those the registry's index of the
// hash listed before.
func index(ctx context.Context, c *oci.Client, repo oci.Repository, dir string, log io.Writer) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	found := map[string]map[string]oci.Descriptor{}
	for _, e := range entries {
		m := manifestName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var p pushed
		if err := json.Unmarshal(data, &p); err != nil {
			return nil, fmt.Errorf("reading %s: %w", e.Name(), err)
		}
		if p.Hash != m[1] || p.Manifest.Platform == nil || p.Manifest.Platform.Architecture != m[2] || !oci.ValidDigest(p.Manifest.Digest) {
			return nil, fmt.Errorf("%s doesn't describe the manifest its name says", e.Name())
		}
		if found[p.Hash] == nil {
			found[p.Hash] = map[string]oci.Descriptor{}
		}
		found[p.Hash][m[2]] = p.Manifest
	}
	hashes := make([]string, 0, len(found))
	for h := range found {
		hashes = append(hashes, h)
	}
	sort.Strings(hashes)
	for _, hash := range hashes {
		have, err := platforms(ctx, c, repo, hash)
		if err != nil {
			return nil, err
		}
		for arch, d := range found[hash] {
			have[arch] = d
		}
		manifests := make([]oci.Descriptor, 0, len(have))
		for _, d := range have {
			manifests = append(manifests, d)
		}
		data, err := builder.ArtifactIndex(hash, manifests)
		if err != nil {
			return nil, err
		}
		if _, err := c.PushManifest(ctx, repo, hash, oci.MediaTypeIndex, data); err != nil {
			return nil, fmt.Errorf("tagging %s: %w", hash, err)
		}
		fmt.Fprintf(log, "tagged %s with %d architectures\n", hash, len(manifests))
	}
	return hashes, nil
}

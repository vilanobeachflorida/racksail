package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore/sigstoretest"
	"github.com/vilanobeachflorida/racksail/modules/builder"
	"github.com/vilanobeachflorida/racksail/modules/builder/oci"
	"github.com/vilanobeachflorida/racksail/modules/builder/oci/ocitest"
)

var ctx = context.Background()

func registry(t *testing.T) (*oci.Client, oci.Repository) {
	t.Helper()
	reg := ocitest.New()
	t.Cleanup(reg.Close)
	repo, err := oci.ParseRepository(reg.Host() + "/racksail/runtimes")
	if err != nil {
		t.Fatal(err)
	}
	return &oci.Client{HTTP: reg.Client(), Username: reg.Username, Password: reg.Password}, repo
}

// recipe returns the popular recipe of a line's newest release with the most
// extensions.
func recipe(t *testing.T, runtime, line string) builder.RecipeContent {
	t.Helper()
	newest, _ := builder.LatestRelease(runtime, line)
	var found *builder.RecipeContent
	for _, c := range builder.PopularRecipes() {
		if c.Runtime == runtime && c.Version == newest.Version && (found == nil || len(c.Extensions) > len(found.Extensions)) {
			found = &c
		}
	}
	if found == nil {
		t.Fatalf("no popular recipe of %s %s", runtime, line)
	}
	return *found
}

// sign signs the layers in dir as identity, as cosign does in the
// workflow.
func sign(t *testing.T, s *sigstoretest.Sigstore, dir string, identity sigstore.Identity) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !layerName.MatchString(e.Name()) {
			continue
		}
		layer, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(layer)
		sig := s.SignDigest(sum[:], identity.Subject, identity.Issuer, sigstoretest.Options{})
		if err := os.WriteFile(filepath.Join(dir, e.Name()+signatureSuffix), sig, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func layerFiles(t *testing.T, layer []byte) []string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(layer))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
}

func TestPrebuildsAreBuiltSignedAndPublishedAsServersLookThemUp(t *testing.T) {
	dir := t.TempDir()
	m, err := sim.Open(filepath.Join(dir, "machine"), sim.Options{Packages: []string{"mmdebstrap"}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	client := agent.NewLocal(m.Backend(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	php, node := recipe(t, builder.PHP, "8.4"), recipe(t, builder.Node, builder.Releases(builder.Node)[0].Line())
	out := filepath.Join(dir, "dist")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	o := buildOptions{
		Arch: builder.AMD64, Jobs: 2, MemoryMB: 1024, Minutes: 30, Out: out, Every: 5 * time.Millisecond,
		Open: func(p string) (fs.FS, error) {
			if err := m.Flush(); err != nil {
				return nil, err
			}
			return os.DirFS(m.HostPath(p)), nil
		},
	}
	files, err := build(ctx, client, []builder.RecipeContent{php, node}, o, &log)
	if err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if len(files) != 2 || files[0] != layerFile(out, php.Hash(), builder.AMD64) {
		t.Fatalf("layers: %v", files)
	}
	if !strings.Contains(log.String(), "::group::PHP "+php.Version) || !strings.Contains(log.String(), "==> Configuring PHP "+php.Version) {
		t.Errorf("the build's log isn't in the output:\n%s", log.String())
	}
	layer, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	names := layerFiles(t, layer)
	if !slices.Contains(names, "bin/php") || !slices.Contains(names, "lib/php/extensions/no-debug-non-zts/redis.so") ||
		!slices.Contains(names, ".racksail-build.json") || slices.Contains(names, ".racksail-bundle.json") {
		t.Errorf("the layer holds %v", names)
	}

	// The signature must be the builds workflow's, as servers check it.
	s := sigstoretest.New()
	root, err := sigstore.ParseTrustedRoot(s.TrustedRoot())
	if err != nil {
		t.Fatal(err)
	}
	c, repo := registry(t)
	release := sigstore.Identity{Subject: "https://github.com/" + updates.Repository + "/.github/workflows/release.yml@refs/heads/main", Issuer: updates.Issuer}
	sign(t, s, out, release)
	if _, err := push(ctx, c, repo, out, root, builder.BuildsIdentity, &log); err == nil || !strings.Contains(err.Error(), "servers would refuse") {
		t.Fatalf("a layer signed by another workflow was pushed: %v", err)
	}
	sign(t, s, out, builder.BuildsIdentity)
	pushed, err := push(ctx, c, repo, out, root, builder.BuildsIdentity, &log)
	if err != nil || len(pushed) != 2 {
		t.Fatalf("push: %+v, %v", pushed, err)
	}
	hashes, err := index(ctx, c, repo, out, &log)
	if err != nil || len(hashes) != 2 {
		t.Fatalf("index: %v, %v", hashes, err)
	}

	// A server finds the bundle by the recipe's hash and architecture.
	mt, data, _, err := c.Manifest(ctx, repo, php.Hash())
	if err != nil || mt != oci.MediaTypeIndex {
		t.Fatalf("the index: %s, %v", mt, err)
	}
	var ix oci.Index
	if err := json.Unmarshal(data, &ix); err != nil {
		t.Fatal(err)
	}
	entry, ok := ix.ForPlatform(builder.AMD64)
	if !ok || ix.Annotations[builder.AnnotationHash] != php.Hash() {
		t.Fatalf("the index lists %+v", ix)
	}
	_, data, _, err = c.Manifest(ctx, repo, entry.Digest)
	if err != nil {
		t.Fatal(err)
	}
	var man oci.Manifest
	if err := json.Unmarshal(data, &man); err != nil {
		t.Fatal(err)
	}
	l, okLayer := man.Layer(builder.MediaTypeBundle)
	sigDesc, okSig := man.Layer(builder.MediaTypeSigstore)
	if man.ArtifactType != builder.ArtifactType || man.Annotations[builder.AnnotationHash] != php.Hash() || !okLayer || !okSig {
		t.Fatalf("the manifest: %+v", man)
	}
	got, err := c.ReadBlob(ctx, repo, l, 1<<30)
	if err != nil || !bytes.Equal(got, layer) {
		t.Fatalf("the layer: %d bytes, %v", len(got), err)
	}
	sig, err := c.ReadBlob(ctx, repo, sigDesc, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(got)
	if _, err := sigstore.Verify(root, sig, sum[:], builder.BuildsIdentity); err != nil {
		t.Errorf("the published signature: %v", err)
	}

	// The registry now lacks only the other architecture, which a later
	// job adds to the index without dropping this one.
	targets, err := missing(ctx, c, repo, []builder.RecipeContent{php, node})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 || targets[0].Arch != builder.ARM64 || targets[1].Arch != builder.ARM64 {
		t.Fatalf("missing: %+v", targets)
	}
	arm := filepath.Join(dir, "arm")
	if err := os.Mkdir(arm, 0o755); err != nil {
		t.Fatal(err)
	}
	// The amd64 layer isn't pushed as the arm64 build: its statement says
	// what it is, which servers check.
	if err := os.WriteFile(layerFile(arm, php.Hash(), builder.ARM64), layer, 0o644); err != nil {
		t.Fatal(err)
	}
	sign(t, s, arm, builder.BuildsIdentity)
	if _, err := push(ctx, c, repo, arm, root, builder.BuildsIdentity, &log); err == nil || !strings.Contains(err.Error(), "built for amd64, not arm64") {
		t.Fatalf("the amd64 layer was pushed as the arm64 build: %v", err)
	}
	// The arm64 job runs on a runner of its own, without the amd64 build.
	if err := m.Backend().Files.RemoveAll(ctx, builder.BundlePath(php.Hash())); err != nil {
		t.Fatal(err)
	}
	o.Arch, o.Out = builder.ARM64, arm
	if _, err := build(ctx, client, []builder.RecipeContent{php}, o, &log); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	sign(t, s, arm, builder.BuildsIdentity)
	if _, err := push(ctx, c, repo, arm, root, builder.BuildsIdentity, &log); err != nil {
		t.Fatal(err)
	}
	if _, err := index(ctx, c, repo, arm, &log); err != nil {
		t.Fatal(err)
	}
	have, err := platforms(ctx, c, repo, php.Hash())
	if err != nil || len(have) != 2 || have[builder.AMD64].Digest != entry.Digest {
		t.Errorf("after the arm64 job the index lists %+v, %v", have, err)
	}
}

func TestPlansGroupRecipesByRootAndArchitecture(t *testing.T) {
	c, repo := registry(t)
	recipes := builder.PopularRecipes()
	targets, err := missing(ctx, c, repo, recipes)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2*len(recipes) {
		t.Fatalf("an empty registry lacks %d builds, not %d", len(targets), 2*len(recipes))
	}
	jobs := plan(targets)
	byHash := map[string]target{}
	for _, tg := range targets {
		byHash[tg.Hash+tg.Arch] = tg
	}
	seen := 0
	for _, j := range jobs {
		hashes := strings.Fields(j.Recipes)
		if len(hashes) == 0 || len(hashes) > perJob || j.Runner != runners[j.Arch] || j.Name == "" {
			t.Errorf("job %+v", j)
		}
		debian := byHash[hashes[0]+j.Arch].Debian
		for _, h := range hashes {
			tg, ok := byHash[h+j.Arch]
			if !ok || tg.Debian != debian {
				t.Errorf("job %q builds %s, which isn't one of its root's", j.Name, h)
			}
			seen++
		}
	}
	if seen != len(targets) {
		t.Errorf("the jobs build %d recipes of %d", seen, len(targets))
	}
	t.Logf("%d builds in %d jobs", len(targets), len(jobs))
	if first := jobs[0]; first.Arch != builder.AMD64 || !strings.HasPrefix(first.Name, "Debian 8, amd64") {
		t.Errorf("the first job is %+v", first)
	}
}

func TestTheCommandRefusesWhatIsntAPopularRecipe(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := run(ctx, []string{"build", "-arch", builder.AMD64, strings.Repeat("a", 64)}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "isn't the hash of a popular recipe") {
		t.Errorf("building an unknown hash: %v", err)
	}
	if err := run(ctx, []string{"build"}, &stdout, &stderr); err != errUsage {
		t.Errorf("build without an architecture: %v", err)
	}
	if err := run(ctx, []string{"nonsense"}, &stdout, &stderr); err != errUsage {
		t.Errorf("an unknown command: %v", err)
	}
}

// The roots the recipes of a job need are made once each, before the
// job builds in them.
func TestRootsAreMadeOncePerRelease(t *testing.T) {
	m := sim.New(sim.Options{Packages: []string{"mmdebstrap"}})
	client := agent.NewLocal(m.Backend(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	recipes := []builder.RecipeContent{recipe(t, builder.PHP, "8.4"), recipe(t, builder.PHP, "8.3"), recipe(t, builder.PHP, "7.4")}
	var log bytes.Buffer
	names, err := roots(ctx, client, recipes, builder.ARM64, &log)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || !strings.HasPrefix(names[0], "bookworm-arm64-") || !strings.HasPrefix(names[1], "buster-arm64-") {
		t.Errorf("roots %v", names)
	}
	made := 0
	for _, c := range m.Calls() {
		if c.Area == "exec" && c.Op == "run" && c.Target == "/usr/bin/mmdebstrap" {
			made++
		}
	}
	if made != 2 || !strings.Contains(log.String(), "::group::The Debian 12 build root, arm64") {
		t.Errorf("mmdebstrap ran %d times:\n%s", made, log.String())
	}
	if _, err := roots(ctx, client, []builder.RecipeContent{{Runtime: "php", Version: "4.4.9"}}, builder.ARM64, &log); err == nil {
		t.Error("a root for a recipe the builder doesn't know")
	}
}

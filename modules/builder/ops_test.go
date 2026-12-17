package builder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore/sigstoretest"
	"github.com/vilanobeachflorida/racksail/modules/builder/oci"
)

var ctx = context.Background()

func newMachine(t *testing.T) (*sim.Machine, agent.Client) {
	t.Helper()
	m := sim.New(sim.Options{})
	return m, agent.NewLocal(m.Backend(), slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func content(s RecipeSpec) RecipeContent {
	normalizeRecipe(&s)
	return s.Content()
}

// testSigstore is a private Sigstore whose trusted root the agent may
// check bundles against, served where the agent fetches it from.
type testSigstore struct {
	*sigstoretest.Sigstore
	root string
}

func newSigstore(t *testing.T, m *sim.Machine) testSigstore {
	t.Helper()
	s := sigstoretest.New()
	root := s.TrustedRoot()
	sum := sha256.Sum256(root)
	sha := hex.EncodeToString(sum[:])
	updates.TrustRoot(sha)
	m.SetDownload(updates.SigstoreTUF+"/targets/"+sha+".trusted_root.json", root)
	return testSigstore{Sigstore: s, root: sha}
}

// packBundle packs a bundle of a recipe built for arch, with the statement
// a build writes into it, and the files given besides its binary.
func packBundle(t *testing.T, c RecipeContent, arch string, extra fstest.MapFS) []byte {
	t.Helper()
	p, err := planBuild(c, arch)
	if err != nil {
		t.Fatal(err)
	}
	statement, _ := json.Marshal(statementOf(p))
	files := fstest.MapFS{bundleBinary(c.Runtime): {Data: []byte("ELF " + c.Version), Mode: 0o755}, buildFile: {Data: statement, Mode: 0o644}}
	for name, f := range extra {
		files[name] = f
	}
	layer, err := PackBundle(files)
	if err != nil {
		t.Fatal(err)
	}
	return layer
}

// publish puts a bundle of a recipe in the simulated registry, signed as
// identity.
func publish(t *testing.T, m *sim.Machine, s testSigstore, c RecipeContent, arch string, identity sigstore.Identity) []byte {
	t.Helper()
	layer := packBundle(t, c, arch, fstest.MapFS{"etc/php.ini": {Data: []byte("; ini\n"), Mode: 0o644}})
	serve(t, m, s, c, arch, layer, identity)
	return layer
}

// recipeAnnotation is a recipe as the builds workflow annotates its
// bundles' manifests with it.
func recipeAnnotation(c RecipeContent) string {
	data, _ := json.Marshal(c)
	return string(data)
}

// registryBase is where the simulated registry answers.
var registryBase = "https://" + DefaultRegistry[:strings.IndexByte(DefaultRegistry, '/')] + "/v2/" + DefaultRegistry[strings.IndexByte(DefaultRegistry, '/')+1:]

// serve puts a layer in the simulated registry as the bundle of a recipe
// for arch, signed as identity, whatever the layer holds, as a registry
// that isn't to be trusted could.
func serve(t *testing.T, m *sim.Machine, s testSigstore, c RecipeContent, arch string, layer []byte, identity sigstore.Identity) {
	t.Helper()
	sum := sha256.Sum256(layer)
	sig := s.SignDigest(sum[:], identity.Subject, identity.Issuer, sigstoretest.Options{})
	layerDesc := oci.Descriptor{MediaType: MediaTypeBundle, Digest: oci.Digest(layer), Size: int64(len(layer))}
	sigDesc := oci.Descriptor{MediaType: MediaTypeSigstore, Digest: oci.Digest(sig), Size: int64(len(sig))}
	manifest, _ := json.Marshal(oci.Manifest{
		SchemaVersion: 2, MediaType: oci.MediaTypeManifest, ArtifactType: ArtifactType,
		Config:      oci.Descriptor{MediaType: oci.MediaTypeEmpty, Digest: oci.Digest(oci.EmptyConfig), Size: int64(len(oci.EmptyConfig))},
		Layers:      []oci.Descriptor{layerDesc, sigDesc},
		Annotations: map[string]string{AnnotationHash: c.Hash(), AnnotationRecipe: recipeAnnotation(c)},
	})
	desc := oci.Descriptor{MediaType: oci.MediaTypeManifest, ArtifactType: ArtifactType, Digest: oci.Digest(manifest), Size: int64(len(manifest)), Platform: &oci.Platform{OS: "linux", Architecture: arch}}
	index, err := ArtifactIndex(c.Hash(), []oci.Descriptor{desc})
	if err != nil {
		t.Fatal(err)
	}
	m.SetDownload(registryBase+"/manifests/"+c.Hash(), index)
	m.SetDownload(registryBase+"/manifests/"+desc.Digest, manifest)
	m.SetDownload(registryBase+"/blobs/"+layerDesc.Digest, layer)
	m.SetDownload(registryBase+"/blobs/"+sigDesc.Digest, sig)
}

// A registry can only serve layers the builds workflow signed, but it
// could serve one under the tag of another recipe or architecture: an
// older build, another recipe's, or one for the other processor. The
// statement inside the signed layer gives it away, so the bundle isn't
// installed and the cache doesn't keep it.
func TestSignedBundlesOfOtherBuildsAreRefused(t *testing.T) {
	m, client := newMachine(t)
	s := newSigstore(t, m)
	want := content(RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}}})
	other := content(RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "gd"}}})
	cases := []struct {
		name  string
		layer []byte
	}{
		{"another recipe's build", packBundle(t, other, AMD64, nil)},
		{"a build for arm64", packBundle(t, want, ARM64, nil)},
		{"a layer without a statement", func() []byte {
			layer, _ := PackBundle(fstest.MapFS{"bin/php": {Data: []byte("ELF"), Mode: 0o755}})
			return layer
		}()},
	}
	files := m.Backend().Files
	for _, c := range cases {
		serve(t, m, s, want, AMD64, c.layer, BuildsIdentity)
		_, err := InstallBundle.Call(ctx, client, InstallBundleInput{Recipe: want, Arch: AMD64, Registry: DefaultRegistry, TrustedRoot: s.root}, agent.CallOptions{})
		if !ErrWrongBundle.Is(err) {
			t.Errorf("%s: %v", c.name, err)
		}
		if _, err := files.Stat(ctx, BundlePath(want.Hash())); err == nil {
			t.Errorf("%s was installed", c.name)
		}
		if _, err := files.Stat(ctx, blobPath(oci.Digest(c.layer))); err == nil {
			t.Errorf("%s is kept in the cache", c.name)
		}
		if _, ok := readRef(ctx, files, want.Hash(), AMD64); ok {
			t.Errorf("the cache still leads to %s", c.name)
		}
	}
	// The right layer, signed the same way, is installed.
	serve(t, m, s, want, AMD64, packBundle(t, want, AMD64, nil), BuildsIdentity)
	out, err := InstallBundle.Call(ctx, client, InstallBundleInput{Recipe: want, Arch: AMD64, Registry: DefaultRegistry, TrustedRoot: s.root}, agent.CallOptions{})
	if err != nil || out.State != BundleInstalled {
		t.Fatalf("install: %+v, %v", out, err)
	}
}

// Files of a prebuilt bundle that others than root could change are made
// root's alone, as a local build's are.
func TestPrebuiltBundlesAreRootsAlone(t *testing.T) {
	m, client := newMachine(t)
	s := newSigstore(t, m)
	c := content(RecipeSpec{Runtime: PHP, Version: "8.3"})
	layer := packBundle(t, c, AMD64, fstest.MapFS{
		"etc":         {Mode: fs.ModeDir | 0o777},
		"etc/php.ini": {Data: []byte("; ini\n"), Mode: 0o666},
		"lib/x.so":    {Data: []byte("ELF"), Mode: 0o775},
	})
	serve(t, m, s, c, AMD64, layer, BuildsIdentity)
	if _, err := InstallBundle.Call(ctx, client, InstallBundleInput{Recipe: c, Arch: AMD64, Registry: DefaultRegistry, TrustedRoot: s.root}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	files := m.Backend().Files
	for name, want := range map[string]fs.FileMode{"etc": 0o755, "etc/php.ini": 0o644, "lib/x.so": 0o755} {
		info, err := files.Stat(ctx, path.Join(BundlePath(c.Hash()), name))
		if err != nil || info.Mode.Perm() != want {
			t.Errorf("%s: %v, %v", name, info.Mode, err)
		}
	}
}

func TestPrebuiltBundlesAreCheckedThenInstalled(t *testing.T) {
	m, client := newMachine(t)
	s := newSigstore(t, m)
	c := content(RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}, {Name: "redis"}}})
	publish(t, m, s, c, AMD64, BuildsIdentity)
	in := InstallBundleInput{Recipe: c, Arch: AMD64, Registry: DefaultRegistry, TrustedRoot: s.root}

	preview, err := InstallBundle.Call(ctx, client, in, agent.CallOptions{Check: true})
	if err != nil {
		t.Fatal(err)
	}
	if preview.State != BundleInstalled || preview.Source != "prebuilt" || !preview.Changed || preview.Effects[0].Type != system.EffectDownload {
		t.Fatalf("preview: %+v", preview)
	}
	files := m.Backend().Files
	if _, err := files.Stat(ctx, BundlePath(c.Hash())); err == nil {
		t.Fatal("a preview installed the bundle")
	}
	out, err := InstallBundle.Call(ctx, client, in, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if out.State != BundleInstalled || out.Source != "prebuilt" || out.Size == 0 {
		t.Fatalf("install: %+v", out)
	}
	prefix := BundlePath(c.Hash())
	if data, err := files.ReadFile(ctx, prefix+"/bin/php", 0); err != nil || string(data) != "ELF "+c.Version {
		t.Errorf("bin/php = %q, %v", data, err)
	}
	if bm, ok := readBundle(ctx, files, prefix, c.Hash()); !ok || bm.Source != "prebuilt" || bm.Digest == "" {
		t.Errorf("manifest = %+v, %v", bm, ok)
	}
	again, err := InstallBundle.Call(ctx, client, in, agent.CallOptions{})
	if err != nil || again.State != BundlePresent || again.Changed {
		t.Errorf("again: %+v, %v", again, err)
	}

	// Gone from the runtimes but still in the cache, it comes back from
	// there without the registry.
	if err := files.RemoveAll(ctx, prefix); err != nil {
		t.Fatal(err)
	}
	cached, err := InstallBundle.Call(ctx, client, InstallBundleInput{Recipe: c, Arch: AMD64}, agent.CallOptions{})
	if err != nil || cached.State != BundleInstalled || cached.Source != "cache" {
		t.Errorf("from the cache: %+v, %v", cached, err)
	}
}

func TestBundlesNotSignedByTheBuildsWorkflowAreRefused(t *testing.T) {
	m, client := newMachine(t)
	s := newSigstore(t, m)
	c := content(RecipeSpec{Runtime: PHP, Version: "8.3", Extensions: []RecipeExtension{{Name: "gd"}}})
	publish(t, m, s, c, AMD64, sigstore.Identity{Subject: "https://github.com/someone/else/.github/workflows/builds.yml@refs/heads/main", Issuer: BuildsIdentity.Issuer})
	_, err := InstallBundle.Call(ctx, client, InstallBundleInput{Recipe: c, Arch: AMD64, Registry: DefaultRegistry, TrustedRoot: s.root}, agent.CallOptions{})
	if !ErrUnsigned.Is(err) {
		t.Fatalf("an unsigned bundle: %v", err)
	}
	if _, err := m.Backend().Files.Stat(ctx, BundlePath(c.Hash())); err == nil {
		t.Error("a bundle with the wrong signature was installed")
	}
	// A bundle for another architecture isn't one for this server.
	other := content(RecipeSpec{Runtime: PHP, Version: "8.2"})
	publish(t, m, s, other, ARM64, BuildsIdentity)
	out, err := InstallBundle.Call(ctx, client, InstallBundleInput{Recipe: other, Arch: AMD64, Registry: DefaultRegistry, TrustedRoot: s.root}, agent.CallOptions{})
	if err != nil || out.State != BundleBuild {
		t.Errorf("another architecture's bundle: %+v, %v", out, err)
	}
}

func TestRecipesTheRegistryLacksAreBuiltHere(t *testing.T) {
	m, client := newMachine(t)
	files := m.Backend().Files
	c := content(RecipeSpec{Runtime: PHP, Version: "7.4", Extensions: []RecipeExtension{{Name: "redis"}, {Name: "gd"}}, Ini: map[string]string{"memory_limit": "512M"}})
	in := InstallBundleInput{Recipe: c, Arch: AMD64, Registry: DefaultRegistry}

	preview, err := InstallBundle.Call(ctx, client, in, agent.CallOptions{Check: true})
	if err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, e := range preview.Effects {
		targets = append(targets, string(e.Type)+" "+e.Target)
	}
	got := strings.Join(targets, ", ")
	for _, want := range []string{"package mmdebstrap", "user racksail-builder", "download the Debian 10 build root", "download php", "download pecl-redis", "process racksail-build-", "file /opt/racksail/runtimes/builds/" + c.Hash()} {
		if !strings.Contains(got, want) {
			t.Errorf("the preview lacks %q: %s", want, got)
		}
	}
	if preview.State != BundleBuild {
		t.Fatalf("state %s", preview.State)
	}

	if err := m.Backend().Packages.Install(ctx, system.PackageRequest{Name: "mmdebstrap"}); err != nil {
		t.Fatal(err)
	}
	limits := BuildInput{Recipe: c, Arch: AMD64, Jobs: 2, MemoryMB: 1024, Minutes: 30}
	if _, err := Build.Call(ctx, client, limits, agent.CallOptions{}); !ErrNoRoot.Is(err) {
		t.Fatalf("a build without its root: %v", err)
	}
	if _, err := agent.EnsureUser.Call(ctx, client, agent.EnsureUserInput{Name: builderUser, System: true, Locked: true, Home: "/nonexistent"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	root, err := EnsureRoot.Call(ctx, client, EnsureRootInput{Debian: "buster", Arch: AMD64}, agent.CallOptions{})
	if err != nil || !root.Changed || !strings.HasPrefix(root.Name, "buster-amd64-") {
		t.Fatalf("root: %+v, %v", root, err)
	}
	if again, err := EnsureRoot.Call(ctx, client, EnsureRootInput{Debian: "buster", Arch: AMD64}, agent.CallOptions{}); err != nil || again.Changed {
		t.Errorf("making the root again: %+v, %v", again, err)
	}
	built, err := Build.Call(ctx, client, limits, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !built.Changed || built.Size == 0 {
		t.Errorf("build: %+v", built)
	}
	prefix := BundlePath(c.Hash())
	ini, err := files.ReadFile(ctx, prefix+"/etc/conf.d/10-extensions.ini", 0)
	if err != nil || !strings.Contains(string(ini), "extension = redis.so") || !strings.Contains(string(ini), "${RACKSAIL_PHP_ROOT}/") {
		t.Errorf("ini = %q, %v", ini, err)
	}
	if s, err := files.ReadFile(ctx, path.Join(prefix, buildFile), 0); err != nil || !strings.Contains(string(s), c.Hash()) {
		t.Errorf("the build's statement: %q, %v", s, err)
	}
	if _, err := files.Stat(ctx, path.Join(prefix, bundleFile)); err != nil {
		t.Errorf("the bundle isn't marked complete where the web module looks: %v", err)
	}
	if info, err := files.Stat(ctx, prefix+"/bin/php"); err != nil || info.Owner != "" && info.Owner != "root" {
		t.Errorf("the bundle is owned by %q (%v); builds hand it to root", info.Owner, err)
	}
	if _, err := files.Stat(ctx, workPath(c.Hash())); err == nil {
		t.Error("the build's work directory is left")
	}
	page, err := m.Backend().Journal.Read(ctx, system.JournalQuery{Units: []string{buildUnit(c.Hash())}})
	if err != nil || len(page.Entries) == 0 || !strings.Contains(page.Entries[0].Message, "Unpacking PHP 7.4.33") {
		t.Errorf("the build's journal: %+v, %v", page.Entries, err)
	}
	if out, err := InstallBundle.Call(ctx, client, in, agent.CallOptions{}); err != nil || out.State != BundlePresent {
		t.Errorf("after the build: %+v, %v", out, err)
	}
	// The same recipe built again unchanged does nothing; a rebuild
	// replaces it.
	if again, err := Build.Call(ctx, client, limits, agent.CallOptions{}); err != nil || again.Changed {
		t.Errorf("building again: %+v, %v", again, err)
	}
	limits.Replace = true
	if again, err := Build.Call(ctx, client, limits, agent.CallOptions{}); err != nil || !again.Changed {
		t.Errorf("rebuilding: %+v, %v", again, err)
	}

	// A build that fails leaves nothing installed and says so.
	broken := content(RecipeSpec{Runtime: PHP, Version: "7.4", Extensions: []RecipeExtension{{Name: "intl"}}})
	m.SetProgram(programSystemdRun, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		return system.Output{ExitCode: 2, Stderr: []byte("Job for racksail-build failed.\n")}, nil
	})
	_, err = Build.Call(ctx, client, BuildInput{Recipe: broken, Arch: AMD64, Jobs: 2, MemoryMB: 1024, Minutes: 30}, agent.CallOptions{})
	if !ErrBuildFailed.Is(err) || !strings.Contains(err.Error(), "status 2") {
		t.Errorf("a failed build: %v", err)
	}
	if _, err := files.Stat(ctx, BundlePath(broken.Hash())); err == nil {
		t.Error("a failed build left a bundle")
	}
}

func TestSwitchingBuilds(t *testing.T) {
	m, client := newMachine(t)
	files := m.Backend().Files
	install := func(c RecipeContent) {
		t.Helper()
		layer := packBundle(t, c, AMD64, nil)
		if err := mkdirAll(ctx, files, blobsDir, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		if err := files.WriteFile(ctx, blobPath(oci.Digest(layer)), layer, 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		if err := mkdirAll(ctx, files, refsDir, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		ref := []byte(`{"registry":"x","manifest":"x","layer":{"mediaType":"` + MediaTypeBundle + `","digest":"` + oci.Digest(layer) + `","size":` + strconv.Itoa(len(layer)) + `}}`)
		if err := files.WriteFile(ctx, refPath(c.Hash(), AMD64), ref, 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		if out, err := InstallBundle.Call(ctx, client, InstallBundleInput{Recipe: c, Arch: AMD64}, agent.CallOptions{}); err != nil || out.State != BundleInstalled {
			t.Fatalf("install: %+v, %v", out, err)
		}
	}
	first := content(RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}}})
	second := content(RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}, {Name: "gd"}}})
	link := LinkPath("brcp_01jz0000000000000000000000")
	unit := "racksail-site-blog-php.service"
	units := m.Backend().Units
	if err := units.WriteUnit(ctx, unit, []byte("[Service]\nExecStart=/bin/true\n")); err != nil {
		t.Fatal(err)
	}
	units.DaemonReload(ctx)
	units.Start(ctx, unit)

	in := SwitchBuildInput{Link: link, Runtime: PHP, Version: first.Version, Hash: first.Hash(), Restart: []string{unit}}
	if out, err := SwitchBuild.Call(ctx, client, in, agent.CallOptions{}); err != nil || !out.Pending || out.Changed {
		t.Fatalf("a build that isn't there: %+v, %v", out, err)
	}
	install(first)
	m.ResetCalls()
	out, err := SwitchBuild.Call(ctx, client, in, agent.CallOptions{})
	if err != nil || !out.Changed || out.Previous != "" {
		t.Fatalf("first switch: %+v, %v", out, err)
	}
	if info, err := files.Stat(ctx, link); err != nil || info.Target != BundlePath(first.Hash()) {
		t.Errorf("link = %+v, %v", info, err)
	}
	restarted := false
	for _, c := range m.Calls() {
		restarted = restarted || (c.Area == "units" && c.Op == "restart" && c.Target == unit)
	}
	if !restarted {
		t.Error("the unit that runs on the build wasn't restarted")
	}
	if again, err := SwitchBuild.Call(ctx, client, in, agent.CallOptions{}); err != nil || again.Changed {
		t.Errorf("switching again: %+v, %v", again, err)
	}
	install(second)
	in.Hash = second.Hash()
	out, err = SwitchBuild.Call(ctx, client, in, agent.CallOptions{})
	if err != nil || !out.Changed || out.Previous != BundlePath(first.Hash()) {
		t.Errorf("second switch: %+v, %v", out, err)
	}
	for _, bad := range []SwitchBuildInput{
		{Link: "/etc/passwd", Runtime: PHP, Version: "8.4.26", Hash: first.Hash()},
		{Link: link, Runtime: PHP, Version: "8.4.26", Hash: first.Hash(), Restart: []string{"ssh.service"}},
		{Link: link, Runtime: PHP, Version: "8.4.26", Hash: first.Hash(), Restart: []string{"racksail-edge.service"}},
		{Link: link, Runtime: PHP, Version: "8.4.26", Hash: first.Hash(), Restart: []string{"racksail-build-0123456789ab.service"}},
		{Link: link, Runtime: PHP, Version: "8.4.26", Hash: first.Hash(), Slice: "system.slice"},
		{Link: link, Runtime: PHP, Version: "../8", Hash: first.Hash()},
	} {
		if _, err := SwitchBuild.Call(ctx, client, bad, agent.CallOptions{}); !agent.ErrInvalidInput.Is(err) {
			t.Errorf("%+v: %v", bad, err)
		}
	}

	// The cleanup keeps what recipes use, and what no recipe uses for its
	// days; purging removes everything.
	cleaned, err := CleanCache.Call(ctx, client, CacheInput{Keep: []string{second.Hash()}, KeepUnusedDays: 14, KeepRootsDays: 30}, agent.CallOptions{})
	if err != nil || len(cleaned.Removed) != 0 || len(cleaned.Bundles) != 2 {
		t.Fatalf("a cleanup within the days: %+v, %v", cleaned, err)
	}
	cleaned, err = CleanCache.Call(ctx, client, CacheInput{Keep: []string{second.Hash()}, KeepUnusedDays: 0, KeepRootsDays: 30}, agent.CallOptions{Check: true})
	if err != nil || len(cleaned.Removed) != 1 || cleaned.Removed[0] != BundlePath(first.Hash()) {
		t.Fatalf("a preview of removing an unused build: %+v, %v", cleaned, err)
	}
	if _, err := files.Stat(ctx, BundlePath(first.Hash())); err != nil {
		t.Error("a preview removed a build")
	}
	if _, err := CleanCache.Call(ctx, client, CacheInput{Keep: []string{second.Hash()}, KeepUnusedDays: 0, KeepRootsDays: 30}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, BundlePath(first.Hash())); err == nil {
		t.Error("an unused build was kept past its days")
	}
	if _, err := files.Stat(ctx, BundlePath(second.Hash())); err != nil {
		t.Error("a build in use was removed")
	}
	if _, err := CleanCache.Call(ctx, client, CacheInput{Purge: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{cacheDir, linksDir, BundlePath(second.Hash()), path.Dir(cacheDir)} {
		if _, err := files.Stat(ctx, p); err == nil {
			t.Errorf("%s is left after a purge", p)
		}
	}
}

// installCached puts a recipe's bundle in the cache and installs it from
// there, as a pulled bundle would be.
func installCached(t *testing.T, m *sim.Machine, client agent.Client, c RecipeContent) {
	t.Helper()
	files := m.Backend().Files
	layer := packBundle(t, c, AMD64, nil)
	if err := mkdirAll(ctx, files, blobsDir, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, blobPath(oci.Digest(layer)), layer, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if err := mkdirAll(ctx, files, refsDir, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	ref := []byte(`{"registry":"x","manifest":"x","layer":{"mediaType":"` + MediaTypeBundle + `","digest":"` + oci.Digest(layer) + `","size":` + strconv.Itoa(len(layer)) + `}}`)
	if err := files.WriteFile(ctx, refPath(c.Hash(), AMD64), ref, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if out, err := InstallBundle.Call(ctx, client, InstallBundleInput{Recipe: c, Arch: AMD64}, agent.CallOptions{}); err != nil || out.State != BundleInstalled {
		t.Fatalf("install: %+v, %v", out, err)
	}
}

func startUnit(t *testing.T, m *sim.Machine, name, slice string) {
	t.Helper()
	units := m.Backend().Units
	content := "[Service]\nExecStart=/bin/true\n"
	if slice != "" {
		content = "[Service]\nSlice=" + slice + "\nExecStart=/bin/true\n"
	}
	if err := units.WriteUnit(ctx, name, []byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := units.DaemonReload(ctx); err != nil {
		t.Fatal(err)
	}
	if err := units.Start(ctx, name); err != nil {
		t.Fatal(err)
	}
}

func restarted(m *sim.Machine, unit string) bool {
	for _, c := range m.Calls() {
		if c.Area == "units" && c.Op == "restart" && c.Target == unit {
			return true
		}
	}
	return false
}

// For a recipe of an account, the agent restarts only the account's own
// services, whatever the recipe lists: a service of another account, or
// of the platform, fails the switch before the link moves.
func TestSwitchesRestartOnlyTheAccountsServices(t *testing.T) {
	m, client := newMachine(t)
	files := m.Backend().Files
	first := content(RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "intl"}}})
	second := content(RecipeSpec{Runtime: PHP, Version: "8.4", Extensions: []RecipeExtension{{Name: "gd"}}})
	installCached(t, m, client, first)
	installCached(t, m, client, second)
	own, theirs := "racksail-site-blog-www.service", "racksail-site-shop-www.service"
	startUnit(t, m, own, "racksail-accounts-blog.slice")
	startUnit(t, m, theirs, "racksail-accounts-shop.slice")
	link := LinkPath("brcp_01jz0000000000000000000001")

	in := SwitchBuildInput{Link: link, Runtime: PHP, Version: first.Version, Hash: first.Hash(), Restart: []string{own, theirs}, Slice: "racksail-accounts-blog.slice"}
	if _, err := SwitchBuild.Call(ctx, client, in, agent.CallOptions{Check: true}); !ErrForeignUnit.Is(err) {
		t.Fatalf("a preview restarting another account's service: %v", err)
	}
	m.ResetCalls()
	if _, err := SwitchBuild.Call(ctx, client, in, agent.CallOptions{}); !ErrForeignUnit.Is(err) {
		t.Fatalf("restarting another account's service: %v", err)
	}
	if _, err := files.Stat(ctx, link); err == nil || restarted(m, own) || restarted(m, theirs) {
		t.Fatal("a refused switch moved the link or restarted something")
	}

	in.Restart = []string{own, "racksail-site-blog-gone.service"}
	if out, err := SwitchBuild.Call(ctx, client, in, agent.CallOptions{}); err != nil || !out.Changed {
		t.Fatalf("restarting the account's own service: %+v, %v", out, err)
	}
	if !restarted(m, own) {
		t.Error("the account's service wasn't restarted")
	}
	// A rebuild replaced the bundle in place: the services restart though
	// the link stays.
	m.ResetCalls()
	in.Replaced = true
	if out, err := SwitchBuild.Call(ctx, client, in, agent.CallOptions{}); err != nil || !out.Changed || len(out.Effects) != 1 || out.Effects[0].Type != system.EffectService {
		t.Fatalf("a rebuild's switch: %+v, %v", out, err)
	}
	if !restarted(m, own) {
		t.Error("the service didn't restart on the rebuilt bundle")
	}
	// Without a slice, as for the server's own recipes, any Racksail
	// service may restart.
	in = SwitchBuildInput{Link: link, Runtime: PHP, Version: second.Version, Hash: second.Hash(), Restart: []string{theirs}}
	if _, err := SwitchBuild.Call(ctx, client, in, agent.CallOptions{}); err != nil || !restarted(m, theirs) {
		t.Errorf("a server recipe's switch: %v", err)
	}
}

// Two calls that make the same build root at once both succeed, and one
// root is left, without the other's staging directory.
func TestRootsMadeAtOnce(t *testing.T) {
	m, client := newMachine(t)
	files := m.Backend().Files
	release := make(chan struct{})
	var started sync.WaitGroup
	started.Add(2)
	m.SetProgram(programMmdebstrap, func(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
		started.Done()
		<-release
		return simMmdebstrap(ctx, m, cmd)
	})
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := EnsureRoot.Call(ctx, client, EnsureRootInput{Debian: "stretch", Arch: AMD64}, agent.CallOptions{})
			errs <- err
		}()
	}
	started.Wait()
	close(release)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	deb, _ := Debian("stretch")
	name := rootName(deb, AMD64)
	entries, err := files.ReadDir(ctx, rootsDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, path.Base(e.Path))
	}
	if strings.Join(names, " ") != name+" "+name+".json" {
		t.Errorf("the roots directory holds %v", names)
	}
	if _, err := files.Stat(ctx, rootDir(name)+"/etc/debian_version"); err != nil {
		t.Error("the root isn't complete")
	}
}

// The cleanup removes downloaded sources with everything in them, counts
// them in the cache's size, and leaves alone what a running build uses.
func TestCleanupRemovesSourcesButNotWhatABuildUses(t *testing.T) {
	// The machine's clock runs behind while the build's work directory is
	// made, so it is old enough to be a leftover once the build is gone.
	var behind atomic.Int64
	m := sim.New(sim.Options{Packages: []string{"mmdebstrap"}, Clock: func() time.Time { return time.Now().Add(-time.Duration(behind.Load())) }})
	client := agent.NewLocal(m.Backend(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	files := m.Backend().Files
	c := content(RecipeSpec{Runtime: PHP, Version: "7.4", Extensions: []RecipeExtension{{Name: "redis"}}})
	if _, err := agent.EnsureUser.Call(ctx, client, agent.EnsureUserInput{Name: builderUser, System: true, Locked: true, Home: "/nonexistent"}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	root, err := EnsureRoot.Call(ctx, client, EnsureRootInput{Debian: "buster", Arch: AMD64}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Build.Call(ctx, client, BuildInput{Recipe: c, Arch: AMD64, Jobs: 2, MemoryMB: 1024, Minutes: 30}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	p, _ := planBuild(c, AMD64)
	inv, err := CacheInventory.Call(ctx, client, CacheInput{Keep: []string{c.Hash()}}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Sources) != 2 || inv.Sources[0].Size == 0 || inv.Sources[0].URL == "" || len(inv.Roots) != 1 || inv.Roots[0].Size == 0 {
		t.Fatalf("inventory: %+v", inv)
	}
	var want int64
	for _, s := range inv.Sources {
		want += s.Size
	}
	for _, b := range inv.Bundles {
		want += b.Size + b.Packed
	}
	if inv.Bytes != want {
		t.Errorf("the cache's size %d leaves out what it holds, %d", inv.Bytes, want)
	}

	// A build that runs now uses the root and the PHP sources.
	work := workPath(p.Hash)
	behind.Store(int64(2 * staleWork))
	if err := mkdirAll(ctx, files, work, 0o755, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	busy := p
	busy.Sources = busy.Sources[:1]
	plan, _ := json.Marshal(busy)
	if err := files.WriteFile(ctx, work+"/build.json", plan, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	behind.Store(0)
	startUnit(t, m, buildUnit(p.Hash), buildSlice)
	cleaned, err := CleanCache.Call(ctx, client, CacheInput{Keep: []string{c.Hash()}, All: true}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := files.Stat(ctx, rootDir(root.Name)); err != nil {
		t.Error("the cleanup removed the root a build runs in")
	}
	if _, err := files.Stat(ctx, sourcePath(p.Sources[0].SHA256)); err != nil {
		t.Error("the cleanup removed the source a build uses")
	}
	if _, err := files.Stat(ctx, sourcePath(p.Sources[1].SHA256)); err == nil {
		t.Error("the cleanup kept a source no build uses")
	}
	if cleaned.Freed < inv.Sources[0].Size && cleaned.Freed < inv.Sources[1].Size {
		t.Errorf("freed %d", cleaned.Freed)
	}

	// Once the build is gone, its work directory is a leftover, and the
	// rest goes too.
	if err := m.Backend().Units.Stop(ctx, buildUnit(p.Hash)); err != nil {
		t.Fatal(err)
	}
	if _, err := CleanCache.Call(ctx, client, CacheInput{Keep: []string{c.Hash()}, All: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{work, rootDir(root.Name), sourcePath(p.Sources[0].SHA256), sourceStamp(p.Sources[0].SHA256)} {
		if _, err := files.Stat(ctx, gone); err == nil {
			t.Errorf("%s is left", gone)
		}
	}
	if _, err := files.Stat(ctx, p.Prefix); err != nil {
		t.Error("the build in use was removed")
	}
}

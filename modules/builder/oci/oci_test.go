package oci_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/modules/builder/oci"
	"github.com/vilanobeachflorida/racksail/modules/builder/oci/ocitest"
)

func TestPushAndPullAnArtifact(t *testing.T) {
	reg := ocitest.New()
	defer reg.Close()
	ctx := context.Background()
	repo, err := oci.ParseRepository(reg.Host() + "/racksail/runtimes")
	if err != nil {
		t.Fatal(err)
	}
	pusher := &oci.Client{HTTP: reg.Client(), Username: reg.Username, Password: reg.Password}
	layer := []byte("a bundle")
	config, err := pusher.PushBlob(ctx, repo, oci.EmptyConfig)
	if err != nil {
		t.Fatal(err)
	}
	l, err := pusher.PushBlob(ctx, repo, layer)
	if err != nil {
		t.Fatal(err)
	}
	l.MediaType = "application/vnd.racksail.runtime.bundle.v1.tar+gzip"
	config.MediaType = oci.MediaTypeEmpty
	m, _ := json.Marshal(oci.Manifest{SchemaVersion: 2, MediaType: oci.MediaTypeManifest, Config: config, Layers: []oci.Descriptor{l}})
	md, err := pusher.PushManifest(ctx, repo, "", oci.MediaTypeManifest, m)
	if err != nil {
		t.Fatal(err)
	}
	md.Platform = &oci.Platform{OS: "linux", Architecture: "arm64"}
	ix, _ := json.Marshal(oci.Index{SchemaVersion: 2, MediaType: oci.MediaTypeIndex, Manifests: []oci.Descriptor{md}})
	if _, err := pusher.PushManifest(ctx, repo, "v1", oci.MediaTypeIndex, ix); err != nil {
		t.Fatal(err)
	}
	if _, err := pusher.PushBlob(ctx, repo, layer); err != nil {
		t.Fatal(err)
	}
	uploads := 0
	for _, r := range reg.Requests() {
		if strings.HasPrefix(r, "POST ") {
			uploads++
		}
	}
	if uploads != 2 {
		t.Errorf("%d uploads; a blob the registry has isn't uploaded again", uploads)
	}

	puller := &oci.Client{HTTP: reg.Client()}
	if ok, err := puller.Exists(ctx, repo, "v1"); err != nil || !ok {
		t.Fatalf("exists = %v, %v", ok, err)
	}
	if ok, err := puller.Exists(ctx, repo, "v2"); err != nil || ok {
		t.Fatalf("an unknown tag exists = %v, %v", ok, err)
	}
	mt, data, _, err := puller.Manifest(ctx, repo, "v1")
	if err != nil || mt != oci.MediaTypeIndex {
		t.Fatalf("index = %q, %v", mt, err)
	}
	var index oci.Index
	json.Unmarshal(data, &index)
	entry, ok := index.ForPlatform("arm64")
	if !ok {
		t.Fatal("the index has no arm64 entry")
	}
	if _, ok := index.ForPlatform("amd64"); ok {
		t.Error("the index has an amd64 entry")
	}
	_, data, digest, err := puller.Manifest(ctx, repo, entry.Digest)
	if err != nil || digest != entry.Digest {
		t.Fatalf("manifest = %s, %v", digest, err)
	}
	var manifest oci.Manifest
	json.Unmarshal(data, &manifest)
	d, ok := manifest.Layer("application/vnd.racksail.runtime.bundle.v1.tar+gzip")
	if !ok {
		t.Fatal("no bundle layer")
	}
	got, err := puller.ReadBlob(ctx, repo, d, 1<<20)
	if err != nil || string(got) != "a bundle" {
		t.Fatalf("blob = %q, %v", got, err)
	}
}

func TestPushingNeedsCredentials(t *testing.T) {
	reg := ocitest.New()
	defer reg.Close()
	repo, _ := oci.ParseRepository(reg.Host() + "/racksail/runtimes")
	anonymous := &oci.Client{HTTP: reg.Client()}
	if _, err := anonymous.PushBlob(context.Background(), repo, []byte("x")); err == nil {
		t.Error("a push without credentials worked")
	}
	wrong := &oci.Client{HTTP: reg.Client(), Username: reg.Username, Password: "wrong"}
	if _, err := wrong.PushManifest(context.Background(), repo, "v1", oci.MediaTypeManifest, []byte("{}")); err == nil {
		t.Error("a push with the wrong password worked")
	}
}

func TestBlobsAreChecked(t *testing.T) {
	content := []byte("the right content")
	good := oci.Descriptor{Digest: oci.Digest(content), Size: int64(len(content))}
	if data, err := io.ReadAll(oci.Verify(io.NopCloser(bytes.NewReader(content)), good)); err != nil || !bytes.Equal(data, content) {
		t.Errorf("a good blob: %q, %v", data, err)
	}
	other := []byte("the wrong content")
	if _, err := io.ReadAll(oci.Verify(io.NopCloser(bytes.NewReader(other)), good)); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Errorf("a blob with another digest: %v", err)
	}
	if _, err := io.ReadAll(oci.Verify(io.NopCloser(bytes.NewReader(append(content, 'x'))), good)); err == nil {
		t.Error("a blob larger than its descriptor passed")
	}
	if _, err := io.ReadAll(oci.Verify(io.NopCloser(bytes.NewReader(content[:5])), good)); err == nil {
		t.Error("a short blob passed")
	}
}

func TestManifestsAskedByDigestAreChecked(t *testing.T) {
	reg := ocitest.New()
	defer reg.Close()
	ctx := context.Background()
	repo, _ := oci.ParseRepository(reg.Host() + "/racksail/runtimes")
	pusher := &oci.Client{HTTP: reg.Client(), Username: reg.Username, Password: reg.Password}
	body := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`)
	if _, err := pusher.PushManifest(ctx, repo, "v1", oci.MediaTypeManifest, body); err != nil {
		t.Fatal(err)
	}
	wrong := oci.Digest([]byte("something else"))
	if _, _, _, err := pusher.Manifest(ctx, repo, wrong); !oci.IsNotFound(err) {
		t.Errorf("an unknown digest: %v", err)
	}
}

func TestRepositoriesAndReferences(t *testing.T) {
	for _, s := range []string{"ghcr.io/vilanobeachflorida/racksail/runtimes", "registry.example.com:5000/a/b"} {
		if _, err := oci.ParseRepository(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"runtimes", "ghcr.io", "ghcr.io/UPPER/case", "localhost/x", "ghcr.io/a/../b", "https://ghcr.io/a"} {
		if _, err := oci.ParseRepository(s); err == nil {
			t.Errorf("%s was taken", s)
		}
	}
	for _, s := range []string{"latest", "v1.2", oci.Digest([]byte("x"))} {
		if !oci.ValidReference(s) {
			t.Errorf("%s isn't a reference", s)
		}
	}
	for _, s := range []string{"", "../x", "sha256:abc", "a b"} {
		if oci.ValidReference(s) {
			t.Errorf("%q is a reference", s)
		}
	}
}

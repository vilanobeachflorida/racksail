package builder

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"time"

	"github.com/vilanobeachflorida/racksail/modules/builder/oci"
)

// A prebuilt bundle is published as an OCI artifact: a manifest per
// architecture whose layers are the bundle, packed as a tar.gz of its
// directory, and the Sigstore bundle that signs the layer's digest, and an
// index tagged with the recipe hash that lists the manifest of each
// architecture. InstallBundle reads exactly this.

// Artifact is one architecture's bundle, ready to push.
type Artifact struct {
	Config    oci.Descriptor
	Layer     oci.Descriptor
	Signature oci.Descriptor
	// Manifest is the manifest's content and Descriptor its descriptor,
	// with the platform an index lists it under.
	Manifest   []byte
	Descriptor oci.Descriptor
}

// NewArtifact makes the manifest of a bundle's layer and its signature.
func NewArtifact(c RecipeContent, arch string, layer, signature []byte) (Artifact, error) {
	if !archNames[arch] {
		return Artifact{}, fmt.Errorf("the builder doesn't build for %s", arch)
	}
	hash := c.Hash()
	a := Artifact{
		Config:    oci.Descriptor{MediaType: oci.MediaTypeEmpty, Digest: oci.Digest(oci.EmptyConfig), Size: int64(len(oci.EmptyConfig))},
		Layer:     oci.Descriptor{MediaType: MediaTypeBundle, Digest: oci.Digest(layer), Size: int64(len(layer))},
		Signature: oci.Descriptor{MediaType: MediaTypeSigstore, Digest: oci.Digest(signature), Size: int64(len(signature))},
	}
	annotations := map[string]string{
		AnnotationHash:                      hash,
		"com.racksail.recipe.runtime":       c.Runtime,
		"com.racksail.recipe.version":       c.Version,
		"org.opencontainers.image.title":    runtimeTitles[c.Runtime] + " " + c.Version,
		"org.opencontainers.image.source":   "https://github.com/vilanobeachflorida/racksail",
		"org.opencontainers.image.licenses": "PHP-3.01 AND MIT AND PSF-2.0 AND (Ruby OR BSD-2-Clause)",
	}
	m, err := json.Marshal(oci.Manifest{
		SchemaVersion: 2, MediaType: oci.MediaTypeManifest, ArtifactType: ArtifactType,
		Config: a.Config, Layers: []oci.Descriptor{a.Layer, a.Signature}, Annotations: annotations,
	})
	if err != nil {
		return Artifact{}, err
	}
	a.Manifest = m
	a.Descriptor = oci.Descriptor{
		MediaType: oci.MediaTypeManifest, ArtifactType: ArtifactType, Digest: oci.Digest(m), Size: int64(len(m)),
		Platform: &oci.Platform{OS: "linux", Architecture: arch},
	}
	return a, nil
}

// ArtifactIndex lists the manifests of a recipe's architectures, for the
// tag that is its hash.
func ArtifactIndex(hash string, manifests []oci.Descriptor) ([]byte, error) {
	sorted := append([]oci.Descriptor(nil), manifests...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Platform.Architecture < sorted[j].Platform.Architecture })
	return json.Marshal(oci.Index{
		SchemaVersion: 2, MediaType: oci.MediaTypeIndex, Manifests: sorted,
		Annotations: map[string]string{AnnotationHash: hash},
	})
}

// PackBundle packs a bundle's directory as the layer of its artifact: a
// tar.gz whose entries are sorted, owned by root and dated at the epoch,
// so packing the same bundle twice gives the same digest. The description
// of an installed bundle is left out, since the server that unpacks it
// writes its own.
func PackBundle(fsys fs.FS) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	var names []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != "." && p != bundleFile {
			names = append(names, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	for _, name := range names {
		info, err := fs.Lstat(fsys, name)
		if err != nil {
			return nil, err
		}
		hdr := &tar.Header{Name: name, Mode: int64(info.Mode().Perm()), ModTime: time.Unix(0, 0).UTC(), Format: tar.FormatPAX}
		switch {
		case info.IsDir():
			hdr.Typeflag, hdr.Name = tar.TypeDir, name+"/"
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := fs.ReadLink(fsys, name)
			if err != nil {
				return nil, err
			}
			hdr.Typeflag, hdr.Linkname = tar.TypeSymlink, target
		case info.Mode().IsRegular():
			hdr.Typeflag, hdr.Size = tar.TypeReg, info.Size()
		default:
			return nil, fmt.Errorf("%s isn't a file, directory or link", path.Clean(name))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeReg {
			f, err := fsys.Open(name)
			if err != nil {
				return nil, err
			}
			_, err = io.Copy(tw, f)
			f.Close()
			if err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

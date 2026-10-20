package oci

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// What a registry answers is outside input: its challenges, tokens,
// manifests and indexes are parsed by code that must neither crash nor
// trust what doesn't check out.

func FuzzParseChallenge(f *testing.F) {
	for _, s := range []string{
		`Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="repository:racksail/runtimes:pull"`,
		`bearer realm="https://auth.example.com/token"`,
		`Basic realm="registry"`,
		`Bearer realm="",service=""`,
		`Bearer realm="a" realm="b" error="insufficient_scope"`,
		``,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, h string) {
		params, ok := parseChallenge(h)
		if !ok {
			if params != nil {
				t.Errorf("%q: parameters of a challenge that isn't a bearer one", h)
			}
			return
		}
		for k := range params {
			if k != strings.ToLower(k) {
				t.Errorf("%q: parameter %q isn't lowercase", h, k)
			}
		}
	})
}

func FuzzManifestsAndIndexes(f *testing.F) {
	manifest, _ := json.Marshal(Manifest{SchemaVersion: 2, MediaType: MediaTypeManifest, Config: Descriptor{MediaType: MediaTypeEmpty, Digest: Digest(EmptyConfig), Size: 2},
		Layers: []Descriptor{{MediaType: "application/vnd.racksail.runtime.bundle.v1.tar+gzip", Digest: Digest([]byte("x")), Size: 1}}})
	index, _ := json.Marshal(Index{SchemaVersion: 2, MediaType: MediaTypeIndex, Manifests: []Descriptor{{MediaType: MediaTypeManifest, Digest: Digest(manifest), Size: int64(len(manifest)),
		Platform: &Platform{OS: "linux", Architecture: "amd64"}}}})
	for _, seed := range [][]byte{manifest, index, []byte(`{"layers":null,"manifests":[{"platform":null}]}`), []byte(`[]`), nil} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var m Manifest
		if json.Unmarshal(data, &m) == nil {
			if l, ok := m.Layer("application/vnd.racksail.runtime.bundle.v1.tar+gzip"); ok && l.MediaType != "application/vnd.racksail.runtime.bundle.v1.tar+gzip" {
				t.Errorf("Layer returned a layer of %s", l.MediaType)
			}
		}
		var ix Index
		if json.Unmarshal(data, &ix) == nil {
			if d, ok := ix.ForPlatform("arm64"); ok && (d.Platform == nil || d.Platform.Architecture != "arm64" || d.Platform.OS != "linux") {
				t.Errorf("ForPlatform returned %+v", d)
			}
		}
	})
}

// answers is a registry that answers every request with what the fuzzer
// gives: a challenge first, then the token service's answer, then the
// manifest.
type answers struct {
	challenge string
	token     []byte
	body      []byte
	mediaType string
	requests  int
}

func (a *answers) Do(req *http.Request) (*http.Response, error) {
	a.requests++
	resp := &http.Response{Request: req, Header: http.Header{}, StatusCode: http.StatusOK}
	switch {
	case strings.Contains(req.URL.Path, "/manifests/") && req.Header.Get("Authorization") == "":
		resp.StatusCode = http.StatusUnauthorized
		resp.Header.Set("WWW-Authenticate", a.challenge)
		resp.Body = io.NopCloser(strings.NewReader(""))
	case strings.Contains(req.URL.Path, "/manifests/"):
		resp.Header.Set("Content-Type", a.mediaType)
		resp.Body = io.NopCloser(bytes.NewReader(a.body))
	default:
		resp.Body = io.NopCloser(bytes.NewReader(a.token))
	}
	return resp, nil
}

func FuzzManifestAnswers(f *testing.F) {
	body, _ := json.Marshal(Index{SchemaVersion: 2, MediaType: MediaTypeIndex})
	f.Add(`Bearer realm="https://ghcr.io/token",service="ghcr.io"`, []byte(`{"token":"t"}`), body, MediaTypeIndex, false)
	f.Add(`Bearer realm="http://ghcr.io/token"`, []byte(`{"access_token":"t"}`), []byte(`{}`), "", true)
	f.Add(`Bearer realm="https://ghcr.io/token"`, []byte(`{}`), []byte(`not json`), MediaTypeManifest, true)
	f.Fuzz(func(t *testing.T, challenge string, token, body []byte, mediaType string, byDigest bool) {
		a := &answers{challenge: challenge, token: token, body: body, mediaType: mediaType}
		c := &Client{HTTP: a}
		repo := Repository{Registry: "ghcr.io", Name: "racksail/runtimes"}
		ref := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		if byDigest {
			ref = Digest(body)
		}
		mt, data, digest, err := c.Manifest(context.Background(), repo, ref)
		if a.requests > 3 {
			t.Errorf("%d requests for one manifest", a.requests)
		}
		if err != nil {
			return
		}
		if !bytes.Equal(data, body) || digest != Digest(body) || len(data) > MaxManifestBytes {
			t.Errorf("Manifest returned %d bytes with the digest %s", len(data), digest)
		}
		if byDigest && digest != ref {
			t.Errorf("a manifest asked for by digest has another")
		}
		var probe struct {
			MediaType string `json:"mediaType"`
		}
		if json.Unmarshal(data, &probe) != nil || (probe.MediaType != "" && mt != probe.MediaType) {
			t.Errorf("media type %q for %q", mt, probe.MediaType)
		}
	})
}

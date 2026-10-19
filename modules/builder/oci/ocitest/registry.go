// Package ocitest is an OCI registry in memory for tests: it hands out
// bearer tokens the way the GitHub Container Registry does, refuses pushes
// without the password, and keeps what is pushed.
package ocitest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Registry is a registry served over HTTPS on a local port.
type Registry struct {
	*httptest.Server
	// Username and Password sign in for tokens that may push.
	Username, Password string

	mu        sync.Mutex
	blobs     map[string][]byte
	manifests map[string]stored
	uploads   int
	// Requests counts the requests, by method and path.
	requests []string
}

type stored struct {
	mediaType string
	content   []byte
}

// New starts a registry. Close it when done.
func New() *Registry {
	r := &Registry{Username: "builder", Password: "secret", blobs: map[string][]byte{}, manifests: map[string]stored{}}
	r.Server = httptest.NewTLSServer(http.HandlerFunc(r.serve))
	return r
}

// Host is the registry's host and port, as repositories name it.
func (r *Registry) Host() string { return strings.TrimPrefix(r.URL, "https://") }

// Requests lists the requests made so far, as "METHOD /path".
func (r *Registry) Requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.requests...)
}

// Blob returns a blob that was pushed.
func (r *Registry) Blob(digest string) ([]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.blobs[digest]
	return b, ok
}

// Manifest returns a manifest that was pushed, by repository name and
// tag or digest.
func (r *Registry) Manifest(name, ref string) ([]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.manifests[name+":"+ref]
	return m.content, ok
}

const (
	pullToken = "pull-token"
	pushToken = "push-token"
)

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (r *Registry) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.requests = append(r.requests, req.Method+" "+req.URL.Path)
	r.mu.Unlock()
	if req.URL.Path == "/token" {
		r.token(w, req)
		return
	}
	rest, ok := strings.CutPrefix(req.URL.Path, "/v2/")
	if !ok {
		http.NotFound(w, req)
		return
	}
	write := req.Method == http.MethodPost || req.Method == http.MethodPut
	auth := req.Header.Get("Authorization")
	if auth != "Bearer "+pushToken && (write || auth != "Bearer "+pullToken) {
		scope := "pull"
		if write {
			scope = "pull,push"
		}
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="%s",scope="repository:x:%s"`, r.URL, r.Host(), scope))
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case strings.Contains(rest, "/manifests/"):
		name, ref, _ := strings.Cut(rest, "/manifests/")
		r.manifest(w, req, name, ref)
	case strings.HasSuffix(rest, "/blobs/uploads/") && req.Method == http.MethodPost:
		r.mu.Lock()
		r.uploads++
		n := r.uploads
		r.mu.Unlock()
		name := strings.TrimSuffix(rest, "/blobs/uploads/")
		w.Header().Set("Location", fmt.Sprintf("/v2/%s/blobs/uploads/%d?state=x", name, n))
		w.WriteHeader(http.StatusAccepted)
	case strings.Contains(rest, "/blobs/uploads/") && req.Method == http.MethodPut:
		data, _ := io.ReadAll(req.Body)
		d := req.URL.Query().Get("digest")
		if digest(data) != d {
			http.Error(w, "digest mismatch", http.StatusBadRequest)
			return
		}
		r.mu.Lock()
		r.blobs[d] = data
		r.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	case strings.Contains(rest, "/blobs/"):
		_, d, _ := strings.Cut(rest, "/blobs/")
		r.mu.Lock()
		data, ok := r.blobs[d]
		r.mu.Unlock()
		if !ok {
			http.Error(w, `{"errors":[{"code":"BLOB_UNKNOWN"}]}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		if req.Method == http.MethodGet {
			w.Write(data)
		}
	default:
		http.NotFound(w, req)
	}
}

func (r *Registry) token(w http.ResponseWriter, req *http.Request) {
	tok := pullToken
	if strings.Contains(req.URL.Query().Get("scope"), "push") {
		user, pass, ok := req.BasicAuth()
		if !ok || user != r.Username || pass != r.Password {
			http.Error(w, `{"errors":[{"code":"DENIED"}]}`, http.StatusUnauthorized)
			return
		}
		tok = pushToken
	}
	json.NewEncoder(w).Encode(map[string]string{"token": tok})
}

func (r *Registry) manifest(w http.ResponseWriter, req *http.Request, name, ref string) {
	if req.Method == http.MethodPut {
		data, _ := io.ReadAll(req.Body)
		d := digest(data)
		s := stored{mediaType: req.Header.Get("Content-Type"), content: data}
		r.mu.Lock()
		r.manifests[name+":"+ref] = s
		r.manifests[name+":"+d] = s
		r.mu.Unlock()
		w.Header().Set("Docker-Content-Digest", d)
		w.WriteHeader(http.StatusCreated)
		return
	}
	r.mu.Lock()
	s, ok := r.manifests[name+":"+ref]
	r.mu.Unlock()
	if !ok {
		http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", s.mediaType)
	w.Header().Set("Content-Length", fmt.Sprint(len(s.content)))
	if req.Method == http.MethodGet {
		w.Write(s.content)
	}
}

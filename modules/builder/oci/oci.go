// Package oci is a client of OCI distribution registries, such as the
// GitHub Container Registry, for the builder's artifacts: it pulls
// manifests and blobs, with the bearer tokens registries hand out to
// anonymous readers and to those who sign in, and pushes them. Everything
// it fetches is checked against its digest before it is trusted.
package oci

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Media types of the artifacts the builder publishes.
const (
	MediaTypeIndex    = "application/vnd.oci.image.index.v1+json"
	MediaTypeManifest = "application/vnd.oci.image.manifest.v1+json"
	MediaTypeEmpty    = "application/vnd.oci.empty.v1+json"
)

// EmptyConfig is the config of artifacts that have none: the JSON {}.
var EmptyConfig = []byte("{}")

// Descriptor points at content by its digest.
type Descriptor struct {
	MediaType    string            `json:"mediaType"`
	ArtifactType string            `json:"artifactType,omitempty"`
	Digest       string            `json:"digest"`
	Size         int64             `json:"size"`
	Platform     *Platform         `json:"platform,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
}

// Platform is what an image index entry runs on.
type Platform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
}

// Manifest is an image manifest: a config and layers.
type Manifest struct {
	SchemaVersion int               `json:"schemaVersion"`
	MediaType     string            `json:"mediaType"`
	ArtifactType  string            `json:"artifactType,omitempty"`
	Config        Descriptor        `json:"config"`
	Layers        []Descriptor      `json:"layers"`
	Annotations   map[string]string `json:"annotations,omitempty"`
}

// Index lists manifests, one per platform.
type Index struct {
	SchemaVersion int               `json:"schemaVersion"`
	MediaType     string            `json:"mediaType"`
	Manifests     []Descriptor      `json:"manifests"`
	Annotations   map[string]string `json:"annotations,omitempty"`
}

// Limits on what is read into memory.
const (
	MaxManifestBytes = 4 << 20
	maxTokenBytes    = 64 << 10
)

// Digest returns the digest of content, sha256:<hex>.
func Digest(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}

var digestPattern = lazyregexp.New(`^sha256:[0-9a-f]{64}$`)

// ValidDigest reports whether d is a SHA-256 digest.
func ValidDigest(d string) bool { return digestPattern.MatchString(d) }

// DigestHex returns the hex part of a digest.
func DigestHex(d string) string { return strings.TrimPrefix(d, "sha256:") }

// Repository is a registry and a repository in it, such as
// ghcr.io/vilanobeachflorida/racksail/runtimes.
type Repository struct {
	Registry string
	Name     string
}

var (
	registryPattern = lazyregexp.New(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)
	namePattern     = lazyregexp.New(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)
	tagPattern      = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
)

// ParseRepository reads a repository written as registry/name.
func ParseRepository(s string) (Repository, error) {
	registry, name, ok := strings.Cut(s, "/")
	if !ok || !registryPattern.MatchString(registry) || !strings.Contains(registry, ".") || !namePattern.MatchString(name) || len(s) > 255 {
		return Repository{}, fmt.Errorf("%q isn't a repository such as ghcr.io/owner/name", s)
	}
	return Repository{Registry: registry, Name: name}, nil
}

func (r Repository) String() string { return r.Registry + "/" + r.Name }

// ValidReference reports whether ref is a tag or a digest.
func ValidReference(ref string) bool { return tagPattern.MatchString(ref) || ValidDigest(ref) }

// Doer sends HTTP requests. The agent's is its packages adapter, which
// the simulated server answers; tools use an http.Client.
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// Client talks to registries.
type Client struct {
	HTTP Doer
	// Username and Password sign in for tokens that may push, as GitHub
	// Actions do with their workflow token. Without them the client asks
	// for anonymous tokens, which can pull public repositories.
	Username, Password string
	// Scheme is https, or http for a registry in a test.
	Scheme string

	mu     sync.Mutex
	tokens map[string]string
}

// Error is an answer the registry gave instead of what was asked.
type Error struct {
	Status int
	URL    string
	Body   string
}

func (e *Error) Error() string {
	msg := strings.TrimSpace(e.Body)
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	if msg == "" {
		return fmt.Sprintf("%s answered %d", e.URL, e.Status)
	}
	return fmt.Sprintf("%s answered %d: %s", e.URL, e.Status, msg)
}

// IsNotFound reports whether err is the registry saying it has no such
// content.
func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func (c *Client) scheme() string {
	if c.Scheme == "" {
		return "https"
	}
	return c.Scheme
}

func (c *Client) url(repo Repository, kind, ref string) string {
	return c.scheme() + "://" + repo.Registry + "/v2/" + repo.Name + "/" + kind + "/" + ref
}

// scope is the token scope pulling, or pushing, a repository needs.
func scope(repo Repository, push bool) string {
	if push {
		return "repository:" + repo.Name + ":pull,push"
	}
	return "repository:" + repo.Name + ":pull"
}

// send makes a request with the repository's token, asking for one when
// the registry answers 401 with a bearer challenge, and returns the
// response whatever its status. body is sent again with the retry.
func (c *Client) send(ctx context.Context, repo Repository, push bool, method, target string, header http.Header, body []byte) (*http.Response, error) {
	if c.HTTP == nil {
		return nil, errors.New("oci: the client has no HTTP")
	}
	key := scope(repo, push)
	for attempt := 0; ; attempt++ {
		var r io.Reader
		if body != nil {
			r = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, target, r)
		if err != nil {
			return nil, err
		}
		for k, v := range header {
			req.Header[k] = v
		}
		if body != nil {
			req.ContentLength = int64(len(body))
		}
		if tok := c.token(key); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusUnauthorized || attempt > 0 {
			return resp, nil
		}
		challenge := resp.Header.Get("WWW-Authenticate")
		drain(resp)
		if err := c.authorize(ctx, challenge, key); err != nil {
			return nil, err
		}
	}
}

func (c *Client) token(scope string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tokens[scope]
}

// authorize asks the token service a bearer challenge names for a token
// of the scope.
func (c *Client) authorize(ctx context.Context, challenge, scope string) error {
	params, ok := parseChallenge(challenge)
	if !ok || params["realm"] == "" {
		return fmt.Errorf("oci: the registry asked for credentials it doesn't say how to get: %q", challenge)
	}
	realm, err := url.Parse(params["realm"])
	if err != nil || (realm.Scheme != "https" && realm.Scheme != c.scheme()) {
		return fmt.Errorf("oci: the registry's token service %q isn't https", params["realm"])
	}
	q := realm.Query()
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	q.Set("scope", scope)
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return err
	}
	if c.Username != "" || c.Password != "" {
		req.SetBasicAuth(c.Username, c.Password)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("oci: asking for a token: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenBytes))
	if err != nil {
		return fmt.Errorf("oci: reading the token: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return &Error{Status: resp.StatusCode, URL: realm.Scheme + "://" + realm.Host + realm.Path, Body: string(data)}
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &tok); err != nil {
		return fmt.Errorf("oci: reading the token: %w", err)
	}
	t := tok.Token
	if t == "" {
		t = tok.AccessToken
	}
	if t == "" {
		return errors.New("oci: the token service answered without a token")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tokens == nil {
		c.tokens = map[string]string{}
	}
	c.tokens[scope] = t
	return nil
}

var challengeParam = lazyregexp.New(`([a-zA-Z]+)="([^"]*)"`)

// parseChallenge reads the parameters of a Bearer challenge.
func parseChallenge(h string) (map[string]string, bool) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return nil, false
	}
	out := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(rest, -1) {
		out[strings.ToLower(m[1])] = m[2]
	}
	return out, true
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
}

func answerError(resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	return &Error{Status: resp.StatusCode, URL: resp.Request.URL.Scheme + "://" + resp.Request.URL.Host + resp.Request.URL.Path, Body: string(data)}
}

// Manifest fetches a manifest or an index by tag or digest. It returns the
// media type, the content and its digest; a manifest asked for by digest
// must have that digest.
func (c *Client) Manifest(ctx context.Context, repo Repository, ref string) (string, []byte, string, error) {
	if !ValidReference(ref) {
		return "", nil, "", fmt.Errorf("oci: %q is neither a tag nor a digest", ref)
	}
	header := http.Header{"Accept": {MediaTypeIndex + ", " + MediaTypeManifest}}
	resp, err := c.send(ctx, repo, false, http.MethodGet, c.url(repo, "manifests", ref), header, nil)
	if err != nil {
		return "", nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", nil, "", answerError(resp)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxManifestBytes+1))
	if err != nil {
		return "", nil, "", err
	}
	if len(data) > MaxManifestBytes {
		return "", nil, "", fmt.Errorf("oci: the manifest %s is larger than %d bytes", ref, MaxManifestBytes)
	}
	digest := Digest(data)
	if ValidDigest(ref) && digest != ref {
		return "", nil, "", fmt.Errorf("oci: the manifest fetched for %s has the digest %s", ref, digest)
	}
	var probe struct {
		MediaType string `json:"mediaType"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return "", nil, "", fmt.Errorf("oci: reading the manifest %s: %w", ref, err)
	}
	mediaType := probe.MediaType
	if mediaType == "" {
		mediaType, _, _ = strings.Cut(resp.Header.Get("Content-Type"), ";")
	}
	return mediaType, data, digest, nil
}

// Exists reports whether the registry has a manifest, without fetching it.
func (c *Client) Exists(ctx context.Context, repo Repository, ref string) (bool, error) {
	header := http.Header{"Accept": {MediaTypeIndex + ", " + MediaTypeManifest}}
	resp, err := c.send(ctx, repo, false, http.MethodHead, c.url(repo, "manifests", ref), header, nil)
	if err != nil {
		return false, err
	}
	drain(resp)
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	}
	return false, &Error{Status: resp.StatusCode, URL: c.url(repo, "manifests", ref)}
}

// Blob streams a blob. What it reads is checked against the descriptor's
// size and digest: reading past the size fails, and so does reaching the
// end with another digest, so a caller that reads to the end has the
// right content or an error.
func (c *Client) Blob(ctx context.Context, repo Repository, d Descriptor) (io.ReadCloser, error) {
	if !ValidDigest(d.Digest) || d.Size < 0 {
		return nil, fmt.Errorf("oci: %q isn't a blob's digest", d.Digest)
	}
	resp, err := c.send(ctx, repo, false, http.MethodGet, c.url(repo, "blobs", d.Digest), nil, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, answerError(resp)
	}
	return Verify(resp.Body, d), nil
}

// Verify wraps a stream of a blob so reading it checks the descriptor's
// size and digest.
func Verify(r io.ReadCloser, d Descriptor) io.ReadCloser {
	return &verifier{r: r, want: d, h: sha256.New()}
}

type verifier struct {
	r    io.ReadCloser
	want Descriptor
	h    hash.Hash
	n    int64
}

func (v *verifier) Read(p []byte) (int, error) {
	n, err := v.r.Read(p)
	v.n += int64(n)
	v.h.Write(p[:n])
	if v.n > v.want.Size {
		return n, fmt.Errorf("oci: the blob %s is larger than its %d bytes", v.want.Digest, v.want.Size)
	}
	if err == io.EOF {
		if v.n != v.want.Size {
			return n, fmt.Errorf("oci: the blob %s has %d bytes, not %d", v.want.Digest, v.n, v.want.Size)
		}
		if got := "sha256:" + hex.EncodeToString(v.h.Sum(nil)); got != v.want.Digest {
			return n, fmt.Errorf("oci: the blob %s has the digest %s", v.want.Digest, got)
		}
	}
	return n, err
}

func (v *verifier) Close() error { return v.r.Close() }

// ReadBlob reads a small blob, such as a signature, into memory.
func (c *Client) ReadBlob(ctx context.Context, repo Repository, d Descriptor, max int64) ([]byte, error) {
	if d.Size > max {
		return nil, fmt.Errorf("oci: the blob %s has %d bytes, more than the %d expected", d.Digest, d.Size, max)
	}
	r, err := c.Blob(ctx, repo, d)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// PushBlob uploads a blob unless the registry has it already.
func (c *Client) PushBlob(ctx context.Context, repo Repository, content []byte) (Descriptor, error) {
	d := Descriptor{Digest: Digest(content), Size: int64(len(content))}
	resp, err := c.send(ctx, repo, true, http.MethodHead, c.url(repo, "blobs", d.Digest), nil, nil)
	if err != nil {
		return d, err
	}
	drain(resp)
	if resp.StatusCode == http.StatusOK {
		return d, nil
	}
	resp, err = c.send(ctx, repo, true, http.MethodPost, c.url(repo, "blobs", "uploads/"), nil, []byte{})
	if err != nil {
		return d, err
	}
	if resp.StatusCode != http.StatusAccepted {
		return d, answerError(resp)
	}
	location := resp.Header.Get("Location")
	drain(resp)
	target, err := resp.Request.URL.Parse(location)
	if err != nil || location == "" {
		return d, fmt.Errorf("oci: the registry gave no upload location: %q", location)
	}
	q := target.Query()
	q.Set("digest", d.Digest)
	target.RawQuery = q.Encode()
	header := http.Header{"Content-Type": {"application/octet-stream"}}
	resp, err = c.send(ctx, repo, true, http.MethodPut, target.String(), header, content)
	if err != nil {
		return d, err
	}
	if resp.StatusCode != http.StatusCreated {
		return d, answerError(resp)
	}
	drain(resp)
	return d, nil
}

// PushManifest uploads a manifest or an index under a tag, or by its
// digest when ref is empty, and returns its descriptor.
func (c *Client) PushManifest(ctx context.Context, repo Repository, ref, mediaType string, content []byte) (Descriptor, error) {
	d := Descriptor{MediaType: mediaType, Digest: Digest(content), Size: int64(len(content))}
	if ref == "" {
		ref = d.Digest
	}
	if !ValidReference(ref) {
		return d, fmt.Errorf("oci: %q is neither a tag nor a digest", ref)
	}
	header := http.Header{"Content-Type": {mediaType}}
	resp, err := c.send(ctx, repo, true, http.MethodPut, c.url(repo, "manifests", ref), header, content)
	if err != nil {
		return d, err
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return d, answerError(resp)
	}
	drain(resp)
	return d, nil
}

// ForPlatform returns the entry of an index for an architecture on Linux.
func (ix Index) ForPlatform(arch string) (Descriptor, bool) {
	for _, m := range ix.Manifests {
		if m.Platform != nil && m.Platform.OS == "linux" && m.Platform.Architecture == arch {
			return m, true
		}
	}
	return Descriptor{}, false
}

// Layer returns the manifest's first layer of a media type.
func (m Manifest) Layer(mediaType string) (Descriptor, bool) {
	for _, l := range m.Layers {
		if l.MediaType == mediaType {
			return l, true
		}
	}
	return Descriptor{}, false
}

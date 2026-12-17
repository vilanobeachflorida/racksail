package vendors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
)

// errGone is a file its vendor doesn't have, or no longer.
var errGone = errors.New("it isn't there")

// How large a vendor's list and a release's file may be, how long fetching
// one may take, and how often an address that doesn't answer is asked.
// pecl.php.net leaves about one request in ten without an answer.
const (
	maxList  = 16 << 20
	maxFile  = 4 << 30
	patience = 45 * time.Minute
	tries    = 5
)

// Client asks the vendors what they released, and downloads and checks the
// files. It remembers the lists it read, which lines share, and the keys.
// One goroutine uses it at a time.
type Client struct {
	http *http.Client
	// token is for GitHub's API alone, which answers few requests an hour
	// without one.
	token string
	// pause waits between the tries.
	pause func(ctx context.Context, d time.Duration) error

	read map[string][]byte
	root *sigstore.TrustedRoot
}

// NewClient returns a client with a token for GitHub's API, or none.
func NewClient(token string) *Client {
	return &Client{token: token, read: map[string][]byte{}, http: &http.Client{CheckRedirect: secure}, pause: func(ctx context.Context, d time.Duration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
			return nil
		}
	}}
}

// secure keeps a download from being sent on to an address anyone between
// could answer for.
func secure(req *http.Request, via []*http.Request) error {
	switch {
	case req.URL.Scheme != "https":
		return fmt.Errorf("it leads to %s, which isn't https", req.URL)
	case len(via) >= 10:
		return errors.New("it leads on and on")
	}
	return nil
}

// watched notes an error of reading what it wraps, which isn't the fault
// of what is read.
type watched struct {
	io.Reader
	err error
}

func (w *watched) Read(p []byte) (int, error) {
	n, err := w.Reader.Read(p)
	if err != nil && err != io.EOF {
		w.err = err
	}
	return n, err
}

// request has take read what an address answers. One that doesn't answer,
// breaks off or is busy is asked again.
func (c *Client) request(ctx context.Context, url string, take func(io.Reader) error) error {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	for try := 1; ; try++ {
		again, err := c.once(ctx, url, take)
		if err == nil {
			return nil
		}
		if err = fmt.Errorf("%s: %w", url, err); !again || try == tries {
			return err
		}
		if c.pause(ctx, time.Duration(try)*20*time.Second) != nil {
			return err
		}
	}
}

// once asks an address, and reports whether asking again may help when it
// fails.
func (c *Client) once(ctx context.Context, url string, take func(io.Reader) error) (again bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, err
	}
	if req.URL.Scheme != "https" {
		return false, errors.New("it isn't an https address")
	}
	if req.URL.Host == "api.github.com" && c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return true, err
	}
	defer resp.Body.Close()
	switch code := resp.StatusCode; {
	case code == http.StatusNotFound || code == http.StatusGone:
		return false, errGone
	case code != http.StatusOK:
		return code == http.StatusTooManyRequests || code >= 500, errors.New("the server answered " + resp.Status)
	}
	body := &watched{Reader: resp.Body}
	err = take(body)
	return body.err != nil, err
}

// get reads something small, such as a list of releases or a signature.
func (c *Client) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	if data, ok := c.read[url]; ok {
		return data, nil
	}
	var data []byte
	err := c.request(ctx, url, func(body io.Reader) error {
		var err error
		if data, err = io.ReadAll(io.LimitReader(body, limit+1)); err == nil && int64(len(data)) > limit {
			err = fmt.Errorf("it is larger than %d bytes", limit)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	c.read[url] = data
	return data, nil
}

// list reads a vendor's list in JSON.
func (c *Client) list(ctx context.Context, url string, into any) error {
	data, err := c.get(ctx, url, maxList)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	return nil
}

// fetch downloads a file, whose signature, if it has one, check compares
// with the file as it comes.
func (c *Client) fetch(ctx context.Context, url string, check func(io.Reader) error) (File, error) {
	var f File
	err := c.request(ctx, url, func(body io.Reader) error {
		sum := sha256.New()
		var size counter
		r := io.TeeReader(io.LimitReader(body, maxFile+1), io.MultiWriter(sum, &size))
		if check != nil {
			if err := check(r); err != nil {
				return err
			}
		}
		if _, err := io.Copy(io.Discard, r); err != nil {
			return err
		}
		if size > maxFile {
			return fmt.Errorf("it is larger than %d bytes", int64(maxFile))
		}
		f = File{URL: url, SHA256: hex.EncodeToString(sum.Sum(nil)), Size: int64(size)}
		return nil
	})
	return f, err
}

// counter counts what is written to it.
type counter int64

func (n *counter) Write(p []byte) (int, error) {
	*n += counter(len(p))
	return len(p), nil
}

// is makes sure a file is the one a list is about.
func (f File) is(sum, list string) error {
	if !strings.EqualFold(f.SHA256, sum) {
		return fmt.Errorf("%s has the SHA-256 %s, and %s says %q", f.URL, f.SHA256, list, sum)
	}
	return nil
}

// signer is who signs a vendor's releases with OpenPGP: the fingerprints of
// the keys, which are pinned here, and where the vendor publishes them.
type signer struct {
	url          string
	fingerprints []string
}

// keys fetches a signer's keys and takes those with the pinned
// fingerprints, whatever else comes with them.
func (c *Client) keys(ctx context.Context, s signer) (openpgp.EntityList, error) {
	data, err := c.get(ctx, s.url, maxList)
	if err != nil {
		return nil, fmt.Errorf("fetching the vendor's keys: %w", err)
	}
	ring, err := readKeys(data)
	if err != nil {
		return nil, fmt.Errorf("%s: reading the vendor's keys: %w", s.url, err)
	}
	ring = slices.DeleteFunc(ring, func(e *openpgp.Entity) bool {
		return !slices.Contains(s.fingerprints, fmt.Sprintf("%X", e.PrimaryKey.Fingerprint))
	})
	if len(ring) == 0 {
		return nil, fmt.Errorf("%s has none of the keys pinned for the vendor, %s", s.url, strings.Join(s.fingerprints, ", "))
	}
	return ring, nil
}

func readKeys(data []byte) (openpgp.EntityList, error) {
	if bytes.Contains(data, []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) {
		return openpgp.ReadArmoredKeyRing(bytes.NewReader(data))
	}
	return openpgp.ReadKeyRing(bytes.NewReader(data))
}

// signed checks a file against a detached signature by one of the keys.
func signed(keys openpgp.EntityList, signature []byte) func(io.Reader) error {
	return func(file io.Reader) error {
		if err := system.CheckSignature(keys, file, signature); err != nil {
			return fmt.Errorf("the vendor's signature of it isn't good with the keys pinned for the vendor: %w", err)
		}
		return nil
	}
}

// fetchSigned downloads a file that has its signature at an address of its
// own, and checks it.
func (c *Client) fetchSigned(ctx context.Context, url, signature string, s signer) (File, error) {
	keys, err := c.keys(ctx, s)
	if err != nil {
		return File{}, err
	}
	sig, err := c.get(ctx, signature, system.MaxSignatureBytes)
	if err != nil {
		return File{}, err
	}
	return c.fetch(ctx, url, signed(keys, sig))
}

// trusted returns the Sigstore root Racksail pins, which says whose
// certificates and logs to believe.
func (c *Client) trusted(ctx context.Context) (*sigstore.TrustedRoot, error) {
	if c.root != nil {
		return c.root, nil
	}
	data, err := c.get(ctx, updates.SigstoreTUF+"/targets/"+updates.SigstoreRootSHA256+".trusted_root.json", maxList)
	if err != nil {
		return nil, fmt.Errorf("fetching Sigstore's trusted root: %w", err)
	}
	c.root, err = updates.PinnedRoot(data)
	return c.root, err
}

// githubRelease is a release of a project on GitHub.
type githubRelease struct {
	Tag        string    `json:"tag_name"`
	Date       time.Time `json:"published_at"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
		// Digest is what GitHub made of the file when it came in.
		Digest string `json:"digest"`
	} `json:"assets"`
}

// onGitHub lists the releases of a project on GitHub, whose tags are the
// versions after a prefix.
func onGitHub(project, prefix string) func(context.Context, *Client, Line) ([]Published, error) {
	return func(ctx context.Context, c *Client, l Line) ([]Published, error) {
		var all []githubRelease
		if err := c.list(ctx, "https://api.github.com/repos/"+project+"/releases?per_page=100", &all); err != nil {
			return nil, err
		}
		var out []Published
		for _, r := range all {
			if version, ok := strings.CutPrefix(r.Tag, prefix); ok && !r.Draft && !r.Prerelease {
				out = append(out, Published{Version: version, Date: r.Date})
			}
		}
		return out, nil
	}
}

// fromGitHub finds a release's file on GitHub: where it is, and the SHA-256
// GitHub made of it when it came in, which GitHub's API has and the place
// the file comes from hasn't.
func (c *Client) fromGitHub(ctx context.Context, project, tag, name string) (url, sum string, err error) {
	var r githubRelease
	if err := c.list(ctx, "https://api.github.com/repos/"+project+"/releases/tags/"+tag, &r); err != nil {
		return "", "", err
	}
	for _, a := range r.Assets {
		if a.Name == name {
			sum, ok := strings.CutPrefix(a.Digest, "sha256:")
			if !ok {
				return "", "", fmt.Errorf("GitHub has no checksum of %s", a.URL)
			}
			return a.URL, sum, nil
		}
	}
	return "", "", fmt.Errorf("release %s of %s has no file %s: %w", tag, project, name, errGone)
}

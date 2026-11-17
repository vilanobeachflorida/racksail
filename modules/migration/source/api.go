package source

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
)

// Dialer opens a connection to the source's host. The migration's checks
// the address it reaches is no address of this server's, as SSH sessions
// do.
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// APIClient asks a source's HTTPS API, signed in with its token: requests
// stay on the API's host, follow no redirect, and check the certificate
// against the pin when the settings give one, the system's authorities
// otherwise.
type APIClient struct {
	base     *url.URL
	header   string
	prefix   string
	value    string
	cert     string
	client   *http.Client
	maxBytes int64
}

// Limits of what an API answers.
const (
	defaultAPIBytes = 8 << 20
	maxAPIBytes     = 64 << 20
	apiTimeout      = 2 * time.Minute
)

// ErrAPI is an answer of the source's API that isn't a success.
var ErrAPI = errors.New("the source's API refused the request")

// NewAPIClient returns a client of the API the settings describe, signed
// in with token, the value of their token secret, connecting through dial.
func NewAPIClient(s APISettings, token string, dial Dialer) (*APIClient, error) {
	if err := CheckHTTPSURL(s.URL); err != nil {
		return nil, err
	}
	base, _ := url.Parse(s.URL)
	if !strings.HasSuffix(base.Path, "/") {
		base.Path += "/"
	}
	header := s.Header
	if header == "" {
		header = "Authorization"
	}
	if strings.ContainsAny(token, "\r\n\x00") {
		return nil, errors.New("the API token is one line")
	}
	tlsConf := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: base.Hostname()}
	if s.CertSHA256 != "" {
		pin := strings.ToLower(s.CertSHA256)
		// The pin stands in for the authorities: a certificate no
		// authority signed is taken when it is the one pinned, and only
		// then.
		tlsConf.InsecureSkipVerify = true
		tlsConf.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the server showed no certificate")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if hex.EncodeToString(sum[:]) != pin {
				return fmt.Errorf("the server's certificate isn't the one pinned: its SHA-256 is %s", hex.EncodeToString(sum[:]))
			}
			return nil
		}
	}
	transport := &http.Transport{
		DialContext: dial, TLSClientConfig: tlsConf, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 30 * time.Second, ResponseHeaderTimeout: apiTimeout, MaxIdleConnsPerHost: 4, IdleConnTimeout: time.Minute,
	}
	client := &http.Client{
		Transport: transport, Timeout: apiTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &APIClient{base: base, header: header, prefix: s.Prefix, value: s.Prefix + token, cert: s.CertSHA256, client: client, maxBytes: defaultAPIBytes}, nil
}

// URL is where a path of the API is, with the query given: the path is
// relative to the API's URL and never leaves its host.
func (c *APIClient) URL(p string, query url.Values) (string, error) {
	ref, err := url.Parse(strings.TrimPrefix(p, "/"))
	if err != nil || ref.Scheme != "" || ref.Host != "" || ref.User != nil {
		return "", fmt.Errorf("%q isn't a path of the API", p)
	}
	u := c.base.ResolveReference(ref)
	if u.Host != c.base.Host || u.Scheme != "https" {
		return "", fmt.Errorf("%q leaves the API's host", p)
	}
	if len(query) > 0 {
		q := u.Query()
		for k, vs := range query {
			for _, v := range vs {
				q.Add(k, v)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

// Get asks the API for a path and returns what it answered, up to max
// bytes (8 MiB when zero, 64 MiB at most).
func (c *APIClient) Get(ctx context.Context, p string, query url.Values, max int64) ([]byte, error) {
	return c.Do(ctx, http.MethodGet, p, query, nil, max)
}

// Do sends a request to a path of the API, with body when it isn't nil,
// as JSON, and returns what it answered.
func (c *APIClient) Do(ctx context.Context, method, p string, query url.Values, body any, max int64) ([]byte, error) {
	if max <= 0 {
		max = c.maxBytes
	}
	max = min(max, maxAPIBytes)
	target, err := c.URL(p, query)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set(c.header, c.value)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking the source's API: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("reading the source's API's answer: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("%w: %s %s answered %d %s", ErrAPI, method, p, resp.StatusCode, msg)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("the source's API answered %s with more than %d bytes", p, max)
	}
	return data, nil
}

// GetJSON asks the API for a path and decodes its JSON answer into v.
func (c *APIClient) GetJSON(ctx context.Context, p string, query url.Values, v any) error {
	data, err := c.Get(ctx, p, query, 0)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("the source's API answered %s with what isn't the JSON expected: %w", p, err)
	}
	return nil
}

// Download is how a download transfer fetches a path of the API: signed
// in with the API's token, by its secret setting, and pinned as the API
// is.
func (c *APIClient) Download(p string, query url.Values) (*hooks.HTTPEndpoint, error) {
	target, err := c.URL(p, query)
	if err != nil {
		return nil, err
	}
	return &hooks.HTTPEndpoint{URL: target, CertSHA256: c.cert, Header: c.header, Prefix: c.prefix, Secret: SettingAPIToken}, nil
}

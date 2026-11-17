package remote

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A download fetches a file over HTTPS into a migration's staging
// directory with curl, as the migration's own user: from the address the
// panel checked, following no redirect, with the header that signs it in
// kept in the call's private directory rather than on curl's command
// line, a fetch cut off carrying on where it was, and the file's SHA-256
// checked when the source gives it. A certificate pinned by its SHA-256
// is fetched and compared first, and curl then takes no other public key.

// FetchInput fetches a file over HTTPS into a staging directory.
type FetchInput struct {
	URL string `json:"url" doc:"What is fetched, over HTTPS"`
	// Addr is the address the panel checked for the URL's host, which curl
	// connects to.
	Addr netip.Addr `json:"addr" doc:"The address the URL's host was checked at"`
	// CertSHA256 pins a certificate no authority signed.
	CertSHA256 string `json:"certSha256,omitempty" doc:"The SHA-256 of the server's certificate in hex, for one no authority signed"`
	// Header and Value sign the request in: Value is the header's whole
	// value, the prefix and the secret.
	Header string `json:"header,omitempty" doc:"The header that signs the request in"`
	Value  string `json:"value,omitempty" doc:"What the header holds"`
	SHA256 string `json:"sha256,omitempty" doc:"The file's SHA-256 in hex, checked once it is fetched"`
	Dest   string `json:"dest" doc:"Where it goes, in a migration's staging directory"`
	// MaxBytes stops a file larger than the room the migration has.
	MaxBytes int64 `json:"maxBytes" minimum:"1" doc:"The most the file may take, in bytes"`
	// BandwidthKiB caps the fetch, in KiB a second.
	BandwidthKiB int `json:"bandwidthKiB,omitempty" minimum:"0" doc:"The most the fetch takes, in KiB a second; no cap when left out"`
}

// Validate implements agent.Input.
func (in FetchInput) Validate() error {
	u, err := url.Parse(in.URL)
	switch {
	case err != nil || len(in.URL) > 2048 || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || strings.ContainsFunc(in.URL, unicode.IsControl):
		return fmt.Errorf("%q isn't an https URL without credentials", in.URL)
	case !in.Addr.IsValid() || in.Addr.Zone() != "":
		return errors.New("the fetch needs the address its host was checked at")
	case in.CertSHA256 != "" && !sha256Hex(in.CertSHA256):
		return errors.New("the certificate's SHA-256 is 64 hex digits")
	case in.SHA256 != "" && !sha256Hex(in.SHA256):
		return errors.New("the file's SHA-256 is 64 hex digits")
	case (in.Header == "") != (in.Value == ""):
		return errors.New("a header that signs the request in needs its value, and a value its header")
	case in.Header != "" && !headerToken(in.Header):
		return fmt.Errorf("%q isn't a header's name", in.Header)
	case strings.ContainsAny(in.Value, "\r\n\x00") || len(in.Value) > 8192:
		return errors.New("the header's value is one line of up to 8 KiB")
	case in.MaxBytes <= 0 || in.MaxBytes > MaxExtractBytes:
		return fmt.Errorf("a fetch takes 1 to %d bytes", int64(MaxExtractBytes))
	case in.BandwidthKiB < 0:
		return errors.New("the bandwidth cap is negative")
	}
	if err := hostOf(u); err != nil {
		return err
	}
	return checkStaging(in.Dest)
}

func sha256Hex(s string) bool { return len(s) == 64 && isHex(s) && strings.ToLower(s) == s }

func headerToken(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+.^_`|~-", c)) {
			return false
		}
	}
	return true
}

// hostOf checks the URL's host is a name or an address curl takes as it
// is.
func hostOf(u *url.URL) error {
	h := u.Hostname()
	if _, err := netip.ParseAddr(h); err == nil {
		return nil
	}
	if !hostNamePattern.MatchString(h) {
		return fmt.Errorf("%q isn't a host name", h)
	}
	return nil
}

// FetchStats is what a fetch brought.
type FetchStats struct {
	SizeBytes int64  `json:"sizeBytes" doc:"The file's size, in bytes"`
	SHA256    string `json:"sha256" doc:"Its SHA-256 in hex"`
	// Fetched is false when the file was there whole from before.
	Fetched bool `json:"fetched" doc:"Whether it was fetched now, rather than there from before"`
}

// Fetch fetches a file over HTTPS into a staging directory.
var Fetch = agent.Register(agent.Def[FetchInput, FetchStats]{
	Name:    "migration.Fetch",
	Summary: "Fetch a file a migration imports",
	Description: "Fetches a file over HTTPS into a migration's staging directory with curl, as the migration's own user, from the address " +
		"the panel checked and following no redirect, such as a panel's backup of an account. A fetch cut off carries on where it was, a file " +
		"fetched whole before isn't fetched again, a pinned certificate is compared before anything is sent, and the file's SHA-256 is checked " +
		"when it is given.",
	Sensitive: true,
	Effects: func(in FetchInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "copy", Target: in.Dest, Source: in.URL}}
	},
	Run: func(ctx context.Context, env *agent.Env, in FetchInput) (FetchStats, error) {
		if env.Check {
			return FetchStats{}, nil
		}
		if err := checkOwn(ctx, env, in.Addr); err != nil {
			return FetchStats{}, err
		}
		files := env.System.Files.Beneath(StagingRoot)
		if err := stagingParents(ctx, files, in.Dest); err != nil {
			return FetchStats{}, err
		}
		done := in.Dest + doneSuffix
		mark := fetchMark(in)
		if have, err := files.ReadFile(ctx, done, 1024); err == nil {
			if size, sum, ok := parseMark(string(have), mark); ok {
				if info, err := files.Stat(ctx, in.Dest); err == nil && info.Size == size && !info.IsSymlink() {
					return FetchStats{SizeBytes: size, SHA256: sum}, nil
				}
			}
		}
		u, _ := url.Parse(in.URL)
		var pin string
		if in.CertSHA256 != "" {
			key, err := pinnedKey(ctx, env, in.Addr, u, in.CertSHA256)
			if err != nil {
				return FetchStats{}, err
			}
			pin = key
		}
		var extra map[string][]byte
		if in.Header != "" {
			extra = map[string][]byte{headerFile: []byte(in.Header + ": " + in.Value + "\n")}
		}
		cl, err := openCall(ctx, env, nil, extra)
		if err != nil {
			return FetchStats{}, err
		}
		defer cl.close(ctx)
		partial := in.Dest + partialSuffix
		spec := CurlSpec{URL: in.URL, Addr: in.Addr, Pin: pin, Header: in.Header != "", Dir: cl.dir, Out: partial, MaxBytes: in.MaxBytes, BandwidthKiB: in.BandwidthKiB}
		for attempt := 0; ; attempt++ {
			spec.Resume = attempt == 0
			out, err := env.System.Exec.Run(ctx, system.Command{Path: programCurl, Args: curlArgs(spec), User: User, Env: []string{"HOME=" + cl.dir}, Timeout: copyTimeout, MaxOutput: 64 << 10})
			code, err := exitOf(out, err)
			if err != nil {
				return FetchStats{}, err
			}
			// 33 is a server that can't carry on from where the file was
			// cut off: the fetch starts again from the beginning.
			if code == curlRangeError && attempt == 0 {
				_ = files.Remove(ctx, partial)
				continue
			}
			if code == curlTooLarge {
				_ = files.Remove(ctx, partial)
				return FetchStats{}, fmt.Errorf("%s is larger than the %d bytes the migration has room for", in.URL, in.MaxBytes)
			}
			if code != 0 {
				return FetchStats{}, fmt.Errorf("fetching %s failed (curl %d): %s", in.URL, code, trimStderr(out.Stderr))
			}
			break
		}
		info, err := files.Stat(ctx, partial)
		if err != nil {
			return FetchStats{}, err
		}
		if info.Size > in.MaxBytes {
			_ = files.Remove(ctx, partial)
			return FetchStats{}, fmt.Errorf("%s is larger than the %d bytes the migration has room for", in.URL, in.MaxBytes)
		}
		r, err := files.Open(ctx, partial)
		if err != nil {
			return FetchStats{}, err
		}
		h := sha256.New()
		_, err = io.Copy(h, r)
		r.Close()
		if err != nil {
			return FetchStats{}, err
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if in.SHA256 != "" && sum != in.SHA256 {
			_ = files.Remove(ctx, partial)
			return FetchStats{}, fmt.Errorf("%s isn't the file the source described: its SHA-256 is %s, not %s", in.URL, sum, in.SHA256)
		}
		if err := files.Rename(ctx, partial, in.Dest); err != nil {
			return FetchStats{}, err
		}
		if err := files.WriteFile(ctx, done, []byte(fmt.Sprintf("%s %d %s\n", mark, info.Size, sum)), 0o600, system.Owner{User: User}); err != nil {
			return FetchStats{}, err
		}
		return FetchStats{SizeBytes: info.Size, SHA256: sum, Fetched: true}, nil
	},
})

// Suffixes of the files beside a fetched one: what it holds while it is
// fetched, and the mark of a file fetched whole.
const (
	partialSuffix = ".partial"
	doneSuffix    = ".fetched"
)

// curl's exit statuses that a fetch answers itself.
const (
	curlRangeError = 33
	curlTooLarge   = 63
)

// fetchMark names what was fetched, so a file fetched whole from another
// URL, or for another SHA-256, is fetched again.
func fetchMark(in FetchInput) string {
	h := sha256.Sum256([]byte(in.URL + "\n" + in.SHA256))
	return hex.EncodeToString(h[:8])
}

func parseMark(s, mark string) (int64, string, bool) {
	f := strings.Fields(s)
	if len(f) != 3 || f[0] != mark {
		return 0, "", false
	}
	n, err := strconv.ParseInt(f[1], 10, 64)
	return n, f[2], err == nil && n >= 0 && sha256Hex(f[2])
}

// pinnedKey fetches the certificate the server shows at the checked
// address, compares its SHA-256 with the pin, and returns its public
// key's, as curl's --pinnedpubkey takes it.
func pinnedKey(ctx context.Context, env *agent.Env, addr netip.Addr, u *url.URL, certSHA256 string) (string, error) {
	port := u.Port()
	if port == "" {
		port = "443"
	}
	out, err := env.System.Exec.Run(ctx, system.Command{
		Path: programOpenSSL, Args: []string{"s_client", "-connect", net.JoinHostPort(addr.Unmap().String(), port), "-servername", u.Hostname()},
		User: User, Timeout: certTimeout, MaxOutput: 256 << 10,
	})
	if _, err := exitOf(out, err); err != nil {
		return "", err
	}
	certPEM, err := ParseServerCertificate(out.Stdout)
	if err != nil {
		return "", fmt.Errorf("%s at %s: %w", u.Hostname(), addr, err)
	}
	block, _ := pem.Decode(certPEM)
	return keyPin(block.Bytes, certSHA256)
}

// CurlSpec is how curl fetches a file.
type CurlSpec struct {
	URL  string
	Addr netip.Addr
	// Pin is the public key's SHA-256 in base64, which curl takes alone,
	// for a certificate the panel pinned.
	Pin string
	// Header reads the header that signs the request in from the call's
	// directory.
	Header       bool
	Dir          string
	Out          string
	MaxBytes     int64
	BandwidthKiB int
	// Resume carries on with what Out holds.
	Resume bool
}

// headerFile is the call directory's file of the header that signs a
// fetch in.
const headerFile = "header"

// curlArgs are curl's arguments for a fetch: https alone, no redirect,
// the URL's host reached at the checked address, failing on an HTTP
// error, and stopping a file larger than the room there is.
func curlArgs(s CurlSpec) []string {
	u, _ := url.Parse(s.URL)
	port := u.Port()
	if port == "" {
		port = "443"
	}
	addr := s.Addr.Unmap().String()
	if s.Addr.Unmap().Is6() {
		addr = "[" + addr + "]"
	}
	args := []string{
		"--silent", "--show-error", "--fail", "--proto", "=https", "--max-redirs", "0",
		"--resolve", u.Hostname() + ":" + port + ":" + addr,
		"--connect-timeout", "60", "--speed-limit", "1024", "--speed-time", "300",
		"--max-filesize", strconv.FormatInt(s.MaxBytes, 10),
		"--output", s.Out,
	}
	if s.Resume {
		args = append(args, "--continue-at", "-")
	}
	if s.Pin != "" {
		// The certificate was compared with the pin first; curl then takes
		// no other public key, whoever signed it.
		args = append(args, "--insecure", "--pinnedpubkey", "sha256//"+s.Pin)
	}
	if s.Header {
		args = append(args, "--header", "@"+path.Join(s.Dir, headerFile))
	}
	if s.BandwidthKiB > 0 {
		args = append(args, "--limit-rate", strconv.Itoa(s.BandwidthKiB)+"k")
	}
	return append(args, "--", s.URL)
}

// keyPin is the SHA-256 of a certificate's public key in base64, as curl's
// --pinnedpubkey takes it, once the certificate's own SHA-256 is the pin.
func keyPin(der []byte, certSHA256 string) (string, error) {
	sum := sha256.Sum256(der)
	if hex.EncodeToString(sum[:]) != certSHA256 {
		return "", fmt.Errorf("the server shows a certificate whose SHA-256 is %s, not the %s pinned", hex.EncodeToString(sum[:]), certSHA256)
	}
	return keyPinOf(der)
}

// keyPinOf is the SHA-256 of a certificate's public key in base64.
func keyPinOf(der []byte) (string, error) {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return "", err
	}
	key := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(key[:]), nil
}

// Fetcher fetches files over HTTPS for a migration.
type Fetcher struct {
	client agent.Client
	owner  store.ID
}

// NewFetcher returns a fetcher for the migration owner.
func NewFetcher(client agent.Client, owner store.ID) *Fetcher {
	return &Fetcher{client: client, owner: owner}
}

// Fetch fetches a file into the migration's staging directory.
func (f *Fetcher) Fetch(ctx context.Context, in FetchInput) (FetchStats, error) {
	return Fetch.Call(ctx, f.client, in, agent.CallOptions{Owner: f.owner})
}

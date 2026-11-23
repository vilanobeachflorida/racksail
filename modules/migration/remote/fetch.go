package remote

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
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
//
// A file fetched whole is marked with what it was fetched for and the
// validators the server sent with it. One whose SHA-256 the source gave
// is that file for good, and isn't fetched again; any other is asked for
// again on the condition that it changed, so a backup the URL now serves
// newer replaces the one fetched before, and one the server sent without
// validators is fetched again whole.
//
// A file cut off is marked the same way with the validators of the answer
// it began with, and the server is asked to carry on with it only if it is
// still that file (If-Range): an answer that isn't the rest of that file,
// such as the whole of a newer backup at the same URL, or a range past its
// end for a file of another length, has the fetch start again from the
// beginning rather than splice two files. A file cut off without a
// validator to ask with, a strong ETag or a Last-Modified, is fetched again
// whole, unless the source gave its SHA-256, which tells a splice once it
// is all there.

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
		"the panel checked and following no redirect, such as a panel's backup of an account. A fetch cut off carries on where it was only " +
		"while the server says the file is the one it began with (If-Range), or its SHA-256 is given, and starts again otherwise; a file " +
		"fetched whole before is fetched again only when the server says it changed (never, when its SHA-256 is given), a pinned certificate " +
		"is compared before anything is sent, and the file's SHA-256 is checked when it is given.",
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
		partial := in.Dest + partialSuffix
		resumeAt := in.Dest + resumeSuffix
		mark := fetchMark(in)
		prev := wholeFetch(ctx, files, in.Dest, mark)
		if prev != nil && in.SHA256 != "" {
			return FetchStats{SizeBytes: prev.SizeBytes, SHA256: prev.SHA256}, nil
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
		extra := map[string][]byte{}
		if in.Header != "" {
			extra[headerFile] = []byte(in.Header + ": " + in.Value + "\n")
		}
		// A file fetched whole is asked for again from the beginning, only
		// if it changed since when the server sent validators with it; a
		// file cut off is carried on with only if it is still the file it
		// began as.
		conditions := prev.conditions()
		resume := false
		var cut *fetchedMark
		if prev != nil {
			_ = files.Remove(ctx, partial)
			_ = files.Remove(ctx, resumeAt)
		} else if info, err := files.Stat(ctx, partial); err == nil && !info.IsDir() && !info.IsSymlink() {
			var other bool
			cut, other = cutFetch(ctx, files, in.Dest, mark)
			switch v := cut.ifRange(); {
			case v != "" && !other:
				conditions, resume = []byte("If-Range: "+v+"\n"), true
			case in.SHA256 != "" && !other:
				resume = true
			default:
				_ = files.Remove(ctx, partial)
				_ = files.Remove(ctx, resumeAt)
				cut = nil
			}
		}
		if conditions != nil {
			extra[conditionsFile] = conditions
		}
		cl, err := openCall(ctx, env, nil, extra)
		if err != nil {
			return FetchStats{}, err
		}
		defer cl.close(ctx)
		spec := CurlSpec{URL: in.URL, Addr: in.Addr, Pin: pin, Header: in.Header != "", Dir: cl.dir, Out: partial, MaxBytes: in.MaxBytes, BandwidthKiB: in.BandwidthKiB}
		var status int
		var dump []byte
		for attempt := 0; ; attempt++ {
			// Starting again, the fetch asks for the whole file on no
			// condition.
			spec.Resume, spec.Conditional = resume && attempt == 0, conditions != nil && attempt == 0
			_ = cl.files.Remove(ctx, path.Join(cl.dir, responseFile))
			out, err := env.System.Exec.Run(ctx, system.Command{Path: programCurl, Args: curlArgs(spec), User: User, Env: []string{"HOME=" + cl.dir}, Timeout: copyTimeout, MaxOutput: 64 << 10})
			code, err := exitOf(out, err)
			status, _ = strconv.Atoi(strings.TrimSpace(string(out.Stdout)))
			dump, _ = cl.files.ReadFile(ctx, path.Join(cl.dir, responseFile), 64<<10)
			if err != nil {
				keepCut(ctx, files, in.Dest, mark, spec.Resume, dump)
				return FetchStats{}, err
			}
			// A file fetched before that the server sends again, changed or
			// without validators to tell, is no longer the one fetched: a
			// fetch of it cut off carries on next time.
			if prev != nil && code != 0 && status == http.StatusOK {
				_ = files.Remove(ctx, done)
			}
			// What came isn't the rest of the file cut off, or the server
			// can't carry on with it (curl's 33): the fetch starts again
			// from the beginning.
			if spec.Resume && !carriedOn(ctx, files, partial, code, status, dump, cut) {
				_ = files.Remove(ctx, partial)
				_ = files.Remove(ctx, resumeAt)
				cut = nil
				continue
			}
			if code == curlTooLarge {
				_ = files.Remove(ctx, partial)
				_ = files.Remove(ctx, resumeAt)
				return FetchStats{}, fmt.Errorf("%s is larger than the %d bytes the migration has room for", in.URL, in.MaxBytes)
			}
			if code != 0 {
				keepCut(ctx, files, in.Dest, mark, spec.Resume, dump)
				return FetchStats{}, fmt.Errorf("fetching %s failed (curl %d): %s", in.URL, code, trimStderr(out.Stderr))
			}
			break
		}
		switch {
		case status == http.StatusNotModified && conditions != nil && prev != nil:
			_ = files.Remove(ctx, partial)
			return FetchStats{SizeBytes: prev.SizeBytes, SHA256: prev.SHA256}, nil
		// A range past the end of the file cut off, which carriedOn found
		// to be its whole length, leaves it whole.
		case status == http.StatusOK, status == http.StatusPartialContent, status == http.StatusRequestedRangeNotSatisfiable && spec.Resume:
		default:
			// Without a redirect followed, an answer of another kind is a
			// page about the file rather than the file.
			_ = files.Remove(ctx, partial)
			_ = files.Remove(ctx, resumeAt)
			return FetchStats{}, fmt.Errorf("%s answered HTTP %d rather than with the file", in.URL, status)
		}
		next := &fetchedMark{Mark: mark}
		if status != http.StatusRequestedRangeNotSatisfiable {
			next.ETag, next.LastModified = validators(dump)
		}
		if cut != nil && next.ETag == "" && next.LastModified == "" {
			next.ETag, next.LastModified = cut.ETag, cut.LastModified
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
		// The mark of the file fetched before goes first, so a file
		// replaced without its mark is never taken for the one before.
		if err := files.Remove(ctx, done); err != nil && !missing(err) {
			return FetchStats{}, err
		}
		if err := files.Rename(ctx, partial, in.Dest); err != nil {
			return FetchStats{}, err
		}
		_ = files.Remove(ctx, resumeAt)
		next.SizeBytes, next.SHA256 = info.Size, sum
		data, err := json.Marshal(next)
		if err != nil {
			return FetchStats{}, err
		}
		if err := files.WriteFile(ctx, done, append(data, '\n'), 0o600, system.Owner{User: User}); err != nil {
			return FetchStats{}, err
		}
		return FetchStats{SizeBytes: info.Size, SHA256: sum, Fetched: true}, nil
	},
})

// Suffixes of the files beside a fetched one: what it holds while it is
// fetched, the mark of a file fetched whole, and that of one cut off.
const (
	partialSuffix = ".partial"
	doneSuffix    = ".fetched"
	resumeSuffix  = ".resume"
)

// curl's exit statuses that a fetch answers itself.
const (
	curlRangeError = 33
	curlTooLarge   = 63
)

// Files of a fetch's call directory: what the server answered with, as
// curl dumps it, and the conditions a file fetched before is asked for
// again on.
const (
	responseFile   = "response"
	conditionsFile = "conditions"
)

// fetchMark names what was fetched, so a file fetched whole from another
// URL, or for another SHA-256, is fetched again.
func fetchMark(in FetchInput) string {
	h := sha256.Sum256([]byte(in.URL + "\n" + in.SHA256))
	return hex.EncodeToString(h[:8])
}

// fetchedMark is kept beside a file fetched whole: what it was fetched
// for, its size and SHA-256, and the validators the server sent with it.
type fetchedMark struct {
	Mark         string `json:"mark"`
	SizeBytes    int64  `json:"sizeBytes"`
	SHA256       string `json:"sha256"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"lastModified,omitempty"`
}

// wholeFetch is the mark of the file at dest when it was fetched whole for
// mark and is still that size, or nil.
func wholeFetch(ctx context.Context, files system.Files, dest, mark string) *fetchedMark {
	data, err := files.ReadFile(ctx, dest+doneSuffix, 4096)
	if err != nil {
		return nil
	}
	var m fetchedMark
	if json.Unmarshal(data, &m) != nil || m.Mark != mark || m.SizeBytes < 0 || !sha256Hex(m.SHA256) ||
		(m.ETag != "" && !validatorValue(m.ETag)) || (m.LastModified != "" && !validatorValue(m.LastModified)) {
		return nil
	}
	if info, err := files.Stat(ctx, dest); err != nil || info.Size != m.SizeBytes || info.IsSymlink() {
		return nil
	}
	return &m
}

// cutFetch is the mark of the file cut off at dest's .partial, with the
// validators of the answer it began with, when it was cut off fetching
// mark; other says a mark is there of another fetch, whose file isn't
// this one's.
func cutFetch(ctx context.Context, files system.Files, dest, mark string) (m *fetchedMark, other bool) {
	data, err := files.ReadFile(ctx, dest+resumeSuffix, 4096)
	if err != nil {
		return nil, false
	}
	var cut fetchedMark
	if json.Unmarshal(data, &cut) != nil || cut.Mark != mark ||
		(cut.ETag != "" && !validatorValue(cut.ETag)) || (cut.LastModified != "" && !validatorValue(cut.LastModified)) {
		return nil, true
	}
	return &cut, false
}

// keepCut marks a file cut off with the validators of the answer it began
// with, which dump holds unless the fetch carried on with it, whose mark
// stays as it was; without validators, nothing is kept to ask with.
func keepCut(ctx context.Context, files system.Files, dest, mark string, resumed bool, dump []byte) {
	ctx = context.WithoutCancel(ctx)
	if resumed {
		return
	}
	at := dest + resumeSuffix
	if info, err := files.Stat(ctx, dest+partialSuffix); err != nil || info.IsDir() {
		_ = files.Remove(ctx, at)
		return
	}
	cut := fetchedMark{Mark: mark}
	cut.ETag, cut.LastModified = validators(dump)
	if cut.ifRange() == "" {
		_ = files.Remove(ctx, at)
		return
	}
	data, err := json.Marshal(cut)
	if err == nil {
		_ = files.WriteFile(ctx, at, append(data, '\n'), 0o600, system.Owner{User: User})
	}
}

// ifRange is the validator a fetch carrying on with a file cut off asks
// with: its strong ETag, or its Last-Modified, as If-Range takes no weak
// ETag; "" when it has neither.
func (m *fetchedMark) ifRange() string {
	switch {
	case m == nil:
		return ""
	case m.ETag != "" && !strings.HasPrefix(m.ETag, "W/"):
		return m.ETag
	}
	return m.LastModified
}

// carriedOn reports whether what a fetch carrying on with the file cut off
// got was the rest of that file: the rest of it with validators that match
// those it began with, when the answer has them, or a range past its end
// for a file of just its length; never the whole file, as a server that
// can't carry on or whose file changed sends, nor a refusal of the range
// for a file of another length. An answer that is none of these, such as
// an error, changes nothing in the file and fails the fetch as it is.
func carriedOn(ctx context.Context, files system.Files, partial string, code, status int, dump []byte, cut *fetchedMark) bool {
	etag, modified := validators(dump)
	same := cut == nil || (cut.ETag == "" || etag == "" || cut.ETag == etag) && (cut.LastModified == "" || modified == "" || cut.LastModified == modified)
	switch {
	case code == curlRangeError || status == http.StatusOK:
		return false
	case status == http.StatusPartialContent:
		return same
	case status == http.StatusRequestedRangeNotSatisfiable:
		total, ok := completeLength(dump)
		info, err := files.Stat(ctx, partial)
		return ok && err == nil && info.Size == total && same
	}
	return true
}

// completeLength reads the length of the whole file from the Content-Range
// of the last answer in a dump of the headers curl received, as a refusal
// of a range gives it ("bytes */12345").
func completeLength(dump []byte) (int64, bool) {
	for _, line := range lastAnswer(dump) {
		name, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(name), "content-range") {
			continue
		}
		rest, ok := strings.CutPrefix(strings.TrimSpace(value), "bytes */")
		n, err := strconv.ParseInt(rest, 10, 64)
		if !ok || err != nil || n < 0 {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

// lastAnswer is the header lines of the last answer in a dump of the
// headers curl received, its status line left out.
func lastAnswer(dump []byte) []string {
	blocks := strings.Split(strings.ReplaceAll(string(dump), "\r\n", "\n"), "\n\n")
	last := ""
	for i := len(blocks) - 1; i >= 0; i-- {
		if strings.TrimSpace(blocks[i]) != "" {
			last = blocks[i]
			break
		}
	}
	lines := strings.Split(strings.TrimLeft(last, "\n"), "\n")
	return lines[1:]
}

// conditions are the headers that ask for the file again only if it
// changed, or nil when the server sent no validators to ask with.
func (m *fetchedMark) conditions() []byte {
	if m == nil {
		return nil
	}
	var b strings.Builder
	if m.ETag != "" {
		b.WriteString("If-None-Match: " + m.ETag + "\n")
	}
	if m.LastModified != "" {
		b.WriteString("If-Modified-Since: " + m.LastModified + "\n")
	}
	if b.Len() == 0 {
		return nil
	}
	return []byte(b.String())
}

// validators reads the ETag and Last-Modified of the last answer in a
// dump of the headers curl received.
func validators(dump []byte) (etag, modified string) {
	for _, line := range lastAnswer(dump) {
		name, value, ok := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		if !ok || !validatorValue(value) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "etag":
			etag = value
		case "last-modified":
			modified = value
		}
	}
	return etag, modified
}

// validatorValue reports whether a validator the server sent can be sent
// back as it is: printable ASCII of up to 512 bytes.
func validatorValue(v string) bool {
	if v == "" || len(v) > 512 {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return false
		}
	}
	return true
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
	Header bool
	// Conditional reads from the call's directory the conditions that ask
	// for a file fetched before only if it changed.
	Conditional  bool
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
// error, stopping a file larger than the room there is, and writing the
// headers received to the call's directory and the status to stdout.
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
		"--dump-header", path.Join(s.Dir, responseFile),
		"--write-out", "%{http_code}",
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
	if s.Conditional {
		args = append(args, "--header", "@"+path.Join(s.Dir, conditionsFile))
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

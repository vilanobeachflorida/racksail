package remote

import (
	"context"
	"encoding/pem"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// SimDownload is a file simulated machines fetch over HTTPS, as a
// source's server would serve it.
type SimDownload struct {
	Data []byte
	// Header and Value are what a request has to carry to be answered,
	// when Header isn't empty.
	Header, Value string
	// NoRanges has the server send the whole file to a fetch that carries
	// on, which curl refuses.
	NoRanges bool
	// IgnoresIfRange has the server carry on from where a fetch asks
	// whatever its If-Range says, as some do, rather than send the whole
	// file when it changed.
	IgnoresIfRange bool
	// CutAt cuts the first fetch off once the file fetched is this many
	// bytes long, as a dropped connection does: the first since the
	// server was simulated, or since the file was replaced. Cut at the
	// file's whole length, all of it arrived but not the end of the
	// answer, as when the last chunk of one sent in chunks is lost.
	CutAt int
	// SelfSigned is a certificate no authority signed, which only a fetch
	// that pins the certificate of the SimSource at its address takes.
	SelfSigned bool
	// ETag and LastModified are the validators the server sends, which
	// a request carrying them back is answered "not modified" for.
	ETag, LastModified string

	mu        sync.Mutex
	fetches   int
	unchanged int
	cut       bool
}

// Fetches counts the times the file was sent, whole or from where a fetch
// carried on.
func (d *SimDownload) Fetches() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fetches
}

// Unchanged counts the times a fetch was answered "not modified".
func (d *SimDownload) Unchanged() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.unchanged
}

// Replace has the server send data with the validators given from now on.
func (d *SimDownload) Replace(data []byte, etag, lastModified string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.Data, d.ETag, d.LastModified, d.cut = data, etag, lastModified, false
}

var (
	simDownloadsMu sync.RWMutex
	simDownloads   = map[string]*SimDownload{}
)

// SimulateDownload has every simulated machine fetch d at rawURL, until
// the function it returns is called.
func SimulateDownload(rawURL string, d *SimDownload) func() {
	simDownloadsMu.Lock()
	defer simDownloadsMu.Unlock()
	simDownloads[rawURL] = d
	return func() {
		simDownloadsMu.Lock()
		defer simDownloadsMu.Unlock()
		if simDownloads[rawURL] == d {
			delete(simDownloads, rawURL)
		}
	}
}

func init() {
	sim.RegisterProgram(programCurl, simCurl)
}

// simCurl fetches a simulated download as curl does with the arguments
// curlArgs gives: through the address --resolve names, with the headers
// read from their files, carrying on from the length of what --output
// holds as the server answers a range and If-Range, answering a request
// on the validators the server sent "not modified", dumping the headers
// received and writing the status out, and with the exit statuses a
// fetch answers.
func simCurl(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	args := cmd.Args
	value := func(flag string) string {
		if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	i := slices.Index(args, "--")
	if i < 0 || i+1 >= len(args) || value("--proto") != "=https" || value("--max-redirs") != "0" || !slices.Contains(args, "--fail") ||
		value("--write-out") != "%{http_code}" || value("--dump-header") == "" {
		return fail(2, "curl: unexpected arguments"), nil
	}
	raw := args[i+1]
	u, err := url.Parse(raw)
	if err != nil {
		return fail(3, "curl: (3) URL rejected"), nil
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	resolve := value("--resolve")
	if !strings.HasPrefix(resolve, u.Hostname()+":"+port+":") {
		return fail(6, "curl: (6) Could not resolve host: %s", u.Hostname()), nil
	}
	addr := strings.Trim(strings.TrimPrefix(resolve, u.Hostname()+":"+port+":"), "[]")
	simDownloadsMu.RLock()
	d := simDownloads[raw]
	simDownloadsMu.RUnlock()
	if d == nil {
		return fail(22, "curl: (22) The requested URL returned error: 404"), nil
	}
	files := m.Backend().Files
	if pin := value("--pinnedpubkey"); pin != "" {
		src, ok := simSource(addr)
		if !ok || len(src.Certificate) == 0 || !slices.Contains(args, "--insecure") {
			return fail(7, "curl: (7) Failed to connect to %s port %s", u.Hostname(), port), nil
		}
		block, _ := pem.Decode(src.Certificate)
		want, err := keyPinOf(block.Bytes)
		if err != nil || "sha256//"+want != pin {
			return fail(90, "curl: (90) SSL: public key does not match pinned public key"), nil
		}
	} else if d.SelfSigned {
		return fail(60, "curl: (60) SSL certificate problem: self-signed certificate"), nil
	}
	sent := map[string]string{}
	for j, a := range args[:i] {
		if a != "--header" || j+1 >= i || !strings.HasPrefix(args[j+1], "@") {
			continue
		}
		b, err := files.ReadFile(ctx, strings.TrimPrefix(args[j+1], "@"), 16<<10)
		if err != nil {
			return fail(26, "curl: (26) Failed to open/read local data from file/application"), nil
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if name, v, ok := strings.Cut(line, ":"); ok {
				sent[strings.ToLower(name)] = strings.TrimSpace(v)
			}
		}
	}
	if d.Header != "" && sent[strings.ToLower(d.Header)] != d.Value {
		return fail(22, "curl: (22) The requested URL returned error: 401"), nil
	}
	d.mu.Lock()
	body, etag, modified := d.Data, d.ETag, d.LastModified
	d.mu.Unlock()
	// The headers received go to their dump as they arrive, before the
	// body; the status is written out last, whatever happened.
	dump := value("--dump-header")
	answer := func(status int, text string, more ...string) error {
		var b strings.Builder
		b.WriteString("HTTP/1.1 " + strconv.Itoa(status) + " " + text + "\r\n")
		if etag != "" {
			b.WriteString("ETag: " + etag + "\r\n")
		}
		if modified != "" {
			b.WriteString("Last-Modified: " + modified + "\r\n")
		}
		for _, h := range more {
			b.WriteString(h + "\r\n")
		}
		b.WriteString("\r\n")
		return files.WriteFile(ctx, dump, []byte(b.String()), 0o600, system.Owner{User: cmd.User})
	}
	written := func(o system.Output, status int) system.Output {
		o.Stdout = []byte(strconv.Itoa(status))
		return o
	}
	if inm := sent["if-none-match"]; (inm != "" && inm == etag) || (inm == "" && sent["if-modified-since"] != "" && sent["if-modified-since"] == modified) {
		if err := answer(http.StatusNotModified, "Not Modified"); err != nil {
			return fail(23, "curl: (23) Failure writing output to destination"), nil
		}
		d.mu.Lock()
		d.unchanged++
		d.mu.Unlock()
		return written(system.Output{}, http.StatusNotModified), nil
	}
	// Carrying on, curl asks for the file from the length of what
	// --output holds. The server sends the rest of it only while If-Range,
	// when it is asked, names the file it serves, and the whole file
	// otherwise; a range from past the end of the file it refuses, naming
	// the file's length.
	out := value("--output")
	var have []byte
	if value("--continue-at") == "-" {
		if b, err := files.ReadFile(ctx, out, 1<<40); err == nil {
			have = b
		}
	}
	from := len(have)
	ranged := from > 0 && !d.NoRanges
	if ir := sent["if-range"]; ranged && ir != "" && !d.IgnoresIfRange && ir != etag && ir != modified {
		ranged = false
	}
	if ranged && from >= len(body) {
		// curl takes the refusal as the file being whole, and keeps none
		// of what came with it.
		if err := answer(http.StatusRequestedRangeNotSatisfiable, "Range Not Satisfiable", "Content-Range: bytes */"+strconv.Itoa(len(body))); err != nil {
			return fail(23, "curl: (23) Failure writing output to destination"), nil
		}
		return written(system.Output{}, http.StatusRequestedRangeNotSatisfiable), nil
	}
	if limit, err := strconv.ParseInt(value("--max-filesize"), 10, 64); err == nil && int64(len(body)) > limit {
		return fail(63, "curl: (63) Maximum file size exceeded"), nil
	}
	d.mu.Lock()
	d.fetches++
	first := !d.cut
	d.cut = true
	d.mu.Unlock()
	if from > 0 && !ranged {
		_ = answer(http.StatusOK, "OK", "Content-Length: "+strconv.Itoa(len(body)))
		// curl refuses the whole file where it asked for the rest of one,
		// unless it is just as long as what it holds, which curl then
		// takes as already whole.
		if from == len(body) {
			return written(system.Output{}, http.StatusOK), nil
		}
		return written(fail(33, "curl: (33) HTTP server doesn't seem to support byte ranges. Cannot resume."), http.StatusOK), nil
	}
	status, text, more := http.StatusOK, "OK", "Content-Length: "+strconv.Itoa(len(body))
	if from > 0 {
		status, text = http.StatusPartialContent, "Partial Content"
		more = "Content-Range: bytes " + strconv.Itoa(from) + "-" + strconv.Itoa(len(body)-1) + "/" + strconv.Itoa(len(body))
	}
	if err := answer(status, text, more); err != nil {
		return fail(23, "curl: (23) Failure writing output to destination"), nil
	}
	data := append(slices.Clone(have), body[from:]...)
	cut := first && d.CutAt > 0 && d.CutAt <= len(data)
	if cut {
		data = data[:d.CutAt]
	}
	if err := files.WriteFile(ctx, out, data, 0o600, system.Owner{User: cmd.User}); err != nil {
		return fail(23, "curl: (23) Failure writing output to destination"), nil
	}
	if cut {
		return written(fail(18, "curl: (18) transfer closed with outstanding read data remaining"), status), nil
	}
	return written(system.Output{}, status), nil
}

// simServerCertificate answers openssl s_client without the checks of
// the system's authorities, as a fetch asks for a pinned certificate.
func simServerCertificate(args []string) (system.Output, bool) {
	if len(args) != 5 || args[0] != "s_client" || args[1] != "-connect" || args[3] != "-servername" {
		return system.Output{}, false
	}
	host, _, err := net.SplitHostPort(args[2])
	if err != nil {
		return fail(1, "s_client: -connect: %v", err), true
	}
	src, ok := simSource(host)
	if !ok || len(src.Certificate) == 0 {
		return fail(1, "connect:errno=113"), true
	}
	var b strings.Builder
	b.WriteString("CONNECTED(00000003)\n---\nServer certificate\n")
	b.Write(src.Certificate)
	b.WriteString("---\nVerify return code: 18 (self-signed certificate)\n---\n")
	return system.Output{Stdout: []byte(b.String()), Stderr: []byte("DONE\n")}, true
}

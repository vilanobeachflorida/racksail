package remote

import (
	"bytes"
	"context"
	"encoding/pem"
	"net"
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
	// CutAt cuts the first fetch off after this many bytes, as a dropped
	// connection does.
	CutAt int
	// SelfSigned is a certificate no authority signed, which only a fetch
	// that pins the certificate of the SimSource at its address takes.
	SelfSigned bool

	mu      sync.Mutex
	fetches int
}

// Fetches counts the times the file was fetched.
func (d *SimDownload) Fetches() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fetches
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
// curlArgs gives: through the address --resolve names, with the header
// read from its file, carrying on with what --output holds, and with the
// exit statuses a fetch answers.
func simCurl(ctx context.Context, m *sim.Machine, cmd system.Command) (system.Output, error) {
	args := cmd.Args
	value := func(flag string) string {
		if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	i := slices.Index(args, "--")
	if i < 0 || i+1 >= len(args) || value("--proto") != "=https" || value("--max-redirs") != "0" || !slices.Contains(args, "--fail") {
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
	if d.Header != "" {
		file := strings.TrimPrefix(value("--header"), "@")
		line, err := files.ReadFile(ctx, file, 16<<10)
		if err != nil || strings.TrimSpace(string(line)) != d.Header+": "+d.Value {
			return fail(22, "curl: (22) The requested URL returned error: 401"), nil
		}
	}
	if limit, err := strconv.ParseInt(value("--max-filesize"), 10, 64); err == nil && int64(len(d.Data)) > limit {
		return fail(63, "curl: (63) Maximum file size exceeded"), nil
	}
	out := value("--output")
	var have []byte
	if value("--continue-at") == "-" {
		if b, err := files.ReadFile(ctx, out, 1<<40); err == nil {
			have = b
		}
	}
	d.mu.Lock()
	d.fetches++
	first := d.fetches == 1
	d.mu.Unlock()
	if len(have) > 0 && d.NoRanges {
		return fail(33, "curl: (33) HTTP server doesn't seem to support byte ranges. Cannot resume."), nil
	}
	if len(have) > len(d.Data) || !bytes.HasPrefix(d.Data, have) {
		have = nil
	}
	data := append(slices.Clone(have), d.Data[len(have):]...)
	cut := first && d.CutAt > 0 && d.CutAt < len(data)
	if cut {
		data = data[:d.CutAt]
	}
	if err := files.WriteFile(ctx, out, data, 0o600, system.Owner{User: cmd.User}); err != nil {
		return fail(23, "curl: (23) Failure writing output to destination"), nil
	}
	if cut {
		return fail(18, "curl: (18) transfer closed with outstanding read data remaining"), nil
	}
	return system.Output{}, nil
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

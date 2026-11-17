package system

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"net/http/fcgi"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The client's records are what a FastCGI server reads, and what one
// answers is read back: Go's own FastCGI server stands in for PHP-FPM.
func TestFastCGIRoundTrip(t *testing.T) {
	dir, err := os.MkdirTemp("", "fcgi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	long := strings.Repeat("x", 300)
	go fcgi.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env := fcgi.ProcessEnv(r)
		if r.URL.Path != "/fpm-status" || r.URL.RawQuery != "json&full" || env["SCRIPT_FILENAME"] != "/fpm-status" || env["LONG"] != long {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"pool":"blog"}`))
	}))
	conn, err := net.Dial("unix", filepath.Join(dir, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	params := map[string]string{
		"SCRIPT_NAME": "/fpm-status", "SCRIPT_FILENAME": "/fpm-status", "REQUEST_URI": "/fpm-status?json&full",
		"QUERY_STRING": "json&full", "LONG": long,
	}
	if _, err := conn.Write(EncodeFastCGIRequest(params)); err != nil {
		t.Fatal(err)
	}
	resp, err := ReadFastCGIResponse(conn, 0)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusAccepted || string(resp.Body) != `{"pool":"blog"}` || resp.Headers["Content-Type"] != "application/json" {
		t.Errorf("response = %+v (%s)", resp, resp.Body)
	}
}

func TestFastCGIResponseLimits(t *testing.T) {
	var b bytes.Buffer
	writeRecord(&b, fcgiStdout, []byte("Status: 404 Not Found\r\nContent-Type: text/plain\r\n\r\nFile not found.\n"))
	writeRecord(&b, fcgiStderr, []byte("Primary script unknown"))
	writeRecord(&b, fcgiEndRequest, []byte{0, 0, 0, 0, 0, 0, 0, 0})
	resp, err := ReadFastCGIResponse(bytes.NewReader(b.Bytes()), 0)
	if err != nil || resp.Status != 404 || string(resp.Body) != "File not found.\n" || resp.Stderr != "Primary script unknown" {
		t.Errorf("not found = %+v, %v", resp, err)
	}
	if _, err := ReadFastCGIResponse(bytes.NewReader(b.Bytes()), 10); !errors.Is(err, ErrTooLarge) {
		t.Errorf("an answer past the limit = %v", err)
	}
	if _, err := ReadFastCGIResponse(strings.NewReader("HTTP/1.1 200 OK\r\n"), 0); !errors.Is(err, ErrFastCGIProtocol) {
		t.Errorf("an answer that isn't FastCGI = %v", err)
	}
	var cut bytes.Buffer
	writeRecord(&cut, fcgiStdout, []byte("partial"))
	if _, err := ReadFastCGIResponse(bytes.NewReader(cut.Bytes()), 0); !errors.Is(err, ErrFastCGIProtocol) {
		t.Errorf("an answer without its end = %v", err)
	}
}

func TestFastCGIRequestValidation(t *testing.T) {
	good := FastCGIRequest{Socket: "/run/racksail-sites/acme-blog/status.sock", Owner: "acme", Params: map[string]string{"SCRIPT_NAME": "/fpm-status"}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]FastCGIRequest{
		"outside /run":    {Socket: "/srv/racksail/accounts/acme/x.sock", Owner: "acme"},
		"climbing out":    {Socket: "/run/../etc/x.sock", Owner: "acme"},
		"not a socket":    {Socket: "/run/racksail-sites/acme-blog/status", Owner: "acme"},
		"root's socket":   {Socket: good.Socket, Owner: "root"},
		"a bad parameter": {Socket: good.Socket, Owner: "acme", Params: map[string]string{"script name": "x"}},
		"a newline":       {Socket: good.Socket, Owner: "acme", Params: map[string]string{"QUERY_STRING": "a\nb"}},
		"too large":       {Socket: good.Socket, Owner: "acme", Params: map[string]string{"BIG": strings.Repeat("x", maxFastCGIParams+1)}},
		"too long":        {Socket: good.Socket, Owner: "acme", Timeout: time.Hour},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

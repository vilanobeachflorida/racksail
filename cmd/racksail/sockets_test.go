package main

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// systemd passes the panel two sockets, each under its unit's name: the
// edge's, racksail-panel.socket, and the add-ons', racksail-addons.socket.
// The panel takes each for what its name says, and closes any other, since
// it believes where requests on the edge's one say they come from. The
// test plays systemd, as the edge's does, and passes the edge's admin
// socket too, which the panel mustn't take for its own. systemd promises
// no order, so the edge's comes last, where taking the first socket passed
// would take the wrong one.
func TestThePanelTakesTheSocketsSystemdPassesByName(t *testing.T) {
	if os.Getenv("RACKSAIL_TEST_PANEL_SOCKETS") != "" {
		os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
		sockets, err := panelSockets(slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		// Each socket answers with what the panel took it for.
		for role, ln := range map[string]net.Listener{"edge": sockets.edge, "addons": sockets.addons} {
			if ln != nil {
				go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, role) }))
			}
		}
		select {}
	}
	dir := shortTemp(t)
	units := []string{system.AddonsSocketUnit, system.EdgeSocketUnit, system.PanelSocketUnit}
	paths := map[string]string{}
	var files []*os.File
	for _, unit := range units {
		paths[unit] = filepath.Join(dir, strings.TrimSuffix(unit, ".socket")+".sock")
		files = append(files, heldSocket(t, paths[unit]))
	}
	child := exec.Command(os.Args[0], "-test.run=^TestThePanelTakesTheSocketsSystemdPassesByName$")
	child.Env = append(os.Environ(), "RACKSAIL_TEST_PANEL_SOCKETS=1", "LISTEN_FDS="+strconv.Itoa(len(files)), "LISTEN_FDNAMES="+strings.Join(units, ":"))
	child.ExtraFiles = files
	var output childOutput
	child.Stdout, child.Stderr = &output, &output
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		child.Process.Kill()
		child.Wait()
	}()
	// From here only the panel's process holds the sockets.
	for _, f := range files {
		f.Close()
	}

	var answer string
	var err error
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if answer, _, err = get(paths[system.PanelSocketUnit], ""); err == nil {
			break
		}
		if time.Since(start) > 45*time.Second {
			t.Fatalf("the panel never answered on the edge's socket: %v\n%s", err, output.String())
		}
	}
	if answer != "edge" {
		t.Errorf("the panel took racksail-panel.socket's for %q", answer)
	}
	if answer, _, err := get(paths[system.AddonsSocketUnit], ""); err != nil || answer != "addons" {
		t.Errorf("the panel took racksail-addons.socket's for %q: %v", answer, err)
	}
	if conn, err := net.Dial("unix", paths[system.EdgeSocketUnit]); err == nil {
		conn.Close()
		t.Error("the panel kept a socket it doesn't take")
	}
}

// On a server systemd holds the add-ons' socket in /run/racksail, which the
// panel can't create files in, and passes it to the panel: the gateway
// answers add-ons there, and leaves the socket to systemd when it stops,
// so what add-ons ask next waits for the next panel. Under racksail dev,
// which gets no socket, the gateway creates its own in the run directory.
func TestTheAddonGatewayAnswersOnTheSocketSystemdPasses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := shortTemp(t)
	t.Setenv("XDG_DATA_HOME", dir)
	cfg, err := config.Dev(dir, config.DevAddresses{Panel: "127.0.0.1:0", EdgeHTTP: "127.0.0.1:0", EdgeHTTPS: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDevServer(ctx, cfg, dir, false, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close(context.Background())
	// A token of the form add-ons have, of no add-on that runs.
	token := "rsaddon_" + strings.Repeat("x", 43)

	// The dev server's own.
	own := filepath.Join(cfg.Paths.Run, "addons.sock")
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if _, _, err := get(own, token); err == nil {
			break
		}
		if time.Since(start) > 15*time.Second {
			t.Fatalf("the dev server's gateway never answered: %v", err)
		}
	}
	assertRefused(t, own, token)

	// systemd's, as the panel takes it: in a directory only root may
	// change, as /run/racksail is.
	run := filepath.Join(dir, "racksail")
	if err := os.Mkdir(run, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(run, "addons.sock")
	held := heldSocket(t, path)
	defer held.Close()
	if err := os.Chmod(run, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(run, 0o755)
	passed, err := net.FileListener(held)
	if err != nil {
		t.Fatal(err)
	}
	gateway, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		d.core.serveAddonGateway(gateway, passed)
	}()
	assertRefused(t, path, token)
	if _, status, err := get(path, ""); err != nil || status != http.StatusUnauthorized {
		t.Errorf("without a token = %d, %v", status, err)
	}

	stop()
	<-stopped
	if fi, err := os.Stat(path); err != nil || fi.Mode()&fs.ModeSocket == 0 {
		t.Fatalf("the gateway didn't leave systemd's socket: %v, %v", fi, err)
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("systemd's socket stopped listening with the panel: %v", err)
	}
	conn.Close()
}

// heldSocket listens on path as systemd does for a socket unit, and returns
// the socket as the file systemd passes on. Closing the file closes the
// socket without removing it, as systemd leaves its sockets in place.
func heldSocket(t *testing.T, path string) *os.File {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	defer ln.Close()
	f, err := ln.(*net.UnixListener).File()
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// get asks the server on a Unix socket for an add-on's view of the sites,
// as an add-on with the given token does, and returns the answer and its
// status.
func get(sock, token string) (string, int, error) {
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
	req, err := http.NewRequest(http.MethodGet, "http://panel/api/v1/web/sites", nil)
	if err != nil {
		return "", 0, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return string(body), resp.StatusCode, err
}

// assertRefused checks that the add-on gateway answers on sock: a token of
// no running add-on gets its refusal.
func assertRefused(t *testing.T, sock, token string) {
	t.Helper()
	body, status, err := get(sock, token)
	if err != nil {
		t.Fatalf("the gateway didn't answer on %s: %v", sock, err)
	}
	var problem struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(body), &problem); err != nil {
		t.Fatalf("the answer on %s isn't a problem: %v: %s", sock, err, body)
	}
	if status != http.StatusUnauthorized || problem.Code != "addons.bad_token" {
		t.Errorf("an unknown add-on's token on %s = %d %s, want the gateway's refusal", sock, status, body)
	}
}

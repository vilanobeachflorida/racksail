package waiting

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// Two empty disks of the simulated server.
const (
	diskA = "/dev/disk/by-id/ata-SIM_HDD_4TB_H0001"
	diskB = "/dev/disk/by-id/ata-SIM_HDD_4TB_H0002"
)

// waitingServer is a server that started without the two disks of the pool
// with its data, which it returns. No time passes there, so one that is told
// to restart is still about to when the test looks.
func waitingServer(t *testing.T) (*sim.Machine, *agent.Local, []system.Disk) {
	t.Helper()
	now := time.Now()
	m := sim.New(sim.Options{Hostname: "nas", Stick: true, Clock: func() time.Time { return now }})
	c := agent.NewLocal(m.Backend(), slog.New(slog.DiscardHandler))
	call(t, agent.EnsureFilesystem, c, agent.FilesystemInput{Devices: []string{diskA, diskB}, Type: "btrfs", Label: "rs0123456789",
		Profiles: system.BtrfsProfiles{Data: "raid1", Metadata: "raid1"}})
	call(t, agent.EnsurePoolMount, c, agent.PoolMountInput{Name: "tank", Description: "Racksail pool tank", Source: diskA, FSType: "btrfs", Options: []string{"noatime"}})
	call(t, agent.MoveServerData, c, agent.MoveServerDataInput{ServerDataInput: agent.ServerDataInput{Pool: "tank"}})
	disks, err := m.Backend().Disks.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var pulled []system.Disk
	for _, d := range disks {
		if d.ByID == diskA || d.ByID == diskB {
			pulled = append(pulled, d)
			if err := m.RemoveDisk(d.Name); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(pulled) != 2 {
		t.Fatalf("pulled %d disks", len(pulled))
	}
	m.Reboot()
	if st := state(t, m); st.Phase != usb.PhaseWaiting {
		t.Fatalf("the server is %+v", st)
	}
	return m, c, pulled
}

func call[In agent.Input, Out any](t *testing.T, op *agent.Op[In, Out], c agent.Client, in In) Out {
	t.Helper()
	out, err := op.Call(t.Context(), c, in, agent.CallOptions{})
	if err != nil {
		t.Fatalf("%s: %v", op.Name(), err)
	}
	return out
}

func state(t *testing.T, m *sim.Machine) usb.State {
	t.Helper()
	st, ok, err := usb.ReadState(t.Context(), m.Backend().Files)
	if err != nil || !ok {
		t.Fatalf("reading what the start found: %v, %v", ok, err)
	}
	return st
}

func newPage(t *testing.T, m *sim.Machine, c agent.Client, change func(*Options)) *Page {
	t.Helper()
	o := Options{
		Client: c, State: state(t, m), Hostname: "nas", CodeFile: filepath.Join(t.TempDir(), "code"), Log: slog.New(slog.DiscardHandler),
		Every: 5 * time.Millisecond, Settle: 20 * time.Millisecond,
	}
	if change != nil {
		change(&o)
	}
	p, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	p.wrong = time.Millisecond
	return p
}

// code is what the server's own screen shows.
func (p *Page) screen(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(p.o.CodeFile)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

// ask sends the page a request, a form when it has one.
func (p *Page) ask(target string, form url.Values) (*http.Response, string) {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	if form != nil {
		r = httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, r)
	res := w.Result()
	body, _ := io.ReadAll(res.Body)
	// What every page has around it only hides what went wrong.
	if _, view, ok := strings.Cut(string(body), `<div id="view"`); ok {
		return res, view
	}
	return res, string(body)
}

// until waits for something to be so.
func until(t *testing.T, what string, so func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !so(); {
		if time.Now().After(end) {
			t.Fatalf("%s didn't happen", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// restarts reports whether the server is about to.
func restarts(t *testing.T, m *sim.Machine) bool {
	t.Helper()
	return agent.UnderWay(t.Context(), m.Backend(), "racksail-stop.timer")
}

// The page says which disks are missing and, once all of them are back, has
// the server restart.
func TestDisksComeBack(t *testing.T) {
	m, c, pulled := waitingServer(t)
	p := newPage(t, m, c, nil)
	res, body := p.ask("/", nil)
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("the page answers %d with %v", res.StatusCode, res.Header)
	}
	for _, want := range []string{"nas is waiting for its pool", "SIM HDD 4TB, serial number ending in 0001", "serial number ending in 0002"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
	// Anyone can read it.
	if strings.Contains(body, p.screen(t)) || strings.Contains(body, "H0001") {
		t.Error("the page gives away the code or a whole serial number")
	}

	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { p.Watch(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	shows := func(what string, n int) func() bool {
		return func() bool { _, body := p.ask("/", nil); return strings.Count(body, `<span class="`+what+`">`) == n }
	}
	until(t, "both disks missing", shows("gone", 2))
	if err := m.AddDisk(pulled[0]); err != nil {
		t.Fatal(err)
	}
	until(t, "one disk coming back", shows("there", 1))
	time.Sleep(50 * time.Millisecond)
	if restarts(t, m) {
		t.Fatal("the server restarts without its second disk")
	}
	if err := m.AddDisk(pulled[1]); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the server doesn't restart")
	}
	if !restarts(t, m) {
		t.Error("the server stays on")
	}
	if _, body := p.ask("/", nil); !strings.Contains(body, "The server restarts") {
		t.Errorf("the page says:\n%s", body)
	}
	m.Reboot()
	if st := state(t, m); st.Phase != usb.PhaseReady {
		t.Errorf("with its disks back the server is %+v", st)
	}
}

// Without its stick the server couldn't start again. It stays on until that
// is back, however it is asked to restart, and the page says why.
func TestStickPulledOut(t *testing.T) {
	m, c, pulled := waitingServer(t)
	var log bytes.Buffer
	p := newPage(t, m, c, func(o *Options) { o.Log = slog.New(slog.NewTextHandler(&log, nil)) })
	m.PullStick(true)
	right := url.Values{"code": {p.screen(t)}}
	for _, what := range []string{"/restart", "/start-over"} {
		if res, body := p.ask(what, right); res.StatusCode != http.StatusConflict || !strings.Contains(body, "Plug the server&#39;s USB stick in first") {
			t.Errorf("%s answers %d:\n%s", what, res.StatusCode, body)
		}
	}
	log.Reset()

	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { p.Watch(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	shows := func(words string, n int) func() bool {
		return func() bool { _, body := p.ask("/", nil); return strings.Count(body, words) == n }
	}
	until(t, "both disks missing", shows(`<span class="gone">`, 2))
	for _, d := range pulled {
		if err := m.AddDisk(d); err != nil {
			t.Fatal(err)
		}
	}
	until(t, "both disks coming back", shows(`<span class="there">`, 2))
	time.Sleep(100 * time.Millisecond)
	if _, body := p.ask("/", nil); restarts(t, m) || !strings.Contains(body, "USB stick isn&#39;t plugged in") || strings.Contains(body, "restart by itself") {
		t.Errorf("about to restart: %v, and the page says:\n%s", restarts(t, m), body)
	}

	m.PullStick(false)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the server doesn't restart with its stick back")
	}
	if !restarts(t, m) {
		t.Error("the server stays on")
	}
	if n := strings.Count(log.String(), "plugged in"); n != 1 {
		t.Errorf("the log says %d times why the server stayed on:\n%s", n, log.String())
	}
	m.Reboot()
	if st := state(t, m); st.Phase != usb.PhaseReady {
		t.Errorf("with its disks and its stick back the server is %+v", st)
	}
}

// What can't restart now forgets nothing either.
func TestStartOverWhilePackagesChange(t *testing.T) {
	m, c, _ := waitingServer(t)
	p := newPage(t, m, c, nil)
	m.SetPackagesChanging(true)
	if res, body := p.ask("/start-over", url.Values{"code": {p.screen(t)}}); res.StatusCode != http.StatusConflict || !strings.Contains(body, "Try again in a few minutes") {
		t.Errorf("starting over answers %d:\n%s", res.StatusCode, body)
	}
	m.SetPackagesChanging(false)
	m.Reboot()
	if st := state(t, m); st.Phase != usb.PhaseWaiting || st.Pool == nil {
		t.Errorf("the server is %+v", st)
	}
}

// A server whose disks are all there, and whose pool is still not usable,
// would restart forever.
func TestDisksThereAllAlong(t *testing.T) {
	m, c, pulled := waitingServer(t)
	for _, d := range pulled {
		if err := m.AddDisk(d); err != nil {
			t.Fatal(err)
		}
	}
	p := newPage(t, m, c, func(o *Options) { o.State.Problem = "wrong fs type, bad option, bad superblock" })
	ctx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	p.Watch(ctx)
	if restarts(t, m) {
		t.Error("the server restarts")
	}
	_, body := p.ask("/", nil)
	for _, want := range []string{"which can&#39;t be used", "bad superblock", "All of these disks are connected"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q:\n%s", want, body)
		}
	}
}

// Whatever changes something takes the code from the server's screen.
func TestActions(t *testing.T) {
	m, c, _ := waitingServer(t)
	p := newPage(t, m, c, nil)
	for _, what := range []string{"/restart", "/start-over"} {
		if res, body := p.ask(what, nil); res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, `name="code"`) {
			t.Errorf("%s answers %d:\n%s", what, res.StatusCode, body)
		}
		for _, code := range []string{"", "ABCDE-FGHJK", p.screen(t)[:5]} {
			if res, body := p.ask(what, url.Values{"code": {code}}); res.StatusCode != http.StatusForbidden || !strings.Contains(body, `role="alert"`) {
				t.Errorf("%s with the code %q answers %d", what, code, res.StatusCode)
			}
		}
	}
	if restarts(t, m) {
		t.Fatal("a wrong code restarts the server")
	}

	right := url.Values{"code": {" " + strings.ToLower(strings.ReplaceAll(p.screen(t), "-", "")) + " "}}
	if res, _ := p.ask("/start-over", right); res.StatusCode != http.StatusSeeOther {
		t.Errorf("starting over answers %d", res.StatusCode)
	}
	if _, body := p.ask("/", nil); !strings.Contains(body, "It starts as a new one") {
		t.Errorf("the page says:\n%s", body)
	}
	if !restarts(t, m) {
		t.Error("the server stays on")
	}
	m.Reboot()
	if st := state(t, m); st.Phase != usb.PhaseNew {
		t.Errorf("started over, the server is %+v", st)
	}

	m, c, _ = waitingServer(t)
	p = newPage(t, m, c, nil)
	if res, _ := p.ask("/restart", url.Values{"code": {p.screen(t)}}); res.StatusCode != http.StatusSeeOther {
		t.Errorf("restarting answers %d", res.StatusCode)
	}
	m.Reboot()
	if st := state(t, m); st.Phase != usb.PhaseWaiting || st.Pool == nil {
		t.Errorf("restarted, the server is %+v", st)
	}
}

// Programs get a problem they can tell from any other.
func TestAPI(t *testing.T) {
	m, c, _ := waitingServer(t)
	p := newPage(t, m, c, nil)
	res, body := p.ask("/api/v1/health", nil)
	var problem struct {
		Status int
		Code   string
		Params map[string]string
	}
	if err := json.Unmarshal([]byte(body), &problem); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if res.StatusCode != http.StatusServiceUnavailable || problem.Code != "stick.waiting" || problem.Params["pool"] != "tank" || res.Header.Get("Content-Type") != "application/problem+json" {
		t.Errorf("the API answers %d: %s", res.StatusCode, body)
	}
}

// The page is for whoever the panel is for.
func TestAllowFrom(t *testing.T) {
	m, c, _ := waitingServer(t)
	for network, want := range map[string]int{"192.0.2.0/24": http.StatusServiceUnavailable, "198.51.100.0/24": http.StatusForbidden} {
		p := newPage(t, m, c, func(o *Options) { o.AllowFrom = []netip.Prefix{netip.MustParsePrefix(network)} })
		// httptest's requests come from 192.0.2.1.
		if res, _ := p.ask("/", nil); res.StatusCode != want {
			t.Errorf("with %s allowed, the page answers %d", network, res.StatusCode)
		}
	}
}

// A server that can't read its settings doesn't know its pool either.
func TestUnreadableSettings(t *testing.T) {
	m, c, _ := waitingServer(t)
	p := newPage(t, m, c, func(o *Options) {
		o.State = usb.State{Phase: usb.PhaseWaiting, Problem: "reading the stick's settings: unexpected end of JSON input"}
	})
	_, body := p.ask("/", nil)
	if !strings.Contains(body, "whose settings can&#39;t be read") || !strings.Contains(body, "unexpected end of JSON input") {
		t.Errorf("the page says:\n%s", body)
	}
	if _, body := p.ask("/start-over", nil); !strings.Contains(body, "The server starts as a new one. It keeps its name") {
		t.Errorf("the page to start over says:\n%s", body)
	}
}

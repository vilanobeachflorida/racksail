package browser

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// env is a session on the simulated image that records restarts and can
// fail its first install.
type env struct {
	*installer.Session
	mu       sync.Mutex
	powered  []string
	fails    int
	exported int
}

func (e *env) Power(_ context.Context, action string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.powered = append(e.powered, action)
	return nil
}

func (e *env) Install(ctx context.Context, a *installer.Answers, progress func(i, total int, title string)) error {
	e.mu.Lock()
	fail := e.fails > 0
	e.fails--
	e.mu.Unlock()
	if fail {
		progress(0, 8, "Partition the disks")
		return &installer.StepError{Title: "Partition the disks", Err: errors.New("the partitions doesn't fit")}
	}
	return e.Session.Install(ctx, a, progress)
}

func (e *env) ExportLog(context.Context) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.exported++
	return "/dev/sdc1", nil
}

func newEnv(t *testing.T) *env {
	t.Helper()
	m, err := installer.SimulatedImage()
	if err != nil {
		t.Fatal(err)
	}
	s, err := installer.NewSession(context.Background(), m.Backend(), installer.ImageSource)
	if err != nil {
		t.Fatal(err)
	}
	return &env{Session: s}
}

func newServer(t *testing.T, e Env) *Server {
	t.Helper()
	s, err := New(e, "1.2.3", []string{"racksail-installer"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// client talks to the browser mode's handler as one browser would.
type client struct {
	t      *testing.T
	h      http.Handler
	addr   string
	cookie *http.Cookie
}

func (c *client) do(method, path, contentType, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	r := httptest.NewRequest(method, "https://192.0.2.10"+path, strings.NewReader(body))
	r.RemoteAddr = c.addr + ":51000"
	r.Header.Set("Origin", "https://192.0.2.10")
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	return w
}

func (c *client) signIn(code string) *httptest.ResponseRecorder {
	c.t.Helper()
	w := c.do("POST", "/sign-in", "application/x-www-form-urlencoded", url.Values{"code": {code}}.Encode())
	for _, ck := range w.Result().Cookies() {
		if ck.Name == sessionCookie {
			c.cookie = ck
		}
	}
	return w
}

func (c *client) json(method, path string, in, out any) int {
	c.t.Helper()
	body := ""
	if in != nil {
		data, _ := json.Marshal(in)
		body = string(data)
	}
	w := c.do(method, path, "application/json", body)
	if out != nil {
		_ = json.Unmarshal(w.Body.Bytes(), out)
	}
	return w.Code
}

func TestTheCodeSignsInOneBrowserOnce(t *testing.T) {
	s := newServer(t, newEnv(t))
	h := s.Handler()
	alice := &client{t: t, h: h, addr: "192.0.2.50"}
	if w := alice.do("GET", "/", "", ""); !strings.Contains(w.Body.String(), "Type the code the server's console shows") {
		t.Fatalf("page = %s", w.Body)
	}
	if code := alice.json("GET", "/api/machine", nil, nil); code != http.StatusUnauthorized {
		t.Errorf("machine without signing in = %d", code)
	}
	if w := alice.signIn("WRONG-CODE"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/?wrong=1" || alice.cookie != nil {
		t.Errorf("wrong code = %d %s", w.Code, w.Header().Get("Location"))
	}
	// Typed in lowercase, with the dash.
	if w := alice.signIn(strings.ToLower(s.Code())); w.Code != http.StatusSeeOther || alice.cookie == nil {
		t.Fatalf("right code = %d", w.Code)
	}
	if !alice.cookie.Secure || !alice.cookie.HttpOnly || alice.cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie = %+v", alice.cookie)
	}
	if w := alice.do("GET", "/", "", ""); !strings.Contains(w.Body.String(), "id=\"step-network\"") {
		t.Errorf("signed-in page = %s", w.Body)
	}
	bob := &client{t: t, h: h, addr: "192.0.2.51"}
	if w := bob.signIn(s.Code()); w.Code != http.StatusConflict || bob.cookie != nil {
		t.Errorf("the code worked twice: %d", w.Code)
	}
	// State changes need the page's own JSON requests.
	if w := alice.do("POST", "/api/power", "text/plain", `{"action":"reboot"}`); w.Code != http.StatusForbidden {
		t.Errorf("a form post = %d", w.Code)
	}
	r := httptest.NewRequest("POST", "https://192.0.2.10/api/power", strings.NewReader(`{"action":"reboot"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://evil.example")
	r.AddCookie(alice.cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("another site's request = %d", w.Code)
	}
}

// A code reads the same typed in any case, with or without its dash and
// spaces, and is otherwise read as typed: what isn't of the code's
// alphabet is never turned into what is, or into anything else.
func TestNormalizeCode(t *testing.T) {
	for typed, want := range map[string]string{
		"abcd-efgh":    "ABCDEFGH",
		" AbCd EfGh ":  "ABCDEFGH",
		"2345-6789":    "23456789",
		"01oi-0101":    "01OI0101",
		"wxyz-2-3-4-5": "WXYZ2345",
	} {
		if got := normalizeCode(typed); got != want {
			t.Errorf("normalizeCode(%q) = %q, want %q", typed, got, want)
		}
	}
	for range 50 {
		code, err := newCode()
		if err != nil {
			t.Fatal(err)
		}
		if len(code) != 8 || strings.Trim(code, codeAlphabet) != "" || strings.ContainsAny(code, "01IO") {
			t.Fatalf("code %q isn't eight characters of %s", code, codeAlphabet)
		}
		if got := normalizeCode(strings.ToLower(code[:4]) + "-" + code[4:]); got != code {
			t.Errorf("%q typed as people do reads %q", code, got)
		}
	}
}

func TestWrongCodesAreLimited(t *testing.T) {
	s := newServer(t, newEnv(t))
	h := s.Handler()
	mallory := &client{t: t, h: h, addr: "198.51.100.7"}
	for range maxWrongPerAddress {
		mallory.signIn("AAAA-AAAA")
	}
	if w := mallory.signIn(s.Code()); w.Code != http.StatusTooManyRequests || mallory.cookie != nil {
		t.Errorf("after %d wrong codes, the right one = %d", maxWrongPerAddress, w.Code)
	}
	for i := range maxWrongInAll {
		c := &client{t: t, h: h, addr: fmt.Sprintf("203.0.113.%d", i+1)}
		c.signIn("AAAA-AAAA")
	}
	other := &client{t: t, h: h, addr: "192.0.2.99"}
	if w := other.signIn(s.Code()); w.Code != http.StatusTooManyRequests {
		t.Errorf("after %d wrong codes in all = %d", maxWrongInAll, w.Code)
	}
	if w := other.do("GET", "/", "", ""); !strings.Contains(w.Body.String(), "Too many wrong codes") {
		t.Errorf("page = %s", w.Body)
	}
}

func installRequest(disk string) request {
	return request{
		Hostname: "web2",
		Network:  installer.Network{Mode: "dhcp"},
		Disks:    installer.Disks{Layout: "single", Devices: []string{disk}},
		Account:  account{Username: "admin", Password: "correct horse battery staple"},
	}
}

func waitForState(t *testing.T, c *client, want string) installRun {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var run installRun
		c.json("GET", "/api/status", nil, &run)
		if run.State == want {
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("state = %+v, want %s", run, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestInstallsFromTheBrowser(t *testing.T) {
	e := newEnv(t)
	e.fails = 1
	s := newServer(t, e)
	c := &client{t: t, h: s.Handler(), addr: "192.0.2.50"}
	c.signIn(s.Code())

	var m machineView
	if code := c.json("GET", "/api/machine", nil, &m); code != http.StatusOK || len(m.Disks) == 0 {
		t.Fatalf("machine = %d %+v", code, m)
	}
	disk := m.Disks[0].Path
	var strength map[string]any
	c.json("POST", "/api/strength", map[string]string{"password": "admin1234567", "username": "admin"}, &strength)
	if strength["score"] != float64(0) || strength["problem"] == "" {
		t.Errorf("strength = %v", strength)
	}
	bad := installRequest(disk)
	bad.Account.Password = "short"
	var problem map[string]string
	if code := c.json("POST", "/api/review", bad, &problem); code != http.StatusUnprocessableEntity || !strings.Contains(problem["error"], "stronger password") {
		t.Errorf("weak password review = %d %v", code, problem)
	}
	var review map[string][]string
	if code := c.json("POST", "/api/review", installRequest(disk), &review); code != http.StatusOK || len(review["erases"]) != 0 {
		t.Errorf("review = %d %v", code, review)
	}
	if code := c.json("POST", "/api/install", installRequest(disk), nil); code != http.StatusAccepted {
		t.Fatalf("install = %d", code)
	}
	run := waitForState(t, c, "failed")
	if !strings.Contains(run.Explain, "The partitions don't fit") {
		t.Errorf("failure = %+v", run)
	}
	var exported map[string]string
	c.json("POST", "/api/export-log", nil, &exported)
	c.json("POST", "/api/export-log", nil, &exported)
	if e.exported != 1 || exported["exported"] != "The log is on /dev/sdc1 as "+installer.LogFile+"." {
		t.Errorf("exported %d times: %v", e.exported, exported)
	}
	if code := c.json("POST", "/api/power", map[string]string{"action": "reboot"}, nil); code != http.StatusOK {
		t.Errorf("power after a failure = %d", code)
	}
	if code := c.json("POST", "/api/retry", nil, nil); code != http.StatusAccepted {
		t.Fatalf("retry = %d", code)
	}
	run = waitForState(t, c, "installed")
	if run.Step != run.Total || len(run.Done) != run.Total {
		t.Errorf("installed run = %+v", run)
	}
	if code := c.json("POST", "/api/install", installRequest(disk), nil); code != http.StatusConflict {
		t.Errorf("a second install = %d", code)
	}
	if code := c.json("POST", "/api/power", map[string]string{"action": "poweroff"}, nil); code != http.StatusOK {
		t.Errorf("power = %d", code)
	}
	if strings.Join(e.powered, ",") != "reboot,poweroff" {
		t.Errorf("powered = %v", e.powered)
	}
	if !installer.Installed(context.Background(), e.Backend.Files) {
		t.Error("the image doesn't know it installed")
	}
	hostname, err := e.Backend.Files.ReadFile(context.Background(), system.InstallTarget+"/etc/hostname", 0)
	if err != nil || strings.TrimSpace(string(hostname)) != "web2" {
		t.Errorf("hostname = %q, %v", hostname, err)
	}
}

func TestLaunchServesTLSWithTheShownFingerprint(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, urls, err := Launch(ctx, e, "1.2.3", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if len(urls) != 1 || !strings.HasPrefix(urls[0], "https://127.0.0.1:") {
		t.Fatalf("urls = %v", urls)
	}
	var seen string
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // the test checks the fingerprint, as a person would
		VerifyConnection: func(cs tls.ConnectionState) error {
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			seen = strings.ToUpper(hex.EncodeToString(sum[:]))
			return nil
		},
	}}}
	res, err := client.Get(urls[0])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(body), "Sign in") || strings.ReplaceAll(s.Fingerprint, ":", "") != seen {
		t.Errorf("fingerprint %s, saw %s; body %.200s", s.Fingerprint, seen, body)
	}
	s.Stop()
	select {
	case _, open := <-s.Updates():
		for open {
			_, open = <-s.Updates()
		}
	case <-time.After(5 * time.Second):
		t.Error("the updates didn't close when the browser mode stopped")
	}
	// An install the browser started outlives the mode; what it says then
	// goes nowhere.
	s.say("Racksail is installed.")
}

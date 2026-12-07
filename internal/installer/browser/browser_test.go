package browser

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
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

// client talks to the browser mode's handler as one browser would, in
// the language it asks for, if any.
type client struct {
	t        *testing.T
	h        http.Handler
	addr     string
	cookie   *http.Cookie
	language string
}

func (c *client) do(method, path, contentType, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	r := httptest.NewRequest(method, "https://192.0.2.10"+path, strings.NewReader(body))
	r.RemoteAddr = c.addr + ":51000"
	r.Header.Set("Origin", "https://192.0.2.10")
	if c.language != "" {
		r.Header.Set("Accept-Language", c.language)
	}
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

// page is the text of the page a response holds, as a browser shows it.
func page(w *httptest.ResponseRecorder) string {
	return html.UnescapeString(w.Body.String())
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
	if w := alice.do("GET", "/", "", ""); !strings.Contains(page(w), "Type the code the server's console shows") {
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
	if w := other.do("GET", "/", "", ""); !strings.Contains(page(w), "Too many wrong codes") {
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
	s, urls, err := Launch(ctx, e, "1.2.3", "127.0.0.1:0", installer.English())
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

// translated is the installer's English with some of it in German, and
// its header in Arabic, as a translation partway done would be.
func translated(t *testing.T) *i18n.Catalog {
	t.Helper()
	english, err := os.ReadFile("../messages/en.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := i18n.LoadCatalog(fstest.MapFS{
		"messages/en.json": {Data: english},
		"messages/de.json": {Data: []byte(`{
			"installer.header": "Racksail-Installationsprogramm",
			"installer.page.sign_in.title": "Anmelden",
			"installer.page.sign_in.lead": "Gib den Code ein, den die Konsole des Servers zeigt. Er gilt einmal, in einem Browser.",
			"installer.page.error.sign_in": "Melde dich mit dem Code an, den die Konsole des Servers zeigt.",
			"installer.page.error.weak": "Wähle ein stärkeres Passwort: {problem}",
			"installer.page.erases": "Die Installation löscht: {erases}. Das lässt sich nicht rückgängig machen.",
			"installer.strength.too_short": "nimm mindestens {count} Zeichen",
			"installer.step.partition": "Die Festplatten partitionieren",
			"installer.explain.too_small": "Die Partitionen passen nicht auf eine gewählte Festplatte. Wähle eine größere.",
			"installer.progress.exported": "Das Protokoll liegt auf {device} als {file}.",
			"installer.browser.said.wrong_code": "Von {address} wurde ein falscher Code versucht.",
			"installer.browser.said.failed": "Die Installation ist gescheitert: {reason}"
		}`)},
		"messages/ar.json": {Data: []byte(`{"installer.header": "مثبت Racksail"}`)},
	}, "messages")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// said waits for the console to be told a line that starts with prefix.
func said(t *testing.T, s *Server, prefix string) string {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case line := <-s.Updates():
			if strings.HasPrefix(line, prefix) {
				return line
			}
		case <-deadline:
			t.Fatalf("the console wasn't told %q", prefix)
		}
	}
}

// scriptWords are the words a page gave its script.
func scriptWords(t *testing.T, body string) map[string]string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^const words = (.*);$`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the page gives its script no words: %.300s", body)
	}
	var words map[string]string
	if err := json.Unmarshal([]byte(m[1]), &words); err != nil {
		t.Fatalf("the script's words %s: %v", m[1], err)
	}
	return words
}

func TestEachBrowserAndTheConsoleHaveTheirOwnLanguage(t *testing.T) {
	e := newEnv(t)
	e.fails = 1
	s := newServer(t, e)
	s.catalog = translated(t)
	s.console = i18n.Words{Catalog: s.catalog, Locale: "de"}
	h := s.Handler()

	german := &client{t: t, h: h, addr: "192.0.2.50", language: "de-AT,de;q=0.9,en;q=0.5"}
	english := &client{t: t, h: h, addr: "192.0.2.51", language: "en-GB"}
	arabic := &client{t: t, h: h, addr: "192.0.2.52", language: "ar"}
	if text := page(german.do("GET", "/", "", "")); !strings.Contains(text, `<html lang="de" dir="ltr">`) ||
		!strings.Contains(text, "<h1>Anmelden</h1>") || !strings.Contains(text, "Gib den Code ein, den die Konsole des Servers zeigt.") {
		t.Errorf("German page = %.600s", text)
	}
	// What isn't translated yet stays English rather than showing a key.
	if text := page(german.do("GET", "/", "", "")); !strings.Contains(text, `<label for="code">Code</label>`) {
		t.Errorf("German page's untranslated label = %.900s", text)
	}
	if text := page(english.do("GET", "/", "", "")); !strings.Contains(text, `<html lang="en" dir="ltr">`) ||
		!strings.Contains(text, "Type the code the server's console shows") {
		t.Errorf("English page = %.600s", text)
	}
	if text := page(arabic.do("GET", "/", "", "")); !strings.Contains(text, `<html lang="ar" dir="rtl">`) || !strings.Contains(text, "<title>مثبت Racksail</title>") {
		t.Errorf("Arabic page = %.600s", text)
	}
	var refused map[string]string
	if code := german.json("GET", "/api/machine", nil, &refused); code != http.StatusUnauthorized ||
		refused["error"] != "Melde dich mit dem Code an, den die Konsole des Servers zeigt." {
		t.Errorf("German refusal = %d %v", code, refused)
	}
	// The console's language is its own, whichever browser tried.
	english.signIn("AAAA-AAAA")
	if line := said(t, s, "Von "); line != "Von 192.0.2.51 wurde ein falscher Code versucht." {
		t.Errorf("console = %q", line)
	}

	if w := german.signIn(s.Code()); german.cookie == nil {
		t.Fatalf("sign-in = %d", w.Code)
	}
	words := scriptWords(t, german.do("GET", "/", "", "").Body.String())
	if words["installer.page.erases"] != "Die Installation löscht: {erases}. Das lässt sich nicht rückgängig machen." ||
		words["installer.page.install"] != "Install" || len(words) != len(scriptMessages) {
		t.Errorf("the German script's words = %v", words)
	}
	var m machineView
	german.json("GET", "/api/machine", nil, &m)
	disk := m.Disks[0].Path
	weak := installRequest(disk)
	weak.Account.Password = "short"
	var problem map[string]string
	if code := german.json("POST", "/api/review", weak, &problem); code != http.StatusUnprocessableEntity ||
		!strings.HasPrefix(problem["error"], "Wähle ein stärkeres Passwort: nimm mindestens ") || !strings.HasSuffix(problem["error"], " Zeichen") {
		t.Errorf("German weak password = %d %v", code, problem)
	}

	if code := german.json("POST", "/api/install", installRequest(disk), nil); code != http.StatusAccepted {
		t.Fatalf("install = %d", code)
	}
	run := waitForState(t, german, "failed")
	if run.Title != "Die Festplatten partitionieren" || !strings.HasPrefix(run.Explain, "Die Partitionen passen nicht") {
		t.Errorf("German failure = %+v", run)
	}
	// The same browser asking in English sees the same install in English.
	inEnglish := *german
	inEnglish.language = "en"
	run = waitForState(t, &inEnglish, "failed")
	if run.Title != "Partition the disks" || !strings.HasPrefix(run.Explain, "The partitions don't fit") {
		t.Errorf("English failure = %+v", run)
	}
	if line := said(t, s, "[1/8] "); line != "[1/8] Die Festplatten partitionieren" {
		t.Errorf("console step = %q", line)
	}
	if line := said(t, s, "Die Installation ist gescheitert: "); !strings.Contains(line, "Die Partitionen passen nicht") {
		t.Errorf("console failure = %q", line)
	}

	var exported map[string]string
	german.json("POST", "/api/export-log", nil, &exported)
	if exported["exported"] != "Das Protokoll liegt auf /dev/sdc1 als "+installer.LogFile+"." {
		t.Errorf("German export = %v", exported)
	}
	inEnglish.json("POST", "/api/export-log", nil, &exported)
	if e.exported != 1 || exported["exported"] != "The log is on /dev/sdc1 as "+installer.LogFile+"." {
		t.Errorf("English export, %d exports = %v", e.exported, exported)
	}
	run = waitForState(t, german, "failed")
	if run.Exported != "Das Protokoll liegt auf /dev/sdc1 als "+installer.LogFile+"." {
		t.Errorf("German status after the export = %+v", run)
	}
}

// TestThePageScriptHasItsWords checks that the page's script gets every
// message it says, and only those.
func TestThePageScriptHasItsWords(t *testing.T) {
	src, err := os.ReadFile("page.html")
	if err != nil {
		t.Fatal(err)
	}
	_, script, _ := strings.Cut(string(src), "<script>")
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`"(installer\.[a-z0-9_.]+)"`).FindAllStringSubmatch(script, -1) {
		used[m[1]] = true
	}
	for key := range used {
		if strings.HasSuffix(key, ".") {
			continue
		}
		if !slices.Contains(scriptMessages, key) {
			t.Errorf("the script says %s, which it isn't given", key)
		}
	}
	for _, key := range scriptMessages {
		prefix := key[:strings.LastIndex(key, ".")+1]
		if !used[key] && !used[prefix] {
			t.Errorf("the script is given %s, which it never says", key)
		}
		if installer.English().Say(key) == key {
			t.Errorf("%s isn't in the installer's catalog", key)
		}
	}
}

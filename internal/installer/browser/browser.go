// Package browser is the installer's browser mode: an HTTPS server the
// installer image starts on request, so the install can be answered from a
// browser on another computer. The console shows the address, a one-time
// code and the fingerprint of the certificate the server made for itself.
// The code signs one browser in, and is gone once it has; wrong codes are
// limited per address and in all, after which the browser mode refuses
// every code until it is started again from the console. The browser asks
// the same questions as the terminal installer and drives the same
// installer.Session.
package browser

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// Env is what the browser mode works through; *installer.Session is one.
type Env interface {
	Survey(ctx context.Context) (installer.Machine, error)
	Install(ctx context.Context, a *installer.Answers, progress func(i, total int, title string)) error
	ExportLog(ctx context.Context) (string, error)
	Power(ctx context.Context, action string) error
	GitHubKeys(ctx context.Context, user string) ([]string, error)
}

// Limits on wrong codes: a few per address, and a handful more in all,
// against a code of 40 random bits.
const (
	maxWrongPerAddress = 5
	maxWrongInAll      = 20
	sessionCookie      = "racksail_install"
	sessionLifetime    = 12 * time.Hour
)

// Server is a running browser mode.
type Server struct {
	env     Env
	version string
	code    string
	cert    tls.Certificate
	// Fingerprint is the SHA-256 fingerprint of the server's certificate,
	// as browsers show it.
	Fingerprint string
	page        *template.Template
	// console is the language of what the console is told, its own, and
	// catalog has the words the browser's language is chosen from.
	console i18n.Words
	catalog *i18n.Catalog
	// crossOrigin refuses what another site's page sends, from the
	// Sec-Fetch-Site or Origin header browsers add to every request that
	// changes something.
	crossOrigin *http.CrossOriginProtection

	// updates carries what the browser does to the console. sayMu guards
	// it with closed, so a line said after the mode stopped, as by an
	// install that outlives it, is dropped rather than sent on a closed
	// channel. It is apart from mu, which some callers of say hold.
	sayMu   sync.Mutex
	updates chan string
	closed  bool

	mu       sync.Mutex
	session  string
	expires  time.Time
	wrong    map[string]int
	wrongAll int
	run      *installRun
	answers  *installer.Answers
	ctx      context.Context
	stop     context.CancelFunc
	srv      *http.Server
	listener net.Listener
	now      func() time.Time
}

// installRun is the install the browser started. Its steps' titles are
// kept in English, as the install says them, and what it shows is in the
// language of whoever asks.
type installRun struct {
	State    string   `json:"state"`
	Step     int      `json:"step"`
	Total    int      `json:"total"`
	Title    string   `json:"title"`
	Done     []string `json:"done"`
	Error    string   `json:"error,omitempty"`
	Explain  string   `json:"explain,omitempty"`
	Exported string   `json:"exported,omitempty"`
	exported bool
	err      error
	// device is where the log was exported, or exportErr why it wasn't.
	device    string
	exportErr error
}

// shown is the run as a browser in the language of w sees it.
func (r installRun) shown(w i18n.Words) installRun {
	out := r
	out.Title = installer.StepTitle(w, r.Title)
	out.Done = make([]string, len(r.Done))
	for i, t := range r.Done {
		out.Done[i] = installer.StepTitle(w, t)
	}
	if r.err != nil {
		out.Explain = installer.ExplainIn(w, r.err)
	}
	if r.exported && (r.device != "" || r.exportErr != nil) {
		out.Exported = exportedText(w, r.device, r.exportErr)
	}
	return out
}

// exportedText says where the log went, or why it didn't.
func exportedText(w i18n.Words, device string, err error) string {
	if err != nil {
		return w.Say("installer.progress.export_failed", "error", err.Error())
	}
	return w.Say("installer.progress.exported", "device", device, "file", installer.LogFile)
}

//go:embed page.html
var pageHTML string

// New prepares a browser mode for a machine with the given names and
// addresses, which its certificate carries.
func New(env Env, version string, names []string, addrs []netip.Addr) (*Server, error) {
	code, err := newCode()
	if err != nil {
		return nil, err
	}
	cert, fp, err := selfSigned(names, addrs)
	if err != nil {
		return nil, err
	}
	page, err := template.New("page").Parse(pageHTML)
	if err != nil {
		return nil, err
	}
	return &Server{
		env: env, version: version, code: code, cert: cert, Fingerprint: fp, page: page,
		console: installer.English(), catalog: installer.Messages(), crossOrigin: http.NewCrossOriginProtection(),
		updates: make(chan string, 32), wrong: map[string]int{}, now: time.Now,
	}, nil
}

// Code is the one-time code, as the console shows it.
func (s *Server) Code() string { return s.code[:4] + "-" + s.code[4:] }

// Updates says what the browser does, for the console to show. It closes
// when the browser mode stops.
func (s *Server) Updates() <-chan string { return s.updates }

// codeAlphabet leaves out the characters people mix up, 0 and O, 1 and I,
// so a code has none of them to be read as another.
const codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// newCode makes a code of eight characters from codeAlphabet.
func newCode() (string, error) {
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	enc := base32.NewEncoding(codeAlphabet).WithPadding(base32.NoPadding)
	return enc.EncodeToString(b), nil
}

// normalizeCode reads a code the way people type it: any case, with or
// without the dash and spaces.
func normalizeCode(c string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(c))
}

// selfSigned makes the certificate the browser mode serves, valid for a day,
// and its fingerprint.
func selfSigned(names []string, addrs []netip.Addr) (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, "", err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "Racksail installer", Organization: []string{"Racksail"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     names,
	}
	for _, a := range addrs {
		tmpl.IPAddresses = append(tmpl.IPAddresses, net.IP(a.AsSlice()))
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	sum := sha256.Sum256(der)
	hexed := strings.ToUpper(hex.EncodeToString(sum[:]))
	var pairs []string
	for i := 0; i < len(hexed); i += 2 {
		pairs = append(pairs, hexed[i:i+2])
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, strings.Join(pairs, ":"), nil
}

// Start serves the browser mode on addr, such as :443, until ctx ends or
// Stop is called.
func (s *Server) Start(ctx context.Context, addr string) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ctx, s.stop = context.WithCancel(ctx)
	s.listener = l
	s.srv = &http.Server{
		Handler:           s.Handler(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	srv := s.srv
	stopCtx := s.ctx
	s.mu.Unlock()
	go func() { _ = srv.ServeTLS(l, "", "") }()
	go func() {
		<-stopCtx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
		s.sayMu.Lock()
		s.closed = true
		close(s.updates)
		s.sayMu.Unlock()
	}()
	return nil
}

// Port is the port the browser mode listens on.
func (s *Server) Port() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return 0
	}
	return s.listener.Addr().(*net.TCPAddr).Port
}

// Stop ends the browser mode. An install it started goes on.
func (s *Server) Stop() {
	s.mu.Lock()
	stop := s.stop
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// say tells the console what the browser did, dropping the line when the
// console is behind rather than holding up the browser.
func (s *Server) say(line string) {
	s.sayMu.Lock()
	defer s.sayMu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.updates <- line:
	default:
	}
}

// Handler serves the browser mode's pages and API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.servePage)
	mux.HandleFunc("POST /sign-in", s.signIn)
	mux.HandleFunc("GET /api/machine", s.authed(s.machine))
	mux.HandleFunc("POST /api/strength", s.authed(s.strength))
	mux.HandleFunc("POST /api/review", s.authed(s.review))
	mux.HandleFunc("POST /api/install", s.authed(s.install))
	mux.HandleFunc("GET /api/status", s.authed(s.status))
	mux.HandleFunc("POST /api/retry", s.authed(s.retry))
	mux.HandleFunc("POST /api/export-log", s.authed(s.exportLog))
	mux.HandleFunc("POST /api/power", s.authed(s.power))
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		// same-origin rather than no-referrer: under no-referrer a browser
		// sends "Origin: null" with the sign-in form, which then can't be
		// told from another site's.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		h.Set("Strict-Transport-Security", "max-age=0")
		next.ServeHTTP(w, r)
	})
}

// clientAddress is the address a request came from, without its port.
func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// signedIn reports whether the request carries the session the code
// started.
func (s *Server) signedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.session != "" && s.now().Before(s.expires) && subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.session)) == 1
}

// sameOrigin refuses state-changing requests another site's page sent,
// beside the session cookie's SameSite=Strict. Browsers say where a
// request comes from in Sec-Fetch-Site, or in Origin when they are too old
// for it; programs send neither.
func (s *Server) sameOrigin(r *http.Request) bool {
	return s.crossOrigin.Check(r) == nil
}

// rtlLanguages are written right to left.
var rtlLanguages = []string{"ar", "fa", "he", "ur"}

// words are the installer's words in the language a request's browser
// asks for, English when there is no translation into it.
func (s *Server) words(r *http.Request) i18n.Words {
	return i18n.Words{Catalog: s.catalog, Locale: i18n.Negotiate(r.Header.Get("Accept-Language"), s.catalog.Locales())}
}

// direction is how the language of w runs, for the page.
func direction(w i18n.Words) string {
	if slices.Contains(rtlLanguages, string(w.Locale.Base())) {
		return "rtl"
	}
	return "ltr"
}

func (s *Server) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.signedIn(r) {
			writeError(w, http.StatusUnauthorized, s.words(r).Say("installer.page.error.sign_in"))
			return
		}
		if r.Method != http.MethodGet && (!s.sameOrigin(r) || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")) {
			writeError(w, http.StatusForbidden, s.words(r).Say("installer.page.error.origin"))
			return
		}
		h(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 256<<10))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// scriptMessages are the messages the page's script says, which it gets
// in the page's language with their placeholders to fill.
var scriptMessages = []string{
	"installer.network.port.no_link", "installer.network.port.link", "installer.network.port.speed",
	"installer.disks.none_found", "installer.disks.holds",
	"installer.page.password.empty", "installer.page.meter.weak", "installer.page.meter.fair", "installer.page.meter.good", "installer.page.meter.strong",
	"installer.form.passwords_differ",
	"installer.review.hostname", "installer.review.network", "installer.review.disks", "installer.review.admin.label", "installer.review.keyboard", "installer.review.language",
	"installer.review.network.dhcp", "installer.review.network.static", "installer.list.and", "installer.review.disks.mirror", "installer.review.disks.keep",
	"installer.page.erases", "installer.page.erase_install", "installer.page.install",
	"installer.page.restarting", "installer.page.shutting_down",
	"installer.progress.title", "installer.page.progress.failed", "installer.page.progress.installed",
	"installer.page.progress.step", "installer.page.progress.stopped", "installer.page.announce.failed", "installer.page.announce.installed",
}

func (s *Server) servePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	s.mu.Lock()
	locked := s.wrongAll >= maxWrongInAll
	taken := s.session != ""
	s.mu.Unlock()
	say := s.words(r)
	script := map[string]string{}
	for _, key := range scriptMessages {
		script[key] = say.Catalog.Message(say.Locale, key, nil)
	}
	_ = s.page.Execute(w, map[string]any{
		"SignedIn": s.signedIn(r), "Locked": locked, "Taken": taken, "Version": s.version,
		"Error": r.URL.Query().Get("wrong") != "", "CSS": template.CSS(themeCSS()), "Keyboards": installer.Keyboards,
		"Lang": string(say.Locale), "Dir": direction(say), "T": say.Say, "Script": script,
	})
}

func themeCSS() string {
	t := theme.Default()
	return t.CSS()
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	say := s.words(r)
	if !s.sameOrigin(r) {
		http.Error(w, say.Say("installer.page.error.origin"), http.StatusForbidden)
		return
	}
	addr := clientAddress(r)
	if err := r.ParseForm(); err != nil {
		http.Error(w, say.Say("installer.page.error.form"), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	switch {
	case s.wrongAll >= maxWrongInAll:
		s.mu.Unlock()
		http.Error(w, say.Say("installer.page.sign_in.locked"), http.StatusTooManyRequests)
		return
	case s.wrong[addr] >= maxWrongPerAddress:
		s.mu.Unlock()
		http.Error(w, say.Say("installer.page.error.address_locked"), http.StatusTooManyRequests)
		return
	case s.session != "":
		s.mu.Unlock()
		http.Error(w, say.Say("installer.page.error.taken"), http.StatusConflict)
		return
	}
	if subtle.ConstantTimeCompare([]byte(normalizeCode(r.PostFormValue("code"))), []byte(s.code)) != 1 {
		s.wrong[addr]++
		s.wrongAll++
		s.mu.Unlock()
		s.say(s.console.Say("installer.browser.said.wrong_code", "address", addr))
		http.Redirect(w, r, "/?wrong=1", http.StatusSeeOther)
		return
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		s.mu.Unlock()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.session = hex.EncodeToString(token)
	s.expires = s.now().Add(sessionLifetime)
	session := s.session
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: session, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionLifetime.Seconds())})
	s.say(s.console.Say("installer.browser.said.signed_in", "address", addr))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// machineView is what the browser shows of the machine.
type machineView struct {
	Disks []diskView        `json:"disks"`
	Ports []portView        `json:"ports"`
	Found []installer.Found `json:"found"`
}

type diskView struct {
	Path      string   `json:"path"`
	Model     string   `json:"model,omitempty"`
	SizeBytes int64    `json:"sizeBytes"`
	Transport string   `json:"transport,omitempty"`
	Holds     []string `json:"holds,omitempty"`
	Racksail  bool     `json:"racksail"`
}

type portView struct {
	Name      string   `json:"name"`
	ID        string   `json:"id"`
	Carrier   bool     `json:"carrier"`
	SpeedMbps int      `json:"speedMbps,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
}

func (s *Server) machine(w http.ResponseWriter, r *http.Request) {
	m, err := s.env.Survey(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	v := machineView{Found: m.Found, Disks: []diskView{}, Ports: []portView{}}
	for _, d := range m.Candidates() {
		dv := diskView{Path: d.Path, Model: d.Model, SizeBytes: d.SizeBytes, Transport: d.Transport}
		for _, f := range m.Found {
			for _, fd := range f.Disks {
				if fd == d.Path {
					dv.Holds = append(dv.Holds, f.DescribeIn(s.words(r)))
					dv.Racksail = dv.Racksail || f.Racksail
				}
			}
		}
		v.Disks = append(v.Disks, dv)
	}
	for _, p := range m.Ports() {
		pv := portView{Name: p.Name, ID: p.Name, Carrier: p.Carrier, SpeedMbps: p.SpeedMbps}
		if p.MAC != "" {
			pv.ID = strings.ToLower(p.MAC)
		}
		for _, a := range p.Addresses {
			pv.Addresses = append(pv.Addresses, a.CIDR)
		}
		v.Ports = append(v.Ports, pv)
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) strength(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
		Username string `json:"username"`
	}
	if err := readJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	score, problem := installer.StrengthIn(s.words(r), in.Password, in.Username)
	writeJSON(w, http.StatusOK, map[string]any{"score": score, "problem": problem})
}

// request is what the browser's form sends: the answers, with the admin's
// password in place of its hash, which the server makes.
type request struct {
	Hostname string             `json:"hostname"`
	Keyboard string             `json:"keyboard"`
	Network  installer.Network  `json:"network"`
	Disks    installer.Disks    `json:"disks"`
	Account  account            `json:"account"`
	Restore  *installer.Restore `json:"restore,omitempty"`
}

type account struct {
	Username   string   `json:"username"`
	Password   string   `json:"password,omitempty"`
	SSHKeys    []string `json:"sshKeys,omitempty"`
	GitHubKeys string   `json:"githubKeys,omitempty"`
}

// answers turns the request into answers, checked as strictly as an
// answers file, saying what is wrong in the language of say. The installed
// server speaks that language too, the one the browser was shown.
func (s *Server) answersFor(say i18n.Words, req request) (*installer.Answers, error) {
	a := &installer.Answers{
		Format: 1, Mode: installer.ModeInstall, Locale: installer.ServerLocale(say), Keyboard: req.Keyboard, Hostname: strings.ToLower(strings.TrimSpace(req.Hostname)),
		Network: req.Network, Disks: req.Disks, Restore: req.Restore,
		Account: installer.Account{Username: req.Account.Username, GitHubKeys: req.Account.GitHubKeys},
	}
	if a.Keyboard == "" {
		a.Keyboard = "us"
	}
	if a.Restore != nil {
		a.Mode = installer.ModeRestore
	}
	for _, k := range req.Account.SSHKeys {
		if k = strings.TrimSpace(k); k != "" {
			if _, err := installer.ParseAuthorizedKeys([]byte(k), ""); err != nil {
				return nil, errors.New(say.Say("installer.page.error.ssh_key", "key", string([]rune(k)[:min(20, len([]rune(k)))])))
			}
			a.Account.SSHKeys = append(a.Account.SSHKeys, strings.Join(strings.Fields(k), " "))
		}
	}
	if req.Account.Password != "" {
		if score, problem := installer.StrengthIn(say, req.Account.Password, req.Account.Username); score == 0 {
			return nil, errors.New(say.Say("installer.page.error.weak", "problem", problem))
		}
		hash, err := installer.HashPassword(req.Account.Password)
		if err != nil {
			return nil, err
		}
		a.Account.PasswordHash = hash
	}
	a.Disks.ConfirmWipe = !a.Disks.KeepData
	if err := a.Validate(); err != nil {
		return nil, err
	}
	return a, nil
}

func (s *Server) review(w http.ResponseWriter, r *http.Request) {
	var req request
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a, err := s.answersFor(s.words(r), req)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	m, err := s.env.Survey(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, err := installer.PlanLayout(a.Disks, m.Disks, runtime.GOARCH); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	say := s.words(r)
	out := map[string]any{"erases": nonNil(m.ErasesIn(say, a))}
	// Where the installer speaks more than one language, the review names
	// the one the server gets, the browser's.
	if len(s.catalog.Locales()) > 1 {
		out["language"] = say.Say("installer.review.language.value", "language", installer.LanguageName(say), "locale", a.Locale)
	}
	writeJSON(w, http.StatusOK, out)
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func (s *Server) install(w http.ResponseWriter, r *http.Request) {
	var req request
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a, err := s.answersFor(s.words(r), req)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.mu.Lock()
	if s.run != nil && (s.run.State == "running" || s.run.State == "installed") {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, s.words(r).Say("installer.page.error.started"))
		return
	}
	s.answers = a
	s.mu.Unlock()
	s.startInstall()
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "running"})
}

// startInstall runs the install with the answers given last. It outlives
// the request and the browser mode itself, so closing the browser doesn't
// stop it halfway.
func (s *Server) startInstall() {
	s.mu.Lock()
	run := &installRun{State: "running", Done: []string{}}
	s.run = run
	a := *s.answers
	s.mu.Unlock()
	s.say(s.console.Say("installer.browser.said.started"))
	go func() {
		err := s.env.Install(context.WithoutCancel(s.context()), &a, func(i, total int, title string) {
			s.mu.Lock()
			if run.Title != "" {
				run.Done = append(run.Done, run.Title)
			}
			run.Step, run.Total, run.Title = i, total, title
			s.mu.Unlock()
			s.say(fmt.Sprintf("[%d/%d] %s", i+1, total, installer.StepTitle(s.console, title)))
		})
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			run.State, run.Error, run.Explain, run.err = "failed", err.Error(), installer.Explain(err), err
			s.say(s.console.Say("installer.browser.said.failed", "reason", installer.ExplainIn(s.console, err)))
			return
		}
		if run.Title != "" {
			run.Done = append(run.Done, run.Title)
		}
		run.State, run.Step = "installed", run.Total
		s.say(s.console.Say("installer.browser.said.installed"))
	}()
}

func (s *Server) context() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == nil {
		writeJSON(w, http.StatusOK, installRun{State: "idle", Done: []string{}})
		return
	}
	writeJSON(w, http.StatusOK, s.run.shown(s.words(r)))
}

func (s *Server) retry(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.run == nil || s.run.State != "failed" || s.answers == nil {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, s.words(r).Say("installer.page.error.no_failure"))
		return
	}
	s.mu.Unlock()
	s.startInstall()
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "running"})
}

func (s *Server) exportLog(w http.ResponseWriter, r *http.Request) {
	say := s.words(r)
	s.mu.Lock()
	run := s.run
	if run == nil || run.State != "failed" {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, say.Say("installer.page.error.export_when_failed"))
		return
	}
	if run.exported {
		msg := run.shown(say).Exported
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"exported": msg})
		return
	}
	run.exported = true
	s.mu.Unlock()
	dev, err := s.env.ExportLog(r.Context())
	s.mu.Lock()
	run.device, run.exportErr = dev, err
	run.Exported = exportedText(installer.English(), dev, err)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"exported": exportedText(say, dev, err)})
}

func (s *Server) power(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Action string `json:"action"`
	}
	if err := readJSON(r, &in); err != nil || (in.Action != "reboot" && in.Action != "poweroff") {
		writeError(w, http.StatusBadRequest, s.words(r).Say("installer.page.error.action"))
		return
	}
	s.mu.Lock()
	running := s.run != nil && s.run.State == "running"
	s.mu.Unlock()
	if running {
		writeError(w, http.StatusConflict, s.words(r).Say("installer.page.error.running"))
		return
	}
	if in.Action == "reboot" {
		s.say(s.console.Say("installer.browser.said.restart"))
	} else {
		s.say(s.console.Say("installer.browser.said.shut_down"))
	}
	if err := s.env.Power(context.WithoutCancel(r.Context()), in.Action); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": in.Action})
}

// Launch starts a browser mode on listen, such as :443, for the machine env
// surveys, and returns it with the addresses to open: one for each global
// address of the machine's ports, or the listening address itself when it
// names one. What it tells the console is in the language of console.
func Launch(ctx context.Context, env Env, version, listen string, console i18n.Words) (*Server, []string, error) {
	m, err := env.Survey(ctx)
	if err != nil {
		return nil, nil, err
	}
	var addrs []netip.Addr
	for _, p := range m.Ports() {
		for _, a := range p.Addresses {
			if pfx, err := netip.ParsePrefix(a.CIDR); err == nil && pfx.Addr().IsGlobalUnicast() {
				addrs = append(addrs, pfx.Addr())
			}
		}
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, nil, err
	}
	if ip, err := netip.ParseAddr(host); err == nil && !ip.IsUnspecified() {
		addrs = []netip.Addr{ip}
	}
	srv, err := New(env, version, []string{"racksail-installer"}, addrs)
	if err != nil {
		return nil, nil, err
	}
	if console.Catalog != nil {
		srv.console = console
	}
	if err := srv.Start(ctx, listen); err != nil {
		return nil, nil, err
	}
	port := srv.Port()
	var urls []string
	for _, a := range addrs {
		u := "https://" + a.String()
		if a.Is6() {
			u = "https://[" + a.String() + "]"
		}
		if port != 443 {
			u += fmt.Sprintf(":%d", port)
		}
		urls = append(urls, u+"/")
	}
	return srv, urls, nil
}

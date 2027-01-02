package edge

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddytls"
	"github.com/caddyserver/certmagic"
	"github.com/coreos/go-systemd/v22/daemon"

	"github.com/vilanobeachflorida/racksail/internal/logspace"
)

// Settings are the choices the panel makes for the edge. They are kept in
// the edge's state, so a restarted edge uses them before the panel calls.
type Settings struct {
	// Email registers the ACME accounts; certificates are obtained without
	// one too.
	Email string `json:"email,omitempty" doc:"Contact address for the ACME accounts"`
	// CA is the ACME directory, Let's Encrypt's when empty.
	CA string `json:"ca,omitempty" doc:"ACME directory URL; Let's Encrypt when empty"`
	// CARoots are PEM certificates trusted for the CA's own HTTPS, for a
	// private CA.
	CARoots string `json:"caRoots,omitempty" doc:"PEM certificates to trust for the CA's HTTPS"`
	// ZeroSSL falls back to ZeroSSL when the CA fails. It needs Email.
	ZeroSSL bool `json:"zeroSSL,omitempty" doc:"Fall back to ZeroSSL when the CA fails"`
	// IPProfile is the ACME profile for IP address certificates, which
	// Let's Encrypt only issues short-lived.
	IPProfile string `json:"ipProfile,omitempty" doc:"ACME profile for IP address certificates; shortlived when empty"`
	// DisableHTTP3 serves HTTP/1.1 and HTTP/2 only.
	DisableHTTP3 bool `json:"disableHTTP3,omitempty"`
	// DisableHTTPChallenge and DisableTLSALPNChallenge stop validating
	// names over port 80 or port 443, for networks that block one.
	DisableHTTPChallenge    bool `json:"disableHTTPChallenge,omitempty" doc:"Don't validate names over port 80"`
	DisableTLSALPNChallenge bool `json:"disableTLSALPNChallenge,omitempty" doc:"Don't validate names over port 443"`
	// DNSResolvers check that DNS-01 challenge records are published.
	DNSResolvers []string `json:"dnsResolvers,omitempty" doc:"Resolvers (host:port) that check DNS-01 records are published"`
	// DNSPropagationTimeout bounds that check; negative skips it.
	DNSPropagationTimeout time.Duration `json:"dnsPropagationTimeout,omitempty"`
}

// LetsEncrypt is the default ACME directory.
const LetsEncrypt = "https://acme-v02.api.letsencrypt.org/directory"

// zeroSSL is ZeroSSL's ACME directory.
const zeroSSL = "https://acme.zerossl.com/v2/DV90"

// Validate checks settings.
func (s Settings) Validate() error {
	if s.Email != "" && (strings.ContainsAny(s.Email, " \t\r\n<>") || !strings.Contains(s.Email, "@") || len(s.Email) > 254) {
		return fmt.Errorf("email %q", s.Email)
	}
	if s.CA != "" {
		u, err := url.Parse(s.CA)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("the ACME directory %q must be an https URL", s.CA)
		}
	}
	if s.CARoots != "" {
		if !x509PoolFromPEM([]byte(s.CARoots)) {
			return errors.New("caRoots holds no PEM certificate")
		}
	}
	if s.ZeroSSL && s.Email == "" {
		return errors.New("ZeroSSL needs an email address")
	}
	if s.DisableHTTPChallenge && s.DisableTLSALPNChallenge {
		return errors.New("names need port 80 or port 443 to be validated; keep one of the challenges")
	}
	if s.IPProfile != "" && !routeIDPattern.MatchString(s.IPProfile) {
		return fmt.Errorf("ACME profile %q", s.IPProfile)
	}
	for _, r := range s.DNSResolvers {
		if _, _, err := net.SplitHostPort(r); err != nil {
			return fmt.Errorf("resolver %q must be host:port", r)
		}
	}
	return nil
}

// Options configure an edge.
type Options struct {
	// Table is the routing table; a new one when nil.
	Table *Table
	// HTTP and HTTPS are the listen addresses. A port of 0 picks a free
	// one, which Addrs reports once the edge serves.
	HTTP, HTTPS string
	// StateDir keeps certificates, ACME accounts, settings and the last
	// routing table.
	StateDir string
	// Certs provides uploaded certificates by name.
	Certs CertSource
	// Dev issues every certificate from a local CA, for development where
	// no public CA can reach the edge.
	Dev bool
	// MapPath maps a path on the server to where the edge reads it, for
	// the simulated server in development. Nil leaves paths alone.
	MapPath func(string) string
	// MapUpstream maps the upstream of a proxied route that isn't the
	// panel's to where the edge dials it, for the simulated server in
	// development, whose apps answer on loopback addresses of the process
	// instead. Nil leaves upstreams alone.
	MapUpstream func(Upstream) Upstream
	// Stranger reports whether an address is one on the internet, outside
	// the networks the server is in. Nil takes nobody's for one.
	Stranger func(netip.Addr) bool
	// Responder answers the edge's questions in the same process. Without
	// one, the panel answers them over the admin socket.
	Responder Responder
	// Settings are used until the panel sets others.
	Settings Settings
	// IdleExit makes Run return once the edge has served nothing and
	// nobody has used its admin API for this long. systemd starts the edge
	// again on the next request to its socket. Zero keeps it running.
	IdleExit time.Duration
	// AccessLogDays is how many days of access logs are kept; two weeks
	// when zero. The logs are kept under the state directory.
	AccessLogDays int
	// CacheBytes is the memory the page cache may take; 64 MiB when zero.
	CacheBytes int64
	Log        *slog.Logger
}

// Edge serves the routing table with an embedded Caddy. Caddy starts with
// the first route that isn't passive and stops when the last one goes;
// routes change without reloading it, but for the first with hosts beside
// others at ports of their own, which has it listen on the edge's own ports.
type Edge struct {
	opts  Options
	table *Table
	log   *slog.Logger
	// foreign counts the sign-ins other sites' pages send.
	foreign *foreignSignIns
	// requests logs what visitors cause, as long as that isn't too much.
	requests  *slog.Logger
	id        string
	questions *questionBroker
	asked     *askLimiter
	certs     *cachedCerts
	activity  *activity
	keeper    *certKeeper
	access    *accessLog
	pages     *pageCache
	ports     *ownPorts

	mu        sync.Mutex
	settings  Settings
	settingsC chan struct{}
	running   bool
	// names says that Caddy listens on the edge's own ports, for the routes
	// with hosts.
	names     bool
	httpAddr  string
	httpsAddr string
	loads     int
	lastErr   error
	// subjects are those whose certificates Caddy was last configured to
	// keep.
	subjects []string
	tlsApp   *caddytls.TLS
	magic    *certmagic.Config
	// panel is how the panel serves itself, once it said so, for the
	// routes at ports of their own.
	panel *panelTLS

	// public decides which subjects public CAs certify; certmagic's rules
	// when nil. Tests treat loopback addresses as public.
	public func(string) bool

	// purgeDelay is how long the edge waits, gathering changes, before it
	// reloads to drop the certificates of names no longer served,
	// startRetry how long before it tries again to start, or to listen on
	// its own ports, and signWithin how long the panel has to sign a
	// certificate. Tests shorten them.
	purgeDelay time.Duration
	startRetry time.Duration
	signWithin time.Duration

	// adminBusy counts admin requests in progress and lastUse is when the
	// edge last served or was asked something, in Unix nanoseconds, for
	// IdleExit.
	adminBusy atomic.Int64
	lastUse   atomic.Int64

	// traffic counts what the edge served for each owner since it
	// started, for bandwidth.
	traffic *traffic
}

// used notes that the edge is in use now.
func (e *Edge) used() { e.lastUse.Store(time.Now().UnixNano()) }

// idleFor is how long the edge has served nothing and answered nobody.
func (e *Edge) idleFor() time.Duration {
	if e.table.Active() > 0 || e.Running() || e.adminBusy.Load() > 0 {
		e.used()
		return 0
	}
	return time.Since(time.Unix(0, e.lastUse.Load()))
}

// New returns an edge.
func New(opts Options) (*Edge, error) {
	if opts.Table == nil {
		opts.Table = NewTable()
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.StateDir == "" {
		return nil, errors.New("edge: no state directory")
	}
	if opts.HTTP == "" || opts.HTTPS == "" {
		return nil, errors.New("edge: no listen addresses")
	}
	if opts.Certs == nil {
		opts.Certs = FileCerts{}
	}
	if err := opts.Settings.Validate(); err != nil {
		return nil, fmt.Errorf("edge settings: %w", err)
	}
	var id [8]byte
	rand.Read(id[:])
	e := &Edge{
		opts: opts, table: opts.Table, log: opts.Log, requests: slog.New(logspace.Sparing(opts.Log.Handler())), id: hex.EncodeToString(id[:]),
		questions: newBroker(), asked: newAskLimiter(), certs: newCachedCerts(opts.Certs), activity: newActivity(),
		settings: opts.Settings, settingsC: make(chan struct{}, 1),
		access: newAccessLog(filepath.Join(opts.StateDir, accessDir), opts.AccessLogDays, opts.Log),
		pages:  newPageCache(opts.CacheBytes), foreign: newForeignSignIns(),
	}
	e.keeper = newKeeper(e)
	e.questions.heard = e.keeper.changed
	e.ports = newOwnPorts(e)
	e.purgeDelay, e.startRetry, e.signWithin = 2*time.Minute, 10*time.Second, 20*time.Second
	e.traffic = newTraffic(time.Now())
	e.used()
	opts.Table.checkWith(e.checkRoute)
	return e, nil
}

// protectedDirs are the edge's own files, which no route serves: its state,
// where Caddy keeps certificates, keys and ACME accounts, and the uploaded
// certificates it reads. Each is given as written and as it resolves.
func (e *Edge) protectedDirs() []string {
	var dirs []string
	add := func(p string) {
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		dirs = append(dirs, filepath.ToSlash(abs))
		if real, err := filepath.EvalSymlinks(abs); err == nil && real != abs {
			dirs = append(dirs, filepath.ToSlash(real))
		}
	}
	add(e.opts.StateDir)
	if fc, ok := e.opts.Certs.(FileCerts); ok {
		add(fc.Dir)
	}
	return dirs
}

// checkRoute refuses static and FastCGI roots that are, hold or lie in the
// edge's own files: serving them would hand out every site's keys.
func (e *Edge) checkRoute(r Route) error {
	if r.Handler.Type != HandleStatic && r.Handler.Type != HandleFastCGI {
		return nil
	}
	root, err := filepath.Abs(e.mapPath(r.Handler.Root))
	if err != nil {
		return fmt.Errorf("route %s: root %s: %w", r.ID, r.Handler.Root, err)
	}
	root = filepath.ToSlash(root)
	for _, d := range e.protectedDirs() {
		if within(root, d) || within(d, root) {
			return fmt.Errorf("route %s: the root %s would serve the edge's own files", r.ID, r.Handler.Root)
		}
	}
	return nil
}

// Table returns the routing table the edge serves.
func (e *Edge) Table() *Table { return e.table }

// Addrs returns the addresses the edge serves HTTP and HTTPS on, once it
// does.
func (e *Edge) Addrs() (httpAddr, httpsAddr string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.httpAddr, e.httpsAddr
}

// LocalRoot returns the PEM of the local CA's root certificate, which the
// edge makes the first time it starts and signs development certificates
// with.
func (e *Edge) LocalRoot() ([]byte, error) {
	return os.ReadFile(filepath.Join(e.opts.StateDir, caddyDir, "pki", "authorities", "local", "root.crt"))
}

// Running reports whether the edge serves.
func (e *Edge) Running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}

// servesNames reports whether the edge listens on its own ports, 80 and 443
// on a server, which it does only while routes have hosts.
func (e *Edge) servesNames() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.names
}

// Settings returns the edge's settings.
func (e *Edge) Settings() Settings {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settings
}

// SetSettings changes the settings. Caddy reloads only when what it
// serves with changes; the routes never cause a reload.
func (e *Edge) SetSettings(s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	e.mu.Lock()
	same := settingsEqual(e.settings, s)
	e.settings = s
	e.mu.Unlock()
	if same {
		return nil
	}
	if err := e.saveJSON(settingsFile, s); err != nil {
		return err
	}
	select {
	case e.settingsC <- struct{}{}:
	default:
	}
	return nil
}

func settingsEqual(a, b Settings) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// mapPath maps a server path to where the edge reads it.
func (e *Edge) mapPath(p string) string {
	if e.opts.MapPath == nil {
		return p
	}
	return e.opts.MapPath(p)
}

// ask answers a question, in this process or through the panel's poll. A
// certificate comes with the answer to the question to sign alone.
func (e *Edge) ask(ctx context.Context, q Question) (certificate string, err error) {
	if e.opts.Responder != nil {
		return ask(ctx, e.opts.Responder, q)
	}
	return e.questions.ask(ctx, q)
}

// answered reports whether the panel answers the edge's questions now.
func (e *Edge) answered() bool {
	if e.opts.Responder != nil {
		return true
	}
	e.questions.mu.Lock()
	defer e.questions.mu.Unlock()
	return e.questions.listening()
}

// Files in the state directory.
const (
	settingsFile = "settings.json"
	routesFile   = "routes.json"
	// lookFile holds the table's look, kept with the routes.
	lookFile = "look.json"
	// panelFile holds how the panel serves itself, its key among it.
	panelFile = "panel.json"
	caddyDir  = "caddy"
	accessDir = "access"
)

func (e *Edge) saveJSON(name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(e.opts.StateDir, name), data, 0o640)
}

func writeFileAtomic(p string, data []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	tmp := p + ".tmp"
	// One left from a write that never finished may be open to more.
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// restore loads the settings and routes a previous run kept, so the edge
// serves its sites again before the panel gets in touch. It returns the
// routing table's version that is on disk: 0 when it has none of what the
// table holds, as when someone set routes before the edge ran.
func (e *Edge) restore() (uint64, error) {
	if data, err := os.ReadFile(filepath.Join(e.opts.StateDir, settingsFile)); err == nil {
		var s Settings
		if err := json.Unmarshal(data, &s); err != nil {
			return 0, fmt.Errorf("reading the saved settings: %w", err)
		}
		if err := s.Validate(); err != nil {
			return 0, fmt.Errorf("the saved settings: %w", err)
		}
		e.mu.Lock()
		e.settings = s
		e.mu.Unlock()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	// Sites matter more than how the edge's own pages look: a look that
	// can't be restored leaves Racksail's until the panel sets it again.
	if err := e.restoreLook(); err != nil {
		e.log.Warn("restoring the look of the edge's pages", "error", err)
	}
	// Without the panel's certificate only the routes at ports of their own
	// wait for the panel.
	if err := e.restorePanelTLS(); err != nil {
		e.log.Warn("restoring the panel's certificate", "error", err)
	}
	f, err := os.Open(filepath.Join(e.opts.StateDir, routesFile))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if e.table.Len() > 0 {
		// Someone set routes before the edge ran; they win.
		return 0, nil
	}
	version, dropped, err := e.table.load(f)
	if err != nil {
		return 0, fmt.Errorf("reading the saved routes: %w", err)
	}
	for _, d := range dropped {
		e.log.Warn("dropped a saved route that no longer validates", "error", d)
	}
	return version, nil
}

func (e *Edge) saveRoutes() error {
	var b bytes.Buffer
	if err := e.table.save(&b); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(e.opts.StateDir, routesFile), b.Bytes(), 0o640); err != nil {
		return err
	}
	return e.saveLook()
}

// restoreLook loads the look a previous run kept, unless the panel set
// one before the edge ran, which the next run should find instead.
func (e *Edge) restoreLook() error {
	data, err := os.ReadFile(filepath.Join(e.opts.StateDir, lookFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var l Look
	if err := json.Unmarshal(data, &l); err != nil {
		return err
	}
	if err := e.table.restoreLook(l.ErrorTemplate); err != nil {
		return err
	}
	if e.table.Look() != l.ErrorTemplate {
		return e.saveLook()
	}
	return nil
}

// saveLook keeps the table's look, and no file for Racksail's.
func (e *Edge) saveLook() error {
	if l := e.table.Look(); l != "" {
		return e.saveJSON(lookFile, Look{ErrorTemplate: l})
	}
	if err := os.Remove(filepath.Join(e.opts.StateDir, lookFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// One edge at a time runs Caddy, which is global to the process.
var caddyOwner struct {
	sync.Mutex
	id string
}

// instances finds the edge a Caddy module belongs to.
var instances sync.Map

func lookup(id string) (*Edge, error) {
	if v, ok := instances.Load(id); ok {
		return v.(*Edge), nil
	}
	return nil, fmt.Errorf("edge %q isn't running", id)
}

// Run serves the admin API on admin, which may be nil when the table is
// changed in the same process, and serves the routing table from the first
// route that isn't passive until ctx is done.
func (e *Edge) Run(ctx context.Context, admin net.Listener) error {
	if err := os.MkdirAll(e.opts.StateDir, 0o750); err != nil {
		return err
	}
	saved, err := e.restore()
	if err != nil {
		e.log.Error("restoring the edge's state", "error", err)
	}
	// save keeps the routing table for the next start, if it isn't on disk
	// already. Routes may be set at any moment, before the edge runs and while
	// it starts or stops too, so no change has to be noticed to be kept.
	save := func() {
		v := e.table.Version()
		if v == saved {
			return
		}
		saved = v
		if err := e.saveRoutes(); err != nil {
			e.log.Error("keeping the routing table", "error", err)
		}
	}
	instances.Store(e.id, e)
	defer instances.Delete(e.id)
	defer e.access.close()

	errs := make(chan error, 1)
	var adminSrv *http.Server
	if admin != nil {
		adminSrv = &http.Server{Handler: e.AdminHandler(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: slog.NewLogLogger(e.log.Handler(), slog.LevelWarn)}
		go func() {
			if err := adminSrv.Serve(admin); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- err
			}
		}()
	}
	// Under systemd the unit is of type notify; anywhere else this does
	// nothing.
	if _, err := daemon.SdNotify(false, daemon.SdNotifyReady); err != nil {
		e.log.Warn("telling systemd the edge is ready", "error", err)
	}
	defer func() {
		// Caddy waits for the requests it is answering, which can take longer
		// than whoever stops the edge gives it.
		save()
		e.ports.close()
		e.stopCaddy()
		if adminSrv != nil {
			shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			adminSrv.Shutdown(shutdown)
			save()
		}
	}()

	// The keeper stops with the edge, whichever way Run returns.
	keeperCtx, stopKeeper := context.WithCancel(ctx)
	keeperDone := make(chan struct{})
	go func() {
		defer close(keeperDone)
		e.keeper.run(keeperCtx)
	}()
	defer func() {
		stopKeeper()
		<-keeperDone
	}()

	var retry, purge *time.Timer
	var retryC, persistC, purgeC, idleC, portsC <-chan time.Time
	// failure is why the edge couldn't start last time, which is logged
	// once however often it tries again.
	var failure string
	if e.opts.IdleExit > 0 {
		idle := time.NewTicker(min(e.opts.IdleExit/4, 30*time.Second))
		defer idle.Stop()
		idleC = idle.C
	}
	for {
		changed := e.table.Changed()
		if e.table.Version() != saved && persistC == nil {
			// Changes come in groups, so they are saved together.
			persistC = time.After(time.Second)
		}
		var err error
		switch active, names := e.table.serving(); {
		case !active:
			if e.Running() {
				e.log.Info("the edge stops: no routes are left")
				e.stopCaddy()
			}
		case !e.Running() || names != e.servesNames():
			err = e.serve(names)
		}
		switch {
		case err != nil:
			if s := err.Error(); s != failure {
				e.log.Error("starting the edge", "error", err)
				failure = s
			}
			if retry == nil {
				retry = time.NewTimer(e.startRetry)
			} else {
				retry.Reset(e.startRetry)
			}
			retryC = retry.C
		case failure != "":
			// It serves all there is to serve again, if only because what
			// it couldn't serve is gone.
			e.settled(failure)
			retryC, failure = nil, ""
		}
		if failed := e.ports.sync(); failed && portsC == nil {
			// Something else on the server listens there, for now.
			portsC = time.After(e.ports.retry)
		}
		// The keeper also stops working on certificates while the edge
		// doesn't serve.
		if stale := e.keeper.sync(); stale && e.Running() && purgeC == nil {
			// Certificates of names no longer served, or that have another
			// one now, linger in Caddy's cache until a reload drops them;
			// gather a few changes first.
			purge = time.NewTimer(e.purgeDelay)
			purgeC = purge.C
		}
		e.keeper.follow()
		select {
		case <-ctx.Done():
			return nil
		case err := <-errs:
			return err
		case <-changed:
		case <-e.keeper.woken:
		case <-persistC:
			persistC = nil
			save()
		case <-e.settingsC:
			if e.Running() {
				if err := e.reloadCaddy(); err != nil {
					e.log.Error("applying the edge settings", "error", err)
				}
			}
		case <-purgeC:
			purgeC = nil
			if e.Running() {
				if err := e.reloadCaddy(); err != nil {
					e.log.Error("dropping certificates that are no longer served", "error", err)
				}
			}
		case <-retryC:
			retryC = nil
		case <-portsC:
			portsC = nil
		case <-idleC:
			if idle := e.idleFor(); idle >= e.opts.IdleExit {
				e.log.Info("the edge stops: nothing has needed it for a while", "idle", idle.Round(time.Second))
				return nil
			}
		}
	}
}

// resolveAddr turns a port of 0 into a free port, since Caddy's config
// must name the ports it serves on. With udp the port is free over UDP
// too, as HTTP/3 serves on the HTTPS port over UDP, whose ports are
// handed out apart from TCP's.
func resolveAddr(addr string, udp bool) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	if port != "0" {
		return addr, nil
	}
	var taken error
	for range 20 {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			return "", err
		}
		_, port, _ = net.SplitHostPort(ln.Addr().String())
		free := net.JoinHostPort(host, port)
		if udp {
			pc, err := net.ListenPacket("udp", free)
			if err != nil {
				ln.Close()
				taken = err
				continue
			}
			pc.Close()
		}
		ln.Close()
		return free, nil
	}
	return "", taken
}

// resolveAddrs picks the ports the options leave to the edge, unless it
// has them already.
func (e *Edge) resolveAddrs() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.httpAddr != "" {
		return nil
	}
	// The HTTPS port is free over UDP too, for HTTP/3 whenever it is on.
	var err error
	if e.httpAddr, err = resolveAddr(e.opts.HTTP, false); err == nil {
		e.httpsAddr, err = resolveAddr(e.opts.HTTPS, true)
	}
	if err != nil {
		e.httpAddr, e.httpsAddr = "", ""
	}
	return err
}

func portOf(addr string) int {
	_, port, _ := net.SplitHostPort(addr)
	n, _ := strconv.Atoi(port)
	return n
}

// addrsFree returns why the edge can't listen on its own ports now, as when
// something else on the server does. Caddy would find out by itself, but
// what it had started by then would go on running. It listens the way Caddy
// does, which can share a port with a configuration that has ended but
// still answers the last requests there.
func (e *Edge) addrsFree() error {
	httpAddr, httpsAddr := e.Addrs()
	addrs := []string{"tcp/" + httpAddr, "tcp/" + httpsAddr}
	if !e.Settings().DisableHTTP3 {
		addrs = append(addrs, "udp/"+httpsAddr)
	}
	for _, addr := range addrs {
		na, err := caddy.ParseNetworkAddress(addr)
		if err != nil {
			return err
		}
		ln, err := na.Listen(context.Background(), 0, net.ListenConfig{})
		if err != nil {
			return err
		}
		if c, ok := ln.(io.Closer); ok {
			c.Close()
		}
	}
	return nil
}

// serve has the edge serve its table: the routes with hosts, when names
// says there are any, on its own ports, and the others at theirs. While
// something else on the server listens on the edge's ports, only the
// routes with hosts wait for it.
func (e *Edge) serve(names bool) error {
	err := e.startCaddy(names)
	if err == nil || !names || e.Running() || len(e.table.ports()) == 0 {
		return err
	}
	if e.startCaddy(false) == nil {
		e.failed(err)
	}
	return err
}

// failed notes why the edge doesn't serve all it should.
func (e *Edge) failed(err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lastErr = err
}

// settled takes back a failure to start that nothing waits on any more.
func (e *Edge) settled(failure string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lastErr != nil && e.lastErr.Error() == failure {
		e.lastErr = nil
	}
}

// pickTries is how many times the edge picks free ports before it gives
// up on a start, should someone take them before Caddy binds them.
const pickTries = 3

// startCaddy starts Caddy, which listens on the edge's own ports only when
// names says so, or reloads it when that changes.
func (e *Edge) startCaddy(names bool) error {
	caddyOwner.Lock()
	defer caddyOwner.Unlock()
	if caddyOwner.id != "" && caddyOwner.id != e.id {
		return errors.New("another edge runs in this process")
	}
	// Ports the edge picks are free when picked, but anyone can take one
	// before Caddy binds it, so a start that fails picks others; ports
	// set in the options stay as they are.
	picked := slices.ContainsFunc([]string{e.opts.HTTP, e.opts.HTTPS}, func(addr string) bool {
		_, port, err := net.SplitHostPort(addr)
		return err == nil && port == "0"
	})
	for try := 1; ; try++ {
		if err := e.resolveAddrs(); err != nil {
			return err
		}
		var err error
		if names && !e.servesNames() {
			if err = e.addrsFree(); err != nil {
				e.failed(err)
			}
		}
		if err == nil {
			err = e.loadCaddy(names)
		}
		if err == nil {
			break
		}
		if !picked || try == pickTries {
			return err
		}
		e.log.Warn("starting the edge on other ports", "error", err)
		e.mu.Lock()
		e.httpAddr, e.httpsAddr = "", ""
		e.mu.Unlock()
	}
	caddyOwner.id = e.id
	e.mu.Lock()
	e.running, e.names = true, names
	e.mu.Unlock()
	if !names {
		e.log.Info("edge serving at ports of their own alone", "routes", e.table.Len())
		return nil
	}
	httpAddr, httpsAddr := e.Addrs()
	e.log.Info("edge serving", "http", httpAddr, "https", httpsAddr, "routes", e.table.Len())
	return nil
}

func (e *Edge) reloadCaddy() error {
	caddyOwner.Lock()
	defer caddyOwner.Unlock()
	return e.loadCaddy(e.servesNames())
}

// loadCaddy (re)loads Caddy's configuration. The caller holds caddyOwner.
//
// It leaves out the subjects whose certificates are superseded, which has
// Caddy drop what it had for them; the keeper or their next visitor brings
// them back. Caddy drops only what its configuration had it keep, so when
// that lacks one of them, one with them all comes first.
func (e *Edge) loadCaddy(names bool) error {
	superseded := e.keeper.supersededSubjects()
	var subjects []string
	if names {
		routes, _ := e.table.Routes(context.Background())
		subjects = slices.DeleteFunc(keptSubjects(routes), func(s string) bool { return slices.Contains(superseded, s) })
	}
	e.mu.Lock()
	unknown := e.running && slices.ContainsFunc(superseded, func(s string) bool { return !slices.Contains(e.subjects, s) })
	e.mu.Unlock()
	if unknown {
		if err := e.configureCaddy(names, slices.Concat(subjects, superseded)); err != nil {
			return err
		}
	}
	if err := e.configureCaddy(names, subjects); err != nil {
		return err
	}
	e.keeper.dropped(superseded)
	return nil
}

func (e *Edge) configureCaddy(names bool, subjects []string) error {
	cfg, err := e.caddyConfig(names, subjects)
	if err != nil {
		return err
	}
	if err := caddy.Load(cfg, true); err != nil {
		e.mu.Lock()
		e.lastErr = err
		e.mu.Unlock()
		return err
	}
	e.mu.Lock()
	e.loads++
	e.lastErr, e.subjects = nil, subjects
	e.mu.Unlock()
	return nil
}

func (e *Edge) stopCaddy() {
	caddyOwner.Lock()
	defer caddyOwner.Unlock()
	if caddyOwner.id != e.id {
		return
	}
	if err := caddy.Stop(); err != nil {
		e.log.Warn("stopping the edge", "error", err)
	}
	caddyOwner.id = ""
	e.mu.Lock()
	e.running, e.names, e.tlsApp, e.magic = false, false, nil, nil
	e.mu.Unlock()
}

// Loads returns how many times Caddy's configuration was loaded, which
// route changes must never add to.
func (e *Edge) Loads() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.loads
}

// setTLS records the TLS app and certificate configuration Caddy runs
// with, as the modules see them.
func (e *Edge) setTLS(app *caddytls.TLS, magic *certmagic.Config) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if app != nil {
		e.tlsApp = app
	}
	if magic != nil {
		e.magic = magic
	}
}

func (e *Edge) tls() (*caddytls.TLS, *certmagic.Config) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.tlsApp, e.magic
}

// Health describes the edge.
type Health struct {
	Status   string `json:"status" example:"ok"`
	Running  bool   `json:"running" doc:"Whether the edge serves"`
	Routes   int    `json:"routes"`
	Version  uint64 `json:"version" doc:"Changes with every change to the routing table"`
	HTTP     string `json:"http,omitempty" doc:"Address HTTP is served on"`
	HTTPS    string `json:"https,omitempty" doc:"Address HTTPS is served on"`
	Ports    []int  `json:"ports,omitempty" doc:"Ports routes have of their own that the edge listens on"`
	Error    string `json:"error,omitempty" doc:"Why the edge couldn't start or reload, or listen on a route's port"`
	Answered bool   `json:"answered" doc:"Whether the panel answers the edge's questions"`
}

// Health reports the edge's state.
func (e *Edge) Health() Health {
	e.mu.Lock()
	h := Health{Status: "ok", Running: e.running}
	if e.names {
		h.HTTP, h.HTTPS = e.httpAddr, e.httpsAddr
	}
	if e.lastErr != nil {
		h.Status, h.Error = "degraded", e.lastErr.Error()
	}
	e.mu.Unlock()
	open, failed := e.ports.state()
	h.Ports = open
	if failed != nil && h.Error == "" {
		h.Status, h.Error = "degraded", failed.Error()
	}
	h.Routes, h.Version = e.table.Len(), e.table.Version()
	h.Answered = e.answered()
	return h
}

// keptSubjects lists the names whose certificates the edge obtains ahead
// of the first visitor: hosts of routes in the auto mode.
func keptSubjects(routes []Route) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range routes {
		if r.tlsMode() != TLSAuto {
			continue
		}
		for _, h := range r.Hosts {
			if h != CatchAll && !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
	}
	slices.Sort(out)
	return out
}

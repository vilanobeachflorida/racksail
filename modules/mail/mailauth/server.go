package mailauth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The sockets the service answers on, by the name systemd gives each
// (FileDescriptorName in its socket unit), and the protocol each speaks.
//
// Postfix and Cyrus check passwords for their loopback listeners on
// sockets of their own, so the service knows a sign-in came from the
// server itself, and Postfix those of the port Cyrus sends through on
// another, where only Cyrus signs in, and of the port the service sends
// sites' mail through on a third, where only the service signs in. Every
// user may connect to the sendmail socket, which takes what sites send
// with Racksail's sendmail (sendmail.go); the others are their clients'
// alone.
const (
	SocketPostfixSASL      = "postfix-sasl"
	SocketPostfixLocalSASL = "postfix-sasl-local"
	SocketPostfixCyrusSASL = "postfix-sasl-cyrus"
	SocketPostfixSitesSASL = "postfix-sasl-sites"
	SocketCyrusSASL        = "cyrus-sasl"
	SocketCyrusLocalSASL   = "cyrus-sasl-local"
	SocketMaps             = "postfix-map"
	SocketPolicy           = "postfix-policy"
	SocketReports          = "reports"
	SocketSendmail         = "sendmail"
)

// Sockets lists every socket of the service, by name.
var Sockets = []string{SocketPostfixSASL, SocketPostfixLocalSASL, SocketPostfixCyrusSASL, SocketPostfixSitesSASL, SocketCyrusSASL, SocketCyrusLocalSASL, SocketMaps, SocketPolicy, SocketReports, SocketSendmail}

// SocketPath is where systemd listens for a socket of the service.
func SocketPath(name string) string { return RuntimeDir + "/" + name + ".sock" }

// Options configure the service.
type Options struct {
	// DataDir is what the panel writes; DataDir when empty.
	DataDir string
	// StateDir keeps counters and received reports; StateDir when empty.
	StateDir string
	// Listeners are the sockets to answer on, by name. When nil, the
	// service takes the sockets systemd passes it.
	Listeners map[string]net.Listener
	Log       *slog.Logger
	// StatsEvery is how often the counters are written out; a minute when
	// zero.
	StatsEvery time.Duration
	// SitesDial reaches Postfix's port for sites' mail; SitesSubmission
	// when nil.
	SitesDial func(context.Context) (net.Conn, error)
	// SitesUsers are the first and last user ID whose mail the sendmail
	// socket takes; accounts' when zero.
	SitesUsers [2]uint32
	// Program is the binary the service runs from; this process's when
	// empty.
	Program string
}

// Stats is what the service writes to stats.json for the panel: what went
// out in the last hour and when mailboxes last signed in.
type Stats struct {
	Updated time.Time `json:"updated"`
	// Sent are messages in the last hour by mailbox:<address> and
	// account:<id>.
	Sent map[string]int `json:"sent,omitempty"`
	// Logins are when each mailbox, or address#app password, last signed in.
	Logins map[string]time.Time `json:"logins,omitempty"`
}

// StatsFile is where the service keeps its counters.
func StatsFile(stateDir string) string { return filepath.Join(stateDir, "stats.json") }

// stopWithin is how long the service waits for what it is answering when
// it stops, a little less than systemd waits for the service.
const stopWithin = 25 * time.Second

// Serve answers on the sockets until ctx ends, or until another binary is
// where the service's was, as after an update of Racksail: systemd then
// starts the service again, from the new one.
func Serve(ctx context.Context, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if opts.DataDir == "" {
		opts.DataDir = DataDir
	}
	if opts.StateDir == "" {
		opts.StateDir = StateDir
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.StatsEvery <= 0 {
		opts.StatsEvery = time.Minute
	}
	listeners := opts.Listeners
	if listeners == nil {
		var err error
		if listeners, err = ActivatedListeners(); err != nil {
			return err
		}
	}
	if len(listeners) == 0 {
		return errors.New("no sockets to answer on; the service runs from its systemd socket units")
	}
	st := NewStore(opts.DataDir)
	// The service signs in to Postfix's port for sites with a password it
	// makes now and checks itself, which nothing else ever learns.
	token := rand.Text()
	a := &Authenticator{Store: st, Log: opts.Log, SitesToken: token}
	sites := &Sendmail{Store: st, Log: opts.Log, Token: token, Dial: opts.SitesDial, Users: opts.SitesUsers}
	rates := NewRates()
	prev := readStats(opts.StateDir)
	rates.Restore(prev.Sent, time.Now())
	a.logins = prev.Logins
	maps := &Maps{Store: st, Log: opts.Log}
	policy := &Policy{Store: st, Rates: rates, Log: opts.Log}
	reports := &Reports{Store: st, Dir: filepath.Join(opts.StateDir, "reports"), MaxQueued: 10_000, Log: opts.Log}

	var wg sync.WaitGroup
	for name, l := range listeners {
		var handle func(context.Context, net.Conn)
		switch name {
		case SocketPostfixSASL, SocketCyrusSASL:
			handle = func(ctx context.Context, c net.Conn) { serveSASL(ctx, a, Public, c) }
		case SocketPostfixLocalSASL, SocketCyrusLocalSASL:
			handle = func(ctx context.Context, c net.Conn) { serveSASL(ctx, a, Loopback, c) }
		case SocketPostfixCyrusSASL:
			handle = func(ctx context.Context, c net.Conn) { serveSASL(ctx, a, Cyrus, c) }
		case SocketPostfixSitesSASL:
			handle = func(ctx context.Context, c net.Conn) { serveSASL(ctx, a, Sites, c) }
		case SocketSendmail:
			handle = sites.serve
		case SocketMaps:
			handle = func(ctx context.Context, c net.Conn) { serveMaps(ctx, maps, c) }
		case SocketPolicy:
			handle = func(ctx context.Context, c net.Conn) { servePolicy(ctx, policy, c) }
		case SocketReports:
			handle = func(ctx context.Context, c net.Conn) { serveLMTP(ctx, reports, c) }
		default:
			return fmt.Errorf("the service has no socket called %s", name)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			accept(ctx, l, handle, opts.Log)
		}()
	}
	opts.Log.Info("mail service ready", "sockets", len(listeners))
	stats := func() error {
		return writeStats(opts.StateDir, Stats{Updated: time.Now().UTC(), Sent: rates.Snapshot(time.Now()), Logins: a.Logins()})
	}
	updated := replaced(opts.Program)
	ticker := time.NewTicker(opts.StatsEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			for _, l := range listeners {
				l.Close()
			}
			done := make(chan struct{})
			go func() { wg.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(stopWithin):
				opts.Log.Warn("the mail service stops in the middle of what it still answers")
			}
			return stats()
		case <-ticker.C:
			if err := stats(); err != nil {
				opts.Log.Error("writing the mail service's counters", "error", err)
			}
			if updated() {
				opts.Log.Info("Racksail was updated; the mail service starts again from the new binary")
				cancel()
			}
		}
	}
}

// replaced returns what reports whether the binary at path, this
// process's when empty, is another file than it was now. One that is gone
// isn't: an update puts the new one in its place in one step.
func replaced(path string) func() bool {
	if path == "" {
		path, _ = os.Executable()
	}
	was, err := os.Stat(path)
	return func() bool {
		if err != nil {
			return false
		}
		is, err := os.Stat(path)
		return err == nil && !os.SameFile(was, is)
	}
}

// awaitRequest gives the client of a connection until its next request, d
// from now. A service that stops doesn't wait for that, as Postfix keeps
// its connections open between its questions; what was asked before is
// still answered. The caller calls what it returns once it has the request.
func awaitRequest(ctx context.Context, conn net.Conn, d time.Duration) func() bool {
	_ = conn.SetDeadline(time.Now().Add(d))
	return context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Unix(1, 0)) })
}

// accept serves a listener's connections until it closes, each in its own
// goroutine, with a bound on how many run at once.
func accept(ctx context.Context, l net.Listener, handle func(context.Context, net.Conn), log *slog.Logger) {
	busy := make(chan struct{}, 256)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			log.Error("accepting a connection", "error", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		select {
		case busy <- struct{}{}:
		case <-ctx.Done():
			conn.Close()
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-busy }()
			// One client's request can't take down sign-ins and lookups
			// for the whole server.
			defer func() {
				if r := recover(); r != nil {
					log.Error("answering a connection failed", "panic", r)
					conn.Close()
				}
			}()
			handle(ctx, conn)
		}()
	}
}

func readStats(dir string) Stats {
	var s Stats
	data, err := os.ReadFile(StatsFile(dir))
	if err == nil {
		_ = json.Unmarshal(data, &s)
	}
	// Counters older than an hour mean nothing any more.
	if time.Since(s.Updated) > time.Hour {
		s.Sent = nil
	}
	if s.Logins == nil {
		s.Logins = map[string]time.Time{}
	}
	return s
}

func writeStats(dir string, s Stats) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp := StatsFile(dir) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, StatsFile(dir))
}

// listenFDsStart is the first descriptor systemd passes, after stdin,
// stdout and stderr.
const listenFDsStart = 3

// ActivatedListeners returns the sockets systemd passed the process, by
// the names their socket units gave them, as sd_listen_fds_with_names
// reads them. It is empty when systemd passed none.
func ActivatedListeners() (map[string]net.Listener, error) {
	pid, err := strconv.Atoi(os.Getenv("LISTEN_PID"))
	if err != nil || pid != os.Getpid() {
		return nil, nil
	}
	n, err := strconv.Atoi(os.Getenv("LISTEN_FDS"))
	if err != nil || n <= 0 {
		return nil, nil
	}
	names := strings.Split(os.Getenv("LISTEN_FDNAMES"), ":")
	out := map[string]net.Listener{}
	for i := range n {
		f := os.NewFile(uintptr(listenFDsStart+i), "socket")
		if f == nil {
			continue
		}
		l, err := net.FileListener(f)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("socket %d from systemd: %w", i, err)
		}
		name := ""
		if i < len(names) {
			name = names[i]
		}
		out[name] = l
	}
	os.Unsetenv("LISTEN_PID")
	os.Unsetenv("LISTEN_FDS")
	os.Unsetenv("LISTEN_FDNAMES")
	return out, nil
}

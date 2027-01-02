package installer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The server's console runs as root on its own screen, apart from the
// panel. What it asks of the panel, such as a sign-in link for an admin who
// lost their password, and what it records in the panel's audit log, goes
// through files in a directory of the panel's state that only root and
// the panel's user can write: the console leaves a request there, owned by
// the panel's user, and waits for the panel's answer beside it. So does a
// command that root runs on the server. On Linux each side sleeps until
// inotify says the other left a file, so the panel doesn't wake up for
// requests that rarely come.

// RequestsDir is the directory in the panel's state where the console
// leaves its requests.
const RequestsDir = "console-requests"

// ErrPanelSilent is a request the panel didn't answer in time.
var ErrPanelSilent = errors.New("the panel didn't answer; check that it runs on the status screen")

// Console request actions.
const (
	// RequestReset asks for a sign-in link that lets a panel user choose
	// a new password, lifting a lockout and, when asked, removing their
	// second sign-in steps.
	RequestReset = "reset-password"
	// RequestAudit records something done at the console in the panel's
	// audit log.
	RequestAudit = "audit"
	// RequestStatus asks how the panel is: its version and its health
	// checks, which it tells only those who are signed in otherwise.
	RequestStatus = "status"
)

// ConsoleRequest is a request from the server's console.
type ConsoleRequest struct {
	Action string `json:"action"`
	// By is the Linux login of the admin who signed in to the console's
	// menu.
	By       string    `json:"by"`
	Time     time.Time `json:"time"`
	Username string    `json:"username,omitempty"`
	// RemoveTwoFactor also removes the user's second sign-in steps.
	RemoveTwoFactor bool `json:"removeTwoFactor,omitempty"`
	// What and Summary describe an audited action: what, named like a
	// permission, such as console.network.update, and what happened.
	What    string `json:"what,omitempty"`
	Summary string `json:"summary,omitempty"`
	Outcome string `json:"outcome,omitempty"`
}

// ConsoleResponse is the panel's answer.
type ConsoleResponse struct {
	Error     string    `json:"error,omitempty"`
	Link      string    `json:"link,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	// Status answers RequestStatus.
	Status json.RawMessage `json:"status,omitempty"`
}

// maxRequestAge is how long a request waits for the panel. One the panel
// finds later was left by a console that has stopped waiting, so it is
// dropped rather than acted on.
const maxRequestAge = 2 * time.Minute

// Requests is the directory the console and the panel share.
type Requests struct {
	Dir string
	// Owner gives a file the console wrote to the panel's user; nil gives
	// it to updates' panel user when running as root.
	Owner func(path string) error
	// Poll is how often each side looks where it can't watch the
	// directory; a fifth of a second when zero.
	Poll time.Duration
	// Stats, when set, follows how Serve is doing, for the panel's health
	// check and metrics.
	Stats *RequestStats
}

// RequestStats follows how the panel serves the console's requests. The
// zero value is ready to use.
type RequestStats struct {
	mu                         sync.Mutex
	started, serving, watching bool
	answered, dropped, stopped int64
	err                        error
}

// RequestState is how serving the console's requests is going.
type RequestState struct {
	// Started says the panel started serving them at all, which only the
	// panel on a server does.
	Started bool
	// Serving says it answers them now, and Polling that it looks for them
	// on a timer, since it can't watch their directory.
	Serving, Polling bool
	// Answered counts the requests answered, Dropped those found after the
	// console had stopped waiting, and Stopped the times serving stopped on
	// an error.
	Answered, Dropped, Stopped int64
	// Err is why serving last stopped, until it serves again.
	Err error
}

// State returns how serving is going.
func (s *RequestStats) State() RequestState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return RequestState{
		Started: s.started, Serving: s.serving, Polling: s.serving && !s.watching,
		Answered: s.answered, Dropped: s.dropped, Stopped: s.stopped, Err: s.err,
	}
}

// Check returns why the panel doesn't answer the console's requests, or
// nil while it does.
func (s *RequestStats) Check(context.Context) error {
	st := s.State()
	switch {
	case st.Serving:
		return nil
	case st.Err != nil:
		return fmt.Errorf("the panel stopped answering the server's console: %w", st.Err)
	}
	return errors.New("the panel isn't answering the server's console")
}

func (s *RequestStats) update(fn func(s *RequestStats)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

// wake returns what wakes a side waiting for the other's files: changes in
// the directory where they can be watched, or a ticker where they can't.
// stop ends both.
func (r Requests) wake(ctx context.Context) (changes <-chan struct{}, tick <-chan time.Time, stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	if c, err := watchDir(ctx, r.Dir); err == nil && c != nil {
		return c, nil, cancel
	}
	t := time.NewTicker(r.poll())
	return nil, t.C, func() { t.Stop(); cancel() }
}

func (r Requests) poll() time.Duration {
	if r.Poll > 0 {
		return r.Poll
	}
	return 200 * time.Millisecond
}

// panelOwner gives a file to the panel's user, which reads it, when the
// console runs as root; anyone else's files are already theirs.
func panelOwner(p string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	u, err := user.Lookup("racksail")
	if errors.As(err, new(user.UnknownUserError)) {
		return nil
	}
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return err
	}
	return os.Chown(p, uid, gid)
}

// Ask leaves a request and waits for the panel's answer, for as long as ctx
// allows and at most a little under the time the panel keeps a request.
func (r Requests) Ask(ctx context.Context, req ConsoleRequest) (ConsoleResponse, error) {
	if req.Time.IsZero() {
		req.Time = time.Now()
	}
	id := make([]byte, 12)
	if _, err := rand.Read(id); err != nil {
		return ConsoleResponse{}, err
	}
	name := hex.EncodeToString(id)
	data, err := json.Marshal(req)
	if err != nil {
		return ConsoleResponse{}, err
	}
	// The watch starts before the request is there, so the answer can't
	// come before it.
	changes, tick, stop := r.wake(ctx)
	defer stop()
	tmp := filepath.Join(r.Dir, "."+name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return ConsoleResponse{}, fmt.Errorf("leaving the request for the panel: %w", err)
	}
	owner := r.Owner
	if owner == nil {
		owner = panelOwner
	}
	if err := owner(tmp); err != nil {
		_ = os.Remove(tmp)
		return ConsoleResponse{}, err
	}
	reqPath := filepath.Join(r.Dir, name+".request")
	if err := os.Rename(tmp, reqPath); err != nil {
		_ = os.Remove(tmp)
		return ConsoleResponse{}, err
	}
	respPath := filepath.Join(r.Dir, name+".response")
	ctx, cancel := context.WithTimeout(ctx, maxRequestAge-10*time.Second)
	defer cancel()
	for {
		if data, err := os.ReadFile(respPath); err == nil {
			_ = os.Remove(respPath)
			var resp ConsoleResponse
			if err := json.Unmarshal(data, &resp); err != nil {
				return ConsoleResponse{}, err
			}
			if resp.Error != "" {
				return resp, errors.New(resp.Error)
			}
			return resp, nil
		}
		select {
		case <-ctx.Done():
			_ = os.Remove(reqPath)
			return ConsoleResponse{}, ErrPanelSilent
		case _, ok := <-changes:
			if !ok {
				changes, tick = nil, time.Tick(r.poll())
			}
		case <-tick:
		}
	}
}

// Serve answers the console's requests with handle until ctx ends. The
// panel runs it; requests older than the console waits for are dropped, and
// so are answers left that long, which no console waits for any more.
func (r Requests) Serve(ctx context.Context, handle func(context.Context, ConsoleRequest) ConsoleResponse) (err error) {
	r.Stats.update(func(s *RequestStats) { s.started = true })
	defer func() {
		r.Stats.update(func(s *RequestStats) {
			s.serving = false
			if err != nil {
				s.err = err
				s.stopped++
			}
		})
	}()
	if err := os.MkdirAll(r.Dir, 0o700); err != nil {
		return err
	}
	changes, tick, stop := r.wake(ctx)
	defer stop()
	r.Stats.update(func(s *RequestStats) { s.serving, s.watching, s.err = true, changes != nil, nil })
	// Where the directory is watched nothing lands while the console is
	// quiet, so a timer wakes the panel when what it left is due to go.
	due := time.NewTimer(maxRequestAge)
	defer due.Stop()
	for {
		entries, err := os.ReadDir(r.Dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name, ok := strings.CutSuffix(e.Name(), ".request")
			if !ok || strings.HasPrefix(name, ".") {
				continue
			}
			p := filepath.Join(r.Dir, e.Name())
			data, err := os.ReadFile(p)
			_ = os.Remove(p)
			if err != nil {
				continue
			}
			var req ConsoleRequest
			resp := ConsoleResponse{}
			switch {
			case json.Unmarshal(data, &req) != nil:
				resp.Error = "the request couldn't be read"
			case time.Since(req.Time) > maxRequestAge:
				r.Stats.update(func(s *RequestStats) { s.dropped++ })
				continue
			default:
				resp = handle(ctx, req)
			}
			r.Stats.update(func(s *RequestStats) { s.answered++ })
			out, err := json.Marshal(resp)
			if err != nil {
				continue
			}
			tmp := filepath.Join(r.Dir, "."+name+".tmp")
			if err := os.WriteFile(tmp, out, 0o600); err == nil {
				_ = os.Rename(tmp, filepath.Join(r.Dir, name+".response"))
			}
		}
		due.Reset(r.sweep(time.Now()))
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-changes:
			// A watch that ended, as when the directory was replaced, gives
			// way to looking on a timer.
			if !ok {
				changes, tick = nil, time.Tick(r.poll())
				r.Stats.update(func(s *RequestStats) { s.watching = false })
			}
		case <-tick:
		case <-due.C:
		}
	}
}

// sweep removes what nobody will read any more, once it is as old as a
// request may be: an answer the console stopped waiting for before it came,
// and a file either side left half written when it stopped. A console waits
// for less than that from when it asked, which was before the panel
// answered, so an answer that old is past its reader. sweep returns how long
// until the next of the rest is that old, or a request's age when nothing
// is waiting to go.
func (r Requests) sweep(now time.Time) time.Duration {
	next := maxRequestAge
	entries, err := os.ReadDir(r.Dir)
	if err != nil {
		return next
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || (!strings.HasSuffix(name, ".response") && !strings.HasSuffix(name, ".tmp")) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		age := now.Sub(info.ModTime())
		if age >= maxRequestAge {
			_ = os.Remove(filepath.Join(r.Dir, name))
			continue
		}
		next = min(next, maxRequestAge-age)
	}
	return next
}

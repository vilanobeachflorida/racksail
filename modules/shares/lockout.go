package shares

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Guessing share users' passwords is slowed by lockouts, as signing in to
// the panel is: a share user who gives too many wrong passwords within a
// while is locked out for a while, over SMB and over WebDAV, wherever the
// guesses come from. Samba keeps its own lockouts in the account policy of
// its password database, which the module sets from its settings. Apache
// keeps none, so the module watches the wrong passwords the WebDAV server
// logs and locks the user's WebDAV sign-in itself, which also spares
// Apache a bcrypt check for every further guess. Lockouts go by share user
// rather than by address: the WebDAV server sees every client at the
// loopback address its wake proxy connects from, and programs on the
// server reach Samba from loopback too, which no ban can cover. Addresses
// that try a password on many share users are the network module's to
// ban, from what Samba's audit log and the edge say of refused sign-ins.
// Whoever looks after a share user can let them back in before the
// lockout ends.

// The lockout's defaults, which are the panel's own sign-in policy's.
const (
	defaultLockoutAttempts = 10
	defaultLockoutMinutes  = 15
)

// lockout returns how many wrong passwords lock a share user out, and how
// many minutes the lockout lasts and they count for, with the defaults.
func (s settings) lockout() (attempts, minutes int) {
	attempts, minutes = s.LockoutAttempts, s.LockoutMinutes
	if attempts < 3 || attempts > 100 {
		attempts = defaultLockoutAttempts
	}
	if minutes < 1 || minutes > 1440 {
		minutes = defaultLockoutMinutes
	}
	return attempts, minutes
}

// SambaLockoutInput is how many wrong passwords lock a share user out of
// Samba, and for how long.
type SambaLockoutInput struct {
	Attempts int `json:"attempts" minimum:"3" maximum:"100" doc:"Wrong passwords that lock a share user out"`
	Minutes  int `json:"minutes" minimum:"1" maximum:"1440" doc:"How long a lockout lasts, and how long a wrong password counts towards one, in minutes"`
}

// Validate implements agent.Input.
func (in SambaLockoutInput) Validate() error {
	if in.Attempts < 3 || in.Attempts > 100 || in.Minutes < 1 || in.Minutes > 1440 {
		return fmt.Errorf("lock a user out after 3 to 100 wrong passwords, for 1 to 1440 minutes: %w", system.ErrInvalid)
	}
	return nil
}

// sambaPolicy is one account policy of Samba's password database.
type sambaPolicy struct {
	name  string
	value int
}

// policies are the account policies of a lockout: how many wrong
// passwords lock a user out, how long the lockout lasts, and how long a
// wrong password counts towards one.
func (in SambaLockoutInput) policies() []sambaPolicy {
	return []sambaPolicy{{"bad lockout attempt", in.Attempts}, {"lockout duration", in.Minutes}, {"reset count minutes", in.Minutes}}
}

func (in SambaLockoutInput) effect() system.Effect {
	return system.Effect{Type: system.EffectUser, Action: "samba-lockout", Target: "Samba's password database",
		Detail: fmt.Sprintf("%d wrong passwords lock a share user out for %d minutes", in.Attempts, in.Minutes)}
}

// ApplySambaLockout sets the account policies that lock share users out
// of Samba after too many wrong passwords. Samba counts them and lifts the
// lockout itself.
var ApplySambaLockout = agent.Register(agent.Def[SambaLockoutInput, agent.Result]{
	Name:    "shares.ApplySambaLockout",
	Summary: "Set Samba's lockouts",
	Description: "Sets the account policies of Samba's password database that lock a share user out over SMB after a number of " +
		"wrong passwords given within some minutes, for as many minutes. Nothing happens when they are set so already, or Samba " +
		"isn't installed.",
	Effects: func(in SambaLockoutInput) []system.Effect { return []system.Effect{in.effect()} },
	Run: func(ctx context.Context, env *agent.Env, in SambaLockoutInput) (agent.Result, error) {
		installed, err := sambaInstalled(ctx, env)
		if err != nil || !installed {
			return agent.Unchanged(), err
		}
		var todo []sambaPolicy
		for _, p := range in.policies() {
			v, ok, err := sambaPolicyValue(ctx, env, p.name)
			if err != nil {
				return agent.Result{}, err
			}
			if !ok || v != p.value {
				todo = append(todo, p)
			}
		}
		if len(todo) == 0 {
			return agent.Unchanged(), nil
		}
		if env.Check {
			return agent.Changed(in.effect()), nil
		}
		for _, p := range todo {
			if out, err := env.System.Exec.Run(ctx, system.Command{Path: pdbeditPath, Args: []string{"-P", p.name, "-C", strconv.Itoa(p.value)}}); err != nil {
				return agent.Result{}, fmt.Errorf("setting Samba's %s: %s: %w", p.name, firstLine(out.Stderr), err)
			}
		}
		return agent.Changed(in.effect()), nil
	},
})

// sambaPolicyValue reads an account policy of Samba's password database;
// false when pdbedit doesn't say it.
func sambaPolicyValue(ctx context.Context, env *agent.Env, name string) (int, bool, error) {
	out, err := env.System.Exec.Run(ctx, system.Command{Path: pdbeditPath, Args: []string{"-P", name}})
	if err != nil {
		return 0, false, fmt.Errorf("reading Samba's %s: %s: %w", name, firstLine(out.Stderr), err)
	}
	for _, line := range strings.Split(string(out.Stdout), "\n") {
		if _, value, ok := strings.Cut(line, "value is: "); ok {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			return n, err == nil, nil
		}
	}
	return 0, false, nil
}

// sambaLock is what Samba's password database says of a user's lockout.
type sambaLock struct {
	// flags are those of the account's flags pdbedit -c sets, such as D for
	// one turned off, but the lock.
	flags  string
	locked bool
	wrong  int
}

// sambaLockState reads a user's lockout from Samba's password database;
// nil when they have no account.
func sambaLockState(ctx context.Context, env *agent.Env, user string) (*sambaLock, error) {
	out, err := env.System.Exec.Run(ctx, system.Command{Path: pdbeditPath, Args: []string{"-L", "-v", "-u", user}})
	if err != nil {
		var exit *system.ExitError
		if errors.As(err, &exit) {
			return nil, nil
		}
		return nil, fmt.Errorf("looking up %s's Samba account: %w", user, err)
	}
	st := &sambaLock{}
	described := false
	for _, line := range strings.Split(string(out.Stdout), "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "Account Flags":
			described = true
			flags := strings.Trim(value, "[] ")
			st.locked = strings.Contains(flags, "L")
			for _, f := range flags {
				if strings.ContainsRune("NDHX", f) {
					st.flags += string(f)
				}
			}
		case "Bad password count":
			st.wrong, _ = strconv.Atoi(value)
		}
	}
	if !described {
		return nil, fmt.Errorf("pdbedit described %s in a way Racksail can't read", user)
	}
	return st, nil
}

// ResetSambaLockout lets a share user sign in over SMB again before their
// lockout ends.
var ResetSambaLockout = agent.Register(agent.Def[SambaUserName, agent.Result]{
	Name:    "shares.ResetSambaLockout",
	Summary: "End a share user's lockout in Samba",
	Description: "Clears the count of wrong passwords Samba's password database keeps for a share user, and the lock it put on the " +
		"account after too many, so they sign in over SMB again at once. An account that is turned off stays so. Nothing happens " +
		"when there is nothing to clear, or Samba isn't installed.",
	Effects: func(in SambaUserName) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "unlock-samba-account", Target: in.User}}
	},
	Run: func(ctx context.Context, env *agent.Env, in SambaUserName) (agent.Result, error) {
		installed, err := sambaInstalled(ctx, env)
		if err != nil || !installed {
			return agent.Unchanged(), err
		}
		st, err := sambaLockState(ctx, env, in.User)
		if err != nil || st == nil || !st.locked && st.wrong == 0 {
			return agent.Unchanged(), err
		}
		effect := system.Effect{Type: system.EffectUser, Action: "unlock-samba-account", Target: in.User}
		if env.Check {
			return agent.Changed(effect), nil
		}
		runs := [][]string{{"-z", "-u", in.User}}
		if st.locked {
			// Clearing the count leaves the lock, which would then never
			// end on its own; the account keeps its other flags.
			runs = append(runs, []string{"-c", "[" + st.flags + "]", "-u", in.User})
		}
		for _, args := range runs {
			if out, err := env.System.Exec.Run(ctx, system.Command{Path: pdbeditPath, Args: args}); err != nil {
				return agent.Result{}, fmt.Errorf("ending %s's lockout in Samba: %s: %w", in.User, firstLine(out.Stderr), err)
			}
		}
		return agent.Changed(effect), nil
	},
})

// WebDAVLockInput locks a share user out of WebDAV for a while.
type WebDAVLockInput struct {
	User    string `json:"user" doc:"The name the share user signs in with"`
	Minutes int    `json:"minutes" minimum:"1" maximum:"1440" doc:"How long the lockout lasts, in minutes"`
}

// Validate implements agent.Input.
func (in WebDAVLockInput) Validate() error {
	if err := (WebDAVUserName{User: in.User}).Validate(); err != nil {
		return err
	}
	if in.Minutes < 1 || in.Minutes > 1440 {
		return fmt.Errorf("lock a user out for 1 to 1440 minutes: %w", system.ErrInvalid)
	}
	return nil
}

// WebDAVLockResult says until when a share user is locked out of WebDAV.
type WebDAVLockResult struct {
	agent.Result
	Until time.Time `json:"until,omitzero" doc:"When the lockout ends; empty when the user had no sign-in to lock"`
}

// LockWebDAVUser locks a share user out of WebDAV: their sign-in leaves
// the file Apache checks for the one of locked sign-ins, which keeps when
// the lockout ends. The time is the server's, so the lockout ends on time
// whatever the panel does meanwhile.
var LockWebDAVUser = agent.Register(agent.Def[WebDAVLockInput, WebDAVLockResult]{
	Name:    "shares.LockWebDAVUser",
	Summary: "Lock a share user out of WebDAV",
	Description: "Moves a share user's sign-in out of the file the WebDAV server checks into one it never reads, until the lockout " +
		"ends some minutes from now, as after too many wrong passwords. A lockout that is on already lasts until whichever ends " +
		"later. Nothing happens when the user has no sign-in.",
	Effects: func(in WebDAVLockInput) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "lock-webdav-sign-in", Target: in.User}}
	},
	Run: func(ctx context.Context, env *agent.Env, in WebDAVLockInput) (WebDAVLockResult, error) {
		signInsMu.Lock()
		defer signInsMu.Unlock()
		st, err := loadSignIns(ctx, env.System.Files)
		if err != nil {
			return WebDAVLockResult{}, err
		}
		hash, has := st.active.get(in.User)
		lock, locked := st.locked.get(in.User)
		if !has && !locked {
			return WebDAVLockResult{Result: agent.Unchanged()}, nil
		}
		next := lock
		if has {
			next = lockedSignIn{User: in.User, Hash: hash, Until: lock.Until}
		}
		until := machineNow(ctx, env).Add(time.Duration(in.Minutes) * time.Minute).Truncate(time.Second)
		if !locked || until.After(next.Until) {
			next.Until = until
		}
		if !has && next.Until.Equal(lock.Until) {
			return WebDAVLockResult{Result: agent.Unchanged(), Until: lock.Until}, nil
		}
		st.active, st.locked = st.active.without(in.User), st.locked.with(next)
		res := WebDAVLockResult{Until: next.Until, Result: agent.Changed(system.Effect{
			Type: system.EffectUser, Action: "lock-webdav-sign-in", Target: in.User, Detail: "until " + next.Until.Format(time.RFC3339),
		})}
		if env.Check {
			return res, nil
		}
		return res, st.save(ctx, env)
	},
})

// UnlockWebDAVUser lets a share user locked out of WebDAV back in before
// the lockout ends.
var UnlockWebDAVUser = agent.Register(agent.Def[WebDAVUserName, agent.Result]{
	Name:    "shares.UnlockWebDAVUser",
	Summary: "Let a share user sign in to WebDAV again",
	Description: "Ends a share user's WebDAV lockout before its time: their sign-in goes back to the file the WebDAV server " +
		"checks. Nothing happens when no lockout keeps them out.",
	Effects: func(in WebDAVUserName) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "unlock-webdav-sign-in", Target: in.User}}
	},
	Run: func(ctx context.Context, env *agent.Env, in WebDAVUserName) (agent.Result, error) {
		signInsMu.Lock()
		defer signInsMu.Unlock()
		st, err := loadSignIns(ctx, env.System.Files)
		if err != nil {
			return agent.Result{}, err
		}
		lock, locked := st.locked.get(in.User)
		if !locked {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectUser, Action: "unlock-webdav-sign-in", Target: in.User}
		if env.Check {
			return agent.Changed(effect), nil
		}
		st.locked, st.active = st.locked.without(in.User), st.active.with(in.User, lock.Hash)
		return agent.Changed(effect), st.save(ctx, env)
	},
})

// WebDAVLock is a share user's lockout from WebDAV.
type WebDAVLock struct {
	User  string    `json:"user" doc:"The name the share user signs in with"`
	Until time.Time `json:"until" doc:"When the lockout ends"`
}

// WebDAVReleaseResult says whose WebDAV lockouts ended, and whose go on.
type WebDAVReleaseResult struct {
	agent.Result
	Released []string     `json:"released,omitempty" doc:"The share users let back in, whose lockouts ended"`
	Locked   []WebDAVLock `json:"locked,omitempty" doc:"The lockouts that go on"`
}

// ReleaseWebDAVLocks lets back in the share users whose WebDAV lockouts
// ended, by the server's clock, and says whose go on.
var ReleaseWebDAVLocks = agent.Register(agent.Def[agent.Empty, WebDAVReleaseResult]{
	Name:    "shares.ReleaseWebDAVLocks",
	Summary: "End the WebDAV lockouts whose time is up",
	Description: "Moves the sign-ins of share users whose WebDAV lockouts have ended back to the file the WebDAV server checks, " +
		"and lists the lockouts that go on. Nothing happens when none has ended.",
	Effects: func(agent.Empty) []system.Effect {
		return []system.Effect{{Type: system.EffectUser, Action: "unlock-webdav-sign-in", Target: "share users whose lockouts ended"}}
	},
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (WebDAVReleaseResult, error) {
		signInsMu.Lock()
		defer signInsMu.Unlock()
		st, err := loadSignIns(ctx, env.System.Files)
		if err != nil {
			return WebDAVReleaseResult{}, err
		}
		now := machineNow(ctx, env)
		var res WebDAVReleaseResult
		var effects []system.Effect
		for _, lock := range st.locked {
			if now.Before(lock.Until) {
				res.Locked = append(res.Locked, WebDAVLock{User: lock.User, Until: lock.Until})
				continue
			}
			res.Released = append(res.Released, lock.User)
			effects = append(effects, system.Effect{Type: system.EffectUser, Action: "unlock-webdav-sign-in", Target: lock.User})
			st.locked, st.active = st.locked.without(lock.User), st.active.with(lock.User, lock.Hash)
		}
		if len(effects) == 0 {
			res.Result = agent.Unchanged()
			return res, nil
		}
		res.Result = agent.Changed(effects...)
		if env.Check {
			return res, nil
		}
		return res, st.save(ctx, env)
	},
})

// How the watcher reads the WebDAV server's log.
const (
	// signInPoll is how often it reads what is new.
	signInPoll = 2 * time.Second
	// releaseEvery is how often it asks the server for lockouts that
	// ended, besides when a share user's status says one did.
	releaseEvery = time.Minute
	// signInPage bounds what one read of the journal takes.
	signInPage = 500
	// wrongPasswordCode is what Apache's basic authentication logs a wrong
	// password for a user it knows with.
	wrongPasswordCode = "AH01617"
)

// wrongPasswordLine is a wrong password a share user who has a sign-in
// gave, as the WebDAV server logs it with webdavLogFormat. Names Apache
// doesn't know are logged as AH01618 and never lock anyone out.
var wrongPasswordLine = lazyregexp.New(`^\[auth_basic:error\] ` + wrongPasswordCode + `: user ([a-z][a-z0-9._-]{0,16}): authentication failure for "`)

// parseWrongPassword reads the share user a line of the WebDAV server's
// log says gave a wrong password; false for any other line.
func parseWrongPassword(line string) (string, bool) {
	m := wrongPasswordLine.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// signInWatch locks share users out of WebDAV once they give too many
// wrong passwords, and lets them back in when their lockouts end.
type signInWatch struct {
	m   *Module
	now func() time.Time
	// polling has one poll run at a time, so no two read the same lines.
	polling sync.Mutex

	mu sync.Mutex
	// started says the watcher read where the WebDAV server's log ended,
	// and cursor is where its last read ended, empty until something was
	// logged.
	started bool
	cursor  string
	// wrong are the times of each share user's recent wrong passwords,
	// by name.
	wrong map[string][]time.Time
	// released is when the server was last asked for lockouts that ended.
	released time.Time
	// failingSince is when polls began to fail, and failure why the last
	// one did; zero and nil while they succeed.
	failingSince time.Time
	failure      error
}

func newSignInWatch(m *Module) *signInWatch {
	return &signInWatch{m: m, now: time.Now, wrong: map[string][]time.Time{}}
}

// run watches until ctx ends.
func (w *signInWatch) run(ctx context.Context) {
	// What failed before the module last stopped is no longer news.
	w.noteResult(nil)
	ticker := time.NewTicker(signInPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		err := w.poll(ctx)
		if ctx.Err() != nil {
			return
		}
		w.noteResult(err)
		if err != nil {
			if svc := w.m.services(); svc != nil && svc.Log != nil {
				svc.Log.Debug("watching the WebDAV server's sign-ins", "error", err)
			}
		}
	}
}

// signInWatchGrace is how long polls may fail before the health check
// says so, which rides out the agent restarting.
const signInWatchGrace = time.Minute

// noteResult remembers whether a poll failed, and since when polls fail.
func (w *signInWatch) noteResult(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case err == nil:
		w.failingSince, w.failure = time.Time{}, nil
	case w.failure == nil:
		w.failingSince, w.failure = w.now(), err
	default:
		w.failure = err
	}
}

// healthy is the health check of the WebDAV lockouts: it fails once the
// watcher has failed to read the WebDAV server's log for a while, since
// wrong passwords given over WebDAV then lock nobody out.
func (w *signInWatch) healthy(context.Context, *modules.Services) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failure == nil || w.now().Sub(w.failingSince) < signInWatchGrace {
		return nil
	}
	return fmt.Errorf("wrong passwords given over WebDAV lock nobody out: the WebDAV server's sign-ins can't be watched since %s: %w",
		w.failingSince.UTC().Format(time.RFC3339), w.failure)
}

// poll lets back in the share users whose lockouts ended, reads what the
// WebDAV server logged since it last did, and locks out those who gave
// too many wrong passwords.
func (w *signInWatch) poll(ctx context.Context) error {
	svc := w.m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil {
		return errNoServices
	}
	w.polling.Lock()
	defer w.polling.Unlock()
	now := w.now()
	users := map[string]*store.Object[UserSpec, UserStatus]{}
	locks, ended := false, false
	if err := each(ctx, svc.Store, User, func(o *store.Object[UserSpec, UserStatus]) error {
		users[o.Spec.Name] = o
		if !o.Status.LockedUntil.IsZero() {
			locks = true
			ended = ended || !now.Before(o.Status.LockedUntil)
		}
		return nil
	}); err != nil {
		return err
	}
	served := false
	if err := each(ctx, svc.Store, Share, func(o *store.Object[ShareSpec, ShareStatus]) error {
		served = served || o.Spec.Protocols.WebDAV
		return nil
	}); err != nil {
		return err
	}
	// The server is asked as soon as a status says a lockout ended, and
	// now and then while there could be one a status doesn't show.
	w.mu.Lock()
	due := ended || (served || locks) && now.Sub(w.released) >= releaseEvery
	w.mu.Unlock()
	if due {
		if err := w.release(ctx, svc, users); err != nil {
			return err
		}
	}
	if !served {
		// Without a share over WebDAV there is nothing to watch; reading
		// starts again from where the log ends once there is one.
		w.mu.Lock()
		w.started, w.cursor, w.wrong = false, "", map[string][]time.Time{}
		w.mu.Unlock()
		return nil
	}
	set, err := moduleSettings(ctx, svc.Store)
	if err != nil {
		return err
	}
	attempts, minutes := set.lockout()
	wrong, err := w.read(ctx, svc, now)
	if err != nil {
		return err
	}
	for _, f := range wrong {
		u := users[f.user]
		if u == nil || u.Spec.Disabled || !u.Status.LockedUntil.IsZero() && now.Before(u.Status.LockedUntil) {
			continue
		}
		if n := w.count(f.user, f.at, time.Duration(minutes)*time.Minute); n >= attempts {
			w.lock(ctx, svc, u, minutes, n)
		}
	}
	return nil
}

// wrongPassword is a wrong password the WebDAV server logged.
type wrongPassword struct {
	user string
	at   time.Time
}

// read returns the wrong passwords the WebDAV server logged since the
// last read. The first read finds where the log ends, so what was logged
// before the watcher started counts for nothing.
func (w *signInWatch) read(ctx context.Context, svc *modules.Services, now time.Time) ([]wrongPassword, error) {
	w.mu.Lock()
	started, cursor := w.started, w.cursor
	w.mu.Unlock()
	if !started {
		page, err := agent.ReadJournal.Call(ctx, svc.Agent, agent.ReadJournalInput{Query: system.JournalQuery{
			Units: []string{webdavAppUnit}, Newest: true, Limit: 1,
		}}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		w.mu.Lock()
		w.started = true
		if len(page.Entries) > 0 {
			w.cursor = page.Entries[0].Cursor
		}
		w.mu.Unlock()
		return nil, nil
	}
	var out []wrongPassword
	for range 10 {
		q := system.JournalQuery{Units: []string{webdavAppUnit}, Grep: wrongPasswordCode, After: cursor, Limit: signInPage}
		if cursor == "" {
			q.Since = now.Add(-2 * signInPoll)
		}
		page, err := agent.ReadJournal.Call(ctx, svc.Agent, agent.ReadJournalInput{Query: q}, agent.CallOptions{})
		if err != nil {
			return out, err
		}
		for _, e := range page.Entries {
			if user, ok := parseWrongPassword(e.Message); ok {
				out = append(out, wrongPassword{user: user, at: e.Time})
			}
		}
		if page.Cursor != "" {
			cursor = page.Cursor
			w.mu.Lock()
			w.cursor = cursor
			w.mu.Unlock()
		}
		if len(page.Entries) < signInPage {
			break
		}
	}
	return out, nil
}

// count adds a wrong password of a share user's and says how many they
// gave within the window, forgetting those older.
func (w *signInWatch) count(user string, at time.Time, window time.Duration) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	times := slices.DeleteFunc(append(w.wrong[user], at), func(t time.Time) bool { return at.Sub(t) >= window })
	w.wrong[user] = times
	return len(times)
}

// lock locks a share user out of WebDAV, says so in their status and tells
// people.
func (w *signInWatch) lock(ctx context.Context, svc *modules.Services, u *store.Object[UserSpec, UserStatus], minutes, wrong int) {
	w.mu.Lock()
	delete(w.wrong, u.Spec.Name)
	w.mu.Unlock()
	res, err := LockWebDAVUser.Call(ctx, svc.Agent, WebDAVLockInput{User: u.Spec.Name, Minutes: minutes}, agent.CallOptions{Owner: u.ID})
	if err != nil {
		if svc.Log != nil {
			svc.Log.Warn("locking a share user out of WebDAV", "user", u.Spec.Name, "error", err)
		}
		return
	}
	if res.Until.IsZero() || !res.Changed {
		return
	}
	_ = updateStatus(ctx, svc, User, u.ID, func(st *UserStatus) { st.LockedUntil = res.Until })
	until := res.Until.UTC()
	publish(ctx, svc, events.Event{Type: EventUserLockedOut, Severity: events.SeverityWarning, Subject: u.ID, Kind: User.Name(), Scope: u.Scope,
		Message: fmt.Sprintf("%s gave %d wrong passwords over WebDAV, so they can't sign in until %s.", u.Spec.Name, wrong, until.Format(time.RFC3339))},
		UserLockedOut{User: u.Spec.Name, Protocol: "webdav", WrongPasswords: wrong, Until: until})
}

// release asks the server for the WebDAV lockouts that ended, which lets
// those users back in, and puts their status right: a lockout the server
// ended is over, and one it still keeps lasts until it says.
func (w *signInWatch) release(ctx context.Context, svc *modules.Services, users map[string]*store.Object[UserSpec, UserStatus]) error {
	res, err := ReleaseWebDAVLocks.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.released = w.now()
	w.mu.Unlock()
	for _, u := range users {
		until := time.Time{}
		if i := slices.IndexFunc(res.Locked, func(l WebDAVLock) bool { return l.User == u.Spec.Name }); i >= 0 {
			until = res.Locked[i].Until
		}
		if u.Status.LockedUntil.Equal(until) {
			continue
		}
		if err := updateStatus(ctx, svc, User, u.ID, func(st *UserStatus) { st.LockedUntil = until }); err != nil {
			return err
		}
	}
	return nil
}

// unlockSteps let a share user locked out sign in again at once, over SMB
// and WebDAV.
func unlockSteps(u UserSpec) []agent.Step {
	return []agent.Step{
		ResetSambaLockout.Titled("Let "+u.Name+" sign in over SMB again", SambaUserName{User: unixUser(u.Name)}),
		UnlockWebDAVUser.Titled("Let "+u.Name+" sign in over WebDAV again", WebDAVUserName{User: u.Name}),
	}
}

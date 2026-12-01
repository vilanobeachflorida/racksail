package cpanel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// A live transfer asks WHM's API, signed in with root's API token, for
// the server's accounts and packages, and has pkgacct package each
// account as WHM's own transfers do: start_background_pkgacct writes
// /home/cpmove-<user>.tar.gz at a low priority, outside the account's
// home and its quota, and get_pkgacct_session_state says when it is done
// or failed. SSH then copies the archive into the staging directory, as
// the user signed in as: the archive is root's, in a directory only root
// writes, so no link of an account's is on the way.
//
// The scan stays light, so a server of any size is scanned within the
// scan's time: pkgacct packs each account's settings alone, without its
// home and databases, and the rest is read where it is, over SSH as root
// (home.go): the home's mail settings, automatic replies and .htaccess
// files, du for what the sites and the mail take, and MySQL's own tables
// for the databases list_mysql_databases_and_users says are the
// account's. Each copy has pkgacct package the account whole, or without
// what nothing chosen of it needs, and the data comes out of that.
// Nothing is run there but what reads, so the archives stay in /home,
// each replaced by the next pkgacct of its account, and the plan says so.

// tarRoot is where pkgacct writes the archives.
const tarRoot = "/home"

// scanParallel is how many accounts a scan has pkgacct pack the settings
// of at once, and how many it reads at once on the server.
const scanParallel = 4

// archivePath is where pkgacct writes an account's archive.
func archivePath(user string) string { return tarRoot + "/cpmove-" + user + ".tar.gz" }

// connect opens the WHM API and, for the copies, SSH to the same host,
// with the host key and secret the settings give.
func connect(ctx context.Context, env *source.Env, r source.Reacher) error {
	if env.Reach != source.ReachAPI {
		return source.ConnectReach(ctx, env, r)
	}
	if env.Settings.API == nil {
		return fmt.Errorf("the source has no API settings")
	}
	var err error
	if env.API, err = r.API(ctx, whmSettings(*env.Settings.API)); err != nil {
		return err
	}
	ep, err := sshEndpoint(env.Settings)
	if err != nil {
		return err
	}
	env.Session, err = r.SSH(ctx, ep)
	return err
}

// whmSettings are the API settings WHM is asked with: WHM takes its
// tokens as "whm <user>:<token>", root's when the settings leave the
// header as it comes, and has its functions below json-api/, which the
// URL may name already, as cPanel's own examples do.
func whmSettings(s source.APISettings) source.APISettings {
	if (s.Header == "" || strings.EqualFold(s.Header, "Authorization")) && (s.Prefix == "" || strings.EqualFold(strings.TrimSpace(s.Prefix), "Bearer")) {
		s.Header, s.Prefix = "Authorization", "whm root:"
	}
	if u, err := url.Parse(s.URL); err == nil {
		p, named := strings.TrimRight(u.Path, "/"), false
		for p == "/json-api" || strings.HasSuffix(p, "/json-api") {
			p, named = strings.TrimRight(strings.TrimSuffix(p, "json-api"), "/"), true
		}
		if named {
			u.Path = p + "/"
			s.URL = u.String()
		}
	}
	return s
}

// sshEndpoint is how the server is read and the archives copied: SSH to
// the API's host, as the fields say.
func sshEndpoint(s source.Settings) (*hooks.SSHEndpoint, error) {
	u, err := url.Parse(s.API.URL)
	if err != nil {
		return nil, err
	}
	ep := &hooks.SSHEndpoint{Host: u.Hostname(), User: "root", HostKey: s.Options[fieldHostKey]}
	if p := s.Options[fieldPort]; p != "" {
		ep.Port, _ = strconv.Atoi(p)
	}
	if u := s.Options[fieldUser]; u != "" {
		ep.User = u
	}
	switch {
	case s.Options[fieldKey] != "":
		ep.Key = source.OptionSecret(fieldKey)
	case s.Options[fieldPass] != "":
		ep.Password = source.OptionSecret(fieldPass)
	default:
		return nil, fmt.Errorf("the source has no SSH password or key to copy the archives with")
	}
	return ep, nil
}

// live is the WHM API and SSH session of a live transfer.
type live struct {
	api     *source.APIClient
	session *remote.Session
	// noState says WHM doesn't answer get_pkgacct_session_state, as
	// versions older than it don't, so pkgacct's log alone tells.
	noState atomic.Bool
}

func newLive(env source.Env) *live {
	return &live{api: env.API, session: env.Session}
}

// Waiting on pkgacct: how often it is asked after, for how long at most,
// and, on a WHM that can't say how a session stands, how long it may
// print and write nothing before it is taken to have stopped. It is
// asked after sooner at first, as packing an account's settings alone
// takes seconds. Tests shorten them.
var (
	pollEvery  = 5 * time.Second
	pollFor    = 12 * time.Hour
	stallAfter = 30 * time.Minute
)

// ErrBackup says pkgacct couldn't make an account's archive.
var ErrBackup = errors.New("pkgacct didn't make the account's archive")

// whmMeta is the part of every WHM API 1 answer that says how it went.
type whmMeta struct {
	Metadata struct {
		Result  int    `json:"result"`
		Reason  string `json:"reason"`
		Version int    `json:"version"`
	} `json:"metadata"`
}

// refusal is a WHM API 1 answer that says the function failed, or that
// WHM has no such function.
type refusal struct{ fn, reason string }

func (r *refusal) Error() string { return "WHM refused " + r.fn + ": " + r.reason }

// whm asks a WHM API 1 function and decodes its data into v.
func (l *live) whm(ctx context.Context, fn string, query url.Values, v any) error {
	q := url.Values{"api.version": {"1"}}
	for k, vs := range query {
		q[k] = vs
	}
	raw, err := l.api.Get(ctx, "json-api/"+fn, q, 0)
	if err != nil {
		return err
	}
	return decodeWHM(fn, raw, v)
}

// decodeWHM reads a WHM API 1 answer, its data into v.
func decodeWHM(fn string, raw []byte, v any) error {
	var meta whmMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return fmt.Errorf("WHM answered %s with what isn't its JSON: %w", fn, err)
	}
	if meta.Metadata.Result != 1 {
		return &refusal{fn: fn, reason: oneLine(meta.Metadata.Reason, 300)}
	}
	var data struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &data); err != nil || v == nil {
		return err
	}
	if err := json.Unmarshal(data.Data, v); err != nil {
		return fmt.Errorf("WHM answered %s with data that isn't as expected: %w", fn, err)
	}
	return nil
}

// whmAccount is an account as listaccts lists it.
type whmAccount struct {
	User string `json:"user"`
}

// whmPackage is a package as listpkgs lists it.
type whmPackage struct {
	Name     string `json:"name"`
	Quota    any    `json:"QUOTA"`
	MaxPOP   any    `json:"MAXPOP"`
	MaxSQL   any    `json:"MAXSQL"`
	MaxSub   any    `json:"MAXSUB"`
	MaxAddon any    `json:"MAXADDON"`
}

// maxLimit is past any limit a server could reach, a quota of 8 EiB in
// MiB among them, so a quota in bytes stays in range.
const maxLimit = 1 << 43

// limit reads one of a package's limits, which WHM gives as a number or
// as a string, unlimited among them: 0 for none, as for one past
// maxLimit.
func limit(v any) int64 {
	var n int64
	switch x := v.(type) {
	case float64:
		if x >= 0 && x < maxLimit {
			n = int64(x)
		}
	case string:
		n, _ = strconv.ParseInt(strings.TrimSpace(x), 10, 64)
	}
	if n < 0 || n >= maxLimit {
		return 0
	}
	return n
}

// planOf is the plan a package comes over as, when it has a name.
func planOf(p whmPackage) (planInfo, bool) {
	if strings.TrimSpace(p.Name) == "" {
		return planInfo{}, false
	}
	limits := map[string]int64{"MAXPOP": limit(p.MaxPOP), "MAXSQL": limit(p.MaxSQL), "MAXSUB": limit(p.MaxSub), "MAXADDON": limit(p.MaxAddon)}
	return planInfo{name: p.Name, limits: planLimits(limits, limit(p.Quota)<<20)}, true
}

// loadLive lists the server's accounts and packages and finds each
// account's settings: a scan has pkgacct pack them and copies them into
// the staging directory, where they stay for the copies' transfers to be
// worked out from; an account whose settings can't be had is left out,
// and the plan says why. Otherwise they are read as the scan left them.
// Either way the account's home and databases are read on the server.
func (im *Importer) loadLive(ctx context.Context, scan bool) error {
	l := newLive(im.env)
	im.live = l
	var ver struct {
		Version string `json:"version"`
	}
	if err := l.whm(ctx, "version", nil, &ver); err != nil {
		return err
	}
	im.server.version = ver.Version
	var host struct {
		Hostname string `json:"hostname"`
	}
	if err := l.whm(ctx, "gethostname", nil, &host); err == nil {
		im.server.hostname = host.Hostname
	}
	var accts struct {
		Acct []whmAccount `json:"acct"`
	}
	if err := l.whm(ctx, "listaccts", nil, &accts); err != nil {
		return err
	}
	var pkgs struct {
		Pkg []whmPackage `json:"pkg"`
	}
	im.server.plans = nil
	if err := l.whm(ctx, "listpkgs", nil, &pkgs); err == nil {
		for _, p := range pkgs.Pkg {
			if plan, ok := planOf(p); ok {
				im.server.plans = append(im.server.plans, plan)
			}
		}
	}
	var users []string
	for _, a := range accts.Acct {
		if validUser(a.User) && !slices.Contains(users, a.User) {
			users = append(users, a.User)
		}
	}
	slices.Sort(users)
	if len(users) == 0 {
		return fmt.Errorf("WHM lists no accounts this token may see")
	}
	failed := make([]error, len(users))
	if scan {
		// pkgacct packs a few accounts' settings at once, each session
		// mostly waiting on the next time it is asked after.
		var wg sync.WaitGroup
		slots := make(chan struct{}, scanParallel)
		for i, user := range users {
			wg.Go(func() {
				select {
				case slots <- struct{}{}:
				case <-ctx.Done():
					return
				}
				defer func() { <-slots }()
				failed[i] = im.copySettings(ctx, user, im.scratch()+"/"+user+".tar.gz")
			})
		}
		wg.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	for i, user := range users {
		dest := im.scratch() + "/" + user + ".tar.gz"
		if failed[i] != nil {
			im.notes.add("", "%s doesn't come over: %v; scan again once that is seen to", user, failed[i])
			continue
		}
		ar, err := l.session.Archive(dest)
		if err != nil {
			return err
		}
		p, err := livePack(ctx, ar, user)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// An account the scan left out has no settings to read, and
			// what is chosen of one whose settings can't be read now is
			// refused by the transfers.
			if scan {
				im.notes.add("", "%s doesn't come over: %v; scan again once that is seen to", user, err)
			}
			continue
		}
		// The home is read on the server, and the archives the copies
		// make keep it in homedir.tar, as pkgacct packs it.
		p.session, p.homeTar = l.session, true
		im.packs = append(im.packs, p)
	}
	if len(im.packs) == 0 {
		if scan {
			return fmt.Errorf("no account's settings could be had: %s", im.notes.list[0].Message)
		}
		return fmt.Errorf("the scan read no account's settings; scan again")
	}
	if scan {
		im.notes.add("", "pkgacct leaves each account's archive on the old server as /home/cpmove-<account>.tar.gz, which each copy of the data replaces with a new one; delete them there once the migration is finished")
	}
	return nil
}

// copySettings has pkgacct pack an account's settings alone and copies
// them to dest.
func (im *Importer) copySettings(ctx context.Context, user, dest string) error {
	size, err := im.live.pkgacct(ctx, user, packing{})
	if err != nil {
		return err
	}
	room := int64(remote.MaxExtractBytes)
	if im.env.Room != nil {
		if room = im.env.Room(ctx); size > room {
			return fmt.Errorf("its settings take %s, and the staging directory's disk has room for %s", sizeText(size), sizeText(room))
		}
	}
	_, err = im.live.fetch(ctx, user, dest, im.env.BandwidthKiB, max(room, 1))
	return err
}

// livePack is the account's archive pkgacct made, as it lays it out:
// below cpmove-<user>/.
func livePack(ctx context.Context, ar *remote.Archive, user string) (*pack, error) {
	entries, truncated, err := ar.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("its archive can't be read: %w", err)
	}
	found := findPacks(entries, truncated)
	if len(found) != 1 || found[0].user != user || found[0].top != liveID(user) {
		return nil, fmt.Errorf("its archive isn't the %s archive pkgacct makes", liveID(user))
	}
	p := found[0]
	p.ar, p.truncated, p.from = ar, truncated, liveID(user)
	return p, nil
}

// packing is what an archive pkgacct makes holds besides the account's
// settings: its home directory and its databases.
type packing struct{ home, databases bool }

// whole is an account's archive with everything in it.
var whole = packing{home: true, databases: true}

// Session states, as get_pkgacct_session_state says them.
const (
	stateRunning   = "RUNNING"
	stateCompleted = "COMPLETED"
	stateFailed    = "FAILED"
)

// pkgacct has pkgacct make an account's archive, with what given, waits
// until WHM says it is done, and says how large the archive is.
func (l *live) pkgacct(ctx context.Context, user string, what packing) (int64, error) {
	var started struct {
		SessionID string `json:"session_id"`
	}
	q := url.Values{"user": {user}, "tarroot": {tarRoot}, "compressionsetting": {"compress"}, "low_priority": {"1"},
		"serialized_output": {"1"}, "skiplogs": {"1"}, "skipbwdata": {"1"}}
	if !what.home {
		q.Set("skiphomedir", "1")
	}
	if !what.databases {
		q.Set("skipacctdb", "1")
	}
	if err := l.whm(ctx, "start_background_pkgacct", q, &started); err != nil {
		return 0, fmt.Errorf("%w: %v", ErrBackup, err)
	}
	id := started.SessionID
	if id == "" || len(id) > 256 {
		return 0, fmt.Errorf("%w: WHM didn't say which session makes it", ErrBackup)
	}
	deadline := time.Now().Add(pollFor)
	wait := min(time.Second, pollEvery)
	quiet, lastLen, lastSize := time.Now(), -1, int64(-1)
	for {
		state, err := l.state(ctx, id)
		switch {
		case err == nil && state == stateCompleted:
			return l.made(ctx, user)
		case err == nil && state == stateFailed:
			return 0, fmt.Errorf("%w: pkgacct failed%s", ErrBackup, l.lastLine(ctx, id))
		case err == nil && state == stateRunning:
		default:
			// A WHM that doesn't say how the session stands: its log says
			// when pkgacct is done, and what it writes that it is still at
			// it, as it prints nothing while it packs a large home.
			var res struct {
				Log string `json:"log"`
			}
			if err := l.whm(ctx, "fetch_pkgacct_master_log", url.Values{"session_id": {id}}, &res); err != nil {
				return 0, fmt.Errorf("%w: %v", ErrBackup, err)
			}
			st := ParsePkgacctLog(res.Log)
			if st.Done {
				return l.made(ctx, user)
			}
			switch {
			case len(res.Log) != lastLen:
				lastLen, quiet = len(res.Log), time.Now()
			case time.Since(quiet) > stallAfter:
				size, err := l.written(ctx, user)
				if err != nil {
					return 0, fmt.Errorf("checking over SSH what pkgacct wrote of %s's archive: %w", user, err)
				}
				if size == lastSize {
					return 0, fmt.Errorf("%w: pkgacct stopped after %q", ErrBackup, st.Last)
				}
				lastSize, quiet = size, time.Now()
			}
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("%w: pkgacct wasn't done after %s", ErrBackup, pollFor)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, pollEvery)
	}
}

// state asks WHM how a pkgacct session stands; an error when it can't
// say, for a WHM without get_pkgacct_session_state among them, which
// isn't asked again.
func (l *live) state(ctx context.Context, id string) (string, error) {
	if l.noState.Load() {
		return "", errors.ErrUnsupported
	}
	var res struct {
		State string `json:"state"`
	}
	err := l.whm(ctx, "get_pkgacct_session_state", url.Values{"session_id": {id}}, &res)
	var refused *refusal
	if errors.As(err, &refused) {
		l.noState.Store(true)
	}
	if err != nil {
		return "", err
	}
	return strings.ToUpper(strings.TrimSpace(res.State)), nil
}

// lastLine is the last line a session's log has, to say where a pkgacct
// that failed stopped: `: after "<line>"`, or nothing when the log can't
// be read.
func (l *live) lastLine(ctx context.Context, id string) string {
	var res struct {
		Log string `json:"log"`
	}
	if err := l.whm(ctx, "fetch_pkgacct_master_log", url.Values{"session_id": {id}}, &res); err != nil {
		return ""
	}
	if last := ParsePkgacctLog(res.Log).Last; last != "" {
		return fmt.Sprintf(" after %q", last)
	}
	return ""
}

// made is the size of the archive pkgacct finished, which it must have
// left.
func (l *live) made(ctx context.Context, user string) (int64, error) {
	size, err := l.size(ctx, archivePath(user))
	if err != nil {
		return 0, err
	}
	if size <= 0 {
		return 0, fmt.Errorf("%w: pkgacct finished without leaving %s", ErrBackup, archivePath(user))
	}
	return size, nil
}

// size is a file's size on the server, as du prints it; 0 for one that
// isn't there.
func (l *live) size(ctx context.Context, p string) (int64, error) {
	out, err := l.session.Output(ctx, "/usr/bin/du", "-sb", p)
	if err != nil {
		var exit *remote.ExitError
		if errors.As(err, &exit) {
			return 0, nil
		}
		return 0, err
	}
	return source.ParseDu(out)[p], nil
}

// written is how much pkgacct has written of an account's archive: its
// working directory and the archive itself, of which either may not be
// there yet or any more.
func (l *live) written(ctx context.Context, user string) (int64, error) {
	work := tarRoot + "/cpmove-" + user
	res, err := l.session.Run(ctx, "/usr/bin/du", "-sb", work, archivePath(user))
	if err != nil {
		return 0, err
	}
	var n int64
	for _, size := range source.ParseDu(res.Stdout) {
		n += size
	}
	return n, nil
}

// fetch copies an account's archive over SSH into dest, at no more than
// bandwidthKiB a second when it isn't zero, writing no more than maxBytes,
// in case the archive grew since pkgacct said how large it is.
func (l *live) fetch(ctx context.Context, user, dest string, bandwidthKiB int, maxBytes int64) (remote.PullStats, error) {
	stats, err := l.session.PullFile(ctx, "", archivePath(user), dest, bandwidthKiB, maxBytes)
	if err != nil {
		return stats, fmt.Errorf("copying %s's archive over SSH: %w", user, err)
	}
	return stats, nil
}

package cpanel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// A live transfer asks WHM's API, signed in with an API token, for the
// server's accounts and packages and has pkgacct package each account,
// through cPanel's own full backup of it into its home. SSH then copies
// each archive into the staging directory, read as the account's own
// user, so a link the account made there leads nowhere it couldn't read
// anyway; nothing else is run there, and the server changes no more than
// the backup each copy makes in the account's home.

// connect opens the WHM API and, for the copies, SSH to the same host,
// with the host key and secret the settings give.
func connect(ctx context.Context, env *source.Env, r source.Reacher) error {
	if env.Reach != source.ReachAPI {
		return source.ConnectReach(ctx, env, r)
	}
	if env.Settings.API == nil {
		return fmt.Errorf("the source has no API settings")
	}
	api := *env.Settings.API
	// WHM takes its tokens as "whm <user>:<token>"; a prefix left as the
	// default signs in as root.
	if strings.EqualFold(api.Header, "Authorization") && (api.Prefix == "" || api.Prefix == "Bearer ") {
		api.Prefix = "whm root:"
	}
	var err error
	if env.API, err = r.API(ctx, api); err != nil {
		return err
	}
	ep, err := sshEndpoint(env.Settings)
	if err != nil {
		return err
	}
	env.Session, err = r.SSH(ctx, ep)
	return err
}

// sshEndpoint is how the archives are copied: SSH to the API's host, as
// the fields say.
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
	staging string
	// homes are the accounts' homes, by name, as WHM lists them.
	homes map[string]string
}

func newLive(env source.Env) *live {
	return &live{api: env.API, session: env.Session, staging: remote.StagingDir(env.Migration), homes: map[string]string{}}
}

// Waiting on pkgacct: how often the backups are looked at, and for how
// long at most. Tests shorten them.
var (
	pollEvery = 5 * time.Second
	pollFor   = 6 * time.Hour
)

// ErrBackup says pkgacct couldn't make an account's archive.
var ErrBackup = errors.New("cPanel didn't make the account's backup")

// whmMeta is the part of every WHM API 1 answer that says how it went.
type whmMeta struct {
	Metadata struct {
		Result  int    `json:"result"`
		Reason  string `json:"reason"`
		Version int    `json:"version"`
	} `json:"metadata"`
}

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
	var meta whmMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return fmt.Errorf("WHM answered %s with what isn't its JSON: %w", fn, err)
	}
	if meta.Metadata.Result != 1 {
		return fmt.Errorf("WHM refused %s: %s", fn, oneLine(meta.Metadata.Reason, 300))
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

// uapi calls a cPanel UAPI function as an account, through WHM's cpanel
// function, and decodes its data into v.
func (l *live) uapi(ctx context.Context, user, module, fn string, v any) error {
	q := url.Values{
		"cpanel_jsonapi_user": {user}, "cpanel_jsonapi_apiversion": {"3"},
		"cpanel_jsonapi_module": {module}, "cpanel_jsonapi_func": {fn},
	}
	raw, err := l.api.Get(ctx, "json-api/cpanel", q, 0)
	if err != nil {
		return err
	}
	var res struct {
		Result struct {
			Status int             `json:"status"`
			Errors []string        `json:"errors"`
			Data   json.RawMessage `json:"data"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return fmt.Errorf("cPanel answered %s::%s with what isn't its JSON: %w", module, fn, err)
	}
	if res.Result.Status != 1 {
		return fmt.Errorf("cPanel refused %s::%s for %s: %s", module, fn, user, oneLine(strings.Join(res.Result.Errors, "; "), 300))
	}
	if v == nil || len(res.Result.Data) == 0 {
		return nil
	}
	return json.Unmarshal(res.Result.Data, v)
}

// whmAccount is an account as listaccts lists it.
type whmAccount struct {
	User      string          `json:"user"`
	Domain    string          `json:"domain"`
	Email     string          `json:"email"`
	Plan      string          `json:"plan"`
	Partition string          `json:"partition"`
	Suspended json.RawMessage `json:"suspended"`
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

// limit reads one of a package's limits, which WHM gives as a number or
// as a string, unlimited among them.
func limit(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	}
	return 0
}

// loadLive lists the server's accounts and packages and has each
// account's archive made and copied, for the scan; Transfers reads them
// as the scan left them.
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
	if err := l.whm(ctx, "listpkgs", nil, &pkgs); err == nil {
		for _, p := range pkgs.Pkg {
			if strings.TrimSpace(p.Name) == "" {
				continue
			}
			limits := map[string]int64{"MAXPOP": limit(p.MaxPOP), "MAXSQL": limit(p.MaxSQL), "MAXSUB": limit(p.MaxSub), "MAXADDON": limit(p.MaxAddon)}
			im.server.plans = append(im.server.plans, planInfo{name: p.Name, limits: planLimits(limits, limit(p.Quota)<<20)})
		}
	}
	slices.SortFunc(accts.Acct, func(a, b whmAccount) int { return strings.Compare(a.User, b.User) })
	for _, a := range accts.Acct {
		if !validUser(a.User) {
			continue
		}
		part := strings.Trim(a.Partition, "/")
		if part == "" || strings.Contains(part, "..") {
			part = "home"
		}
		l.homes[a.User] = "/" + part + "/" + a.User
		p := &pack{user: a.User, from: liveID(a.User)}
		im.packs = append(im.packs, p)
	}
	if len(im.packs) == 0 {
		return fmt.Errorf("WHM lists no accounts this token may see")
	}
	for _, p := range im.packs {
		dest := im.scratch() + "/" + p.user + ".tar.gz"
		ar, err := l.session.Archive(dest)
		if err != nil {
			return err
		}
		// What comes over, and from where in each archive, is what the
		// scan read, so Transfers reads the archives the scan copied; a
		// scan copies them anew.
		entries, truncated, err := ar.List(ctx)
		if scan || err != nil {
			file, err := l.backup(ctx, p.user)
			if err != nil {
				return err
			}
			if _, err := l.fetch(ctx, p.user, file, dest); err != nil {
				return err
			}
			if entries, truncated, err = ar.List(ctx); err != nil {
				return fmt.Errorf("reading %s's backup: %w", p.user, err)
			}
		}
		found := findPacks(entries)
		if len(found) != 1 || found[0].user != p.user {
			return fmt.Errorf("%s's backup isn't the account's cpmove archive", p.user)
		}
		p.top, p.entries, p.homeTar, p.ar, p.truncated, p.listed = found[0].top, found[0].entries, found[0].homeTar, ar, truncated, true
	}
	return nil
}

// backupName is the name of a full backup cPanel writes into an
// account's home: backup-<month>.<day>.<year>_<hour>-<minute>-<second>_<user>.tar.gz.
var backupName = regexp.MustCompile(`^backup-([0-9]{1,2})\.([0-9]{1,2})\.([0-9]{4})_([0-9]{2})-([0-9]{2})-([0-9]{2})_([a-z][a-z0-9_-]{0,31})\.tar\.gz$`)

// backupTime is when a backup's name says it was made.
func backupTime(name string) (time.Time, string, bool) {
	m := backupName.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, "", false
	}
	n := make([]int, 6)
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	t := time.Date(n[2], time.Month(n[0]), n[1], n[3], n[4], n[5], 0, time.UTC)
	return t, m[7], true
}

// backup has pkgacct make the account's archive, through cPanel's full
// backup into its home, and waits until it is whole: listed by cPanel,
// and the same size twice in a row. It returns the archive's path.
func (l *live) backup(ctx context.Context, user string) (string, error) {
	before, err := l.backups(ctx, user)
	if err != nil {
		return "", err
	}
	if err := l.uapi(ctx, user, "Backup", "fullbackup_to_homedir", nil); err != nil {
		return "", fmt.Errorf("%w: %v", ErrBackup, err)
	}
	deadline := time.Now().Add(pollFor)
	last := int64(-1)
	for {
		names, err := l.backups(ctx, user)
		if err != nil {
			return "", err
		}
		if name := newest(names, before); name != "" {
			p := path.Join(l.home(user), name)
			size, err := l.size(ctx, p)
			if err != nil {
				return "", err
			}
			if size > 0 && size == last {
				return p, nil
			}
			last = size
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("%w: %s's backup wasn't done after %s", ErrBackup, user, pollFor)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// home is an account's home directory on the server.
func (l *live) home(user string) string {
	if h, ok := l.homes[user]; ok {
		return h
	}
	return "/home/" + user
}

// backups lists the full backups in an account's home, as cPanel lists
// them: their names, or objects that name them.
func (l *live) backups(ctx context.Context, user string) ([]string, error) {
	var raw []json.RawMessage
	if err := l.uapi(ctx, user, "Backup", "list_backups", &raw); err != nil {
		return nil, err
	}
	var out []string
	for _, r := range raw {
		var name string
		if json.Unmarshal(r, &name) != nil {
			var obj struct {
				File string `json:"file"`
				Name string `json:"name"`
			}
			if json.Unmarshal(r, &obj) != nil {
				continue
			}
			name = obj.File
			if name == "" {
				name = obj.Name
			}
		}
		name = path.Base(name)
		if _, owner, ok := backupTime(name); ok && owner == user {
			out = append(out, name)
		}
	}
	return out, nil
}

// newest is the newest backup of names that wasn't there before.
func newest(names, before []string) string {
	best, bestAt := "", time.Time{}
	for _, n := range names {
		if slices.Contains(before, n) {
			continue
		}
		if at, _, ok := backupTime(n); ok && !at.Before(bestAt) {
			best, bestAt = n, at
		}
	}
	return best
}

// size is a file's size on the server, as du prints it.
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

// fetch copies an account's archive over SSH into dest, read as the
// account's user when the session signs in as root.
func (l *live) fetch(ctx context.Context, user, file, dest string) (remote.PullStats, error) {
	as := ""
	if l.session.User() == "root" {
		as = user
	}
	stats, err := l.session.PullFile(ctx, as, file, dest, 0)
	if err != nil {
		return stats, fmt.Errorf("copying %s's backup over SSH: %w", user, err)
	}
	return stats, nil
}

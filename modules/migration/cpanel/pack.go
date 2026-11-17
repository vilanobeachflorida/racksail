package cpanel

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// pack is one account's cpmove archive as pkgacct writes it, below its
// top directory, cpmove-<user>/ or backup-<date>_<user>/:
//
//	cp/<user>              the account's settings: domains, plan, limits, contact
//	userdata/main          its domains: main, addon, parked and subdomains
//	userdata/<domain>      each virtual host: aliases, document root, PHP version
//	homedir.tar, homedir/  the home directory, as a tar or as it is
//	  etc/<domain>/        each mail domain's passwd, shadow and quota
//	  mail/<domain>/<box>/ each mailbox's Maildir
//	  .autorespond/        automatic replies and their settings
//	mysql/<db>.sql         each database's dump, with <db>.create
//	mysql.sql              the database users and their grants, with hashes
//	dnszones/<domain>.db   the zones
//	va/<domain>            forwarders and the catch-all
//	sslcerts/, sslkeys/    certificates and their keys
//	cron/<user>            the crontab
//	proftpdpasswd          the FTP accounts, with hashes
//	quota, version         the disk quota in MiB and pkgacct's version
type pack struct {
	user string
	top  string
	ar   *remote.Archive
	// from names the archive for archive transfers: "" for the one the
	// source was reached by, or the ID of the transfer that keeps it.
	from    string
	entries map[string]remote.ArchiveEntry
	listed  bool
	// homeTar says the home is homedir.tar, which the scan takes out and
	// opens as home to read what it holds.
	homeTar     bool
	home        *remote.Archive
	homeEntries map[string]remote.ArchiveEntry
	// truncated and homeTruncated say a listing stopped short, so sizes
	// and what was found may be short too.
	truncated, homeTruncated bool
}

// maxReadSmall bounds the settings files a scan reads; maxReadHead is how
// much of a dump tells its engine.
const (
	maxReadSmall = 4 << 20
	maxReadHead  = 1024
)

// member is the path in the archive of a file below the top directory.
func (p *pack) member(name string) string {
	if p.top == "" {
		return name
	}
	return p.top + "/" + name
}

// homeMember is the path of a file of the home directory: in homedir.tar
// when the archive keeps one, or below homedir/ otherwise.
func (p *pack) homeMember(rel string) string {
	if p.homeTar {
		return rel
	}
	return p.member(path.Join("homedir", rel))
}

// findPacks finds the accounts an archive holds by their cp/<user> files:
// a cpmove archive holds one below its top directory, and an archive of
// several cpmove directories one below each.
func findPacks(entries []remote.ArchiveEntry) []*pack {
	byTop := map[string]*pack{}
	var tops []string
	for _, e := range entries {
		if e.Type != remote.EntryFile {
			continue
		}
		parts := strings.Split(e.Name, "/")
		var top, user string
		switch {
		case len(parts) == 3 && parts[1] == "cp":
			top, user = parts[0], parts[2]
		case len(parts) == 2 && parts[0] == "cp":
			user = parts[1]
		default:
			continue
		}
		if !validUser(user) {
			continue
		}
		if _, ok := byTop[top]; !ok {
			byTop[top] = &pack{user: user, top: top, entries: map[string]remote.ArchiveEntry{}}
			tops = append(tops, top)
		}
	}
	for _, e := range entries {
		for _, top := range tops {
			p := byTop[top]
			rel := e.Name
			if top != "" {
				var ok bool
				if rel, ok = strings.CutPrefix(e.Name, top+"/"); !ok {
					continue
				}
			}
			p.entries[rel] = e
			if rel == "homedir.tar" && e.Type == remote.EntryFile {
				p.homeTar = true
			}
		}
	}
	slices.Sort(tops)
	out := make([]*pack, len(tops))
	for i, top := range tops {
		out[i] = byTop[top]
		out[i].listed = true
	}
	return out
}

// validUser is a cPanel account's name: small letters and digits,
// starting with a letter, up to 16 characters, as cPanel allows them
// (and a few more, for older servers).
func validUser(s string) bool {
	if s == "" || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

// names lists the files below dir in the archive, by their names in it.
func (p *pack) names(dir string) []string {
	var out []string
	for rel, e := range p.entries {
		if e.Type == remote.EntryFile && path.Dir(rel) == dir {
			out = append(out, path.Base(rel))
		}
	}
	slices.Sort(out)
	return out
}

// homeNames lists the files and directories directly below dir of the
// home.
func (p *pack) homeNames(dir string, typ string) []string {
	var out []string
	add := func(rel string, e remote.ArchiveEntry) {
		if e.Type == typ && path.Dir(rel) == dir && !slices.Contains(out, path.Base(rel)) {
			out = append(out, path.Base(rel))
		}
	}
	if p.homeTar {
		for rel, e := range p.homeEntries {
			add(rel, e)
		}
	} else {
		for rel, e := range p.entries {
			if r, ok := strings.CutPrefix(rel, "homedir/"); ok {
				add(r, e)
			}
		}
	}
	// A tar names the directories its files are in only when it was made
	// with them; their files say they are there all the same.
	if typ == remote.EntryDir {
		walk := func(rel string) {
			for d := path.Dir(rel); d != "." && d != "/"; d = path.Dir(d) {
				if path.Dir(d) == dir && !slices.Contains(out, path.Base(d)) {
					out = append(out, path.Base(d))
				}
			}
		}
		if p.homeTar {
			for rel := range p.homeEntries {
				walk(rel)
			}
		} else {
			for rel := range p.entries {
				if r, ok := strings.CutPrefix(rel, "homedir/"); ok {
					walk(r)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

// homeSize adds up the sizes of the home's files below dir.
func (p *pack) homeSize(dir string) int64 {
	var n int64
	prefix := dir + "/"
	if p.homeTar {
		for rel, e := range p.homeEntries {
			if strings.HasPrefix(rel, prefix) {
				n += e.Size
			}
		}
		return n
	}
	prefix = "homedir/" + prefix
	for rel, e := range p.entries {
		if strings.HasPrefix(rel, prefix) {
			n += e.Size
		}
	}
	return n
}

// read reads files below the top directory, by their names there.
func (p *pack) read(ctx context.Context, max int64, names ...string) (map[string][]byte, error) {
	if len(names) == 0 {
		return map[string][]byte{}, nil
	}
	members := make([]string, len(names))
	for i, n := range names {
		members[i] = p.member(n)
	}
	got, err := p.ar.ReadFiles(ctx, max, members...)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for i, n := range names {
		if data, ok := got[members[i]]; ok {
			out[n] = data
		}
	}
	return out, nil
}

// readHome reads files of the home directory, by their paths in it.
func (p *pack) readHome(ctx context.Context, names ...string) (map[string][]byte, error) {
	if !p.homeTar {
		rel := make([]string, len(names))
		for i, n := range names {
			rel[i] = path.Join("homedir", n)
		}
		got, err := p.read(ctx, maxReadSmall, rel...)
		if err != nil {
			return nil, err
		}
		out := map[string][]byte{}
		for i, n := range names {
			if data, ok := got[rel[i]]; ok {
				out[n] = data
			}
		}
		return out, nil
	}
	if p.home == nil || len(names) == 0 {
		return map[string][]byte{}, nil
	}
	return p.home.ReadFiles(ctx, maxReadSmall, names...)
}

// openHome takes homedir.tar out of the archive into the staging
// directory and opens it, so the scan reads the mail settings and the
// automatic replies the home holds.
func (p *pack) openHome(ctx context.Context, dir string) error {
	if !p.homeTar || p.home != nil {
		return nil
	}
	dest := dir + "/" + p.user + "-homedir.tar"
	stats, err := p.ar.Extract(ctx, []remote.ExtractMember{{Path: p.member("homedir.tar"), Dest: dest}}, remote.MaxExtractBytes)
	if err != nil {
		return fmt.Errorf("taking %s's homedir.tar out of the archive: %w", p.user, err)
	}
	if len(stats) == 0 || !stats[0].Found {
		return fmt.Errorf("the archive has no homedir.tar for %s", p.user)
	}
	home, err := p.ar.Open(dest)
	if err != nil {
		return err
	}
	entries, truncated, err := home.List(ctx)
	if err != nil {
		return fmt.Errorf("listing %s's homedir.tar: %w", p.user, err)
	}
	p.home, p.homeEntries = home, map[string]remote.ArchiveEntry{}
	for _, e := range entries {
		p.homeEntries[e.Name] = e
	}
	if truncated {
		p.homeTruncated = true
	}
	return nil
}

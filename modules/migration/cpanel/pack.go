package cpanel

import (
	"context"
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
//	  mail/<domain>/<box>/ each mailbox's Maildir, and mail/ the account's own
//	  .autorespond/        automatic replies and their settings
//	mysql/<db>.sql         each database's dump, with <db>.create
//	mysql.sql              the database users and their grants, with hashes
//	dnszones/<domain>.db   the zones
//	va/, vad/, vf/         each domain's forwarders, domain forwarders and filters
//	sslcerts/, sslkeys/    certificates and their keys
//	cron/<user>            the crontab
//	proftpdpasswd          the FTP accounts, with hashes
//	shadow, homedir_paths  the account's own password hash and home
//	quota, version         the disk quota and pkgacct's version
type pack struct {
	user string
	top  string
	ar   *remote.Archive
	// from names the archive for archive transfers: "" for the one the
	// source was reached by, or the ID of the transfer that keeps it.
	from    string
	entries map[string]remote.ArchiveEntry
	// homeTar says the home is homedir.tar, which is read within the
	// archive as it streams by, never taken out to be read.
	homeTar     bool
	home        *remote.Archive
	homeEntries map[string]remote.ArchiveEntry
	homeListed  bool
	// truncated and homeTruncated say a listing stopped short, so sizes
	// and what was found may be short too.
	truncated, homeTruncated bool
	// size is the archive's size, for the room its copy takes.
	size int64
}

// Limits of what is read of an archive's files: the settings, of which
// one larger is read that far and the plan says so, the start of a dump,
// which tells what made it, and .htaccess files, as the other sources
// read them.
const (
	maxSettings = 8 << 20
	maxHead     = 4096
	maxHtaccess = 256 << 10
)

// member is the path in the archive of a file below the top directory.
func (p *pack) member(name string) string {
	if p.top == "" {
		return name
	}
	return p.top + "/" + name
}

// homeMember is the path of a file of the home directory in what the home
// is read from: homedir.tar when the archive keeps one, the archive below
// homedir/ otherwise.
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

// file reports whether the archive has a file below the top directory.
func (p *pack) file(name string) (remote.ArchiveEntry, bool) {
	e, ok := p.entries[name]
	return e, ok && e.Type == remote.EntryFile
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

// homeEntriesBelow calls fn with each entry of the home the listings
// have, by its path in the home.
func (p *pack) homeEntriesBelow(fn func(rel string, e remote.ArchiveEntry)) {
	if p.homeTar {
		for rel, e := range p.homeEntries {
			fn(rel, e)
		}
		return
	}
	for rel, e := range p.entries {
		if r, ok := strings.CutPrefix(rel, "homedir/"); ok {
			fn(r, e)
		}
	}
}

// homeFile is a file of the home, by its path in it, once the home is
// listed.
func (p *pack) homeFile(rel string) (remote.ArchiveEntry, bool) {
	var e remote.ArchiveEntry
	var ok bool
	if p.homeTar {
		e, ok = p.homeEntries[rel]
	} else {
		e, ok = p.entries[path.Join("homedir", rel)]
	}
	return e, ok && e.Type == remote.EntryFile
}

// homeNames lists the files or directories directly below dir of the
// home.
func (p *pack) homeNames(dir string, typ string) []string {
	var out []string
	p.homeEntriesBelow(func(rel string, e remote.ArchiveEntry) {
		if e.Type == typ && path.Dir(rel) == dir && !slices.Contains(out, path.Base(rel)) {
			out = append(out, path.Base(rel))
		}
		// A tar names the directories its files are in only when it was
		// made with them; their files say they are there all the same.
		if typ == remote.EntryDir {
			for d := path.Dir(rel); d != "." && d != "/"; d = path.Dir(d) {
				if path.Dir(d) == dir && !slices.Contains(out, path.Base(d)) {
					out = append(out, path.Base(d))
				}
			}
		}
	})
	slices.Sort(out)
	return out
}

// homeSize adds up the sizes of the home's files below dir.
func (p *pack) homeSize(dir string) int64 {
	var n int64
	prefix := dir + "/"
	p.homeEntriesBelow(func(rel string, e remote.ArchiveEntry) {
		if strings.HasPrefix(rel, prefix) {
			n += e.Size
		}
	})
	return n
}

// read reads the files below the top directory the listing has, by their
// names there, each up to max bytes: a larger one is cut there, which
// cut says.
func (p *pack) read(ctx context.Context, max int64, names ...string) (files map[string][]byte, cut []string, err error) {
	files = map[string][]byte{}
	var members []string
	for _, n := range names {
		if e, ok := p.file(n); ok {
			members = append(members, p.member(n))
			if e.Size > max {
				cut = append(cut, n)
			}
		}
	}
	if len(members) == 0 {
		return files, nil, nil
	}
	got, err := p.ar.ReadHeads(ctx, max, members...)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range names {
		if data, ok := got[p.member(n)]; ok {
			files[n] = data
		}
	}
	return files, cut, nil
}

// homeArchive is what the home's files are read from: homedir.tar within
// the archive, or the archive itself.
func (p *pack) homeArchive() (*remote.Archive, error) {
	if !p.homeTar {
		return p.ar, nil
	}
	if p.home == nil {
		h, err := p.ar.Within(p.member("homedir.tar"))
		if err != nil {
			return nil, err
		}
		p.home = h
	}
	return p.home, nil
}

// listHome lists homedir.tar, read within the archive, for what the home
// holds; the archive's own listing has a home kept under homedir/.
func (p *pack) listHome(ctx context.Context) error {
	if !p.homeTar || p.homeListed {
		return nil
	}
	home, err := p.homeArchive()
	if err != nil {
		return err
	}
	entries, truncated, err := home.List(ctx)
	if err != nil {
		return err
	}
	p.homeEntries = make(map[string]remote.ArchiveEntry, len(entries))
	for _, e := range entries {
		p.homeEntries[e.Name] = e
	}
	p.homeListed, p.homeTruncated = true, truncated
	return nil
}

// readHome reads files of the home directory, by their paths in it, each
// up to max bytes. Once the home is listed, only the files it has are
// asked for, so a read ends at the last of them.
func (p *pack) readHome(ctx context.Context, max int64, names ...string) (map[string][]byte, error) {
	out := map[string][]byte{}
	listed := !p.homeTar || p.homeListed
	var members []string
	for _, n := range names {
		if _, ok := p.homeFile(n); ok || !listed {
			members = append(members, p.homeMember(n))
		}
	}
	if len(members) == 0 {
		return out, nil
	}
	home, err := p.homeArchive()
	if err != nil {
		return nil, err
	}
	got, err := home.ReadHeads(ctx, max, members...)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		if data, ok := got[p.homeMember(n)]; ok {
			out[n] = data
		}
	}
	return out, nil
}

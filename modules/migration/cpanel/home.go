package cpanel

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// A live account's home is read on the server itself, over SSH as root,
// for what the scan needs of it alone: find lists etc/ and .autorespond/,
// the directories mail is in and the .htaccess files of the sites, du
// sizes the sites and the mail, and grep reads the files the scan needs.
// The account may point a link inside its home at what only root may
// read, so what files hold is read by grep alone, from the home down: it
// opens nothing below the home through a link, so a file swapped for one
// between the listing and the read isn't read through it. What the home
// holds comes over out of the archives pkgacct makes for the copies.

// Commands of the live home's reads.
const (
	findBin = "/usr/bin/find"
	duBin   = "/usr/bin/du"
	grepBin = "/usr/bin/grep"
	// findEntry prints an entry's type, size and path, ended with a NUL.
	findEntry = `%y\t%s\t%p\0`
	// homeBatch is how many paths one find or du is given, and how many
	// names one grep looks for or leaves out.
	homeBatch = 100
	// missingLine is the most find or du prints of a path it is given
	// that isn't there, the path aside.
	missingLine = 64
	// runOutput is what is kept of what one command prints.
	runOutput = 8 << 20
)

// errHomeOutput says the files a read of a live home looked at printed
// more than is kept of one command's output.
var errHomeOutput = errors.New("more of the home's files are read than one read takes")

// liveHome reports whether an account's home is a directory its files can
// be read in on the server: an absolute, clean path below a directory of
// the root, such as /home/acme.
func liveHome(home string) bool {
	return path.IsAbs(home) && path.Clean(home) == home && strings.Count(home, "/") >= 2 && !strings.ContainsAny(home, "\x00\r\n")
}

// listHome lists what the home holds: within the archive, or, live, on
// the server.
func (a *account) listHome(ctx context.Context) error {
	if a.pack.session == nil {
		return a.pack.listHome(ctx)
	}
	return a.listLiveHome(ctx)
}

// listLiveHome lists what the scan reads of a live account's home: etc/
// and .autorespond/, the directories of mail/ and its domains, and the
// .htaccess files within four directories of each site's document root.
func (a *account) listLiveHome(ctx context.Context) error {
	p := a.pack
	if p.homeListed {
		return nil
	}
	if !liveHome(a.home) {
		return fmt.Errorf("its home, %s, isn't a directory its files can be read in on the server", a.home)
	}
	p.root = a.home
	entries := map[string]remote.ArchiveEntry{}
	var failed []string
	run := func(argv ...string) error {
		// find exits with 1 for a directory that isn't there, such as an
		// account's .autorespond/, as for one it can't read, and lists the
		// rest all the same.
		res, err := p.session.Run(ctx, argv...)
		if err != nil {
			return err
		}
		failed = append(failed, unread(res)...)
		for rel, e := range a.liveEntries(res.Stdout) {
			entries[rel] = e
		}
		return nil
	}
	// The home's own directories, which grep leaves out of its look
	// through the home but for those on the way to the files it reads.
	if err := run(findBin, a.home, "-mindepth", "1", "-maxdepth", "1", "-type", "d", "-printf", findEntry); err != nil {
		return err
	}
	if err := run(findBin, a.home+"/etc", a.home+"/.autorespond", "-mindepth", "1", "-maxdepth", "3",
		"(", "-type", "f", "-o", "-type", "d", ")", "-printf", findEntry); err != nil {
		return err
	}
	if err := run(findBin, a.home+"/mail", "-mindepth", "1", "-maxdepth", "2", "-type", "d", "-printf", findEntry); err != nil {
		return err
	}
	var roots []string
	for _, s := range a.sites {
		if !s.outside && !slices.Contains(roots, s.docroot) {
			roots = append(roots, s.docroot)
		}
	}
	for _, batch := range homeBatches(roots) {
		argv := slices.Concat([]string{findBin}, batch,
			[]string{"-maxdepth", "4", "-type", "f", "-name", ".htaccess", "-size", "-257k", "-printf", findEntry})
		if err := run(argv...); err != nil {
			return err
		}
	}
	p.homeEntries, p.homeListed = entries, true
	a.warnUnread("%s's home couldn't all be listed, so the plan may be missing some of its mailboxes, their settings or what its .htaccess files say: %s", failed)
	return nil
}

// unread is what find or du printed of what it couldn't read, a line
// each, but for what isn't there, which a home may well lack, as it may
// .autorespond/, or have lost since it was listed. Run keeps the start of
// what a command prints as errors, so a line it may have cut is left out
// with the rest, and when all it kept says what isn't there, what it cut
// may have said what couldn't be read, which is said instead. A command
// that exited as neither does, as one stopped by a signal, may have read
// less than it printed of.
func unread(res remote.RunOutput) []string {
	lines := strings.Split(res.Stderr, "\n")
	cut := len(res.Stderr) >= remote.MaxStderr
	if cut {
		lines = lines[:len(lines)-1]
	}
	var out []string
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" && !strings.HasSuffix(l, ": No such file or directory") {
			out = append(out, l)
		}
	}
	switch {
	case len(out) > 0:
	case cut && res.ExitCode != 0:
		out = append(out, "it printed more of what it couldn't read than is kept, and what is kept says only what isn't there")
	case res.ExitCode > 1:
		out = append(out, fmt.Sprintf("it exited with %d", res.ExitCode))
	}
	return out
}

// homeBatches splits paths into those one find or du is given at a time:
// up to homeBatch, and no more than what it prints of those that aren't
// there fits in what Run keeps of what a command prints as errors, so
// that alone never fills it and what couldn't be read is kept after it.
func homeBatches(paths []string) [][]string {
	var out [][]string
	size := 0
	for _, p := range paths {
		n := len(p) + missingLine
		if last := len(out) - 1; last >= 0 && len(out[last]) < homeBatch && size+n <= remote.MaxStderr {
			out[last] = append(out[last], p)
			size += n
			continue
		}
		out = append(out, []string{p})
		size = n
	}
	return out
}

// warnUnread has the plan say, once, what a read of a live home couldn't
// read: format names the account and then the first of it, with how many
// more there are.
func (a *account) warnUnread(format string, failed []string) {
	if len(failed) == 0 {
		return
	}
	first := oneLine(failed[0], 300)
	if len(failed) > 1 {
		first = fmt.Sprintf("%s (and %d more)", first, len(failed)-1)
	}
	a.w.add("", format, a.user, first)
}

// liveEntries reads what find printed with findEntry, by the entries'
// paths in the home.
func (a *account) liveEntries(out []byte) map[string]remote.ArchiveEntry {
	entries := map[string]remote.ArchiveEntry{}
	for _, rec := range strings.Split(string(out), "\x00") {
		typ, rest, ok := strings.Cut(rec, "\t")
		size, full, ok2 := strings.Cut(rest, "\t")
		rel, ok3 := strings.CutPrefix(full, a.home+"/")
		n, err := strconv.ParseInt(size, 10, 64)
		if !ok || !ok2 || !ok3 || err != nil || n < 0 || rel == "" || rel == "." || rel == ".." || path.Clean(rel) != rel || path.IsAbs(rel) || strings.HasPrefix(rel, "../") {
			continue
		}
		switch typ {
		case "f":
			entries[rel] = remote.ArchiveEntry{Name: rel, Type: remote.EntryFile, Size: n}
		case "d":
			entries[rel] = remote.ArchiveEntry{Name: rel, Type: remote.EntryDir}
		}
	}
	return entries
}

// listLiveFiles adds files of a live account's home to its listing, by
// their paths in it, those that are regular files.
func (a *account) listLiveFiles(ctx context.Context, rels []string) error {
	p := a.pack
	var paths []string
	for _, rel := range rels {
		if _, listed := p.homeEntries[rel]; !listed && path.Clean(rel) == rel && !strings.HasPrefix(rel, "../") && rel != "." {
			paths = append(paths, a.home+"/"+rel)
		}
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	var failed []string
	for _, batch := range homeBatches(paths) {
		argv := slices.Concat([]string{findBin}, batch, []string{"-maxdepth", "0", "-type", "f", "-printf", findEntry})
		res, err := p.session.Run(ctx, argv...)
		if err != nil {
			return err
		}
		failed = append(failed, unread(res)...)
		for rel, e := range a.liveEntries(res.Stdout) {
			p.homeEntries[rel] = e
		}
	}
	a.warnUnread("%s's password files couldn't all be looked for, so some of those its .htaccess files name may not come over: %s", failed)
	return nil
}

// sizeLiveHome has du size, on the server, the directories of a live
// account's sites and its mail: each mailbox's Maildir, and the folders
// of the account's own mailbox, mail/ itself.
func (a *account) sizeLiveHome(ctx context.Context) error {
	p := a.pack
	if p.homeSizes != nil {
		return nil
	}
	var dirs, own []string
	for _, s := range a.sites {
		if !s.outside {
			dirs = append(dirs, s.dir, a.homeRel(s.docroot))
		}
	}
	for rel, e := range p.homeEntries {
		rest, ok := strings.CutPrefix(rel, "mail/")
		if !ok || e.Type != remote.EntryDir {
			continue
		}
		parts := strings.Split(rest, "/")
		switch {
		case len(parts) == 1 && (parts[0] == "cur" || parts[0] == "new"),
			len(parts) == 2 && strings.HasPrefix(parts[0], ".") && (parts[1] == "cur" || parts[1] == "new"):
			own = append(own, rel)
		case len(parts) == 2 && capabilities.ValidDNSName(strings.ToLower(parts[0])):
			dirs = append(dirs, rel)
		}
	}
	sizes := map[string]int64{}
	var failed []string
	// du counts what it has counted once, so a directory inside another
	// it was given is sized with another du.
	for _, layer := range layers(slices.Concat(dirs, own)) {
		var paths []string
		for _, rel := range layer {
			paths = append(paths, a.home+"/"+rel)
		}
		for _, batch := range homeBatches(paths) {
			res, err := p.session.Run(ctx, append([]string{duBin, "-sb"}, batch...)...)
			if err != nil {
				return err
			}
			// du sizes what it can read of each all the same.
			failed = append(failed, unread(res)...)
			for full, n := range source.ParseDu(res.Stdout) {
				if rel, ok := strings.CutPrefix(full, a.home+"/"); ok {
					sizes[rel] = n
				}
			}
		}
	}
	p.ownMail = 0
	for _, rel := range own {
		p.ownMail += sizes[rel]
	}
	p.homeSizes = sizes
	a.warnUnread("%s's sites and mail couldn't all be sized, so the plan may give them less room than they take: %s", failed)
	return nil
}

// layers splits paths into groups none of which holds a path inside
// another of its own, the fewest it can.
func layers(paths []string) [][]string {
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	var out [][]string
	for _, p := range sorted {
		placed := false
		for i, layer := range out {
			if !slices.ContainsFunc(layer, func(q string) bool { return strings.HasPrefix(p, q+"/") || strings.HasPrefix(q, p+"/") }) {
				out[i] = append(layer, p)
				placed = true
				break
			}
		}
		if !placed {
			out = append(out, []string{p})
		}
	}
	return out
}

// readLive reads files of a live account's home that its listing has, by
// their paths in it, each up to max bytes, with grep (grepHome). What it
// read of files that printed more than one command keeps is there, but
// the last of them, which may be cut, and errHomeOutput says so.
func (p *pack) readLive(ctx context.Context, max int64, names ...string) (map[string][]byte, error) {
	var wanted []string
	for _, n := range names {
		// A path with a colon or a line break couldn't be told from the
		// lines grep prints.
		if _, ok := p.homeFile(n); ok && !strings.ContainsAny(n, ":\r\n") {
			wanted = append(wanted, n)
		}
	}
	slices.Sort(wanted)
	files, err := p.grepHome(ctx, slices.Compact(wanted))
	if err != nil && !errors.Is(err, errHomeOutput) {
		return nil, err
	}
	out := map[string][]byte{}
	for _, n := range wanted {
		if data, ok := files[p.root+"/"+n]; ok {
			out[n] = data[:min(int64(len(data)), max)]
		}
	}
	return out, err
}

// grepBudget is about how much the files one grep is given may print: a
// quarter of what is kept of a command's output, which leaves room for
// the files of the same names that aren't wanted, which grep reads too.
const grepBudget = runOutput / 4

// grepHome has grep read the files of names, sorted paths in the home.
// Each grep starts at the home, which the account can't swap for a link
// as it can what is in it, and opens nothing below it through one. It is
// given files of up to a hundred base names, about as many as print
// grepBudget, and leaves out the home's own directories none of them is
// in. grep leaves out each directory of a name it is told to, however
// deep, so a directory on the way to a file that is named as one of the
// home's, as etc/example.org/ is beside the document root
// /home/acme/example.org, has that name looked through.
func (p *pack) grepHome(ctx context.Context, names []string) (map[string][]byte, error) {
	dirs := map[string]bool{}
	for rel, e := range p.homeEntries {
		if e.Type == remote.EntryDir && !strings.Contains(rel, "/") {
			dirs[rel] = true
		}
	}
	// The home's directory named as the home is never left out, as grep
	// would take the name for the home's own.
	delete(dirs, path.Base(p.root))
	files := map[string][]byte{}
	var short error
	for len(names) > 0 {
		kept, bases := map[string]bool{}, map[string]bool{}
		var paths []string
		var size int64
		n := 0
		for ; n < len(names); n++ {
			name, base := names[n], path.Base(names[n])
			// What grep prints of a file: the file, and its path before
			// each of its lines.
			e, _ := p.homeFile(name)
			printed := e.Size + (e.Size/40+1)*int64(len(p.root)+len(name)+2)
			if n > 0 && (size+printed > grepBudget || !bases[base] && len(bases) == homeBatch) {
				break
			}
			size += printed
			bases[base] = true
			paths = append(paths, p.root+"/"+name)
			for d := path.Dir(name); d != "."; d = path.Dir(d) {
				if dirs[path.Base(d)] {
					kept[path.Base(d)] = true
				}
			}
		}
		names = names[n:]
		var skip []string
		for d := range dirs {
			if !kept[d] {
				skip = append(skip, d)
			}
		}
		// mail/ is the largest to leave out by far; past the most one grep
		// is given, a directory is looked through all the same.
		slices.SortFunc(skip, func(a, b string) int {
			switch {
			case a == b:
				return 0
			case a == "mail":
				return -1
			case b == "mail":
				return 1
			}
			return cmp.Compare(a, b)
		})
		got, err := p.grepRun(ctx, slices.Sorted(maps.Keys(bases)), skip[:min(len(skip), homeBatch)], paths)
		if errors.Is(err, errHomeOutput) {
			short = err
		} else if err != nil {
			return nil, err
		}
		maps.Copy(files, got)
	}
	return files, short
}

// grepRun runs one grep from the home for the files of the base names
// given, in none of the directories of skip, and reads those of paths out
// of what it printed.
func (p *pack) grepRun(ctx context.Context, bases, skip, paths []string) (map[string][]byte, error) {
	argv := []string{grepBin, "-r", "-a", "-H", "-s"}
	for _, b := range bases {
		argv = append(argv, "--include="+globLiteral(b))
	}
	for _, d := range skip {
		argv = append(argv, "--exclude-dir="+globLiteral(d))
	}
	argv = append(argv, "", "--", p.root)
	res, err := p.session.Run(ctx, argv...)
	if err != nil {
		return nil, err
	}
	// grep exits with 1 when nothing matched, as for empty files, and
	// with 2 when it couldn't read a file; what it did read is there.
	if res.ExitCode > 2 {
		return nil, &remote.ExitError{Argv: argv[:1], Code: res.ExitCode, Stderr: res.Stderr}
	}
	if len(res.Stdout) < runOutput {
		return remote.ParseGrepFiles(res.Stdout, paths), nil
	}
	// What was printed was cut short: the last file whole lines are there
	// of may go on past them, so it is left out with the rest.
	whole := res.Stdout[:bytes.LastIndexByte(res.Stdout, '\n')+1]
	files := remote.ParseGrepFiles(whole, paths)
	if i := bytes.LastIndexByte(whole[:max(len(whole)-1, 0)], '\n'); len(whole) > 0 {
		last := whole[i+1:]
		for _, q := range paths {
			if bytes.HasPrefix(last, []byte(q+":")) {
				delete(files, q)
			}
		}
	}
	what := bases[0]
	if len(bases) > 1 {
		what = fmt.Sprintf("%s and %d other names", bases[0], len(bases)-1)
	}
	return files, fmt.Errorf("%w: its files named %s print more than %s", errHomeOutput, what, sizeText(runOutput))
}

// globLiteral is a name as a pattern grep matches it alone by.
func globLiteral(name string) string {
	var b strings.Builder
	for _, r := range name {
		if strings.ContainsRune(`\*?[]`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// livePasswordFiles lists the password files a live account's sites'
// .htaccess files name, which their transfers take out of the home.
func (a *account) livePasswordFiles(ctx context.Context) error {
	if a.pack.session == nil {
		return nil
	}
	var rels []string
	for _, s := range a.sites {
		for _, f := range a.passwordFiles(s.key) {
			rels = append(rels, a.homeRel(f))
		}
	}
	return a.listLiveFiles(ctx, rels)
}

package backups

import (
	"bytes"
	"errors"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// A database writes what it is about to change to a log first, and replays
// that log into its files when it starts after it was cut off. It takes any
// log it finds there for its own: one that was written for other files undoes
// what a restore put back, or ruins it, and nothing says so. So a log only
// ever stays beside the files it was written for. What a restore replaces
// goes together with its log, and what stays isn't given the backup's.

// journal is how the files of a log are called that databases of a kind keep
// in more than one file, whose names change as they go.
type journal struct {
	// in is what the directory they are in is called, when it is always
	// the same.
	in    string
	names *lazyregexp.Regexp
	// of is a file beside them that has to be there for them to be a log,
	// when their names don't say so on their own.
	of string
	// starts is what that file starts with, or each of them when there is
	// none.
	starts string
}

var journals = []journal{
	// PostgreSQL, whose directory had another name before version 10.
	{in: "pg_wal", names: lazyregexp.New(`^[0-9A-F]{24}(\.partial)?$`)},
	{in: "pg_xlog", names: lazyregexp.New(`^[0-9A-F]{24}(\.partial)?$`)},
	// MySQL and MariaDB: InnoDB, in one directory since MySQL 8.0.30, and
	// Aria.
	{in: "#innodb_redo", names: lazyregexp.New(`^#ib_redo[0-9]+(_tmp)?$`)},
	{names: lazyregexp.New(`^ib_logfile[0-9]+$`), of: "ibdata1"},
	{names: lazyregexp.New(`^aria_log\.[0-9]{8}$`), of: "aria_log_control"},
	// MongoDB.
	{names: lazyregexp.New(`^WiredTiger(Log|Preplog|Tmplog)\.[0-9]{10}$`)},
	// LevelDB and RocksDB, which many programs have inside.
	{names: lazyregexp.New(`^[0-9]{6,}\.log$`), of: "CURRENT", starts: "MANIFEST-"},
	// Lucene, which Elasticsearch, OpenSearch and Solr search with: it takes
	// the newest list of the files an index is made of.
	{names: lazyregexp.New(`^segments_[0-9a-z]+$`), starts: "\x3f\xd7\x6c\x17"},
	{in: "translog", names: lazyregexp.New(`^translog-[0-9]+\.(tlog|ckp)$`)},
	// etcd.
	{in: "wal", names: lazyregexp.New(`^[0-9a-f]{16}-[0-9a-f]{16}\.wal$`)},
	{in: "snap", names: lazyregexp.New(`^[0-9a-f]{16}-[0-9a-f]{16}\.snap$`)},
}

// anyJournal is what the files of some log are called.
var anyJournal = func() *lazyregexp.Regexp {
	var all []string
	for _, j := range journals {
		all = append(all, j.names.String())
	}
	return lazyregexp.New(strings.Join(all, "|"))
}()

// sqliteLogs are what SQLite calls the logs of a database after it, and what
// each starts with while there is something in it: the write-ahead log, and
// the journal with what an unfinished change replaced.
var sqliteLogs = []struct {
	suffix string
	starts []string
}{
	{"-wal", []string{"\x37\x7f\x06\x82", "\x37\x7f\x06\x83"}},
	{"-journal", []string{"\xd9\xd5\x05\xf9\x20\xa1\x63\xd7"}},
}

// sqliteHeader is what an SQLite database starts with.
const sqliteHeader = "SQLite format 3\x00"

// startsWith reports whether a regular file starts with one of some texts.
func startsWith(t system.Tree, name string, texts ...string) (bool, error) {
	r, err := t.Open(name)
	if errors.Is(err, system.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer r.Close()
	longest := 0
	for _, text := range texts {
		longest = max(longest, len(text))
	}
	head := make([]byte, longest)
	n, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}
	return slices.ContainsFunc(texts, func(text string) bool { return bytes.HasPrefix(head[:n], []byte(text)) }), nil
}

// sqliteLogOf is the database that a file is called as the log of, and what
// it starts with when it is one.
func sqliteLogOf(name string) (db string, starts []string, ok bool) {
	for _, l := range sqliteLogs {
		if db, ok := strings.CutSuffix(name, l.suffix); ok && db != "" {
			return db, l.starts, true
		}
	}
	return "", nil, false
}

// side is a directory that logs are looked for in, with the regular files in
// it by their names: the one of the backup, or the one it goes to.
type side struct {
	tree  system.Tree
	dir   string
	files map[string]system.FileInfo
}

func sideOf(t system.Tree, dir string, entries []system.FileInfo) side {
	s := side{tree: t, dir: dir, files: map[string]system.FileInfo{}}
	for _, e := range entries {
		if e.Mode.IsRegular() {
			s.files[path.Base(e.Path)] = e
		}
	}
	return s
}

func (s side) has(name string) bool {
	_, ok := s.files[name]
	return ok
}

func (s side) startsWith(name string, texts ...string) (bool, error) {
	return startsWith(s.tree, path.Join(s.dir, name), texts...)
}

// logs are the files of the side that are of a kind of log, and whether the
// side has what they are the log of.
func (s side) logs(j journal) (names []string, has bool, err error) {
	for name := range s.files {
		if !j.names.MatchString(name) {
			continue
		}
		if j.of == "" && j.starts != "" {
			if ok, err := s.startsWith(name, j.starts); err != nil {
				return nil, false, err
			} else if !ok {
				continue
			}
		}
		names = append(names, name)
	}
	if j.of == "" {
		return names, len(names) > 0, nil
	}
	if has = s.has(j.of); has && j.starts != "" {
		has, err = s.startsWith(j.of, j.starts)
	}
	return names, has, err
}

// logPlan is what becomes of the logs in a directory that a restore puts
// files in.
type logPlan struct {
	// left are the backup's that aren't put beside what stays.
	left map[string]bool
	// before are those there that the backup hasn't, by the file that is put
	// there after they are gone.
	before map[string][]string
}

// maybeLog reports whether a file is called as one of a log is.
func maybeLog(e system.FileInfo) bool {
	name := path.Base(e.Path)
	_, _, ok := sqliteLogOf(name)
	return e.Mode.IsRegular() && (ok || anyJournal.MatchString(name))
}

// logsIn is what becomes of the logs in the directory at to, which holds
// there, when back is put in it in the order of the names.
func (plan copyPlan) logsIn(to string, back, there side) (logPlan, error) {
	out := logPlan{left: map[string]bool{}, before: map[string][]string{}}
	for name, info := range there.files {
		db, starts, ok := sqliteLogOf(name)
		// The log of a database that isn't replaced stays with it. One that
		// was there without its database would be taken for the log of the
		// one that comes back.
		if !ok || !back.has(db) || !plan.replace && there.has(db) {
			continue
		}
		if own, ok := back.files[name]; ok && own.Size == info.Size && own.ModTime.Equal(info.ModTime) {
			continue
		}
		if is, err := there.startsWith(name, starts...); err != nil {
			return out, err
		} else if is {
			out.before[db] = append(out.before[db], name)
		}
	}
	for name := range back.files {
		db, starts, ok := sqliteLogOf(name)
		if !ok || !there.has(db) || plan.replace && back.has(db) {
			continue
		}
		is, err := back.startsWith(name, starts...)
		if err != nil {
			return out, err
		}
		out.left[name] = is
	}
	for _, j := range journals {
		if j.in != "" && j.in != path.Base(to) {
			continue
		}
		gets, comes, err := back.logs(j)
		if err != nil {
			return out, err
		}
		has, stays, err := there.logs(j)
		if err != nil {
			return out, err
		}
		switch {
		case stays && (!plan.replace || !comes):
			for _, name := range gets {
				out.left[name] = true
			}
		case comes && len(has) > 0:
			// They go before the first of what they would be taken for the
			// log of is there. Those the backup has too are replaced.
			first := slices.Clone(gets)
			if j.of != "" {
				first = append(first, j.of)
			}
			at := slices.Min(first)
			for _, name := range has {
				if !plan.replace || !back.has(name) {
					out.before[at] = append(out.before[at], name)
				}
			}
		}
	}
	return out, nil
}

// clear takes away the logs there that a file the restore is about to put
// there isn't to be found with. Those of what is replaced go with it, and
// those that were there without what they are of are set aside.
func (plan copyPlan) clear(to system.Tree, dir string, names []string, res *PlaceResult) error {
	for _, name := range names {
		p := path.Join(dir, name)
		if !plan.replace {
			if err := setAside(to, p); err != nil {
				return err
			}
		}
		if err := to.Remove(p); err != nil && !errors.Is(err, system.ErrNotFound) {
			return err
		}
		res.Logs++
	}
	return nil
}

// asideSuffix is what follows the name of a log that was there without its
// database, from when that came back.
const asideSuffix = ".before-restore"

// setAside copies a file to one beside it that nothing takes for a log.
func setAside(t system.Tree, name string) error {
	info, err := t.Lstat(name)
	if err != nil {
		return err
	}
	aside := name + asideSuffix
	for i := 2; ; i++ {
		if _, err := t.Lstat(aside); errors.Is(err, system.ErrNotFound) {
			break
		} else if err != nil {
			return err
		}
		aside = name + asideSuffix + "-" + strconv.Itoa(i)
	}
	r, err := t.Open(name)
	if err != nil {
		return err
	}
	defer r.Close()
	if _, err := t.Create(aside, r, info.Perm(), system.Owner{User: info.Owner, Group: info.Group}); err != nil {
		return err
	}
	return errors.Join(keepAttrs(t, name, t, aside), setTime(t, aside, info))
}

// one puts a single file in place. The log of an SQLite database comes with
// it when that is there: without it, the database is as it was some time
// before the backup. The log alone isn't put beside a database that stays.
func (plan copyPlan) one(from system.Tree, src string, to system.Tree, name string, info system.FileInfo, res *PlaceResult) error {
	existing, err := to.Lstat(name)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return err
	}
	if err == nil && (!plan.replace || existing.IsDir()) {
		res.Kept++
		return nil
	}
	// What the backup has is called as it is where it goes.
	back, there := side{tree: from, dir: path.Dir(src), files: map[string]system.FileInfo{}}, side{tree: to, dir: ".", files: map[string]system.FileInfo{}}
	db, log := path.Base(src), ""
	if of, _, ok := sqliteLogOf(db); ok {
		db, log = of, db
	}
	look := func(s side, name string) error {
		info, err := s.tree.Lstat(path.Join(s.dir, name))
		if errors.Is(err, system.ErrNotFound) {
			return nil
		}
		if err == nil && info.Mode.IsRegular() {
			s.files[name] = info
		}
		return err
	}
	for _, l := range append([]string{""}, sqliteSuffixes()...) {
		if err := errors.Join(look(back, db+l), look(there, db+l)); err != nil {
			return err
		}
	}
	if log != "" {
		if _, starts, _ := sqliteLogOf(log); there.has(db) {
			if is, err := back.startsWith(log, starts...); err != nil {
				return err
			} else if is {
				res.Kept++
				return nil
			}
		}
		// The database may be asked for too, and looks for it.
		plan.move = false
		return plan.file(from, src, to, name, info, res)
	}
	if path.Base(src) != name {
		return plan.file(from, src, to, name, info, res)
	}
	logs, err := plan.logsIn(plan.to, back, there)
	if err != nil {
		return err
	}
	if err := plan.clear(to, ".", logs.before[name], res); err != nil {
		return err
	}
	if err := plan.file(from, src, to, name, info, res); err != nil {
		return err
	}
	plan.move, plan.replace = false, true
	for _, l := range sqliteLogs {
		log, ok := back.files[name+l.suffix]
		if !ok {
			continue
		}
		if is, err := back.startsWith(name+l.suffix, l.starts...); err != nil {
			return err
		} else if is {
			if err := plan.file(from, src+l.suffix, to, name+l.suffix, log, res); err != nil {
				return err
			}
		}
	}
	return nil
}

func sqliteSuffixes() []string {
	var out []string
	for _, l := range sqliteLogs {
		out = append(out, l.suffix)
	}
	return out
}

package backups

import (
	"errors"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// What the files of databases start with.
const (
	db     = sqliteHeader
	wal    = "\x37\x7f\x06\x82"
	hot    = "\xd9\xd5\x05\xf9\x20\xa1\x63\xd7"
	lucene = "\x3f\xd7\x6c\x17"
)

// put writes files below a directory of a machine, which is made.
func put(t *testing.T, m *sim.Machine, dir string, files map[string]string) {
	t.Helper()
	fs := m.Backend().Files
	var mkdir func(p string)
	mkdir = func(p string) {
		if _, err := fs.Stat(ctx, p); err == nil {
			return
		}
		mkdir(path.Dir(p))
		if err := fs.Mkdir(ctx, p, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	mkdir(dir)
	for name, content := range files {
		p := path.Join(dir, name)
		mkdir(path.Dir(p))
		if err := fs.WriteFile(ctx, p, []byte(content), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
}

// below reads the files below a directory of a machine.
func below(t *testing.T, m *sim.Machine, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	var walk func(p string)
	walk = func(p string) {
		list, err := m.Backend().Files.ReadDir(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list {
			if e.IsDir() {
				walk(e.Path)
				continue
			}
			data, err := m.Backend().Files.ReadFile(ctx, e.Path, 0)
			if err != nil {
				t.Fatal(err)
			}
			out[strings.TrimPrefix(e.Path, dir+"/")] = string(data)
		}
	}
	walk(dir)
	return out
}

// backwards is a tree that lists what is in a directory the other way round,
// as a disk may.
type backwards struct{ system.Tree }

func (b backwards) ReadDir(name string) ([]system.FileInfo, error) {
	out, err := b.Tree.ReadDir(name)
	slices.Reverse(out)
	return out, err
}

type files = map[string]string

// The log of a database that is there never ends up beside files a restore
// put back, which the database would play it back into, nor the backup's
// beside files that stay. Whatever else is called like one stays.
func TestLogsStayWithTheirDatabases(t *testing.T) {
	seg := func(n string) string { return "pg_wal/0000000100000000000000" + n }
	for name, tc := range map[string]struct {
		there, back files
		// replaced and added are what is there after a restore that replaces
		// what is there, and after one that only puts back what is missing.
		replaced, added files
		logs, aside     int64
	}{
		"SQLite, written on since": {
			there:    files{"app.db": db + "2", "app.db-wal": wal + "2", "app.db-shm": "2"},
			back:     files{"app.db": db + "1"},
			replaced: files{"app.db": db + "1", "app.db-shm": "2"}, logs: 1,
			added: files{"app.db": db + "2", "app.db-wal": wal + "2", "app.db-shm": "2"},
		},
		"SQLite, backed up as it ran": {
			there:    files{"app.db": db + "2"},
			back:     files{"app.db": db + "1", "app.db-wal": wal + "1"},
			replaced: files{"app.db": db + "1", "app.db-wal": wal + "1"},
			added:    files{"app.db": db + "2"},
		},
		"SQLite, both with a log": {
			there:    files{"app.db": db + "2", "app.db-wal": wal + "22"},
			back:     files{"app.db": db + "1", "app.db-wal": wal + "1"},
			replaced: files{"app.db": db + "1", "app.db-wal": wal + "1"}, logs: 1,
			added: files{"app.db": db + "2", "app.db-wal": wal + "22"},
		},
		"SQLite, cut off in a change": {
			there:    files{"app.db": db + "2", "app.db-journal": hot + "2"},
			back:     files{"app.db": db + "1"},
			replaced: files{"app.db": db + "1"}, logs: 1,
			added: files{"app.db": db + "2", "app.db-journal": hot + "2"},
		},
		"SQLite, its database deleted": {
			there:    files{"app.db-wal": wal + "22"},
			back:     files{"app.db": db + "1", "app.db-wal": wal + "1"},
			replaced: files{"app.db": db + "1", "app.db-wal": wal + "1"}, logs: 1,
			added: files{"app.db": db + "1", "app.db-wal": wal + "1", "app.db-wal.before-restore": wal + "22"}, aside: 1,
		},
		"SQLite, its database not in the backup": {
			there:    files{"app.db": db + "2", "app.db-wal": wal + "2"},
			back:     files{"app.db-wal": wal + "1", "a.txt": "1"},
			replaced: files{"app.db": db + "2", "app.db-wal": wal + "2", "a.txt": "1"},
			added:    files{"app.db": db + "2", "app.db-wal": wal + "2", "a.txt": "1"},
		},
		"a diary": {
			there:    files{"trip": "2", "trip-journal": "Dear diary", "sea-wal": "a whale"},
			back:     files{"trip": "1", "sea": "1"},
			replaced: files{"trip": "1", "trip-journal": "Dear diary", "sea-wal": "a whale", "sea": "1"},
			added:    files{"trip": "2", "trip-journal": "Dear diary", "sea-wal": "a whale", "sea": "1"},
		},
		"PostgreSQL": {
			there:    files{"PG_VERSION": "17", seg("04"): "4", seg("05"): "5", seg("06"): "6", "pg_wal/00000002.history": "h", "pg_wal/readme": "mine"},
			back:     files{"PG_VERSION": "17", seg("02"): "2", seg("04"): "four"},
			replaced: files{"PG_VERSION": "17", seg("02"): "2", seg("04"): "four", "pg_wal/00000002.history": "h", "pg_wal/readme": "mine"}, logs: 2,
			added: files{"PG_VERSION": "17", seg("04"): "4", seg("05"): "5", seg("06"): "6", "pg_wal/00000002.history": "h", "pg_wal/readme": "mine"},
		},
		"PostgreSQL's names elsewhere": {
			there:    files{"photos/000000010000000000000005": "5"},
			back:     files{"photos/000000010000000000000004": "4"},
			replaced: files{"photos/000000010000000000000004": "4", "photos/000000010000000000000005": "5"},
			added:    files{"photos/000000010000000000000004": "4", "photos/000000010000000000000005": "5"},
		},
		"MySQL": {
			there:    files{"#innodb_redo/#ib_redo8": "8", "#innodb_redo/#ib_redo9": "9", "#innodb_redo/#ib_redo10_tmp": "10"},
			back:     files{"#innodb_redo/#ib_redo3": "3"},
			replaced: files{"#innodb_redo/#ib_redo3": "3"}, logs: 3,
			added: files{"#innodb_redo/#ib_redo8": "8", "#innodb_redo/#ib_redo9": "9", "#innodb_redo/#ib_redo10_tmp": "10"},
		},
		"MariaDB": {
			there:    files{"ibdata1": "2", "ib_logfile0": "2", "ib_logfile1": "2", "aria_log_control": "2", "aria_log.00000002": "2"},
			back:     files{"ibdata1": "1", "ib_logfile0": "1", "aria_log_control": "1", "aria_log.00000001": "1"},
			replaced: files{"ibdata1": "1", "ib_logfile0": "1", "aria_log_control": "1", "aria_log.00000001": "1"}, logs: 2,
			added: files{"ibdata1": "2", "ib_logfile0": "2", "ib_logfile1": "2", "aria_log_control": "2", "aria_log.00000002": "2"},
		},
		"MongoDB": {
			there:    files{"journal/WiredTigerLog.0000000007": "7", "journal/WiredTigerPreplog.0000000001": "p"},
			back:     files{"journal/WiredTigerLog.0000000005": "5"},
			replaced: files{"journal/WiredTigerLog.0000000005": "5"}, logs: 2,
			added: files{"journal/WiredTigerLog.0000000007": "7", "journal/WiredTigerPreplog.0000000001": "p"},
		},
		"LevelDB": {
			there:    files{"CURRENT": "MANIFEST-000009\n", "000010.log": "10", "MANIFEST-000009": "9"},
			back:     files{"CURRENT": "MANIFEST-000004\n", "000005.log": "5", "MANIFEST-000004": "4"},
			replaced: files{"CURRENT": "MANIFEST-000004\n", "000005.log": "5", "MANIFEST-000004": "4", "MANIFEST-000009": "9"}, logs: 1,
			added: files{"CURRENT": "MANIFEST-000009\n", "000010.log": "10", "MANIFEST-000009": "9", "MANIFEST-000004": "4"},
		},
		"LevelDB, its database deleted": {
			there:    files{"000010.log": "10"},
			back:     files{"CURRENT": "MANIFEST-000004\n", "000005.log": "5"},
			replaced: files{"CURRENT": "MANIFEST-000004\n", "000005.log": "5"}, logs: 1,
			added: files{"CURRENT": "MANIFEST-000004\n", "000005.log": "5", "000010.log.before-restore": "10"}, aside: 1,
		},
		"logs that are only numbered": {
			there:    files{"000010.log": "10", "sub/CURRENT": "2026", "sub/000010.log": "10"},
			back:     files{"000005.log": "5", "sub/CURRENT": "2025", "sub/000005.log": "5"},
			replaced: files{"000005.log": "5", "000010.log": "10", "sub/CURRENT": "2025", "sub/000005.log": "5", "sub/000010.log": "10"},
			added:    files{"000005.log": "5", "000010.log": "10", "sub/CURRENT": "2026", "sub/000005.log": "5", "sub/000010.log": "10"},
		},
		"Elasticsearch": {
			there:    files{"index/segments_9": lucene + "9", "index/_a.si": "a", "translog/translog-9.tlog": "9", "translog/translog.ckp": "9"},
			back:     files{"index/segments_4": lucene + "4", "index/_a.si": "a", "translog/translog-4.tlog": "4", "translog/translog.ckp": "4"},
			replaced: files{"index/segments_4": lucene + "4", "index/_a.si": "a", "translog/translog-4.tlog": "4", "translog/translog.ckp": "4"}, logs: 2,
			added: files{"index/segments_9": lucene + "9", "index/_a.si": "a", "translog/translog-9.tlog": "9", "translog/translog.ckp": "9"},
		},
		"etcd": {
			there:    files{"wal/0000000000000001-000000000000000b.wal": "b", "snap/0000000000000002-000000000000000b.snap": "b", "snap/db": "2"},
			back:     files{"wal/0000000000000000-0000000000000000.wal": "0", "snap/0000000000000001-0000000000000005.snap": "5", "snap/db": "1"},
			replaced: files{"wal/0000000000000000-0000000000000000.wal": "0", "snap/0000000000000001-0000000000000005.snap": "5", "snap/db": "1"}, logs: 2,
			added: files{"wal/0000000000000001-000000000000000b.wal": "b", "snap/0000000000000002-000000000000000b.snap": "b", "snap/db": "2"},
		},
	} {
		for _, replace := range []bool{true, false} {
			for _, order := range []string{"in order", "backwards"} {
				m := newMachine()
				put(t, m, "/srv/racksail/apps/wiki", tc.there)
				put(t, m, StagingDir+"/restore-1/wiki", tc.back)
				open := func(dir string) system.Tree {
					tree, err := m.Backend().Files.OpenTree(ctx, dir)
					if err != nil {
						t.Fatal(err)
					}
					if order == "backwards" {
						return backwards{tree}
					}
					return tree
				}
				var res PlaceResult
				plan := copyPlan{to: "/srv/racksail/apps/wiki", replace: replace}
				if _, err := copyTree(ctx, open(StagingDir+"/restore-1/wiki"), ".", open(plan.to), ".", true, plan, &res); err != nil {
					t.Fatal(err)
				}
				want, logs := tc.added, tc.aside
				if replace {
					want, logs = tc.replaced, tc.logs
				}
				if got := below(t, m, plan.to); !maps.Equal(got, want) || res.Logs != logs {
					t.Errorf("%s, %s, replacing: %v: there is %q, not %q, and %d logs went", name, order, replace, got, want, res.Logs)
				}
				if _, held := tc.back["app.db"]; replace && !held && res.Files+res.Kept != int64(len(tc.back)) {
					t.Errorf("%s: %d files were put back and %d kept, of %d", name, res.Files, res.Kept, len(tc.back))
				}
			}
		}
	}
}

// The log goes right before what it is of is replaced: when the restore
// fails before that, the database that stays has its log.
func TestADatabaseKeepsItsLogUntilItIsReplaced(t *testing.T) {
	m := newMachine()
	client := agent.NewLocal(m.Backend(), quiet)
	const dir = "/srv/racksail/apps/wiki"
	there := files{"app.db": db + "2", "app.db-wal": wal + "2", "a.txt": "2"}
	put(t, m, dir, there)
	put(t, m, StagingDir+"/restore-1/wiki", files{"app.db": db + "1", "a.txt": "1"})
	m.FailNext("files.write", dir+"/a.txt", errors.New("no space left on the disk"))
	in := PlaceInput{From: StagingDir + "/restore-1/wiki", To: dir, Replace: true}
	if _, err := PlaceFiles.Call(ctx, client, in, agent.CallOptions{}); err == nil {
		t.Fatal("the restore went well")
	}
	if got := below(t, m, dir); !maps.Equal(got, there) {
		t.Errorf("after a restore that failed before, there is %q", got)
	}
	if res, err := PlaceFiles.Call(ctx, client, in, agent.CallOptions{}); err != nil || res.Logs != 1 {
		t.Errorf("the next = %+v, %v", res, err)
	}
	if got, want := below(t, m, dir), (files{"app.db": db + "1", "a.txt": "1"}); !maps.Equal(got, want) {
		t.Errorf("after the next restore, there is %q", got)
	}
}

// A database that is restored as a single file comes with the log it had,
// whose changes it would be without, and never keeps another's. The log is
// asked for alone in vain while the database stays.
func TestRestoringADatabaseOnItsOwn(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	scope, slug := te.account(t)
	te.site(t, scope, "blog", files{"app.db": db + "1", "app.db-wal": wal + "1", "notes": "1"})
	p := te.nightly(t, scope, te.destination(t, "disk").ID)
	dir := siteDir(slug, "blog")
	te.write(t, dir, files{"app.db": db + "2", "app.db-wal": wal + "22"})
	last := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{dir}, Replace: true}, nil).Status.Snapshot
	one, two := files{"app.db": db + "1", "app.db-wal": wal + "1", "notes": "1"}, files{"app.db": db + "2", "app.db-wal": wal + "22", "notes": "1"}
	for name, tc := range map[string]struct {
		there files
		spec  RestoreSpec
		want  files
	}{
		"the database":                  {two, RestoreSpec{Point: p.ID, Paths: []string{dir + "/app.db"}, Replace: true}, one},
		"the database and its log":      {two, RestoreSpec{Point: p.ID, Paths: []string{dir + "/app.db", dir + "/app.db-wal"}, Replace: true}, one},
		"its log and the database":      {two, RestoreSpec{Point: p.ID, Paths: []string{dir + "/app.db-wal", dir + "/app.db"}, Replace: true}, one},
		"the log alone":                 {two, RestoreSpec{Point: p.ID, Paths: []string{dir + "/app.db-wal"}, Replace: true}, two},
		"the missing database":          {files{"notes": "1"}, RestoreSpec{Point: p.ID, Paths: []string{dir + "/app.db"}}, one},
		"both, when both are missing":   {files{"notes": "1"}, RestoreSpec{Point: p.ID, Paths: []string{dir + "/app.db-wal", dir + "/app.db"}}, one},
		"the database from a snapshot":  {one, RestoreSpec{Point: last, Paths: []string{dir + "/app.db"}, Replace: true}, two},
		"the database that was missing": {files{"app.db-wal": wal + "333", "notes": "1"}, RestoreSpec{Point: p.ID, Paths: []string{dir + "/app.db"}}, files{"app.db": db + "1", "app.db-wal": wal + "1", "app.db-wal.before-restore": wal + "333", "notes": "1"}},
	} {
		if err := te.Machine.Backend().Files.RemoveAll(ctx, dir); err != nil {
			t.Fatal(err)
		}
		put(t, te.Machine, dir, tc.there)
		st := te.restore(t, scope, tc.spec, nil).Status
		if st.State != StateDone || len(st.Lacking) > 0 {
			t.Errorf("restoring %s = %+v", name, st)
		}
		if got := below(t, te.Machine, dir); !maps.Equal(got, tc.want) {
			t.Errorf("after restoring %s, there is %q, not %q", name, got, tc.want)
		}
	}
}

package backups

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// oddNames are files as people name them, with what each holds: with
// spaces, in other alphabets, and with the characters that patterns, units
// and shells read as more than themselves.
var oddNames = map[string]string{
	"Grüße aus Köln/lies mich.txt":     "umlauts and spaces",
	"Film.[1080p].mkv":                 "brackets",
	"Film.1.mkv":                       "what the brackets would match as a pattern",
	"[2019/half open [":                "brackets that never close",
	`what's "new" - all of it*?.txt`:   "quotes and wildcards",
	"what's new.txt":                   "nearly the same",
	`wp-content\uploads\logo.png`:      "backslashes",
	"C: 50% of $HOME; #1 & {a,b}~.txt": "what shells and units read",
	"休暇の写真/夏.jpg":                      "another alphabet",
	" spaces around ":                  "spaces at both ends",
	"-rf":                              "looks like an option",
	"!not/**/this":                     "a pattern's own words",
}

// Files come back whatever they are called: each by itself, with nothing
// else beside it, and all of them with the folder they are in. The browser
// of a backup opens their folders, and the test of a destination, which
// restores files by name, passes with them.
func TestRestoresTakeAnyName(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "shop", oddNames)
	dir := siteDir(slug, "shop")
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	points := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})
	if len(points) != 1 {
		t.Fatalf("restore points = %+v", points)
	}
	p := points[0]

	for name, content := range oddNames {
		files, _, err := te.m.pointFiles(ctx, te.Services, p, path.Dir(path.Join(dir, name)), 100)
		if err != nil || !slices.ContainsFunc(files, func(f FileEntry) bool { return f.Path == path.Join(dir, name) }) {
			t.Errorf("the folder of %q holds %+v, %v", name, files, err)
		}
		changed := map[string]string{}
		for other := range oddNames {
			changed[other] = "changed"
		}
		te.write(t, dir, changed)
		r := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{path.Join(dir, name)}, Replace: true}, owner(scope))
		if r.Status.State != StateDone || r.Status.Files != 1 {
			t.Errorf("restoring %q = %+v", name, r.Status)
		}
		for other := range oddNames {
			want := "changed"
			if other == name {
				want = content
			}
			if got := te.read(t, path.Join(dir, other)); got != want {
				t.Errorf("after restoring %q, %q holds %q, not %q", name, other, got, want)
			}
		}
	}

	if err := te.Machine.Backend().Files.RemoveAll(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if r := te.restore(t, scope, RestoreSpec{Point: p.ID, Paths: []string{dir}}, owner(scope)); r.Status.State != StateDone || r.Status.Files != int64(len(oddNames)) {
		t.Errorf("restoring the folder = %+v", r.Status)
	}
	for name, content := range oddNames {
		if got := te.read(t, path.Join(dir, name)); got != content {
			t.Errorf("%q came back as %q", name, got)
		}
	}
	te.testPasses(t, dest.ID, len(oddNames))
}

// subvolumes makes subvolumes with a file each, as the volumes of a pool
// are, with one below another.
func (te *testEnv) subvolumes(t *testing.T, files map[string]string) {
	t.Helper()
	for _, p := range slices.SortedFunc(maps.Keys(files), func(a, b string) int { return strings.Compare(path.Dir(a), path.Dir(b)) }) {
		if err := te.Machine.Backend().Btrfs.CreateSubvolume(ctx, path.Dir(p)); err != nil {
			t.Fatal(err)
		}
		te.write(t, path.Dir(p), map[string]string{path.Base(p): files[p]})
	}
}

// noRunSnapshots checks that no backup's snapshot is left.
func (te *testEnv) noRunSnapshots(t *testing.T) {
	t.Helper()
	svs, err := te.Machine.Backend().Btrfs.Subvolumes(ctx, "/srv/racksail")
	if err != nil {
		t.Fatal(err)
	}
	for _, sv := range svs {
		if strings.Contains(sv.Path, "/"+labelRun) {
			t.Errorf("a backup left its snapshot %s", sv.Path)
		}
	}
}

// testPasses has a destination checked and its newest backup tested, and
// checks that the test restored some files.
func (te *testEnv) testPasses(t *testing.T, dest store.ID, files int) {
	t.Helper()
	te.actionJob(t, Destination.Name(), "check", dest)
	tests, _, err := te.m.records().Tests(ctx, dest, 1, TestRestore)
	if err != nil || len(tests) != 1 {
		t.Fatalf("the restore tests = %+v, %v", tests, err)
	}
	if !tests[0].Passed || tests[0].Files != int64(files) {
		t.Errorf("the restore test = %+v, not of %d files", tests[0], files)
	}
}

// A name that isn't text can't be asked for by itself, and the panel says
// to restore the folder instead.
func TestRestoresOfNamesThatArentText(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	te.site(t, scope, "shop", map[string]string{"index.php": "v1", "M\xfcller.jpg": "photo"})
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	if rec := te.run(t, pol); rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})[0]
	files, _, err := te.m.pointFiles(ctx, te.Services, p, siteDir(slug, "shop"), 100)
	if err != nil || len(files) != 2 {
		t.Fatalf("the files = %+v, %v", files, err)
	}
	for _, f := range files {
		_, err := te.Submit(t, changeset.Request{Title: "Restore", Actor: owner(scope), Changes: []changeset.Change{{
			Op: changeset.OpCreate, Kind: Restore.Name(), Scope: scope, Spec: modulestest.JSON(t, RestoreSpec{Point: p.ID, Paths: []string{f.Path}}),
		}}})
		if f.Name == "index.php" {
			if err != nil {
				t.Errorf("restoring %s: %v", f.Path, err)
			}
			continue
		}
		if f := i18n.From(err); f == nil || !slices.ContainsFunc(f.Fields, func(fe i18n.FieldError) bool {
			return fe.Path == "spec.paths[0]" && strings.Contains(fe.Message, "restore the folder it is in")
		}) {
			t.Errorf("restoring a name that isn't text: %v", err)
		}
	}
	te.testPasses(t, dest.ID, 1)
}

// An account with hundreds of mailboxes or sites has a path or two for
// each, and patterns beside them: all of it is snapshotted, backed up and
// restored, and the restore test takes a sample from everywhere rather than
// every small file by its name.
func TestAccountsWithHundredsOfPaths(t *testing.T) {
	te := newEnv(t)
	te.key(t)
	dest := te.destination(t, "offsite")
	scope, slug := te.account(t)
	const sites = 300
	req := changeset.Request{Title: "Add sites"}
	many := map[string]string{}
	for i := range 2 * testSampleFiles {
		many["mail/"+strconv.Itoa(i)] = strconv.Itoa(i)
	}
	for i := range sites {
		name := fmt.Sprintf("site-%d", i)
		req.Changes = append(req.Changes, changeset.Change{
			Op: changeset.OpCreate, Kind: siteKind.Name(), ID: store.NewID(siteKind.Info().Prefix), Scope: scope, Spec: modulestest.JSON(t, siteSpec{Name: name}),
		})
		te.write(t, siteDir(slug, name), map[string]string{"index.html": name})
	}
	te.MustApply(t, req)
	te.site(t, scope, "archive", many)
	pol := te.policy(t, PolicySpec{Name: "nightly", Target: Target{AllAccounts: true}, Frequency: FrequencyDaily, Destinations: []store.ID{dest.ID}})
	rec := te.run(t, pol)
	if rec.Outcome != OutcomeSucceeded {
		t.Fatalf("the backup = %+v", rec)
	}
	p := te.points(t, PointFilter{Scopes: []store.Scope{scope}, Source: SourceBackup})[0]
	if len(p.Resources) != sites+1 {
		t.Errorf("the backup holds %d resources", len(p.Resources))
	}
	var resources []RestoreResource
	for _, r := range p.Resources {
		resources = append(resources, RestoreResource{ID: r.ID})
	}
	te.write(t, siteDir(slug, "site-299"), map[string]string{"index.html": "broken"})
	if r := te.restore(t, scope, RestoreSpec{Point: p.ID, Resources: resources, Replace: true}, owner(scope)); r.Status.State != StateDone || r.Status.Files != sites+2*testSampleFiles {
		t.Errorf("the restore = %+v", r.Status)
	}
	if got := te.read(t, siteDir(slug, "site-299")+"/index.html"); got != "site-299" {
		t.Errorf("the last site came back as %q", got)
	}
	te.actionJob(t, Destination.Name(), "check", dest.ID)
	tests, _, err := te.m.records().Tests(ctx, dest.ID, 1, TestRestore)
	if err != nil || len(tests) != 1 || !tests[0].Passed || tests[0].Files <= sites || tests[0].Files > testSampleFiles {
		t.Errorf("the restore test = %+v, %v", tests, err)
	}
}

// The limits on what one run of restic takes leave room for accounts with
// a few thousand mailboxes.
func TestBackupsTakeThousandsOfMailboxes(t *testing.T) {
	in := BackupInput{Repo: Repo{Name: "offsite", Location: "/mnt/racksail/usb1/backups", Password: strings.Repeat("k", 20)}, Tags: []string{"racksail"}, Host: "web1"}
	const mailboxes = 2000
	for i := range mailboxes {
		for _, p := range []string{fmt.Sprintf("/srv/racksail/mail/user%d", i), fmt.Sprintf("/srv/racksail/sieve/user%d", i)} {
			in.Paths = append(in.Paths, p)
			for _, x := range []string{"cyrus.cache", "cyrus.squat", "*.lock"} {
				in.Exclude = append(in.Exclude, p+"/"+x)
			}
		}
	}
	if err := in.Validate(); err != nil {
		t.Error(err)
	}
	if err := (agent.SnapshotPathsInput{Paths: in.Paths, Label: "bkrun_1"}).Validate(); err != nil {
		t.Error(err)
	}
	if err := (RestoreInput{Repo: in.Repo, Snapshot: "9f2c4e1a", Include: in.Paths, Target: StagingDir + "/restore-1"}).Validate(); err != nil {
		t.Error(err)
	}
}

// A path is given to restic as the pattern that matches it and nothing
// else, and what can't be given by name is refused.
func TestPathsAsPatterns(t *testing.T) {
	for p, want := range map[string]string{
		"/srv/racksail/plain.txt": "/srv/racksail/plain.txt",
		"/a/Film [1080p].mkv":     `/a/Film \[1080p].mkv`,
		`/a/b\c`:                  `/a/b\\c`,
		"/a/*/?":                  `/a/\*/\?`,
		"/a/**/c":                 `/a/\*\*/c`,
	} {
		got := patternOf(p)
		if got != want {
			t.Errorf("the pattern of %s is %s, not %s", p, got, want)
		}
		if !wellFormed(got) {
			t.Errorf("the pattern %s isn't well formed", got)
		}
	}
	for name := range maps.Keys(oddNames) {
		p := path.Join("/srv/racksail", name)
		for other := range maps.Keys(oddNames) {
			o := path.Join("/srv/racksail", other)
			if ok, err := path.Match(patternOf(p), o); err != nil || ok != (p == o) {
				t.Errorf("the pattern of %q matches %q: %v, %v", p, o, ok, err)
			}
		}
		if err := checkPath(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
		if plain := !strings.ContainsAny(p, " \"'\\:ößü休"); (checkPlainPath(p) == nil) != plain {
			t.Errorf("%q is a plain path: %v", p, !plain)
		}
	}
	for _, p := range []string{"", "/", "relative", "/a/../b", "/a/", "/a//b", "/a/line\nbreak", "/a/\x7f", "/a/M\xfcller", "/a/M\ufffdller", "/a/\x00"} {
		if err := checkPath(p); err == nil {
			t.Errorf("%q was taken", p)
		}
	}
	for pattern, ok := range map[string]bool{
		"*.tmp": true, "/srv/racksail/accounts/*/tmp": true, "!keep.tmp": true, "**/cache": true, "[a-z]*": true, "*.größe": true,
		"": false, "[abc": false, "/a/[/b": false, `ends\`: false, "line\nbreak": false, "M\xfcller": false,
	} {
		if err := checkPatterns([]string{pattern}); (err == nil) != ok {
			t.Errorf("the pattern %q: %v", pattern, err)
		}
	}
}

package security

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// appRelease serves an app's release for archive sites to download.
func (e *webEnv) appRelease(t *testing.T, name string, files map[string]string) *web.ArchiveSource {
	t.Helper()
	data := zipOf(t, files)
	sum := sha256.Sum256(data)
	url := "https://apps.example.com/" + name + ".zip"
	e.Machine.SetDownload(url, data)
	return &web.ArchiveSource{URL: url, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
}

// blockDeploys sets the module's setting, as an admin does.
func (e *webEnv) blockDeploys(t *testing.T, on bool) {
	t.Helper()
	id, _ := e.Manager.Resource("security")
	mod, err := modules.Kind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	spec := mod.Spec
	if spec.Settings == nil {
		spec.Settings = map[string]any{}
	}
	spec.Settings["blockDeploys"] = on
	e.MustApply(t, changeset.Request{Title: "Block deploys", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: modules.Kind.Name(), ID: id, Spec: mustJSON(spec)}}})
}

type nopReporter struct{}

func (nopReporter) Progress(int64, int64, string)  {}
func (nopReporter) Log(slog.Level, string, ...any) {}

func (e *webEnv) refusals(t *testing.T) []DeployRefusal {
	t.Helper()
	list, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{EventDeployRefused}, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var out []DeployRefusal
	for _, ev := range list {
		var d DeployRefusal
		if json.Unmarshal(ev.Data, &d) == nil {
			out = append(out, d)
		}
	}
	return out
}

// releaseCheck reads what the newest check of a release found.
func (e *webEnv) releaseCheck(t *testing.T, title string) ReleaseCheck {
	t.Helper()
	list, _, err := e.Queue.List(ctx, jobs.Filter{Type: jobRelease, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range list {
		if j.Title == title {
			var out ReleaseCheck
			if err := json.Unmarshal(j.Result, &out); err != nil {
				t.Fatalf("%s: %s (%v)", title, j.Error, err)
			}
			return out
		}
	}
	t.Fatalf("no job %q", title)
	return ReleaseCheck{}
}

// collect takes what release checks refused on the panel's own server, as
// the module does once a plan fails and every minute.
func (e *webEnv) collect(t *testing.T) {
	t.Helper()
	e.m.collectRefusals(ctx, []store.ID{""})
	e.Settle(t)
}

// fails submits a request that is refused while it is carried out, as a
// plan whose release check refuses its release is, and returns why.
func (e *webEnv) fails(t *testing.T, req changeset.Request) string {
	t.Helper()
	cs, err := e.Submit(t, req)
	if err != nil {
		t.Fatalf("%s was refused before it ran: %v", req.Title, err)
	}
	if cs.State != changeset.StateFailed {
		t.Fatalf("%s ended %s", req.Title, cs.State)
	}
	e.Settle(t)
	return cs.Error
}

// awaitFinding waits for a finding of a file of the name given, which the
// module records once it takes what a release check refused, as it does
// on its own once the plan that ran the check fails.
func (e *webEnv) awaitFinding(t *testing.T, name string) Finding {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, f := range e.findings(t) {
			if path.Base(f.Path) == name {
				// A collection of nothing waits for the one that recorded
				// it, which says the release was refused before it ends.
				e.m.collectRefusals(ctx, nil)
				e.Settle(t)
				return f
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no finding of %s", name)
	return Finding{}
}

// awaitObserved waits for the module's observe hook to see a release of a
// site go live, which it does in the background once the change that put
// it live is applied, whether or not it checks the release then.
func (e *webEnv) awaitObserved(t *testing.T, site store.ID, release string) {
	t.Helper()
	key := checkKey("", site, release)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		e.m.mu.Lock()
		_, ok := e.m.checking[key]
		e.m.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the module didn't see release %s of %s go live", release, site)
}

// releaseJobs counts the checks of a release once live.
func (e *webEnv) releaseJobs(t *testing.T, release string) int {
	t.Helper()
	list, _, err := e.Queue.List(ctx, jobs.Filter{Type: jobRelease, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, j := range list {
		if j.Title == "Check release "+release+" for web shells" {
			n++
		}
	}
	return n
}

// A site made from a catalog's app has its release read before it is
// marked complete, so a release holding a shell never goes live, though
// the site has none to go back to; the finding and the event say which
// release was refused.
func TestNewAppSiteWithShellNeverGoesLive(t *testing.T) {
	e := newWebEnv(t)
	app := e.appRelease(t, "shop-1.0", map[string]string{"index.php": "<?php echo 'shop';", "lib/x.php": evalShell})
	shop := store.NewID("site")
	why := e.fails(t, changeset.Request{Title: "Add shop", Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: web.Site.Name(), ID: shop, Scope: e.scope,
		Spec: mustJSON(web.SiteSpec{Name: "shop", Domains: []web.SiteDomain{{Name: "shop.example.com"}}, Stack: web.StackStatic,
			Source: web.SiteSource{Type: web.SourceArchive, Archive: app}}),
	}}})
	if !strings.Contains(why, "lib/x.php") {
		t.Errorf("the refusal says %q", why)
	}
	if got := e.siteObj(t, shop).Status.Release; got != "" {
		t.Fatalf("release %s went live", got)
	}
	e.collect(t)
	found := e.findings(t)
	if len(found) != 1 || found[0].Path != path.Join("sites", "shop", "releases", "r1", "lib", "x.php") || found[0].State != StateOpen {
		t.Fatalf("findings = %+v", found)
	}
	refused := e.refusals(t)
	if len(refused) != 1 || refused[0].Live || refused[0].RolledBack || refused[0].Site != shop || refused[0].Release != "r1" || refused[0].Finding != found[0].ID {
		t.Fatalf("refusals = %+v", refused)
	}
	if n := e.releaseJobs(t, "r1"); n != 0 {
		t.Errorf("the refused release was checked %d times once live", n)
	}
}

// Upgrading a catalog's app builds its new release without a deploy, and
// reads it before it is marked complete: one holding a shell never goes
// live, the site stays on the release before, and the release can't be
// made live by hand. Once the finding is marked as safe, deploying the
// app's release puts it live.
func TestAppUpgradeWithShellNeverGoesLive(t *testing.T) {
	e := newWebEnv(t)
	v1 := e.appRelease(t, "blog-1.0", map[string]string{"index.php": "<?php echo 'one';"})
	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceArchive, Archive: v1}, nil)
	first := e.siteObj(t, blog).Status.Release
	if first == "" {
		t.Fatal("the app's release isn't live")
	}
	e.awaitObserved(t, blog, first)
	if n := e.releaseJobs(t, first); n != 0 {
		t.Errorf("the release read before it went live was read %d times once live", n)
	}

	v2 := e.appRelease(t, "blog-2.0", map[string]string{"index.php": "<?php echo 'two';", "x.php": evalShell})
	s := e.siteObj(t, blog)
	spec := s.Spec
	spec.Source.Archive = v2
	why := e.fails(t, changeset.Request{Title: "Upgrade", Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: web.Site.Name(), ID: blog, Spec: mustJSON(spec),
	}}})
	if !strings.Contains(why, "x.php") {
		t.Errorf("the refusal says %q", why)
	}
	s = e.siteObj(t, blog)
	if s.Status.Release != first {
		t.Fatalf("live %q after the upgrade was refused, wanted %q", s.Status.Release, first)
	}
	e.collect(t)
	found := e.findings(t)
	if len(found) != 1 || path.Base(found[0].Path) != "x.php" || found[0].State != StateOpen {
		t.Fatalf("findings = %+v", found)
	}
	refused := e.refusals(t)
	if len(refused) != 1 || refused[0].RolledBack || refused[0].Live || refused[0].Release == "" || refused[0].Release == first {
		t.Fatalf("refusals = %+v", refused)
	}
	upgraded := refused[0].Release
	if slices.ContainsFunc(s.Status.Releases, func(r web.Release) bool { return r.ID == upgraded && r.Ready }) {
		t.Fatalf("the refused release was marked complete: %+v", s.Status.Releases)
	}
	if cs, err := e.Submit(t, changeset.Request{Title: "Back to the upgrade", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: web.Site.Name(), ID: blog, Action: "rollback", Input: mustJSON(map[string]string{"release": upgraded}),
	}}}); err == nil && cs.State == changeset.StateApplied {
		t.Fatal("the refused release was made live by hand")
	}
	if got := e.siteObj(t, blog).Status.Release; got != first {
		t.Fatalf("live %q, wanted %q", got, first)
	}

	// Once the finding is marked as safe, the app's release may go live.
	f := found[0]
	f.State, f.By = StateIgnored, "admin"
	if err := e.m.putFinding(ctx, f); err != nil {
		t.Fatal(err)
	}
	if _, err := e.act(t, blog, "deploy", web.DeployInput{}); err != nil {
		t.Fatalf("the deploy once marked as safe = %v", err)
	}
	s = e.siteObj(t, blog)
	if i := slices.IndexFunc(s.Status.Releases, func(r web.Release) bool { return r.ID == s.Status.Release }); i < 0 || s.Status.Releases[i].Ref != v2.SHA256 {
		t.Fatalf("the upgrade isn't live: %q of %+v", s.Status.Release, s.Status.Releases)
	}
}

// The check before a deploy fails closed: files it can't read, or more
// than one check reads, keep the deploy from going live, saying why.
func TestDeployThatCantBeCheckedIsRefused(t *testing.T) {
	e := newWebEnv(t)
	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceUpload}, nil)
	root := system.AccountDir(e.slug)
	err := e.m.checkDeploy(ctx, &hooks.Context{Change: &changeset.ResourceChange{
		Op: changeset.OpAction, Kind: web.Site.Name(), ID: blog, Action: "deploy", Scope: e.scope,
		Steps: []agent.Step{{Op: web.CopyTree.Name(), Input: web.CopyTreeInput{Account: e.slug, From: root + "/sites/gone/files", To: root + "/sites/blog/releases/r1"}}},
	}})
	if !ErrUnchecked.Is(err) || strings.Contains(i18n.From(err).Message, "sites/gone") {
		t.Fatalf("the check of a missing folder = %v", err)
	}

	// An archive in a format the check doesn't read is refused, not let
	// through unread.
	err = e.m.checkDeploy(ctx, &hooks.Context{Change: &changeset.ResourceChange{
		Op: changeset.OpAction, Kind: web.Site.Name(), ID: blog, Action: "deploy", Scope: e.scope,
		Steps: []agent.Step{{Op: agent.ExtractArchive.Name(), Input: agent.ExtractArchiveInput{
			Root: root + "/sites/blog", Archive: ".racksail/uploads/u0000000000000003.tar.zst", Dest: "releases/r1", Format: "tar.zst",
		}}},
	}})
	if !ErrUnreadFormat.Is(err) || !strings.Contains(err.Error(), "tar.zst") || !strings.Contains(err.Error(), "blog") {
		t.Fatalf("the check of a tar.zst archive = %v", err)
	}

	// A check that runs out of time says so, and what to do about it.
	e.upload(t, "blog", "u0000000000000002.zip", map[string]string{"a.php": "<?php echo 1;"})
	savedDeadline := deployCheckDeadline
	deployCheckDeadline = time.Nanosecond
	_, err = e.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000002.zip"})
	deployCheckDeadline = savedDeadline
	if !ErrCheckSlow.Is(err) || !strings.Contains(err.Error(), "blocking deploys") {
		t.Fatalf("the check that ran out of time = %v", err)
	}
	// A tar.gz upload is read through to its end, media and all, so one
	// that runs out of time says so, and that a zip archive's PHP is read
	// on its own.
	e.upload(t, "blog", "u0000000000000004.tar.gz", map[string]string{"a.php": "<?php echo 1;", "logo.png": "png"})
	deployCheckDeadline = time.Nanosecond
	_, err = e.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000004.tar.gz"})
	deployCheckDeadline = savedDeadline
	if !ErrArchiveSlow.Is(err) || !strings.Contains(err.Error(), "zip archive") {
		t.Fatalf("the check of a tar.gz upload that ran out of time = %v", err)
	}

	saved := maxReleaseFiles
	maxReleaseFiles = 2
	t.Cleanup(func() { maxReleaseFiles = saved })
	e.upload(t, "blog", "u0000000000000001.zip", map[string]string{"a.php": "<?php echo 1;", "b.php": "<?php echo 2;", "c.php": "<?php echo 3;"})
	if _, err := e.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000001.zip"}); !ErrTooLarge.Is(err) {
		t.Fatalf("the deploy of more than a check reads = %v", err)
	}
	if s := e.siteObj(t, blog); s.Status.Release != "" {
		t.Fatalf("release %s went live", s.Status.Release)
	}

	// With deploys not blocked, nothing is checked before they go live.
	e.blockDeploys(t, false)
	if _, err := e.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000001.zip"}); err != nil {
		t.Fatalf("the deploy with blocking off = %v", err)
	}
}

// What one call reads is bounded, and the next call reads on from where
// it stopped, so the check of a live release reads all of it.
func TestReleaseIsReadInParts(t *testing.T) {
	e := newWebEnv(t)
	dir := path.Join(system.AccountDir(e.slug), "sites", "big", "files")
	for _, name := range []string{"a.php", "b.php", "c/d.php", "z.php"} {
		content := "<?php echo 1;"
		if name == "z.php" {
			content = evalShell
		}
		e.write(t, path.Join(dir, name), []byte(content))
	}
	saved := maxReleaseFiles
	maxReleaseFiles = 2
	t.Cleanup(func() { maxReleaseFiles = saved })
	in := ScanReleaseInput{Account: e.slug, Path: "sites/big/files", Format: "dir"}
	var read []int
	var matches []string
	for range 5 {
		out, err := ScanRelease.Call(ctx, e.Agent, in, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		read = append(read, out.Files)
		for _, m := range out.Matches {
			matches = append(matches, m.Path)
		}
		if !out.Truncated {
			break
		}
		in.From = out.Next
	}
	if len(read) != 2 || read[0] != 2 || read[1] != 2 || strings.Join(matches, ",") != "z.php" {
		t.Fatalf("read %v, matched %v", read, matches)
	}
}

// The bounds count the files that hold PHP: a release with far more images
// than the bounds' files goes live, read whole, while a shell hidden in an
// image is still found and counts as PHP.
func TestMediaHeavyReleaseIsCheckedWhole(t *testing.T) {
	e := newWebEnv(t)
	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceUpload}, nil)
	saved := maxReleaseFiles
	maxReleaseFiles = 2
	t.Cleanup(func() { maxReleaseFiles = saved })
	media := map[string]string{"index.php": "<?php echo 1;", "lib.php": "<?php echo 2;"}
	for i := range 40 {
		media[fmt.Sprintf("media/catalog/%02d.jpg", i)] = "\xff\xd8\xff\xe0JFIF photo " + strings.Repeat("x", i*100)
	}
	// Files after the last that holds PHP don't stop the check either.
	media["zz/last.png"] = "\x89PNG picture"
	e.upload(t, "blog", "u0000000000000003.zip", media)
	if _, err := e.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000003.zip"}); err != nil {
		t.Fatalf("the deploy of a site with much media = %v", err)
	}
	live := e.siteObj(t, blog).Status.Release
	if live == "" {
		t.Fatal("no release went live")
	}
	out, err := ScanRelease.Call(ctx, e.Agent, ScanReleaseInput{Account: e.slug, Path: "sites/blog/releases/" + live, Format: "dir"}, agent.CallOptions{})
	if err != nil || out.Truncated || out.Files != 2 {
		t.Fatalf("the check of the live release read %d files, truncated %v: %v", out.Files, out.Truncated, err)
	}

	hidden := map[string]string{"index.php": "<?php echo 1;", "media/catalog/shell.jpg": "GIF89a" + evalShell}
	for i := range 40 {
		hidden[fmt.Sprintf("media/catalog/%02d.jpg", i)] = "\xff\xd8\xff\xe0JFIF photo"
	}
	e.upload(t, "blog", "u0000000000000004.zip", hidden)
	if _, err := e.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000004.zip"}); !ErrWebShell.Is(err) || !strings.Contains(err.Error(), "shell.jpg") {
		t.Fatalf("the deploy of a shell hidden in an image = %v", err)
	}
	if got := e.siteObj(t, blog).Status.Release; got != live {
		t.Fatalf("release %s went live", got)
	}
}

// steppingClock stands in for the clock a check's time to read is measured
// by, a second later each time it is read.
func steppingClock(t *testing.T) {
	t.Helper()
	saved := scanClock
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	scanClock = func() time.Time {
		at = at.Add(time.Second)
		return at
	}
	t.Cleanup(func() { scanClock = saved })
}

// A check reads the files named as PHP, or only the others, and stops once
// its time to read is up, saying where to read on.
func TestReleaseCheckReadsCodeOrMediaWithinItsTime(t *testing.T) {
	e := newWebEnv(t)
	dir := path.Join(system.AccountDir(e.slug), "sites", "shop", "files")
	for name, content := range map[string]string{
		"a.php": "<?php echo 1;", "b.jpg": "\xff\xd8\xff\xe0JFIF photo", "c.jpg": "GIF89a" + evalShell, "d.png": "\x89PNG picture", "e.php": evalShell,
	} {
		e.write(t, path.Join(dir, name), []byte(content))
	}
	scan := func(in ScanReleaseInput) ScanReleaseOutput {
		t.Helper()
		out, err := ScanRelease.Call(ctx, e.Agent, in, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	matched := func(out ScanReleaseOutput) string {
		var names []string
		for _, m := range out.Matches {
			names = append(names, m.Path)
		}
		return strings.Join(names, ",")
	}
	in := ScanReleaseInput{Account: e.slug, Path: "sites/shop/files", Format: "dir"}
	named := in
	named.Only = onlyNamed
	if out := scan(named); out.Files != 2 || out.Truncated || matched(out) != "e.php" {
		t.Errorf("the files named as PHP: %d read, matched %q", out.Files, matched(out))
	}
	unnamed := in
	unnamed.Only = onlyUnnamed
	if out := scan(unnamed); out.Files != 1 || out.Truncated || matched(out) != "c.jpg" {
		t.Errorf("the other files: %d hold PHP, matched %q", out.Files, matched(out))
	}

	steppingClock(t)
	unnamed.WithinMS = 2000
	out := scan(unnamed)
	if !out.Truncated || out.Next != 1 || len(out.Matches) != 0 {
		t.Fatalf("the check with two seconds to read = %+v", out)
	}
	unnamed.WithinMS, unnamed.From = 0, out.Next
	if out := scan(unnamed); out.Truncated || matched(out) != "c.jpg" {
		t.Errorf("reading on = %+v", out)
	}
}

// Before a deploy goes live, its files named as PHP are read whole and the
// rest while the validate hook has time. A release with more media than
// that passes it, and the check its plan runs before the release is
// complete reads the rest, refusing it for a shell hidden in an image the
// first check didn't reach, so it never goes live.
func TestMediaPastTheCheckIsReadBeforeLive(t *testing.T) {
	e := newWebEnv(t)
	blog := e.site(t, "blog", web.SiteSource{Type: web.SourceUpload}, nil)
	uploads := path.Join(system.AccountDir(e.slug), "sites", "blog", ".racksail", "uploads")
	e.write(t, path.Join(uploads, "u0000000000000005.zip"), zipInOrder(t, [][2]string{{"index.php", "<?php echo 1;"}}))
	if _, err := e.act(t, blog, "deploy", web.DeployInput{Upload: "u0000000000000005.zip"}); err != nil {
		t.Fatal(err)
	}
	first := e.siteObj(t, blog).Status.Release

	entries := [][2]string{{"index.php", "<?php echo 2;"}}
	for i := range 40 {
		entries = append(entries, [2]string{fmt.Sprintf("media/%02d.jpg", i), "\xff\xd8\xff\xe0JFIF photo"})
	}
	entries = append(entries, [2]string{"media/zz-shell.jpg", "GIF89a" + evalShell})
	e.write(t, path.Join(uploads, "u0000000000000006.zip"), zipInOrder(t, entries))
	steppingClock(t)
	why := e.fails(t, changeset.Request{Title: "Deploy", Changes: []changeset.Change{{
		Op: changeset.OpAction, Kind: web.Site.Name(), ID: blog, Action: "deploy", Input: mustJSON(web.DeployInput{Upload: "u0000000000000006.zip"}),
	}}})
	if !strings.Contains(why, "zz-shell.jpg") {
		t.Errorf("the refusal says %q", why)
	}
	if got := e.siteObj(t, blog).Status.Release; got != first {
		t.Fatalf("live %q after the deploy was refused, wanted %q", got, first)
	}
	e.collect(t)
	found := e.findings(t)
	if len(found) != 1 || path.Base(found[0].Path) != "zz-shell.jpg" || found[0].Entry != "" {
		t.Fatalf("findings = %+v", found)
	}
	if refused := e.refusals(t); len(refused) != 1 || refused[0].RolledBack || refused[0].Release == "" {
		t.Fatalf("refusals = %+v", refused)
	}
	list, _, err := e.Queue.List(ctx, jobs.Filter{Type: jobRelease, Limit: 20})
	if err != nil || len(list) != 0 {
		t.Fatalf("releases were checked once live: %+v, %v", list, err)
	}
}

// zipInOrder is an archive of the files given, in the order given.
func zipInOrder(t *testing.T, files [][2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.Create(f[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A site edited in place has no release to go back to: once its files are
// pushed live, a shell found in them is reported and stays.
func TestCheckOfSiteEditedInPlaceOnlyReports(t *testing.T) {
	e := newWebEnv(t)
	prod := e.site(t, "store", web.SiteSource{Type: web.SourceDirect}, nil)
	args := releaseArgs{Site: prod, Account: e.scope.ID, Action: "push"}
	e.write(t, path.Join(system.AccountDir(e.slug), "sites", "store", "files", "x.php"), []byte(evalShell))
	out, err := e.m.runReleaseCheck(ctx, &jobs.Job{}, mustJSON(args), nopReporter{})
	if err != nil {
		t.Fatal(err)
	}
	if check := out.(ReleaseCheck); len(check.Matches) != 1 || check.Rollback != "" {
		t.Fatalf("the check = %+v", check)
	}
	if refused := e.refusals(t); len(refused) != 1 || !refused[0].Live {
		t.Fatalf("refusals = %+v", refused)
	}
	if found := e.findings(t); len(found) != 1 || found[0].Scope != store.AccountScope(e.scope.ID) {
		t.Fatalf("findings = %+v", found)
	}
}

// A release can go live outside a change, as when the runtime its site
// waits for is built: the module sees it in the site's status and checks
// it a while later, unless a hook or a check before it already read it.
func TestReleaseLiveOutsideAChangeIsChecked(t *testing.T) {
	e := newWebEnv(t)
	v1 := e.appRelease(t, "news-1.0", map[string]string{"index.php": "<?php echo 'news';"})
	news := e.site(t, "news", web.SiteSource{Type: web.SourceArchive, Archive: v1}, nil)
	first := e.siteObj(t, news).Status.Release
	// The site's release was read before it went live; once the module has
	// seen it go live, a release that goes live next is web hosting's own.
	e.awaitObserved(t, news, first)

	sw := e.m.watchSites(ctx)
	if sw == nil {
		t.Fatal("web hosting's sites aren't followed")
	}
	defer sw.w.Close()
	drain := func() {
		for {
			select {
			case n := <-sw.w.C:
				e.m.siteWritten(ctx, sw, n)
			default:
				return
			}
		}
	}
	checks := func(release string) int { return e.releaseJobs(t, release) }

	// Web hosting's reconcile makes a new release live by itself.
	e.write(t, path.Join(system.AccountDir(e.slug), "sites", "news", "releases", "r9", "x.php"), []byte(evalShell))
	st := e.siteObj(t, news).Status
	st.Release = "r9"
	st.Releases = append(st.Releases, web.Release{ID: "r9", Source: "archive", Ref: v1.SHA256, Ready: true})
	if err := e.Store.Write(ctx, store.WriteMeta{Actor: "system:reconciler"}, func(tx store.Tx) error {
		return tx.UpdateStatus(ctx, news, mustJSON(st))
	}); err != nil {
		t.Fatal(err)
	}
	drain()
	e.m.checkNoticed(ctx, sw, time.Now())
	if checks("r9") != 0 {
		t.Fatal("the release was checked before the change that may have made it live could")
	}
	e.m.checkNoticed(ctx, sw, time.Now().Add(2*noticeGrace))
	e.awaitJob(t, jobRelease, "Check release r9 for web shells")
	if got := e.siteObj(t, news).Status.Release; got != first {
		t.Fatalf("live %q after the check, wanted %q", got, first)
	}
	check := e.releaseCheck(t, "Check release r9 for web shells")
	if check.Site != news || check.Release != "r9" || len(check.Matches) != 1 || check.Matches[0].Path != "x.php" || check.Rollback == "" {
		t.Fatalf("the check = %+v", check)
	}
	if cs, err := e.Pipeline.Get(ctx, check.Rollback); err != nil || cs.State != changeset.StateApplied {
		t.Fatalf("the rollback the check asked for: %+v, %v", cs, err)
	}
	if refused := e.refusals(t); len(refused) != 1 || !refused[0].RolledBack {
		t.Fatalf("refusals = %+v", refused)
	}

	// The release gone back to holds no known shell and isn't read again,
	// as it was read before it first went live.
	drain()
	e.m.checkNoticed(ctx, sw, time.Now().Add(2*noticeGrace))
	e.Settle(t)
	if n := checks(first); n != 0 {
		t.Fatalf("release %s checked %d times once live", first, n)
	}
	if n := checks("r9"); n != 1 {
		t.Fatalf("release r9 checked %d times", n)
	}
}

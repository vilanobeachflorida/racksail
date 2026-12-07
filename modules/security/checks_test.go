package security

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

func sumOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// A release check fails a release holding a web shell, naming the file,
// and keeps what it found until the panel says it kept it; files marked
// as safe don't stop it, a preview reads nothing, and a release that
// can't be read is refused, saying which, without the server's words.
// The module stays off, as its scheduler would take the records first.
func TestCheckReleaseKeepsWhatItRefused(t *testing.T) {
	e := newWebEnvOff(t)
	dir := "sites/shop/releases/r3"
	root := path.Join(system.AccountDir(e.slug), dir)
	image := "GIF89a" + evalShell
	e.write(t, path.Join(root, "index.php"), []byte("<?php echo 'shop';"))
	e.write(t, path.Join(root, "lib", "x.php"), []byte(evalShell))
	e.write(t, path.Join(root, "media", "y.jpg"), []byte(image))
	e.write(t, path.Join(root, "media", "z.png"), []byte("\x89PNG picture"))
	shop := store.NewID("site")
	in := CheckReleaseInput{Account: e.slug, Path: dir, Release: "r3", Resource: shop, AccountID: e.scope.ID, Name: "shop"}
	take := func(done ...string) []Refusal {
		t.Helper()
		out, err := TakeRefusals.Call(ctx, e.Agent, TakeRefusalsInput{Done: done}, agent.CallOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return out.Refusals
	}

	if out, err := CheckRelease.Call(ctx, e.Agent, in, agent.CallOptions{Check: true}); err != nil || out.Changed || out.Files != 0 {
		t.Fatalf("the preview of the check = %+v, %v", out, err)
	}
	if got := take(); len(got) != 0 {
		t.Fatalf("a preview kept %+v", got)
	}

	_, err := CheckRelease.Call(ctx, e.Agent, in, agent.CallOptions{})
	if !ErrWebShell.Is(err) || !strings.Contains(i18n.From(err).Message, "x.php") {
		t.Fatalf("the check of a release holding a shell = %v", err)
	}
	got := take()
	if len(got) != 1 {
		t.Fatalf("refusals = %+v", got)
	}
	r := got[0]
	files := []string{}
	for _, m := range r.Matches {
		files = append(files, m.Path)
		if m.SHA256 == "" || m.Size == 0 || !m.Severity.blocks() {
			t.Errorf("the match of %s = %+v", m.Path, m)
		}
	}
	slices.Sort(files)
	if r.Key != refusalKey(e.slug, dir) || r.Resource != shop || r.AccountID != e.scope.ID || r.Name != "shop" || r.Release != "r3" ||
		r.Dir != dir || r.At.IsZero() || !reflect.DeepEqual(files, []string{"lib/x.php", "media/y.jpg"}) {
		t.Fatalf("the refusal = %+v", r)
	}
	if again := take(); len(again) != 1 || again[0].Key != r.Key {
		t.Fatalf("the record went before the panel kept it: %+v", again)
	}
	if left := take(r.Key); len(left) != 0 {
		t.Fatalf("the record the panel kept is still there: %+v", left)
	}

	// Contents marked as safe in the account don't stop the release.
	in.Safe = []string{sumOf(evalShell), sumOf(image)}
	slices.Sort(in.Safe)
	out, err := CheckRelease.Call(ctx, e.Agent, in, agent.CallOptions{})
	if err != nil || out.Files != 3 {
		t.Fatalf("the check with the shells marked as safe = %+v, %v", out, err)
	}
	if left := take(); len(left) != 0 {
		t.Fatalf("a release let through was kept: %+v", left)
	}

	in.Path, in.Release = "sites/shop/releases/r9", "r9"
	_, err = CheckRelease.Call(ctx, e.Agent, in, agent.CallOptions{})
	ie := i18n.From(err)
	if !ErrReleaseUnread.Is(err) || ie.Params["site"] != "shop" || ie.Params["release"] != "r9" || strings.Contains(ie.Message, "sites/shop") {
		t.Fatalf("the check of a missing release = %v (%+v)", err, ie)
	}
}

// What the panel takes are records it can keep, oldest first and a batch
// at a time; a record that isn't one is dropped rather than answered each
// time. The module stays off, as its scheduler would take the records
// first.
func TestTakeRefusalsAnswersRecordsOldestFirst(t *testing.T) {
	e := newWebEnvOff(t)
	files := e.Machine.Backend().Files
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	keep := func(i int) Refusal {
		t.Helper()
		dir := fmt.Sprintf("sites/s%02d/releases/r1", i)
		rec := Refusal{
			Key: refusalKey(e.slug, dir), Resource: store.NewID("site"), AccountID: e.scope.ID, Name: fmt.Sprintf("s%02d", i), Release: "r1", Dir: dir,
			Matches: []FileMatch{{Path: "x.php", Match: Match{Rule: "php.eval.request", Title: "Runs PHP code a request sends", Severity: SeverityHigh}, SHA256: sumOf(evalShell), Size: 10}},
			// The newest is written first.
			At: at.Add(-time.Duration(i) * time.Minute),
		}
		write(t, e, refusalFile(rec.Key), mustJSON(rec))
		return rec
	}
	for _, d := range []string{path.Dir(system.AgentStateDir), system.AgentStateDir, StateDir, RefusedDir} {
		if err := files.Mkdir(ctx, d, 0o700, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	var kept []Refusal
	for i := range maxRefusalsTaken + 5 {
		kept = append(kept, keep(i))
	}
	bad := strings.Repeat("ab", 12)
	write(t, e, refusalFile(bad), []byte("{not a record"))
	other := strings.Repeat("cd", 12)
	write(t, e, refusalFile(other), mustJSON(Refusal{Key: bad, AccountID: e.scope.ID, Matches: kept[0].Matches}))

	out, err := TakeRefusals.Call(ctx, e.Agent, TakeRefusalsInput{}, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Refusals) != maxRefusalsTaken {
		t.Fatalf("%d records in one batch", len(out.Refusals))
	}
	for i, r := range out.Refusals {
		if want := kept[len(kept)-1-i]; r.Key != want.Key || !r.At.Equal(want.At) {
			t.Fatalf("record %d is %s of %s, wanted %s of %s", i, r.Name, r.At, want.Name, want.At)
		}
	}
	for _, key := range []string{bad, other} {
		if _, err := files.Stat(ctx, refusalFile(key)); err == nil {
			t.Errorf("%s, which isn't a record, is still there", key)
		}
	}

	var done []string
	for _, r := range out.Refusals {
		done = append(done, r.Key)
	}
	out, err = TakeRefusals.Call(ctx, e.Agent, TakeRefusalsInput{Done: done}, agent.CallOptions{})
	if err != nil || len(out.Refusals) != 5 {
		t.Fatalf("after the first batch: %d records, %v", len(out.Refusals), err)
	}
}

func write(t *testing.T, e *webEnv, name string, data []byte) {
	t.Helper()
	if err := e.Machine.Backend().Files.WriteFile(ctx, name, data, 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
}

// What a release check is given, and what the panel asks back, are held
// to what the check needs.
func TestReleaseCheckInputs(t *testing.T) {
	good := CheckReleaseInput{
		Account: "acme", Path: "sites/shop/releases/r3", Release: "r3", Resource: store.NewID("site"), AccountID: store.NewID("acct"), Name: "shop (feature/x)",
		Safe: []string{sumOf("a"), sumOf("b")},
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("a good input: %v", err)
	}
	many := make([]string, maxSafeSums+1)
	for i := range many {
		many[i] = sumOf(fmt.Sprint(i))
	}
	for name, change := range map[string]func(*CheckReleaseInput){
		"account":       func(in *CheckReleaseInput) { in.Account = "../acme" },
		"no folder":     func(in *CheckReleaseInput) { in.Path = "" },
		"folder above":  func(in *CheckReleaseInput) { in.Path = "../../etc" },
		"absolute":      func(in *CheckReleaseInput) { in.Path = "/etc" },
		"release":       func(in *CheckReleaseInput) { in.Release = "current" },
		"no site":       func(in *CheckReleaseInput) { in.Resource = "" },
		"no account":    func(in *CheckReleaseInput) { in.AccountID = "" },
		"no name":       func(in *CheckReleaseInput) { in.Name = "" },
		"two lines":     func(in *CheckReleaseInput) { in.Name = "shop\nRefused nothing" },
		"long name":     func(in *CheckReleaseInput) { in.Name = strings.Repeat("a", maxCheckName+1) },
		"not a sum":     func(in *CheckReleaseInput) { in.Safe = []string{"not a sum"} },
		"too many sums": func(in *CheckReleaseInput) { in.Safe = many },
	} {
		in := good
		change(&in)
		if err := in.Validate(); err == nil {
			t.Errorf("%s: taken", name)
		}
	}

	if err := (TakeRefusalsInput{Done: []string{refusalKey("acme", "sites/shop/releases/r3")}}).Validate(); err != nil {
		t.Errorf("a record the panel kept: %v", err)
	}
	if err := (TakeRefusalsInput{Done: []string{"../../etc/passwd"}}).Validate(); err == nil {
		t.Error("a path was taken as a record")
	}
	keys := make([]string, maxRefusalsTaken+1)
	for i := range keys {
		keys[i] = refusalKey("acme", fmt.Sprint(i))
	}
	if err := (TakeRefusalsInput{Done: keys}).Validate(); err == nil {
		t.Error("more records than a batch were taken")
	}
}

// While deploys are blocked, a release web hosting builds gets a step that
// reads it, given the contents marked as safe in its account in order, and
// the module notes the release was read before it went live; with
// blocking off it gets none. A release that can't be named to the check
// is refused, saying which site, without the reason's English.
func TestReleaseChecksBefore(t *testing.T) {
	e := newWebEnv(t)
	rc := releaseChecks{m: e.m}
	shop := store.NewID("site")
	req := capabilities.ReleaseCheckRequest{Resource: shop, Name: "shop", Account: e.scope.ID, Dir: "sites/shop/releases/r2", Release: "r2"}
	safe := []string{sumOf("b"), sumOf("a")}
	for i, sum := range append(slices.Clone(safe), safe[0]) {
		f := Finding{
			Account: e.scope.ID, Scope: e.scope, Path: fmt.Sprintf("sites/shop/releases/r1/%d.php", i), Engine: "rules",
			Rule: "php.eval.request", Title: "Runs PHP code a request sends", Severity: SeverityHigh, SHA256: sum, State: StateIgnored, By: "admin",
		}
		f.ID = f.key()
		if err := e.m.putFinding(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	open := Finding{Account: e.scope.ID, Scope: e.scope, Path: "sites/shop/files/x.php", Engine: "rules", Rule: "php.eval.request",
		Title: "Runs PHP code a request sends", Severity: SeverityHigh, SHA256: sumOf("c"), State: StateOpen}
	open.ID = open.key()
	if err := e.m.putFinding(ctx, open); err != nil {
		t.Fatal(err)
	}

	steps, err := rc.Before(ctx, e.Store, req)
	if err != nil || len(steps) != 1 || steps[0].Op != CheckRelease.Name() || steps[0].Title != "Check release r2 for web shells" {
		t.Fatalf("the steps = %+v, %v", steps, err)
	}
	var in CheckReleaseInput
	raw, _ := json.Marshal(steps[0].Input)
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	slices.Sort(safe)
	want := CheckReleaseInput{Account: e.slug, Path: req.Dir, Release: "r2", Resource: shop, AccountID: e.scope.ID, Name: "shop", Safe: safe}
	if !reflect.DeepEqual(in, want) {
		t.Fatalf("the check is given %+v, wanted %+v", in, want)
	}
	if !e.m.checkedBefore(shop, "r2") || e.m.checkedBefore(shop, "r3") {
		t.Error("the module doesn't know which release was read before it went live")
	}
	if again, err := rc.Before(ctx, e.Store, req); err != nil || !reflect.DeepEqual(again, steps) {
		t.Errorf("asked again, the steps differ, so a change's preview wouldn't match it: %+v, %v", again, err)
	}

	bad := req
	bad.Release = "current"
	_, err = rc.Before(ctx, e.Store, bad)
	ie := i18n.From(err)
	if !ErrUncheckable.Is(err) || ie.Params["site"] != "shop" || len(ie.Params) != 1 || strings.Contains(ie.Message, "current") {
		t.Fatalf("a release the check can't be given = %v (%+v)", err, ie)
	}

	e.blockDeploys(t, false)
	if steps, err := rc.Before(ctx, e.Store, req); err != nil || len(steps) != 0 {
		t.Fatalf("with blocking off, the steps = %+v, %v", steps, err)
	}
}

// Every file a check refused becomes a finding, and the refusal is told
// once for a release and its file, however often a plan tried again with
// the same release, as a reconcile is, refuses it.
func TestRefusalsAreToldOnce(t *testing.T) {
	e := newWebEnv(t)
	shop := e.site(t, "shop", web.SiteSource{Type: web.SourceUpload}, nil)
	dir := "sites/shop/releases/r2"
	high := Match{Rule: "php.eval.request", Title: "Runs PHP code a request sends", Severity: SeverityHigh, Line: 1}
	r := Refusal{
		Key: refusalKey(e.slug, dir), Resource: shop, AccountID: e.scope.ID, Name: "shop", Release: "r2", Dir: dir, At: time.Now(),
		Matches: []FileMatch{
			{Path: "x.php", Match: high, SHA256: sumOf(evalShell), Size: int64(len(evalShell))},
			{Path: "lib/y.php", Match: high, SHA256: sumOf(evalShell + " "), Size: int64(len(evalShell) + 1)},
		},
	}
	e.m.recordRefusal(ctx, r)
	e.m.recordRefusal(ctx, r)

	found := e.findings(t)
	paths := []string{}
	for _, f := range found {
		paths = append(paths, f.Path)
		if f.By != "deploy check" || f.State != StateOpen || f.Account != e.scope.ID || f.Scan != "" {
			t.Errorf("the finding = %+v", f)
		}
	}
	slices.Sort(paths)
	if !reflect.DeepEqual(paths, []string{dir + "/lib/y.php", dir + "/x.php"}) {
		t.Fatalf("findings = %+v", found)
	}
	list, _, err := e.Events.QueryEvents(ctx, events.Query{Types: []string{EventDeployRefused}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Kind != web.Site.Name() || list[0].Subject != shop || !strings.Contains(list[0].Message, "release r2 of shop") {
		t.Fatalf("the refusals told = %+v", list)
	}
	var d DeployRefusal
	if err := json.Unmarshal(list[0].Data, &d); err != nil || d.Release != "r2" || d.File != dir+"/x.php" || d.RolledBack || d.Live {
		t.Fatalf("the refusal = %+v, %v", d, err)
	}
}

// What checks refused is looked for on the servers checks were planned on
// lately, and once the module starts on every server until each was
// swept; a check planned long ago is forgotten, with the release it read
// before it went live.
func TestRefusalsAreLookedForWhereChecksRan(t *testing.T) {
	m := New()
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return at }
	web2 := store.NewID("srv")
	shop, blog := store.NewID("site"), store.NewID("site")
	m.planCheck(shop, "r2", web2)
	m.planCheck(blog, "r5", "")
	if got := m.refusalServers(ctx); !reflect.DeepEqual(got, []store.ID{"", web2}) {
		t.Fatalf("looked for on %v", got)
	}
	if !m.checkedBefore(shop, "r2") || !m.checkedBefore(blog, "r5") || m.checkedBefore(blog, "") {
		t.Fatal("the releases read before they went live aren't known")
	}
	at = at.Add(plannedFor)
	if got := m.refusalServers(ctx); len(got) != 0 {
		t.Fatalf("looked for on %v after the checks were forgotten", got)
	}
	if m.checkedBefore(shop, "r2") {
		t.Error("a release read long ago still counts as read before it went live")
	}

	// Started, as Start does, the module sweeps the panel's own server,
	// the only one without Multi-server, until it was swept.
	m.mu.Lock()
	m.sweep = map[store.ID]bool{}
	m.mu.Unlock()
	for range 2 {
		if got := m.refusalServers(ctx); !reflect.DeepEqual(got, []store.ID{""}) {
			t.Fatalf("once started, looked for on %v", got)
		}
	}
	m.mu.Lock()
	m.sweep[""] = true
	m.mu.Unlock()
	if got := m.refusalServers(ctx); len(got) != 0 {
		t.Errorf("looked for on %v once every server was swept", got)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sweep != nil {
		t.Errorf("the sweep goes on: %v", m.sweep)
	}
}

// What a check refused while the panel was away, or before it took it, is
// taken once the module starts, and again each time it starts.
func TestRefusalsLeftBeforeStartAreTaken(t *testing.T) {
	e := newWebEnvOff(t)
	shop := e.site(t, "shop", web.SiteSource{Type: web.SourceUpload}, nil)
	dir := "sites/shop/releases/r4"
	e.write(t, path.Join(system.AccountDir(e.slug), dir, "x.php"), []byte(evalShell))
	in := CheckReleaseInput{Account: e.slug, Path: dir, Release: "r4", Resource: shop, AccountID: e.scope.ID, Name: "shop"}
	if _, err := CheckRelease.Call(ctx, e.Agent, in, agent.CallOptions{}); !ErrWebShell.Is(err) {
		t.Fatalf("the check = %v", err)
	}

	e.TurnOn(t, "security")
	f := e.awaitFinding(t, "x.php")
	if f.Path != dir+"/x.php" {
		t.Fatalf("the finding = %+v", f)
	}
	if refused := e.refusals(t); len(refused) != 1 || refused[0].Release != "r4" || refused[0].Site != shop {
		t.Fatalf("refusals = %+v", refused)
	}
	out, err := TakeRefusals.Call(ctx, e.Agent, TakeRefusalsInput{}, agent.CallOptions{})
	if err != nil || len(out.Refusals) != 0 {
		t.Fatalf("the record is still on the server: %+v, %v", out.Refusals, err)
	}

	e.TurnOff(t, "security")
	dir = "sites/shop/releases/r5"
	e.write(t, path.Join(system.AccountDir(e.slug), dir, "y.php"), []byte(evalShell))
	in.Path, in.Release = dir, "r5"
	if _, err := CheckRelease.Call(ctx, e.Agent, in, agent.CallOptions{}); !ErrWebShell.Is(err) {
		t.Fatalf("the check while the module was off = %v", err)
	}
	e.TurnOn(t, "security")
	if f := e.awaitFinding(t, "y.php"); f.Path != dir+"/y.php" {
		t.Fatalf("the finding once the module started again = %+v", f)
	}
}

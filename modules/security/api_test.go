package security

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Every operation is described, carries its risk, and each that changes
// something takes dryRun and an Idempotency-Key.
func TestOperationsAreDescribed(t *testing.T) {
	_, a := humatest.New(t)
	New().RegisterAPI(a, &modules.Services{})
	count := 0
	for p, item := range a.OpenAPI().Paths {
		for method, op := range map[string]*huma.Operation{http.MethodGet: item.Get, http.MethodPost: item.Post, http.MethodDelete: item.Delete} {
			if op == nil {
				continue
			}
			count++
			if op.Summary == "" || op.Description == "" || op.Extensions["x-racksail-risk"] == nil {
				t.Errorf("%s %s (%s) needs a summary, a description and a risk", method, p, op.OperationID)
			}
			if method == http.MethodGet {
				continue
			}
			dry, key := false, false
			for _, param := range op.Parameters {
				dry = dry || (param.In == "query" && param.Name == "dryRun")
				key = key || (param.In == "header" && param.Name == "Idempotency-Key")
			}
			if !dry || !key {
				t.Errorf("%s %s takes dryRun %v and an Idempotency-Key %v", method, p, dry, key)
			}
		}
	}
	if count != 11 {
		t.Errorf("%d operations, want 11", count)
	}
}

// apiAs serves the module's operations to an actor.
func apiAs(t *testing.T, e *modulestest.Env, m *Module, actor *auth.Actor) humatest.TestAPI {
	t.Helper()
	_, a := humatest.New(t)
	a.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		next(huma.WithContext(ctx, auth.WithActor(ctx.Context(), actor)))
	})
	m.RegisterAPI(a, e.Services)
	return a
}

func decodeBody[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return v
}

// owner is a person who runs one account.
func owner(acct store.ID) *auth.Actor {
	return &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Source: auth.SourceUI,
		Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: store.AccountScope(acct)}}}
}

// Lists show what the caller may see a page at a time, the pages filled
// from the caller's own accounts; a change previews with dryRun and is
// recorded in the audit log once made.
func TestFindingOperations(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	e.TurnOn(t, "security")
	mine, theirs := e.Account(t), e.Account(t)
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	var ids []string
	for i, scope := range []store.Scope{mine, theirs, mine, theirs, mine, mine, mine} {
		f := Finding{
			Account: scope.ID, Scope: scope, Path: fmt.Sprintf("sites/blog/x%d.php", i), Engine: "rules", Rule: "php.eval.request",
			Title: "Runs PHP code a request sends", Severity: SeverityHigh, State: StateOpen, FirstSeen: base, LastSeen: base.Add(time.Duration(i) * time.Minute),
		}
		f.ID = f.key()
		if err := m.putFinding(ctx, f); err != nil {
			t.Fatal(err)
		}
		if scope == mine {
			ids = append(ids, f.ID)
		}
	}

	api := apiAs(t, e, m, owner(mine.ID))
	var seen []string
	cursor := ""
	for pages := 0; ; pages++ {
		if pages > 5 {
			t.Fatal("the pages never end")
		}
		url := "/api/v1/security/findings?limit=2"
		if cursor != "" {
			url += "&cursor=" + cursor
		}
		resp := api.Get(url)
		if resp.Code != http.StatusOK {
			t.Fatalf("findings = %d %s", resp.Code, resp.Body)
		}
		page := decodeBody[FindingList](t, resp.Body.Bytes())
		for _, f := range page.Items {
			if f.Account != mine.ID {
				t.Fatalf("the owner sees %s's finding", f.Account)
			}
			seen = append(seen, f.ID)
		}
		if page.Next == "" {
			break
		}
		if len(page.Items) != 2 {
			t.Fatalf("a page before the last has %d findings", len(page.Items))
		}
		cursor = page.Next
	}
	if len(seen) != len(ids) || seen[0] != ids[len(ids)-1] {
		t.Fatalf("the owner's pages = %v, want %v newest first", seen, ids)
	}
	if resp := api.Get("/api/v1/security/findings?cursor=nope"); resp.Code != http.StatusBadRequest {
		t.Errorf("a bad cursor = %d %s", resp.Code, resp.Body)
	}
	if resp := apiAs(t, e, m, e.Admin).Get("/api/v1/security/findings?limit=500"); resp.Code != http.StatusOK || len(decodeBody[FindingList](t, resp.Body.Bytes()).Items) != 7 {
		t.Errorf("the admin's findings = %d %s", resp.Code, resp.Body)
	}
	// The summary counts what each may see, however many there are.
	for _, c := range []struct {
		who  *auth.Actor
		open int
	}{{owner(mine.ID), len(ids)}, {e.Admin, 7}} {
		resp := apiAs(t, e, m, c.who).Get("/api/v1/security/summary")
		if resp.Code != http.StatusOK {
			t.Fatalf("the summary = %d %s", resp.Code, resp.Body)
		}
		sum := decodeBody[Summary](t, resp.Body.Bytes())
		if sum.Open != c.open || sum.Severity["high"] != c.open || sum.Quarantined == nil || *sum.Quarantined != 0 {
			t.Errorf("%s's summary = %+v, want %d open", c.who.Name, sum, c.open)
		}
	}

	// Another account's finding is not there for the owner.
	theirsRows, _ := m.records().list(ctx, recordQuery{Kind: recFinding, Accounts: []string{string(theirs.ID)}})
	other := decodeRows[Finding](theirsRows)[0]
	if resp := api.Post("/api/v1/security/findings/"+other.ID+"/state", map[string]any{"state": "ignored"}); resp.Code != http.StatusNotFound {
		t.Errorf("marking another account's finding = %d %s", resp.Code, resp.Body)
	}

	// A preview changes nothing; the change is made once, and recorded.
	id := ids[0]
	resp := api.Post("/api/v1/security/findings/"+id+"/state?dryRun=true", "Idempotency-Key: mark-safe-1", map[string]any{"state": "ignored"})
	if resp.Code != http.StatusOK || decodeBody[Finding](t, resp.Body.Bytes()).State != StateIgnored {
		t.Fatalf("the preview = %d %s", resp.Code, resp.Body)
	}
	if row, _ := m.records().get(ctx, recFinding, id); decodeRows[Finding]([]recordRow{row})[0].State != StateOpen {
		t.Fatal("the preview changed the finding")
	}
	resp = api.Post("/api/v1/security/findings/"+id+"/state", "Idempotency-Key: mark-safe-1", map[string]any{"state": "ignored"})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("marking it safe = %d %s", resp.Code, resp.Body)
	}
	row, _ := m.records().get(ctx, recFinding, id)
	if f := decodeRows[Finding]([]recordRow{row})[0]; f.State != StateIgnored || f.By == "" {
		t.Fatalf("the finding = %+v", f)
	}
	records, _, err := e.Events.QueryAudit(ctx, events.Query{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	audited := 0
	for _, r := range records {
		if r.Action == "security.finding.ignored" && r.Scope == mine {
			audited++
		}
	}
	if audited != 1 {
		t.Errorf("%d audit records of marking it safe: %+v", audited, records)
	}

	// Quarantined files and runs are paged too.
	for _, p := range []string{"/api/v1/security/quarantine?limit=1", "/api/v1/security/runs?limit=1"} {
		if resp := api.Get(p); resp.Code != http.StatusOK {
			t.Errorf("%s = %d %s", p, resp.Code, resp.Body)
		}
	}
}

// A quarantine's preview asks the agent whether the file is there to move
// and says when the copy would be deleted, moving nothing; a file gone
// since it was found is reported as moved.
func TestQuarantinePreview(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	e.TurnOn(t, "security")
	acct := e.Account(t)
	slug, err := slugOf(ctx, e.Store, acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	backend := e.Machine.Backend()
	dir := "/"
	for _, part := range strings.Split(strings.TrimPrefix(system.AccountDir(slug)+"/sites/blog", "/"), "/") {
		dir = path.Join(dir, part)
		_ = backend.Files.Mkdir(ctx, dir, 0o755, rootOwner)
	}
	file := system.AccountDir(slug) + "/sites/blog/shell.php"
	if err := backend.Files.WriteFile(ctx, file, []byte(wso), 0o640, rootOwner); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(wso))
	now := time.Now().UTC()
	f := Finding{
		Account: acct.ID, Scope: acct, Path: "sites/blog/shell.php", Engine: "rules", Rule: "php.eval.request", Title: "Runs PHP code a request sends",
		Severity: SeverityHigh, State: StateOpen, SHA256: hex.EncodeToString(sum[:]), FirstSeen: now, LastSeen: now,
	}
	f.ID = f.key()
	if err := m.putFinding(ctx, f); err != nil {
		t.Fatal(err)
	}
	api := apiAs(t, e, m, owner(acct.ID))
	url := "/api/v1/security/findings/" + f.ID + "/quarantine?dryRun=true"
	resp := api.Post(url, "Idempotency-Key: quarantine-1")
	if resp.Code != http.StatusOK {
		t.Fatalf("the preview = %d %s", resp.Code, resp.Body)
	}
	qf := decodeBody[QuarantinedFile](t, resp.Body.Bytes())
	if qf.Path != f.Path || qf.Size != int64(len(wso)) || !qf.Expires.After(now) {
		t.Fatalf("the preview = %+v", qf)
	}
	if _, err := backend.Files.Stat(ctx, file); err != nil {
		t.Fatalf("the preview moved the file: %v", err)
	}
	if row, _ := m.records().get(ctx, recFinding, f.ID); decodeRows[Finding]([]recordRow{row})[0].State != StateOpen {
		t.Fatal("the preview changed the finding")
	}

	if err := backend.Files.Remove(ctx, file); err != nil {
		t.Fatal(err)
	}
	resp = api.Post(url, "Idempotency-Key: quarantine-2")
	if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), "security.file_moved") {
		t.Fatalf("the preview of a file gone since = %d %s", resp.Code, resp.Body)
	}

	// Putting a file back is recorded in the audit log whether it works or
	// not.
	if err := backend.Files.WriteFile(ctx, file, []byte(wso), 0o640, rootOwner); err != nil {
		t.Fatal(err)
	}
	resp = api.Post("/api/v1/security/findings/"+f.ID+"/quarantine", "Idempotency-Key: quarantine-3")
	if resp.Code != http.StatusAccepted {
		t.Fatalf("the quarantine = %d %s", resp.Code, resp.Body)
	}
	held := decodeBody[QuarantinedFile](t, resp.Body.Bytes())
	if err := backend.Files.WriteFile(ctx, file, []byte("<?php echo 1;"), 0o644, rootOwner); err != nil {
		t.Fatal(err)
	}
	resp = api.Post("/api/v1/security/quarantine/"+held.ID+"/restore", "Idempotency-Key: restore-1", map[string]any{})
	if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), "security.restore_taken") {
		t.Fatalf("putting it back over a file = %d %s", resp.Code, resp.Body)
	}
	if err := backend.Users.CreateUser(ctx, system.User{Name: slug, Home: system.AccountDir(slug), Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	resp = api.Post("/api/v1/security/quarantine/"+held.ID+"/restore", "Idempotency-Key: restore-2", map[string]any{"path": "sites/blog/shell.php.txt"})
	if resp.Code != http.StatusAccepted {
		t.Fatalf("putting it back elsewhere = %d %s", resp.Code, resp.Body)
	}
	records, _, err := e.Events.QueryAudit(ctx, events.Query{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	outcomes := map[events.Outcome]int{}
	for _, r := range records {
		if r.Action == "security.file.restore" {
			outcomes[r.Outcome]++
		}
	}
	if outcomes[events.OutcomeFailed] != 1 || outcomes[events.OutcomeSuccess] != 1 {
		t.Errorf("the restores' audit records = %v", outcomes)
	}
}

// A site's findings are listed by its folder, a page at a time; the rules
// are there for anyone who reads findings, ClamAV's state only for those
// who read the server's; and the inbox reads an owner's own findings
// however many others the server holds.
func TestScopedReads(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	e.TurnOn(t, "security")
	mine, theirs := e.Account(t), e.Account(t)
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	put := func(scope store.Scope, p string, at time.Time) {
		t.Helper()
		f := Finding{
			Account: scope.ID, Scope: scope, Path: p, Engine: "rules", Rule: "php.eval.request",
			Title: "Runs PHP code a request sends", Severity: SeverityHigh, State: StateOpen, FirstSeen: at, LastSeen: at,
		}
		f.ID = f.key()
		if err := m.putFinding(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		put(mine, fmt.Sprintf("sites/blog/x%d.php", i), base.Add(time.Duration(i)*time.Minute))
	}
	put(mine, "sites/blog2/x.php", base.Add(time.Hour))
	put(mine, "sites/shop/x.php", base.Add(time.Hour))
	// More of another account's, newer than the owner's, than the inbox
	// shows.
	for i := range maxInboxFindings + 10 {
		put(theirs, fmt.Sprintf("sites/other/x%d.php", i), base.Add(2*time.Hour+time.Duration(i)*time.Second))
	}

	api := apiAs(t, e, m, owner(mine.ID))
	var seen []string
	url := "/api/v1/security/findings?account=" + string(mine.ID) + "&folder=sites/blog&limit=2"
	for cursor, pages := "", 0; pages < 5; pages++ {
		resp := api.Get(url + cursor)
		if resp.Code != http.StatusOK {
			t.Fatalf("the site's findings = %d %s", resp.Code, resp.Body)
		}
		page := decodeBody[FindingList](t, resp.Body.Bytes())
		for _, f := range page.Items {
			seen = append(seen, f.Path)
		}
		if page.Next == "" {
			break
		}
		cursor = "&cursor=" + page.Next
	}
	if strings.Join(seen, ",") != "sites/blog/x2.php,sites/blog/x1.php,sites/blog/x0.php" {
		t.Fatalf("the site's findings = %v", seen)
	}
	for _, bad := range []string{"folder=../x&account=" + string(mine.ID), "folder=sites/blog"} {
		if resp := api.Get("/api/v1/security/findings?" + bad); resp.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d %s", bad, resp.Code, resp.Body)
		}
	}

	resp := api.Get("/api/v1/security/engines")
	if resp.Code != http.StatusOK {
		t.Fatalf("the engines for an owner = %d %s", resp.Code, resp.Body)
	}
	if eng := decodeBody[Engines](t, resp.Body.Bytes()); len(eng.Rules) == 0 || eng.ClamAV != nil {
		t.Errorf("the engines for an owner = %+v", eng)
	}
	stranger := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "stranger", Source: auth.SourceUI}
	if resp := apiAs(t, e, m, stranger).Get("/api/v1/security/engines"); resp.Code != http.StatusForbidden {
		t.Errorf("the engines for someone with no grants = %d %s", resp.Code, resp.Body)
	}

	items, err := m.inboxItems(ctx, inbox.Query{Scopes: []store.Scope{mine}, Now: base})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 5 {
		t.Fatalf("the owner's inbox holds %d items", len(items))
	}
	for _, it := range items {
		if it.Scope != mine {
			t.Fatalf("the owner's inbox holds %+v", it)
		}
	}
	all, err := m.inboxItems(ctx, inbox.Query{All: true, Now: base})
	if err != nil {
		t.Fatal(err)
	}
	listed, more := 0, []inbox.Item{}
	for _, it := range all {
		if it.Code == "more_findings" {
			more = append(more, it)
		} else {
			listed++
		}
	}
	if listed != maxInboxFindings || len(more) != 1 || more[0].Params["count"] != "15" {
		t.Errorf("the admin's inbox lists %d findings, and counts the rest in %+v", listed, more)
	}
}

// Open findings past those the inbox lists one by one are counted in an
// item for each owner who has more, as grave as the gravest of them, so
// they don't go missing from the inbox while its own items stand in for
// the alerts of what scans find.
func TestFindingsPastTheInboxLimit(t *testing.T) {
	m := New()
	e := modulestest.New(t, modulestest.Options{}, append(lifecycleDeps(capabilitiestest.NewFiles()), m)...)
	e.TurnOn(t, "security")
	mine, theirs := e.Account(t), e.Account(t)
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	var found []Finding
	put := func(scope store.Scope, p string, sev Severity, at time.Time) {
		t.Helper()
		f := Finding{
			Account: scope.ID, Scope: scope, Path: p, Engine: "rules", Rule: "php.eval.request",
			Title: "Runs PHP code a request sends", Severity: sev, State: StateOpen, FirstSeen: at, LastSeen: at,
		}
		f.ID = f.key()
		if err := m.putFinding(ctx, f); err != nil {
			t.Fatal(err)
		}
		found = append(found, f)
	}
	// Three of the owner's, one of them a known shell, and more of another
	// account's, all newer, than the inbox lists.
	put(mine, "sites/blog/a.php", SeverityCritical, base)
	put(mine, "sites/blog/b.php", SeverityMedium, base.Add(time.Minute))
	put(mine, "sites/blog/c.php", SeverityMedium, base.Add(2*time.Minute))
	for i := range maxInboxFindings + 2 {
		put(theirs, fmt.Sprintf("sites/other/x%d.php", i), SeverityHigh, base.Add(time.Hour+time.Duration(i)*time.Second))
	}
	inboxOf := func(q inbox.Query) (int, map[string]inbox.Item) {
		t.Helper()
		items, err := m.inboxItems(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		listed, more := 0, map[string]inbox.Item{}
		for _, it := range items {
			if it.Code == "more_findings" {
				more[it.ID] = it
			} else if strings.HasPrefix(it.ID, "security.finding/") {
				listed++
			}
		}
		return listed, more
	}

	listed, more := inboxOf(inbox.Query{All: true, Now: base})
	it, ok := more["security.findings"]
	if listed != maxInboxFindings || len(more) != 1 || !ok {
		t.Fatalf("the admin's inbox lists %d findings, and counts the rest in %+v", listed, more)
	}
	if it.Params["count"] != "5" || it.Params["limit"] != strconv.Itoa(maxInboxFindings) || it.Severity != events.SeverityCritical ||
		it.Scope != store.ServerScope() || it.Access.Permission != PermFindingRead || it.Access.Scope != store.ServerScope() ||
		!it.Time.Equal(base.Add(time.Hour+time.Second)) {
		t.Errorf("the rest of the admin's findings = %+v", it)
	}

	// Someone who runs both accounts sees what each has past the limit,
	// for those who may read each account's findings.
	listed, more = inboxOf(inbox.Query{Scopes: []store.Scope{mine, theirs}, Now: base})
	own, other := more["security.findings/"+string(mine.ID)], more["security.findings/"+string(theirs.ID)]
	if listed != maxInboxFindings || len(more) != 2 {
		t.Fatalf("the inbox of both accounts lists %d findings, and counts the rest in %+v", listed, more)
	}
	if own.Params["count"] != "3" || own.Severity != events.SeverityCritical || own.Access.Scope != mine || !own.Time.Equal(base.Add(2*time.Minute)) {
		t.Errorf("the rest of the owner's findings = %+v", own)
	}
	if other.Params["count"] != "2" || other.Severity != events.SeverityError || other.Access.Scope != theirs {
		t.Errorf("the rest of the other account's findings = %+v", other)
	}
	// The owner's own inbox lists all three.
	if listed, more := inboxOf(inbox.Query{Scopes: []store.Scope{mine}, Now: base}); listed != 3 || len(more) != 0 {
		t.Errorf("the owner's inbox lists %d findings, and counts %+v", listed, more)
	}

	// Once those past the limit were dealt with, the inbox lists all that
	// are left.
	for _, f := range found[:5] {
		f.State = StateIgnored
		f.Changed = base
		if err := m.putFinding(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	if listed, more := inboxOf(inbox.Query{All: true, Now: base}); listed != maxInboxFindings || len(more) != 0 {
		t.Errorf("with %d open findings, the admin's inbox lists %d, and counts %+v", maxInboxFindings, listed, more)
	}
}

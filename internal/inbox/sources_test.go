package inbox

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/edge"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

type noteSpec struct {
	Name string `json:"name"`
}

type noteStatus struct {
	store.Status
}

var (
	noteKind = store.Define[noteSpec, noteStatus](store.KindInfo{
		Name: "inboxtest.note", Prefix: "itnote", Scope: store.ScopeAccount, Title: "Note", Plural: "notes",
		Description: "A note, for the inbox tests.", UI: store.UIHints{TitleField: "name"},
	})
	settingKind = store.Define[noteSpec, noteStatus](store.KindInfo{
		Name: "core.inboxtest", Prefix: "itset", Scope: store.ScopeServer, Title: "Setting", Plural: "settings",
		Description: "A setting of the core, which backups don't suggest themselves for.",
	})
)

func kindsForTest(t *testing.T) *store.KindRegistry {
	t.Helper()
	kinds := store.NewKindRegistry()
	for _, k := range []store.Kind{noteKind, settingKind} {
		if err := kinds.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	return kinds
}

// putNote stores a note with the given phase in its status.
func putNote(t *testing.T, st store.Store, scope store.Scope, name string, phase store.Phase, message string) store.ID {
	t.Helper()
	ctx := t.Context()
	r := &store.Resource{Meta: store.Meta{Kind: noteKind.Name(), Scope: scope}, Spec: json.RawMessage(`{"name":"` + name + `"}`)}
	if err := st.Write(ctx, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	status := store.Status{Phase: phase, Message: message, ObservedGeneration: 1}
	status.SetCondition(store.Condition{Type: "Ready", Status: store.ConditionFalse}, time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC))
	if err := store.SetStatus(ctx, st, r.ID, status); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func TestFailedJobs(t *testing.T) {
	ctx := t.Context()
	q := jobs.NewMemory(ctx, jobs.ManagerOptions{Log: quiet})
	fail := true
	if err := q.Handle(jobs.Type{Name: "inboxtest.work", Run: func(ctx context.Context, job *jobs.Job, args json.RawMessage, r jobs.Reporter) (any, error) {
		if fail {
			return nil, i18n.ErrUnavailable.New("what", "The mirror")
		}
		return nil, nil
	}}); err != nil {
		t.Fatal(err)
	}
	q.Start()
	acct := store.AccountScope(store.NewID("acct"))
	owner := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "owner", Grants: []auth.Grant{{Role: auth.RoleOwner, Scope: acct}}}
	run := func(opts jobs.Options) *jobs.Job {
		t.Helper()
		j, err := q.Enqueue(ctx, "inboxtest.work", nil, opts)
		if err != nil {
			t.Fatal(err)
		}
		j, err = q.Wait(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	mine := run(jobs.Options{Title: "Install PHP", Actor: owner, Scope: acct})
	theirs := run(jobs.Options{Title: "Install Node", Actor: alice, Scope: store.AccountScope(store.NewID("acct"))})
	undone := run(jobs.Options{Title: "Change a site", Actor: owner, Scope: acct, ChangeSet: store.NewID("chg")})
	stillFailed := run(jobs.Options{Title: "Create a site", Actor: owner, Scope: acct, ChangeSet: store.NewID("chg")})
	changeSets := map[store.ID]*changeset.ChangeSet{
		undone.ChangeSet:      {ID: undone.ChangeSet, State: changeset.StateUndone},
		stillFailed.ChangeSet: {ID: stillFailed.ChangeSet, State: changeset.StateFailed, Changes: []changeset.ResourceChange{{Op: changeset.OpCreate}}},
	}
	src := FailedJobs{Queue: q, ChangeSets: func(ctx context.Context, id store.ID) (*changeset.ChangeSet, error) {
		if cs, ok := changeSets[id]; ok {
			return cs, nil
		}
		return nil, i18n.ErrNotFound.New("what", string(id))
	}}
	now := time.Now()
	items, err := src.Items(ctx, Query{Actor: owner, Scopes: []store.Scope{acct}, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(items), []string{"job:" + string(stillFailed.ID), "job:" + string(mine.ID)}; !slices.Equal(got, want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
	it := items[0]
	if it.Code != "job_failed" || it.Params["title"] != "Create a site" || it.Message != "The mirror isn't available right now. Try again in a moment." ||
		it.Access.Job == nil || it.Version != string(stillFailed.ID) {
		t.Errorf("item = %+v", it)
	}
	var types []ActionType
	for _, a := range it.Actions {
		types = append(types, a.Type)
	}
	if !slices.Equal(types, []ActionType{ActionRetryJob, ActionUndoChangeSet, ActionOpenJob}) {
		t.Errorf("actions = %v", types)
	}
	all, _ := src.Items(ctx, Query{All: true, Now: now})
	if !slices.Contains(ids(all), "job:"+string(theirs.ID)) {
		t.Errorf("everything = %v", ids(all))
	}
	// A job that ran again, or failed long ago, needs nothing more.
	fail = false
	if _, err := q.Retry(ctx, mine.ID, jobs.RetryOptions{Actor: owner}); err != nil {
		t.Fatal(err)
	}
	items, _ = src.Items(ctx, Query{All: true, Now: now})
	if slices.Contains(ids(items), "job:"+string(mine.ID)) {
		t.Errorf("a retried job still shows: %v", ids(items))
	}
	if items, _ := src.Items(ctx, Query{All: true, Now: now.Add(8 * 24 * time.Hour)}); len(items) != 0 {
		t.Errorf("old failures = %v", ids(items))
	}
}

func TestResources(t *testing.T) {
	kinds := kindsForTest(t)
	st := store.NewMemory(kinds)
	acct, other := store.AccountScope(store.NewID("acct")), store.AccountScope(store.NewID("acct"))
	failed := putNote(t, st, acct, "broken", store.PhaseFailed, "The disk is full.")
	degraded := putNote(t, st, acct, "slow", store.PhaseDegraded, "One of two workers runs.")
	putNote(t, st, acct, "fine", store.PhaseReady, "")
	elsewhere := putNote(t, st, other, "theirs", store.PhaseFailed, "Gone.")
	src := Resources{Store: st, Kinds: kinds}
	items, err := src.Items(t.Context(), Query{Scopes: []store.Scope{acct}, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	if len(items) != 2 {
		t.Fatalf("items = %v", ids(items))
	}
	f := byID["resource:"+string(failed)]
	if f.Severity != events.SeverityError || f.Code != "resource_failed" || f.Title != "Note broken isn't working" || f.Message != "The disk is full." ||
		f.Access.Resource == nil || f.Access.Resource.ID != failed || !f.Time.Equal(time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("failed = %+v", f)
	}
	if d := byID["resource:"+string(degraded)]; d.Severity != events.SeverityWarning || d.Code != "resource_degraded" || d.Actions[0].Type != ActionOpenResource {
		t.Errorf("degraded = %+v", d)
	}
	all, _ := src.Items(t.Context(), Query{All: true})
	if !slices.Contains(ids(all), "resource:"+string(elsewhere)) || len(all) != 3 {
		t.Errorf("everything = %v", ids(all))
	}
	// Someone granted single resources sees only those.
	collaborator := &auth.Actor{Grants: []auth.Grant{{Role: auth.RoleCollaborator, Scope: other, Object: elsewhere}}}
	if items, _ := src.Items(t.Context(), Query{Actor: collaborator}); !slices.Equal(ids(items), []string{"resource:" + string(elsewhere)}) {
		t.Errorf("collaborator = %v", ids(items))
	}
	if items, _ := src.Items(t.Context(), Query{Actor: bob}); len(items) != 0 {
		t.Errorf("without grants = %v", ids(items))
	}
	// A status that has a code brings it along, so the message is said in
	// the person's language.
	coded := store.Status{Phase: store.PhaseDegraded, Message: "The last 3 notifications couldn't be sent: a.test doesn't resolve.", ObservedGeneration: 1,
		Code: "notify.sending_fails", Params: map[string]any{"count": 3}}
	if err := store.SetStatus(t.Context(), st, degraded, coded); err != nil {
		t.Fatal(err)
	}
	items, _ = src.Items(t.Context(), Query{Scopes: []store.Scope{acct}, Now: time.Now()})
	for _, it := range items {
		if it.ID == "resource:"+string(degraded) && (it.Message != coded.Message || it.MessageCode != coded.Code || it.MessageParams["count"] != float64(3)) {
			t.Errorf("a coded status = %+v", it)
		}
	}
	// The version changes with what is wrong.
	before := f.Version
	if err := store.SetStatus(t.Context(), st, failed, store.Status{Phase: store.PhaseFailed, Message: "The disk is still full.", ObservedGeneration: 1}); err != nil {
		t.Fatal(err)
	}
	items, _ = src.Items(t.Context(), Query{All: true})
	for _, it := range items {
		if it.Subject == failed && it.Version == before {
			t.Error("a new reason kept the version")
		}
	}
}

func TestAlerts(t *testing.T) {
	log := events.NewMemory(100)
	ctx := t.Context()
	acct := store.AccountScope(store.NewID("acct"))
	site := store.NewID("site")
	publish := func(e events.Event) {
		t.Helper()
		if err := log.Publish(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	corrected, _ := json.Marshal(events.Drift{Source: "resync", Corrected: true})
	open, _ := json.Marshal(events.Drift{Source: "agent", Corrected: false})
	publish(events.Event{Type: "web.site.deploy_failed", Severity: events.SeverityWarning, Subject: site, Kind: "web.site", Scope: acct, Message: "The deploy failed."})
	publish(events.Event{Type: "web.site.deploy_failed", Severity: events.SeverityError, Subject: site, Kind: "web.site", Scope: acct, Message: "The deploy failed again."})
	publish(events.Event{Type: "web.site.failed", Severity: events.SeverityError, Subject: site, Kind: "web.site", Scope: acct, Message: "Applying failed."})
	publish(events.Event{Type: "web.site.drifted", Severity: events.SeverityWarning, Subject: site, Kind: "web.site", Scope: acct, Message: "Put back.", Data: corrected})
	publish(events.Event{Type: "web.site.drifted", Severity: events.SeverityWarning, Subject: store.NewID("site"), Kind: "web.site", Scope: acct, Message: "Changed.", Data: open})
	publish(events.Event{Type: events.ChangeSetFailed.Name, Severity: events.SeverityError, Scope: acct, Message: "Couldn't apply."})
	publish(events.Event{Type: events.HookDisabled.Name, Severity: events.SeverityWarning, Scope: store.ServerScope(), Message: "A hook was switched off."})
	publish(events.Event{Type: "web.site.created", Severity: events.SeverityInfo, Scope: acct, Message: "Created."})

	src := Alerts{Events: log}
	items, err := src.Items(ctx, Query{All: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	// Newest first: the switched-off hook, the drift nothing put back yet,
	// then the deploys.
	if len(items) != 3 || items[0].ID != "alert:"+events.HookDisabled.Name || items[2].ID != "alert:web.site.deploy_failed:"+string(site) {
		t.Fatalf("items = %v", ids(items))
	}
	deploy := items[2]
	if deploy.Count != 2 || deploy.Severity != events.SeverityError || deploy.Title != "The deploy failed again." || deploy.Event == nil ||
		deploy.Version != string(deploy.Event.ID) || deploy.Access.Permission != PermEventRead || deploy.Access.Scope != acct {
		t.Errorf("deploy = %+v", deploy)
	}
	if items, _ := src.Items(ctx, Query{Scopes: []store.Scope{acct}, Now: time.Now()}); len(items) != 2 {
		t.Errorf("an account's = %v", ids(items))
	}
	if items, _ := src.Items(ctx, Query{All: true, Now: time.Now().Add(96 * time.Hour)}); len(items) != 0 {
		t.Errorf("old alerts = %v", ids(items))
	}
}

// What the agent saw change on a resource stops being an alert once
// Racksail puts the resource's settings back, and is one again when the
// agent sees it change after that.
func TestDriftPutRightIsNoAlert(t *testing.T) {
	log := events.NewMemory(100)
	ctx := t.Context()
	svc := store.NewID("ailocal")
	drift := func(corrected bool, message string) {
		t.Helper()
		data, _ := json.Marshal(events.Drift{Source: map[bool]string{true: "resync", false: "agent"}[corrected], Corrected: corrected})
		if err := log.Publish(ctx, events.Event{Type: "ai.local.drifted", Severity: events.SeverityWarning, Subject: svc, Kind: "ai.local",
			Scope: store.ServerScope(), Message: message, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	src := Alerts{Events: log}
	alerts := func() []string {
		t.Helper()
		items, err := src.Items(ctx, Query{All: true, Now: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			out = append(out, fmt.Sprintf("%s (%d)", it.Title, it.Count))
		}
		return out
	}
	drift(false, "Changed on the server: racksail-ai-llama.service failed.")
	if got := alerts(); !slices.Equal(got, []string{"Changed on the server: racksail-ai-llama.service failed. (1)"}) {
		t.Fatalf("reported = %q", got)
	}
	drift(true, "The server no longer matched these settings; Racksail put them back.")
	if got := alerts(); len(got) != 0 {
		t.Errorf("put back = %q", got)
	}
	drift(false, "Changed on the server: racksail-ai-llama.socket failed.")
	if got := alerts(); !slices.Equal(got, []string{"Changed on the server: racksail-ai-llama.socket failed. (1)"}) {
		t.Errorf("changed again = %q", got)
	}
}

// An alert is over once a later event ends it, as a disk that is healthy
// again ends its failing, while the same alert about something else stays,
// and one raised again after it ended shows from then on.
func TestAlertsEndWhenWhatTheySaidIsOver(t *testing.T) {
	log := events.NewMemory(100)
	ctx := t.Context()
	disk, other := store.NewID("disk"), store.NewID("disk")
	service := []string{"service", "check"}
	types := []events.Type{
		{Name: "storage.disk.health_failed", Severity: events.SeverityCritical},
		{Name: "storage.disk.health_recovered", Severity: events.SeverityInfo, Ends: []string{"storage.disk.health_failed"}},
		{Name: "monitoring.service.down", Severity: events.SeverityError, About: service},
		{Name: "monitoring.service.up", Severity: events.SeverityInfo, About: service, Ends: []string{"monitoring.service.down"}},
	}
	publish := func(typ string, sev events.Severity, subject store.ID, message string, data map[string]string) {
		t.Helper()
		raw, _ := json.Marshal(data)
		if err := log.Publish(ctx, events.Event{Type: typ, Severity: sev, Subject: subject, Scope: store.ServerScope(), Message: message, Data: raw}); err != nil {
			t.Fatal(err)
		}
	}
	src := Alerts{Events: log, Types: func() []events.Type { return types }}
	alerts := func() []string {
		t.Helper()
		items, err := src.Items(ctx, Query{All: true, Now: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			out = append(out, fmt.Sprintf("%s (%d)", it.Title, it.Count))
		}
		slices.Sort(out)
		return out
	}

	publish("storage.disk.health_failed", events.SeverityCritical, disk, "The disk WD-1 is failing.", nil)
	publish("storage.disk.health_failed", events.SeverityCritical, other, "The disk WD-2 is failing.", nil)
	publish("monitoring.service.down", events.SeverityError, "", "Local model service is down.", map[string]string{"service": "Local model service", "check": "socket"})
	publish("monitoring.service.down", events.SeverityError, "", "SSH is down.", map[string]string{"service": "SSH", "check": "ssh"})
	if got, want := alerts(), []string{"Local model service is down. (1)", "SSH is down. (1)", "The disk WD-1 is failing. (1)", "The disk WD-2 is failing. (1)"}; !slices.Equal(got, want) {
		t.Fatalf("before anything ended = %q, want %q", got, want)
	}

	// The first disk recovers and the local model service works again; the
	// other disk and SSH, which share a subject with them or have none, are
	// still as they were.
	publish("storage.disk.health_recovered", events.SeverityInfo, disk, "The disk WD-1 is healthy again.", nil)
	publish("monitoring.service.up", events.SeverityInfo, "", "Local model service works again.", map[string]string{"service": "Local model service", "check": "socket"})
	if got, want := alerts(), []string{"SSH is down. (1)", "The disk WD-2 is failing. (1)"}; !slices.Equal(got, want) {
		t.Errorf("once two ended = %q, want %q", got, want)
	}

	// Failing again, the disk shows again, counted from when it recovered.
	publish("storage.disk.health_failed", events.SeverityCritical, disk, "The disk WD-1 is failing again.", nil)
	if got, want := alerts(), []string{"SSH is down. (1)", "The disk WD-1 is failing again. (1)", "The disk WD-2 is failing. (1)"}; !slices.Equal(got, want) {
		t.Errorf("raised again = %q, want %q", got, want)
	}

	// A service's other check is something else, with an item of its own.
	publish("monitoring.service.down", events.SeverityError, "", "Local model service is down: its api check fails.", map[string]string{"service": "Local model service", "check": "api"})
	items, err := src.Items(ctx, Query{All: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	var down []string
	for _, it := range items {
		if it.Event.Type == "monitoring.service.down" {
			down = append(down, it.ID)
		}
	}
	if len(down) != 2 || down[0] == down[1] || !strings.HasPrefix(down[0], "alert:monitoring.service.down:") {
		t.Errorf("the services' items = %q", down)
	}

	// Without the types, nothing ends anything, and the services' events,
	// which have no subject, are one alert.
	src.Types = nil
	if got, want := alerts(), []string{"Local model service is down: its api check fails. (3)", "The disk WD-1 is failing again. (2)", "The disk WD-2 is failing. (1)"}; !slices.Equal(got, want) {
		t.Errorf("without the types = %q, want %q", got, want)
	}
}

// Drift is over once a reconcile clears the resource's mark, even when it
// had nothing to put back, as when what the agent saw was a unit of the
// resource's that failed, which the resource's own status then says.
func TestDriftEndsWithTheResourcesMark(t *testing.T) {
	kinds := kindsForTest(t)
	st := store.NewMemory(kinds)
	acct := store.AccountScope(store.NewID("acct"))
	mark := func(id store.ID, drifted store.ConditionStatus) {
		t.Helper()
		status := store.Status{Phase: store.PhaseReady, ObservedGeneration: 1}
		status.SetCondition(store.Condition{Type: reconcile.ConditionDrifted, Status: drifted}, time.Now())
		if err := store.SetStatus(t.Context(), st, id, status); err != nil {
			t.Fatal(err)
		}
	}
	still := putNote(t, st, acct, "still", store.PhaseReady, "")
	mark(still, store.ConditionTrue)
	cleared := putNote(t, st, acct, "cleared", store.PhaseReady, "")
	mark(cleared, store.ConditionFalse)
	gone := store.NewID("itnote")
	log := events.NewMemory(100)
	open, _ := json.Marshal(events.Drift{Source: "agent"})
	for _, id := range []store.ID{still, cleared, gone} {
		if err := log.Publish(t.Context(), events.Event{Type: noteKind.Name() + ".drifted", Severity: events.SeverityWarning, Subject: id, Kind: noteKind.Name(),
			Scope: acct, Message: "Changed on the server: racksail-note.service failed.", Data: open}); err != nil {
			t.Fatal(err)
		}
	}
	items, err := Alerts{Events: log, Store: st}.Items(t.Context(), Query{All: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(items), []string{"alert:" + noteKind.Name() + ".drifted:" + string(still)}; !slices.Equal(got, want) {
		t.Errorf("drift = %v, want %v", got, want)
	}
	// Without the store, drift stays until Racksail says it put it back.
	if items, _ := (Alerts{Events: log}).Items(t.Context(), Query{All: true, Now: time.Now()}); len(items) != 3 {
		t.Errorf("drift without the store = %v", ids(items))
	}
}

func TestSecondStep(t *testing.T) {
	ctx := t.Context()
	since := time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	open := true
	alone := map[store.ID]bool{alice.ID: true, bob.ID: false}
	var failed error
	src := SecondStep{
		Open: func() (time.Time, bool) { return since, open },
		PasswordAlone: func(ctx context.Context, user store.ID) (bool, error) {
			is, known := alone[user]
			if !known {
				return false, store.ErrNotFound.New("what", string(user))
			}
			return is, failed
		},
	}
	items, err := src.Items(ctx, Query{Actor: alice, Now: since.Add(time.Hour)})
	if err != nil || len(items) != 1 {
		t.Fatalf("someone with a password alone = %+v, %v", items, err)
	}
	it := items[0]
	if it.Code != "sign_in_password_alone" || it.Severity != events.SeverityWarning || !it.Time.Equal(since) || it.Access.Permission != PermServerRead || it.Access.Scope != store.ServerScope() {
		t.Errorf("item = %+v", it)
	}
	if a := it.Actions[0]; a.Type != ActionOpenSettings || a.Target != "security" {
		t.Errorf("action = %+v", a)
	}
	// Who asks through a token of theirs is the same person.
	if items, err := src.Items(ctx, Query{Actor: &auth.Actor{Type: auth.ActorToken, ID: store.NewID("tok"), User: alice.ID}}); err != nil || !slices.Equal(ids(items), []string{it.ID}) {
		t.Errorf("their token = %v, %v", ids(items), err)
	}
	for who, actor := range map[string]*auth.Actor{
		"someone with a second step":   bob,
		"someone viewing it as alice":  {Type: auth.ActorUser, ID: alice.ID, Impersonator: bob.ID},
		"the developer":                {Type: auth.ActorUser, Name: "developer"},
		"something that isn't a user":  {Type: auth.ActorAddon, ID: store.NewID("addon"), User: store.NewID("user")},
		"nobody, for what Racksail is": nil,
	} {
		if items, err := src.Items(ctx, Query{Actor: actor}); err != nil || len(items) != 0 {
			t.Errorf("%s = %v, %v", who, ids(items), err)
		}
	}
	failed = i18n.ErrUnavailable.New("what", "The database")
	if _, err := src.Items(ctx, Query{Actor: alice}); !i18n.ErrUnavailable.Is(err) {
		t.Errorf("when it can't be told = %v", err)
	}
	open, failed = false, nil
	if items, err := src.Items(ctx, Query{Actor: alice}); err != nil || len(items) != 0 {
		t.Errorf("a panel nobody on the internet reaches = %v, %v", ids(items), err)
	}
}

func TestUpdates(t *testing.T) {
	m := sim.New(sim.Options{})
	client := agent.NewLocal(m.Backend(), quiet)
	src := Updates{Agent: client}
	ctx := t.Context()
	items, err := src.Items(ctx, Query{All: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Errorf("a fresh server = %+v", items)
	}
	m.OfferUpgrade("sudo", "1.9.17-1")
	m.OfferUpgrade("linux-image-amd64", "6.12.57-1")
	items, err = src.Items(ctx, Query{All: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(items); !slices.Equal(got, []string{"updates:packages", "updates:kernel"}) {
		t.Fatalf("items = %v", got)
	}
	pkgs, kernel := items[0], items[1]
	if pkgs.Params["count"] != "1" || pkgs.Title != "A package update is available" || pkgs.Access.Permission != PermServerRead || pkgs.Actions[0].Target != "install/updates" {
		t.Errorf("packages = %+v", pkgs)
	}
	if kernel.Params["version"] != "6.12.57-1" || kernel.Code != "kernel_available" {
		t.Errorf("kernel = %+v", kernel)
	}
	before := pkgs.Version
	m.OfferUpgrade("sudo", "1.9.17-2")
	items, _ = src.Items(ctx, Query{All: true, Now: time.Now()})
	if items[0].Version == before {
		t.Error("a newer package kept the version")
	}
	// Installing the kernel leaves a restart to do.
	if _, err := agent.UpgradePackages.Call(ctx, client, agent.UpgradeInput{Full: true}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	items, err = src.Items(ctx, Query{All: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(items), []string{"updates:restart"}) || items[0].Code != "restart_needed" || items[0].Severity != events.SeverityWarning {
		t.Errorf("after upgrading = %+v", items)
	}
}

func TestSecurityUpdates(t *testing.T) {
	debian := system.Package{Name: "sudo", Version: "1.9.17-1", Origin: "deb.debian.org"}
	fix := system.Package{Name: "openssl", Version: "3.5.4-1~deb13u1", Origin: "security.debian.org"}
	cases := []struct {
		pkgs     []system.Package
		severity events.Severity
		all      string
		message  string
	}{
		{[]system.Package{debian}, events.SeverityNotice, "", ""},
		{[]system.Package{debian, fix}, events.SeverityWarning, "false", "One of them fixes security problems."},
		{[]system.Package{fix}, events.SeverityWarning, "true", "It fixes security problems."},
		{[]system.Package{fix, fix}, events.SeverityWarning, "true", "They all fix security problems."},
	}
	for _, c := range cases {
		it := packagesItem(c.pkgs)
		if it.Severity != c.severity || it.Params["all"] != c.all || it.Message != c.message || it.Params["count"] != strconv.Itoa(len(c.pkgs)) {
			t.Errorf("%d packages = %+v", len(c.pkgs), it)
		}
	}
}

func selfSigned(t *testing.T, name string, notAfter time.Time) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: notAfter.Add(-90 * 24 * time.Hour), NotAfter: notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

// signedBy makes a certificate for name that lasts 12 hours, as the local
// CA's do, signed by a CA whose common name is issuer, with the CA's
// certificate after it in the chain.
func signedBy(t *testing.T, name, issuer string, notAfter time.Time) ([]byte, []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: issuer}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: notAfter.Add(-7 * 24 * time.Hour), NotAfter: notAfter.Add(7 * 24 * time.Hour),
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: notAfter.Add(-12 * time.Hour), NotAfter: notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...)
	return chain, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func TestCertificates(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	kinds := kindsForTest(t)
	st := store.NewMemory(kinds)
	acct := store.AccountScope(store.NewID("acct"))
	site := putNote(t, st, acct, "example.com", store.PhaseReady, "")
	m := sim.New(sim.Options{})
	client := agent.NewLocal(m.Backend(), quiet)
	chain, key := selfSigned(t, "mail.example.com", now.Add(3*24*time.Hour))
	if _, err := agent.InstallCertificate.Call(ctx, client, agent.CertificateInput{Name: "mail", Chain: chain, Key: key}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	chain, key = selfSigned(t, "db.example.com", now.Add(60*24*time.Hour))
	if _, err := agent.InstallCertificate.Call(ctx, client, agent.CertificateInput{Name: "db", Chain: chain, Key: key}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// The local CA's certificates last 12 hours and renew themselves, as
	// the edge's own do, so one only needs attention once it expired.
	chain, key = signedBy(t, "mail.internal", edge.LocalCAName+" - ECC Intermediate", now.Add(11*time.Hour))
	if _, err := agent.InstallCertificate.Call(ctx, client, agent.CertificateInput{Name: "submission", Chain: chain, Key: key}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	chain, key = signedBy(t, "imap.internal", edge.LocalCAName+" - ECC Intermediate", now.Add(-time.Hour))
	if _, err := agent.InstallCertificate.Call(ctx, client, agent.CertificateInput{Name: "imap", Chain: chain, Key: key}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	// Another CA's whose name only starts like the local CA's is no exception.
	chain, key = signedBy(t, "relay.example.com", edge.LocalCAName+"s Inc", now.Add(11*time.Hour))
	if _, err := agent.InstallCertificate.Call(ctx, client, agent.CertificateInput{Name: "relay", Chain: chain, Key: key}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	src := Certificates{
		Edge: func(ctx context.Context) ([]edge.Certificate, error) {
			return []edge.Certificate{
				{Subject: "example.com", Source: "acme", Status: edge.CertFailed, Error: "the CA couldn't reach the server", Owners: []store.ID{site}},
				{Subject: "soon.example.com", Source: "acme", Status: edge.CertValid, NotAfter: now.Add(5 * 24 * time.Hour)},
				{Subject: "old.example.com", Source: "uploaded", Status: edge.CertExpired, NotAfter: now.Add(-time.Hour)},
				{Subject: "fine.example.com", Source: "acme", Status: edge.CertValid, NotAfter: now.Add(60 * 24 * time.Hour)},
				{Subject: "dev.localhost", Source: "local", Status: edge.CertValid, NotAfter: now.Add(24 * time.Hour)},
				{Subject: "panel.example.com", Source: "acme", Status: edge.CertFailed, Owners: []store.ID{edge.PanelOwner}},
			}, nil
		},
		Agent: client, Store: st,
	}
	items, err := src.Items(ctx, Query{All: true, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	want := []string{"certificate:example.com", "certificate:soon.example.com", "certificate:old.example.com", "certificate:panel.example.com",
		"certificate:installed:imap", "certificate:installed:mail", "certificate:installed:relay"}
	if got := ids(items); !slices.Equal(got, want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
	failed := byID["certificate:example.com"]
	if failed.Code != "certificate_failed" || failed.Message != "the CA couldn't reach the server" || failed.Access.Resource == nil ||
		failed.Access.Resource.ID != site || failed.Scope != acct || failed.Actions[0].Target != string(site) {
		t.Errorf("failed = %+v", failed)
	}
	if soon := byID["certificate:soon.example.com"]; soon.Code != "certificate_expiring" || soon.Params["days"] != "5" ||
		soon.Access.Permission != PermServerRead {
		t.Errorf("soon = %+v", soon)
	}
	if old := byID["certificate:old.example.com"]; old.Code != "certificate_expired" || old.Severity != events.SeverityError {
		t.Errorf("expired = %+v", old)
	}
	if panel := byID["certificate:panel.example.com"]; panel.Access.Permission != PermServerRead || panel.Subject != "" {
		t.Errorf("the panel's = %+v", panel)
	}
	if mail := byID["certificate:installed:mail"]; mail.Code != "certificate_expiring" || mail.Params["name"] != "mail" {
		t.Errorf("installed = %+v", mail)
	}
	if imap := byID["certificate:installed:imap"]; imap.Code != "certificate_expired" || imap.Severity != events.SeverityError {
		t.Errorf("an expired certificate of the local CA = %+v", imap)
	}
}

// A certificate uploaded for sites is installed for the edge under its
// resource's ID: while the edge serves it, its expiry is one item, the
// edge's, about the site that uses it, rather than one more for its
// installed copy; once nothing serves it, the installed copy's item is
// about the certificate, for whoever may read it. Both call it by the name
// it is for.
func TestAnUploadedCertificateIsOneItem(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	st := store.NewMemory(kindsForTest(t))
	acct := store.AccountScope(store.NewID("acct"))
	site := putNote(t, st, acct, "shop", store.PhaseReady, "")
	served := putNote(t, st, acct, "Shop's certificate", store.PhaseReady, "")
	unused := putNote(t, st, acct, "Old shop's certificate", store.PhaseReady, "")
	m := sim.New(sim.Options{})
	client := agent.NewLocal(m.Backend(), quiet)
	for id, name := range map[store.ID]string{served: "shop.example.com", unused: "old.example.com"} {
		chain, key := selfSigned(t, name, now.Add(3*24*time.Hour))
		if _, err := agent.InstallCertificate.Call(ctx, client, agent.CertificateInput{Name: string(id), Chain: chain, Key: key}, agent.CallOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	src := Certificates{
		Edge: func(ctx context.Context) ([]edge.Certificate, error) {
			return []edge.Certificate{{
				Subject: string(served), Names: []string{"shop.example.com"}, Source: "uploaded", Status: edge.CertValid,
				NotAfter: now.Add(3 * 24 * time.Hour), Owners: []store.ID{site},
			}}, nil
		},
		Agent: client, Store: st,
	}
	items, err := src.Items(ctx, Query{All: true, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(items), []string{"certificate:" + string(served), "certificate:installed:" + string(unused)}; !slices.Equal(got, want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
	edgeItem, installed := items[0], items[1]
	if edgeItem.Params["name"] != "shop.example.com" || !strings.Contains(edgeItem.Title, "shop.example.com") || edgeItem.Subject != site ||
		edgeItem.Access.Resource == nil || edgeItem.Access.Resource.ID != site {
		t.Errorf("the served certificate's item = %+v", edgeItem)
	}
	if installed.Params["name"] != "old.example.com" || strings.Contains(installed.Title, string(unused)) || installed.Subject != unused ||
		installed.Scope != acct || installed.Access.Resource == nil || installed.Access.Resource.ID != unused ||
		len(installed.Actions) != 1 || installed.Actions[0].Target != string(unused) {
		t.Errorf("the unused certificate's item = %+v", installed)
	}
}

func TestSuggestions(t *testing.T) {
	ctx := t.Context()
	kinds := kindsForTest(t)
	st := store.NewMemory(kinds)
	m := sim.New(sim.Options{})
	states := map[string]string{"network": "on", "backups": "off", "storage": "off", "monitoring": "off"}
	src := Suggestions{
		Modules: func() []ModuleState {
			var out []ModuleState
			for _, id := range []string{"network", "backups", "storage", "monitoring", "web"} {
				out = append(out, ModuleState{ID: id, Name: id, State: states[id]})
			}
			return out
		},
		Store: st, Kinds: kinds, UnusedDisks: UnusedDisks(agent.NewLocal(m.Backend(), quiet), time.Minute),
	}
	items, err := src.Items(ctx, Query{All: true, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	// The simulated server has three empty disks, and nothing kept yet.
	if !slices.Equal(ids(items), []string{"suggestion:storage"}) || items[0].Params["count"] != "3" || items[0].Title != "3 disks aren't used yet" ||
		items[0].Access.Permission != PermModuleRead || items[0].Actions[0].Target != "modules/storage" {
		t.Errorf("a fresh server = %+v", items)
	}
	// Core settings aren't what backups are for; a module's resources are.
	ctxw := context.Background()
	core := &store.Resource{Meta: store.Meta{Kind: settingKind.Name(), Scope: store.ServerScope()}, Spec: json.RawMessage(`{"name":"x"}`)}
	st.Write(ctxw, store.WriteMeta{}, func(tx store.Tx) error { return tx.Create(ctxw, core) })
	if items, _ := src.Items(ctx, Query{All: true, Now: time.Now()}); slices.Contains(ids(items), "suggestion:backups") {
		t.Error("backups are suggested for core settings")
	}
	putNote(t, st, store.AccountScope(store.NewID("acct")), "kept", store.PhaseReady, "")
	states["web"] = "on"
	items, _ = src.Items(ctx, Query{All: true, Now: time.Now()})
	if got := ids(items); !slices.Equal(got, []string{"suggestion:backups", "suggestion:storage", "suggestion:monitoring"}) {
		t.Errorf("with data and a module on = %v", got)
	}
	states["backups"], states["storage"], states["monitoring"] = "on", "active", "on"
	if items, _ := src.Items(ctx, Query{All: true, Now: time.Now()}); len(items) != 0 {
		t.Errorf("with the modules on = %v", ids(items))
	}
}

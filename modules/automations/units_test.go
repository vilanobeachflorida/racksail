package automations

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestSchedules(t *testing.T) {
	for _, c := range []struct {
		schedule, tz, from, want string
	}{
		{"0 3 * * *", "", "2026-11-09T02:59:00Z", "2026-11-09T03:00:00Z"},
		{"0 3 * * *", "", "2026-11-09T03:00:00Z", "2026-11-10T03:00:00Z"},
		{"*/15 * * * *", "", "2026-11-09T10:07:30Z", "2026-11-09T10:15:00Z"},
		{"30 9 * * mon-fri", "", "2026-11-07T12:00:00Z", "2026-11-09T09:30:00Z"},
		{"0 0 1 * *", "", "2026-11-09T00:00:00Z", "2026-12-01T00:00:00Z"},
		{"@daily", "", "2026-11-09T12:00:00Z", "2026-11-10T00:00:00Z"},
		{"@every 90m", "", "2026-11-09T12:00:00Z", "2026-11-09T13:30:00Z"},
		{"0 3 * * *", "Europe/Lisbon", "2026-07-01T00:00:00Z", "2026-07-01T02:00:00Z"},
		{"0 12 13 * 5", "", "2026-11-09T00:00:00Z", "2026-11-13T12:00:00Z"},
		{"0 0 * * 7", "", "2026-11-09T00:00:00Z", "2026-11-15T00:00:00Z"},
	} {
		got, err := scheduleNext(Trigger{Schedule: c.schedule, Timezone: c.tz}, at(c.from))
		if err != nil {
			t.Errorf("%s: %v", c.schedule, err)
			continue
		}
		if !got.Equal(at(c.want)) {
			t.Errorf("%s from %s = %s, want %s", c.schedule, c.from, got.Format(time.RFC3339), c.want)
		}
	}
	for _, bad := range []string{"", "* * * *", "61 * * * *", "* * 0 * *", "@every 10s", "@fortnightly", "5-1 * * * *", "*/0 * * * *"} {
		if _, err := parseSchedule(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestDurations(t *testing.T) {
	for in, want := range map[string]time.Duration{"30s": 30 * time.Second, "15m": 15 * time.Minute, "2h": 2 * time.Hour, "1d": 24 * time.Hour} {
		if got, err := parseDuration(in); err != nil || got != want {
			t.Errorf("%s = %v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "soon", "-1m", "400d"} {
		if _, err := parseDuration(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestTemplates(t *testing.T) {
	x := &exprs{}
	vars := scope{
		"inputs": map[string]any{"site": "site_1", "count": 3.0},
		"vars":   map[string]any{"names": []any{"a", "b"}},
		"steps":  map[string]any{"check": map[string]any{"result": map[string]any{"status": map[string]any{"phase": "ready"}}}},
	}
	for in, want := range map[string]any{
		"plain":                       "plain",
		"{{ inputs.site }}":           "site_1",
		"{{ int(inputs.count) + 1 }}": 4.0,
		"{{ vars.names }}":            []any{"a", "b"},
		"site {{ inputs.site }} x{{ inputs.count }}":       "site site_1 x3",
		"{{ steps.check.result.status.phase == 'ready' }}": true,
		"{{ size(vars.names) > 1 }}":                       true,
	} {
		got, err := x.render(in, vars)
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if text(got) != text(want) {
			t.Errorf("%s = %#v, want %#v", in, got, want)
		}
	}
	if err := checkTemplate("{{ inputs. }}"); err == nil {
		t.Error("a broken expression compiled")
	}
	if err := checkTemplate("{{ inputs.site"); err == nil {
		t.Error("an unclosed expression passed")
	}
	if _, err := x.truth("inputs.site", vars); err == nil {
		t.Error("a condition giving text passed as true or false")
	}
}

func TestSignatures(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	a := signature(key, "auwf_1", "deploy", "n1")
	if len(a) != 40 || a != signature(key, "auwf_1", "deploy", "n1") {
		t.Fatalf("signature = %q", a)
	}
	for _, other := range []string{signature(key, "auwf_2", "deploy", "n1"), signature(key, "auwf_1", "other", "n1"),
		signature(key, "auwf_1", "deploy", "n2"), signature(bytes.Repeat([]byte{8}, 32), "auwf_1", "deploy", "n1")} {
		if other == a {
			t.Error("two addresses share a signature")
		}
	}
	if got := webhookPath("auwf_1", "deploy", a); got != "/api/v1/automations/webhooks/auwf_1/deploy?signature="+a {
		t.Errorf("path = %s", got)
	}
}

// sample is a workflow with a step of every type.
func sample() WorkflowSpec {
	return WorkflowSpec{
		Name: "Nightly updates", Description: "Updates the staging site, checks it and pushes it to production once approved.",
		Triggers: []Trigger{
			{ID: "nightly", Type: TriggerSchedule, Schedule: "0 3 * * *", Timezone: "Europe/Lisbon"},
			{ID: "down", Type: TriggerEvent, Events: []string{"web.site.unreachable"}, Filter: "event.data.status >= 500", MinSeverity: "warning"},
			{ID: "deploy", Type: TriggerWebhook, Nonce: "abc"},
		},
		Inputs:    []Input{{Name: "site", Title: "Site", Type: "resource", Kind: "web.site", Required: true}},
		Variables: map[string]string{"label": "nightly-{{ run.id }}"},
		Steps: []Step{
			{ID: "site", Type: StepRead, Read: &ReadStep{Kind: "web.site", Resource: "{{ inputs.site }}"}},
			{ID: "ready", Type: StepCondition, Condition: &ConditionStep{Expression: "steps.site.result.status.phase == 'ready'", Else: ElseFail}},
			{ID: "update", Name: "Update the staging copy", Type: StepAction, Action: &ActionStep{Kind: "web.site", Op: "action", Resource: "{{ inputs.site }}",
				Action: "run", Input: map[string]any{"tool": "wp", "args": []any{"core", "update"}}}, Retry: &Retry{Attempts: 3, DelaySeconds: 60}, TimeoutSeconds: 1800},
			{ID: "settle", Type: StepWait, Wait: &WaitStep{Duration: "5m"}},
			{ID: "ok", Type: StepApproval, Approval: &ApprovalStep{Message: "Push {{ inputs.site }} to production?", TimeoutMinutes: 720}},
			{ID: "push", Type: StepAction, Action: &ActionStep{Kind: "web.site", Op: "action", Resource: "{{ inputs.site }}", Action: "push"}},
			{ID: "tell", Type: StepNotify, Notify: &NotifyStep{To: []Recipient{{Email: "ops@example.com"}}, Title: "{{ workflow.name }} pushed {{ inputs.site }}"},
				ContinueOnError: true},
		},
		Identity:       Identity{Permissions: []string{"web.site.run", "web.site.push"}},
		Concurrency:    Concurrency{Limit: 1, WhenBusy: BusySkip},
		TimeoutMinutes: 1440,
	}
}

func TestValidate(t *testing.T) {
	account := store.AccountScope("acct_1")
	if err := validateSpec(account, sample()); err != nil {
		t.Fatalf("the sample doesn't validate: %+v", i18n.From(err).Fields)
	}
	for name, change := range map[string]func(s *WorkflowSpec){
		"no steps":           func(s *WorkflowSpec) { s.Steps = nil },
		"spaced name":        func(s *WorkflowSpec) { s.Name = " Nightly updates" },
		"two-line name":      func(s *WorkflowSpec) { s.Name = "Nightly\nupdates" },
		"duplicate step":     func(s *WorkflowSpec) { s.Steps[1].ID = "site" },
		"duplicate trigger":  func(s *WorkflowSpec) { s.Triggers[1].ID = "nightly" },
		"bad schedule":       func(s *WorkflowSpec) { s.Triggers[0].Schedule = "every night" },
		"bad time zone":      func(s *WorkflowSpec) { s.Triggers[0].Timezone = "Mars/Olympus" },
		"event without type": func(s *WorkflowSpec) { s.Triggers[1].Events = nil },
		"bad filter":         func(s *WorkflowSpec) { s.Triggers[1].Filter = "event.data.status >=" },
		"missing part":       func(s *WorkflowSpec) { s.Steps[2].Action = nil },
		"wrong part":         func(s *WorkflowSpec) { s.Steps[3].Notify = &NotifyStep{} },
		"bad template":       func(s *WorkflowSpec) { s.Steps[4].Approval.Message = "{{ inputs. }}" },
		"goto backwards":     func(s *WorkflowSpec) { s.Steps[1].Condition.Goto = "site" },
		"two waits":          func(s *WorkflowSpec) { s.Steps[3].Wait.Until = "2026-11-10T00:00:00Z" },
		"no recipient":       func(s *WorkflowSpec) { s.Steps[6].Notify.To = []Recipient{{}} },
		"bad permission":     func(s *WorkflowSpec) { s.Identity.Permissions = []string{"not a permission"} },
		"deciding runs": func(s *WorkflowSpec) {
			s.Steps[5].Action = &ActionStep{Kind: "automations.workflow", Op: "action", Resource: "auwf_1", Action: "approve"}
		},
		"update without resource": func(s *WorkflowSpec) { s.Steps[5].Action = &ActionStep{Kind: "web.site", Op: "update"} },
	} {
		s := sample()
		s.Steps = append([]Step(nil), s.Steps...)
		s.Triggers = append([]Trigger(nil), s.Triggers...)
		for i := range s.Steps {
			st := s.Steps[i]
			if st.Condition != nil {
				c := *st.Condition
				st.Condition = &c
			}
			if st.Wait != nil {
				w := *st.Wait
				st.Wait = &w
			}
			if st.Approval != nil {
				a := *st.Approval
				st.Approval = &a
			}
			if st.Notify != nil {
				n := *st.Notify
				st.Notify = &n
			}
			s.Steps[i] = st
		}
		change(&s)
		err := validateSpec(account, s)
		if err == nil {
			t.Errorf("%s: validated", name)
			continue
		}
		if !i18n.ErrInvalid.Is(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestExportAndImport(t *testing.T) {
	text, err := exportYAML(sample())
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "export.golden.yaml", []byte(text))
	for name, want := range map[string]string{
		"Nightly updates":          "nightly-updates.workflow.yaml",
		"Back up / then check it!": "back-up-then-check-it.workflow.yaml",
		"Café à 6h":                "café-à-6h.workflow.yaml",
		"***":                      "workflow.workflow.yaml",
	} {
		if got := exportFilename(name); got != want {
			t.Errorf("exportFilename(%q) = %q, want %q", name, got, want)
		}
	}
	if strings.Contains(text, "abc") {
		t.Error("the export holds a webhook's nonce")
	}
	// The person responsible is the panel's own, as nonces are.
	owned := sample()
	owned.Identity.Owner = store.NewID("user")
	if again, _ := exportYAML(owned); again != text {
		t.Errorf("the export names the person responsible:\n%s", again)
	}
	named := strings.Replace(text, "    permissions:", "    owner: "+string(owned.Identity.Owner)+"\n    permissions:", 1)
	if !strings.Contains(named, "owner: ") {
		t.Fatalf("the sample's export has no permissions to name the person beside:\n%s", text)
	}
	if spec, err := importYAML(named); err != nil || spec.Identity.Owner != "" {
		t.Errorf("a file naming the person responsible imported as %+v, %v", spec.Identity, err)
	}
	spec, err := importYAML(text)
	if err != nil {
		t.Fatal(err)
	}
	want := sample()
	want.Triggers[2].Nonce = ""
	if a, b := mustJSON(spec), mustJSON(want); string(a) != string(b) {
		t.Errorf("imported %s, want %s", a, b)
	}
	again, _ := exportYAML(spec)
	if again != text {
		t.Errorf("an imported workflow exports differently:\n%s", again)
	}
	if spec.Steps[2].Retry == nil || spec.Steps[2].Retry.Attempts != 3 || spec.Identity.Permissions[1] != "web.site.push" {
		t.Errorf("imported %+v", spec)
	}
	for name, bad := range map[string]string{
		"empty":         "",
		"another kind":  "kind: web.site\nworkflow: {name: x}\n",
		"newer format":  "format: 9\nworkflow: {name: x}\n",
		"unknown field": "format: 1\nworkflow:\n  name: x\n  stepz: []\n",
		"no workflow":   "format: 1\n",
		"not yaml":      "format: [1\n",
	} {
		if _, err := importYAML(bad); !ErrBadYAML.Is(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInputs(t *testing.T) {
	spec := WorkflowSpec{Inputs: []Input{
		{Name: "site", Required: true}, {Name: "count", Type: "number", Default: 2.0}, {Name: "force", Type: "boolean"},
	}}
	got, err := runInputs(spec, map[string]any{"site": "s1"})
	if err != nil || got["site"] != "s1" || got["count"] != 2.0 {
		t.Errorf("inputs = %v, %v", got, err)
	}
	if _, err := runInputs(spec, nil); !ErrMissing.Is(err) {
		t.Errorf("a missing input = %v", err)
	}
	if _, err := runInputs(spec, map[string]any{"site": "s1", "count": "two"}); err == nil {
		t.Error("text passed as a number")
	}
	picked := WorkflowSpec{Inputs: []Input{{Name: "site", Type: "resource", Kind: "web.site"}}}
	site := string(store.NewID("site"))
	if got, err := runInputs(picked, map[string]any{"site": site}); err != nil || got["site"] != site {
		t.Errorf("a resource's ID = %v, %v", got, err)
	}
	for _, bad := range []any{"the shop", 3.0} {
		if _, err := runInputs(picked, map[string]any{"site": bad}); !i18n.ErrInvalid.Is(err) {
			t.Errorf("%v passed as a resource = %v", bad, err)
		}
	}
}

func TestRetryDelay(t *testing.T) {
	r := &Retry{Attempts: 4, DelaySeconds: 10}
	for attempt, want := range map[int]time.Duration{1: 10 * time.Second, 2: 20 * time.Second, 3: 40 * time.Second} {
		if got := retryDelay(r, attempt); got != want {
			t.Errorf("attempt %d waits %s, want %s", attempt, got, want)
		}
	}
}

// TestScheduleClockChanges looks for schedules across the night a clock
// moves forward, when the hour a schedule names may not exist.
func TestScheduleClockChanges(t *testing.T) {
	from := time.Date(2026, 3, 8, 1, 30, 0, 0, time.UTC)
	for _, c := range []struct{ schedule, want string }{
		{"0 3 * * *", "2026-03-08T07:00:00Z"},
		{"30 2 * * *", "2026-03-09T06:30:00Z"},
		{"0 * * * *", "2026-03-08T02:00:00Z"},
	} {
		got, err := scheduleNext(Trigger{Type: TriggerSchedule, Schedule: c.schedule, Timezone: "America/New_York"}, from)
		if err != nil || got.Format(time.RFC3339) != c.want {
			t.Errorf("%s next fires at %v (%v), want %s", c.schedule, got, err, c.want)
		}
	}
}

// TestScheduleFallBack looks for schedules across the night a clock goes
// back, when the hour from 1 to 2 comes twice: at 1:00 EDT, 05:00 UTC, and
// again at 1:00 EST, 06:00 UTC. A time a schedule fixes fires the first
// time round only, and a schedule whose minute or hour starts with * fires
// in both hours, which are different hours.
func TestScheduleFallBack(t *testing.T) {
	for _, c := range []struct{ schedule, from, want string }{
		{"30 1 * * *", "2026-11-01T04:00:00Z", "2026-11-01T05:30:00Z"},
		{"30 1 * * *", "2026-11-01T05:30:00Z", "2026-11-02T06:30:00Z"},
		{"0,30 1 * * *", "2026-11-01T05:30:00Z", "2026-11-02T06:00:00Z"},
		{"0 2 * * *", "2026-11-01T05:00:00Z", "2026-11-01T07:00:00Z"},
		{"0 * * * *", "2026-11-01T05:00:00Z", "2026-11-01T06:00:00Z"},
		{"@hourly", "2026-11-01T05:00:00Z", "2026-11-01T06:00:00Z"},
		{"0 ? * * *", "2026-11-01T05:00:00Z", "2026-11-01T06:00:00Z"},
		{"*/30 * * * *", "2026-11-01T05:30:00Z", "2026-11-01T06:00:00Z"},
		{"15 * * * *", "2026-11-01T05:15:00Z", "2026-11-01T06:15:00Z"},
	} {
		got, err := scheduleNext(Trigger{Type: TriggerSchedule, Schedule: c.schedule, Timezone: "America/New_York"}, at(c.from))
		if err != nil || got.Format(time.RFC3339) != c.want {
			t.Errorf("%s from %s next fires at %v (%v), want %s", c.schedule, c.from, got, err, c.want)
		}
	}
	// Half an hour back, as Lord Howe Island goes, repeats half an hour.
	got, err := scheduleNext(Trigger{Type: TriggerSchedule, Schedule: "45 1 * * *", Timezone: "Australia/Lord_Howe"}, at("2026-04-04T14:45:00Z"))
	if err != nil || got.Format(time.RFC3339) != "2026-04-05T15:15:00Z" {
		t.Errorf("Lord Howe's 1:45 next fires at %v (%v)", got, err)
	}
}

// Notification channels are the server's, and a reseller's workflow tells
// people rather than addresses.
func TestRecipientRules(t *testing.T) {
	tell := func(r Recipient) WorkflowSpec {
		return WorkflowSpec{Name: "Tell", Steps: []Step{{ID: "tell", Type: StepNotify, Notify: &NotifyStep{To: []Recipient{r}, Title: "Hello"}}}}
	}
	channel := Recipient{Channel: store.NewID("ntch")}
	email := Recipient{Email: "ops@example.com"}
	person := Recipient{Person: store.NewID("user")}
	server, account, reseller := store.ServerScope(), store.AccountScope(store.NewID("acct")), store.ResellerScope(store.NewID("rsl"))
	for _, c := range []struct {
		scope store.Scope
		to    Recipient
		ok    bool
	}{
		{server, channel, true}, {account, channel, false}, {reseller, channel, false},
		{server, email, true}, {account, email, true}, {reseller, email, false},
		{server, person, true}, {account, person, true}, {reseller, person, true},
	} {
		if err := validateSpec(c.scope, tell(c.to)); (err == nil) != c.ok {
			t.Errorf("telling %+v from the %s's workflow = %v", c.to, c.scope.Level, err)
		}
	}
}

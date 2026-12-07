package monitoring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Every account's services log to a journal namespace of the account's own
// (LogNamespace=<slug>), which journald keeps apart from the system's and
// from every other account's. Once the settings turn the journals' limits
// on, they say how much and how long each journal keeps; Racksail writes
// them as a drop-in of the system journal's configuration and one
// configuration file per namespace, which journald reads for its namespace
// instances, and restarts the journals that run so they take them.

// Where journald's configuration lives.
const (
	journaldDir      = "/etc/systemd"
	journaldDropIns  = "/etc/systemd/journald.conf.d"
	journaldDropIn   = journaldDropIns + "/racksail.conf"
	journaldService  = "systemd-journald.service"
	journalMarker    = "# Written by Racksail from the monitoring settings; changes made here are put back."
	maxJournalConfig = 64 << 10
)

// pointJournald is the module's system hook point.
const pointJournald = hooks.Point("system.journald.config")

// journaldKeys are the [Journal] settings Racksail and hooks may write.
var journaldKeys = []string{
	"Storage", "Compress", "Seal", "SplitMode", "SyncIntervalSec", "RateLimitIntervalSec", "RateLimitBurst",
	"SystemMaxUse", "SystemKeepFree", "SystemMaxFileSize", "SystemMaxFiles", "RuntimeMaxUse", "RuntimeKeepFree",
	"RuntimeMaxFileSize", "RuntimeMaxFiles", "MaxFileSec", "MaxRetentionSec", "ForwardToSyslog", "ForwardToKMsg",
	"ForwardToConsole", "ForwardToWall", "MaxLevelStore", "MaxLevelSyslog", "MaxLevelKMsg", "MaxLevelConsole",
	"MaxLevelWall", "LineMax", "ReadKMsg", "Audit",
}

var (
	journalValue     = lazyregexp.New(`^[A-Za-z0-9.+_-]{1,64}$`)
	journalNamespace = lazyregexp.New(`^[a-z][a-z0-9_-]{0,63}$`)
	namespaceFile    = lazyregexp.New(`^journald@([a-z][a-z0-9_-]{0,63})\.conf$`)
)

// journalSettings are what the settings give the system journal and every
// account's.
func journalSettings(s settingsOf) (sys, acct map[string]string) {
	l := s.Logs
	sys = map[string]string{
		"Storage":         "persistent",
		"Compress":        "yes",
		"SystemMaxUse":    strconv.Itoa(orDefault(l.SystemMaxMB, defaultSystemMaxMB)) + "M",
		"MaxRetentionSec": strconv.Itoa(orDefault(l.SystemDays, defaultSystemDays)) + "day",
		"ForwardToSyslog": "no",
	}
	if l.ForwardSyslog {
		sys["ForwardToSyslog"] = "yes"
	}
	acct = map[string]string{
		"Storage":         "persistent",
		"Compress":        "yes",
		"SystemMaxUse":    strconv.Itoa(orDefault(l.AccountMaxMB, defaultAccountMaxMB)) + "M",
		"MaxRetentionSec": strconv.Itoa(orDefault(l.AccountDays, defaultAccountDays)) + "day",
	}
	return sys, acct
}

// renderJournald writes a journald configuration file from its settings,
// sorted, so the same settings always give the same file.
func renderJournald(settings map[string]string) []byte {
	var b bytes.Buffer
	b.WriteString(journalMarker + "\n[Journal]\n")
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		fmt.Fprintf(&b, "%s=%s\n", k, settings[k])
	}
	return b.Bytes()
}

// checkJournalSettings refuses settings journald doesn't take, or that
// could break out of their line.
func checkJournalSettings(what string, settings map[string]string) error {
	for k, v := range settings {
		if !slices.Contains(journaldKeys, k) {
			return fmt.Errorf("%s: %q isn't a journald setting Racksail writes", what, k)
		}
		if !journalValue.MatchString(v) {
			return fmt.Errorf("%s: the value of %s must be a plain word, such as 2048M or 30day", what, k)
		}
	}
	return nil
}

// journalConfigService declares system.journald.config, whose document is
// {"system": {...}, "accounts": {...}}: the [Journal] settings of the
// system journal and of every account's namespace.
func journalConfigService() hooks.ConfigService {
	return hooks.ConfigService{
		Point:       pointJournald,
		Description: "Patches to the journal settings Racksail writes: the system journal's and those of every account's namespace.",
		Check: func(_ context.Context, doc map[string]any) error {
			for k, v := range doc {
				if k != "system" && k != "accounts" {
					return fmt.Errorf("%q isn't a part of the journal settings; use system or accounts", k)
				}
				part, ok := v.(map[string]any)
				if !ok {
					return fmt.Errorf("%s must hold settings and their values", k)
				}
				if err := checkJournalSettings(k, stringSettings(part)); err != nil {
					return err
				}
				if len(stringSettings(part)) != len(part) {
					return fmt.Errorf("%s: every value must be text or a number", k)
				}
			}
			return nil
		},
		Invariants: []hooks.Invariant{
			hooks.KeepValue("system.Storage", "Where the system journal keeps logs, which the panel reads"),
			hooks.KeepValue("accounts.Storage", "Where accounts' journals keep logs, which the panel reads"),
		},
	}
}

// stringSettings reads a patched part of the document back as settings.
func stringSettings(part map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range part {
		switch v := v.(type) {
		case string:
			out[k] = v
		case float64:
			out[k] = strconv.FormatFloat(v, 'f', -1, 64)
		case int:
			out[k] = strconv.Itoa(v)
		case bool:
			out[k] = map[bool]string{true: "yes", false: "no"}[v]
		}
	}
	return out
}

// declareConfigs declares the module's system hook point.
func declareConfigs(svc *modules.Services) error {
	if svc == nil || svc.Hooks == nil || svc.Hooks.Registry == nil {
		return nil
	}
	return svc.Hooks.Registry.DeclareConfig(journalConfigService())
}

// ConfigureJournalsInput is the journal settings Racksail writes. Leaving
// out the system's removes Racksail's drop-in, and every namespace
// configuration Racksail wrote that isn't listed goes.
type ConfigureJournalsInput struct {
	System     map[string]string            `json:"system,omitempty" doc:"The system journal's [Journal] settings; left out, Racksail's drop-in is removed"`
	Namespaces map[string]map[string]string `json:"namespaces,omitempty" doc:"Each account's journal namespace's [Journal] settings, by namespace"`
	// Paths name the files the settings go to, which the agent's audit
	// trail records as what the operation touched.
	Paths []string `json:"paths,omitempty" doc:"The files the settings are written to, sorted: the system journal's drop-in when its settings are given, and each namespace's configuration"`
}

// journalsInput is the input that writes the system journal's settings,
// when given, and those of the namespaces.
func journalsInput(sys map[string]string, namespaces map[string]map[string]string) ConfigureJournalsInput {
	in := ConfigureJournalsInput{System: sys, Namespaces: namespaces}
	in.Paths = in.files()
	return in
}

// files are the files the settings go to, sorted.
func (in ConfigureJournalsInput) files() []string {
	var out []string
	if in.System != nil {
		out = append(out, journaldDropIn)
	}
	for ns := range in.Namespaces {
		out = append(out, namespaceConfig(ns))
	}
	slices.Sort(out)
	return out
}

// Validate implements agent.Input.
func (in ConfigureJournalsInput) Validate() error {
	if err := checkJournalSettings("system journal", in.System); err != nil {
		return err
	}
	if len(in.Namespaces) > 20000 {
		return errors.New("at most 20000 journal namespaces")
	}
	for ns, settings := range in.Namespaces {
		if !journalNamespace.MatchString(ns) {
			return fmt.Errorf("%q isn't a journal namespace", ns)
		}
		if err := checkJournalSettings("namespace "+ns, settings); err != nil {
			return err
		}
	}
	if !slices.Equal(in.Paths, in.files()) {
		return errors.New("the paths must be the files the settings go to, sorted")
	}
	return nil
}

// namespaceConfig is where a namespace's configuration goes.
func namespaceConfig(ns string) string { return path.Join(journaldDir, "journald@"+ns+".conf") }

// ConfigureJournals writes the journals' settings and restarts the
// journals that run, so they take them.
var ConfigureJournals = agent.Register(agent.Def[ConfigureJournalsInput, agent.Result]{
	Name:    "monitoring.ConfigureJournals",
	Summary: "Set how much and how long the journals keep",
	Description: "Writes the system journal's settings as a drop-in, /etc/systemd/journald.conf.d/racksail.conf, and every account's journal " +
		"namespace's as /etc/systemd/journald@<namespace>.conf, removes the files it wrote that aren't asked for any more, and restarts " +
		"the journals that run whose settings changed. Files it didn't write are left alone.",
	Effects: func(in ConfigureJournalsInput) []system.Effect {
		out := []system.Effect{}
		if in.System != nil {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: journaldDropIn})
		}
		for _, ns := range slices.Sorted(maps.Keys(in.Namespaces)) {
			out = append(out, system.Effect{Type: system.EffectFile, Action: "write", Target: namespaceConfig(ns)})
		}
		return out
	},
	Run: func(ctx context.Context, env *agent.Env, in ConfigureJournalsInput) (agent.Result, error) {
		files := env.System.Files
		want := map[string][]byte{}
		if in.System != nil {
			want[journaldDropIn] = renderJournald(in.System)
		}
		for ns, settings := range in.Namespaces {
			want[namespaceConfig(ns)] = renderJournald(settings)
		}
		managed, err := managedJournalFiles(ctx, files)
		if err != nil {
			return agent.Result{}, err
		}
		var effects []system.Effect
		var restart []string
		unitOf := func(p string) string {
			if p == journaldDropIn {
				return journaldService
			}
			ns := namespaceFile.FindStringSubmatch(path.Base(p))[1]
			return "systemd-journald@" + ns + ".service"
		}
		for _, p := range slices.Sorted(maps.Keys(want)) {
			cur, err := files.ReadFile(ctx, p, maxJournalConfig)
			switch {
			case err == nil && bytes.Equal(cur, want[p]):
				continue
			case err == nil && !bytes.HasPrefix(cur, []byte(journalMarker)):
				// Someone else's file of the same name stays theirs.
				return agent.Result{}, fmt.Errorf("%s exists and wasn't written by Racksail; move it away for Racksail to manage the journal", p)
			case err != nil && !errors.Is(err, system.ErrNotFound):
				return agent.Result{}, err
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "write", Target: p})
			restart = append(restart, unitOf(p))
			if env.Check {
				continue
			}
			if p == journaldDropIn {
				if err := ensureDir(ctx, files, journaldDropIns); err != nil {
					return agent.Result{}, err
				}
			}
			if err := files.WriteFile(ctx, p, want[p], 0o644, system.Owner{}); err != nil {
				return agent.Result{}, err
			}
		}
		for _, p := range managed {
			if _, ok := want[p]; ok {
				continue
			}
			effects = append(effects, system.Effect{Type: system.EffectFile, Action: "delete", Target: p})
			restart = append(restart, unitOf(p))
			if env.Check {
				continue
			}
			if err := files.Remove(ctx, p); err != nil && !errors.Is(err, system.ErrNotFound) {
				return agent.Result{}, err
			}
		}
		if !env.Check {
			// The drop-in directory goes with Racksail's file, when nothing
			// else is in it.
			if _, ok := want[journaldDropIn]; !ok {
				if entries, err := files.ReadDir(ctx, journaldDropIns); err == nil && len(entries) == 0 {
					_ = files.Remove(ctx, journaldDropIns)
				}
			}
			for _, unit := range restart {
				st, err := env.System.Units.Status(ctx, unit)
				if err != nil || st.ActiveState != "active" {
					continue
				}
				if err := env.System.Units.Restart(ctx, unit); err != nil {
					return agent.Result{}, fmt.Errorf("restarting %s: %w", unit, err)
				}
				effects = append(effects, system.Effect{Type: system.EffectService, Action: "restart", Target: unit})
			}
		}
		if len(effects) == 0 {
			return agent.Unchanged(), nil
		}
		return agent.Changed(effects...), nil
	},
})

// managedJournalFiles lists the journal configuration files Racksail
// wrote.
func managedJournalFiles(ctx context.Context, files system.Files) ([]string, error) {
	var out []string
	candidates := []string{journaldDropIn}
	entries, err := files.ReadDir(ctx, journaldDir)
	if err != nil && !errors.Is(err, system.ErrNotFound) {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() && namespaceFile.MatchString(path.Base(e.Path)) {
			candidates = append(candidates, e.Path)
		}
	}
	for _, p := range candidates {
		data, err := files.ReadFile(ctx, p, maxJournalConfig)
		if errors.Is(err, system.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if bytes.HasPrefix(data, []byte(journalMarker)) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, nil
}

// ensureDir makes a directory that may exist already.
func ensureDir(ctx context.Context, files system.Files, dir string) error {
	if _, err := files.Stat(ctx, dir); err == nil {
		return nil
	}
	err := files.Mkdir(ctx, dir, 0o755, system.Owner{})
	if errors.Is(err, system.ErrExists) {
		return nil
	}
	return err
}

// settingsReconciler writes the journals' settings.
type settingsReconciler struct{ m *Module }

// Plan implements reconcile.TypedReconciler.
func (r *settingsReconciler) Plan(ctx context.Context, obj *store.Object[SettingsSpec, SettingsStatus], req reconcile.Request) (reconcile.Plan, error) {
	switch {
	case obj.Deleted():
		return reconcile.Plan{Steps: []agent.Step{ConfigureJournals.Titled("Give the journals back their own settings", journalsInput(nil, nil))}}, nil
	case !obj.Spec.Logs.Journals:
		// Limits make journald drop what it kept beyond them, so they are
		// written only when asked for; any written before are taken back.
		return reconcile.Plan{Steps: []agent.Step{ConfigureJournals.Titled("Leave the journals their own settings", journalsInput(nil, nil))}}, nil
	}
	sys, acct := journalSettings(settingsOf{SettingsSpec: obj.Spec, ID: obj.ID})
	var effects []system.Effect
	if svc := r.m.services(); svc != nil && svc.Hooks != nil {
		res, err := svc.Hooks.PatchConfig(ctx, "journald", "config", map[string]any{"system": anySettings(sys), "accounts": anySettings(acct)})
		if err != nil {
			return reconcile.Plan{}, err
		}
		if part, ok := res.Config["system"].(map[string]any); ok {
			sys = stringSettings(part)
		}
		if part, ok := res.Config["accounts"].(map[string]any); ok {
			acct = stringSettings(part)
		}
		effects = append(effects, res.Effects(journaldDropIn)...)
	}
	namespaces := map[string]map[string]string{}
	slugs, err := accountSlugs(ctx, req.Read)
	if err != nil {
		return reconcile.Plan{}, err
	}
	for _, slug := range slugs {
		namespaces[slug] = acct
	}
	in := journalsInput(sys, namespaces)
	return reconcile.Plan{
		Steps:   []agent.Step{ConfigureJournals.Titled("Set how much and how long the journals keep", in)},
		Effects: effects,
		Checks:  []reconcile.HealthCheck{{Name: "journal", Type: reconcile.CheckUnit, Target: journaldService, Timeout: 30 * time.Second}},
	}, nil
}

// Apply implements reconcile.TypedReconciler.
func (r *settingsReconciler) Apply(ctx context.Context, obj *store.Object[SettingsSpec, SettingsStatus], plan reconcile.Plan, ex reconcile.Executor) (SettingsStatus, error) {
	st := r.m.latestSettingsStatus(ctx, obj)
	err := reconcile.ApplySteps(ctx, obj.Generation, plan, ex, &st.Status, r.m.now())
	if err == nil && !obj.Deleted() && len(plan.Steps) > 0 {
		var in ConfigureJournalsInput
		if raw, merr := json.Marshal(plan.Steps[0].Input); merr == nil && json.Unmarshal(raw, &in) == nil {
			st.Journals = slices.Sorted(maps.Keys(in.Namespaces))
		}
	}
	return st, err
}

// latestSettingsStatus is the settings' status as the store has it now, so
// what the exporter wrote meanwhile isn't taken back.
func (m *Module) latestSettingsStatus(ctx context.Context, obj *store.Object[SettingsSpec, SettingsStatus]) SettingsStatus {
	if svc := m.services(); svc != nil && svc.Store != nil {
		if cur, err := Settings.Get(ctx, svc.Store, obj.ID); err == nil {
			return cur.Status
		}
	}
	return obj.Status
}

func anySettings(s map[string]string) map[string]any {
	out := make(map[string]any, len(s))
	for k, v := range s {
		out[k] = v
	}
	return out
}

// accountSlugs lists every account's short name, which names its journal
// namespace.
func accountSlugs(ctx context.Context, rd store.Reader) ([]string, error) {
	if rd == nil {
		return nil, nil
	}
	var out []string
	q := store.Query{Kind: account.Kind.Name(), Limit: store.MaxLimit}
	for {
		page, next, err := account.Kind.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		for _, a := range page {
			if !a.Deleted() && journalNamespace.MatchString(a.Spec.Slug) {
				out = append(out, a.Spec.Slug)
			}
		}
		if next == "" {
			break
		}
		q.Cursor = next
	}
	slices.Sort(out)
	return out, nil
}

package monitoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Early warnings come from what the module records, without the
// assistant: a disk forecast to fill up, memory that keeps growing, a
// service restarting over and over, a spike of server errors, someone
// trying passwords, a sudden rise of outgoing mail, and errors the kernel
// reported that can mean failing hardware. Each is raised once while it
// holds and cleared when it stops. A warning carries what it is about and
// the figures it was raised on, so screens put it in their own words; its
// title and message are the English of events and notifications.

// mailSentHour is what the mail module counts of what goes out: the
// messages mailboxes sent in the hour before each minute.
const mailSentHour = "racksail_mail_sent_last_hour"

// Limits of the sudden mail warning.
const (
	// mailMinimum messages in an hour are needed for a warning, so a
	// quiet server sending a few more raises none.
	mailMinimum = 100
	// mailHistory of counts before the last hour are needed to know how
	// much mail usually goes out.
	mailHistory = time.Hour
)

// warner looks for early warnings.
type warner struct {
	m *Module

	// looking is held while a round looks for warnings, so a warning
	// dismissed meanwhile isn't raised again from what the round read
	// before.
	looking sync.Mutex

	mu sync.Mutex
	// restarts are units' restart counts as they were read, oldest first.
	restarts map[string][]restartMark

	signIns signInTally
}

type restartMark struct {
	At    time.Time
	Count int
}

func newWarner(m *Module) *warner {
	return &warner{m: m, restarts: map[string][]restartMark{}}
}

// round looks for every kind of warning, raising what holds and clearing
// what stopped.
func (w *warner) round(ctx context.Context, now time.Time) error {
	w.looking.Lock()
	defer w.looking.Unlock()
	m := w.m
	ds, err := m.store(ctx)
	if err != nil {
		return err
	}
	s := m.settings(ctx)
	found := map[string]Warning{}
	var errs []error
	add := func(list []Warning, err error) {
		if err != nil {
			errs = append(errs, err)
		}
		for _, x := range list {
			found[x.ID] = x
		}
	}
	checked := map[string]bool{}
	for _, kind := range WarningKinds {
		if !s.warningOn(kind) {
			continue
		}
		checked[kind] = true
		switch kind {
		case WarnDiskFull:
			add(w.diskFull(ctx, ds, s, now))
		case WarnMemoryCreep:
			add(w.memoryCreep(ctx, ds, now))
		case WarnRestartLoop:
			add(w.restartLoops(ctx, now))
		case WarnErrorSpike:
			add(w.errorSpikes(ctx, ds, s, now))
		case WarnLoginAttack:
			add(w.loginAttack(ctx, s, now))
		case WarnMailVolume:
			add(w.mailVolume(ctx, ds, s, now))
		case WarnKernelError:
			add(w.kernelErrors(ctx, ds, s, now))
		}
	}
	active, err := activeWarnings(ctx, ds.db)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	held := map[string]Warning{}
	for _, a := range active {
		held[a.ID] = a
	}
	for _, id := range slices.Sorted(maps.Keys(found)) {
		x := found[id]
		x.Updated = now
		prev, was := held[id]
		if was {
			x.Since = prev.Since
		} else {
			x.Since = now
		}
		if err := saveWarning(ctx, ds.db, x); err != nil {
			errs = append(errs, err)
			continue
		}
		if !was {
			m.publish(ctx, events.Event{
				Type: EventWarningRaised, Severity: x.Severity, Subject: x.Resource, Scope: x.Scope,
				Message: x.Title + ". " + x.Message, Data: eventData(x),
			})
		}
	}
	for _, a := range active {
		if _, still := found[a.ID]; still {
			continue
		}
		// A warning of a kind that couldn't be looked for this time stays
		// until it is; one the settings turned off clears.
		if !s.warningOn(a.Kind) || (checked[a.Kind] && !w.failedKind(errs, a.Kind)) {
			if err := clearWarning(ctx, ds.db, a.ID, now); err != nil {
				errs = append(errs, err)
				continue
			}
			a.Cleared = &now
			m.publish(ctx, events.Event{
				Type: EventWarningCleared, Severity: events.SeverityInfo, Subject: a.Resource, Scope: a.Scope,
				Message: "Cleared: " + a.Title + ".", Data: eventData(a),
			})
		}
	}
	return errors.Join(errs...)
}

// kindError is the error of one kind's look, so its warnings stay.
type kindError struct {
	kind string
	err  error
}

func (e kindError) Error() string { return e.kind + ": " + e.err.Error() }
func (e kindError) Unwrap() error { return e.err }

func (w *warner) failedKind(errs []error, kind string) bool {
	for _, err := range errs {
		var ke kindError
		if errors.As(err, &ke) && ke.kind == kind {
			return true
		}
	}
	return false
}

// warningID names a warning by what it is about, so it is the same while
// it holds.
func warningID(kind, target string) string {
	if target == "" {
		return kind
	}
	return kind + ":" + target
}

// diskFull forecasts when each filesystem fills up.
func (w *warner) diskFull(ctx context.Context, ds *dataStore, s settingsOf, now time.Time) ([]Warning, error) {
	w.m.col.mu.Lock()
	var fss []system.FSUsage
	if w.m.col.prev != nil {
		fss = slices.Clone(w.m.col.prev.System.Filesystems)
	}
	w.m.col.mu.Unlock()
	var out []Warning
	horizon := float64(s.diskDays())
	for _, fs := range fss {
		capacity := float64(fs.UsedBytes + fs.FreeBytes)
		if capacity <= 0 {
			continue
		}
		used := float64(fs.UsedBytes)
		percent := 100 * used / capacity
		key := seriesKey{Name: MetricFSUsed, Target: fs.Mount}
		history, err := ds.metrics.History(ctx, key, now.Add(-7*24*time.Hour))
		if err != nil {
			return out, kindError{WarnDiskFull, err}
		}
		x := Warning{
			ID: warningID(WarnDiskFull, fs.Mount), Kind: WarnDiskFull, Target: fs.Mount, Scope: store.ServerScope(), Name: fs.Mount,
			Severity: events.SeverityWarning, Values: map[string]float64{"percent": percent, "used": used, "capacity": capacity},
		}
		forecast, ok := forecastFull(history, capacity, now)
		switch {
		case percent >= 95:
			x.Severity = events.SeverityError
			x.Title = fmt.Sprintf("%s is almost full", fs.Mount)
			x.Message = fmt.Sprintf("%.0f%% of %s is in use, %s left.", percent, formatBytes(capacity), formatBytes(capacity-used))
			if ok {
				x.Forecast = forecast
				x.Message += fmt.Sprintf(" At the rate it grows, it is full by %s.", forecast.FullAt.Format("2 January 15:04 UTC"))
			}
		case ok && forecast.Days <= horizon:
			if forecast.Days <= 1 {
				x.Severity = events.SeverityError
			}
			x.Forecast = forecast
			x.Title = fmt.Sprintf("%s fills up in about %s", fs.Mount, roughDuration(forecast.FullAt.Sub(now)))
			x.Message = fmt.Sprintf("It grows by %s a day and is %.0f%% full; at that rate it is full by %s. Free some space or add a disk before then.",
				formatBytes(forecast.PerDay), percent, forecast.FullAt.Format("2 January 15:04 UTC"))
		default:
			continue
		}
		out = append(out, x)
	}
	return out, nil
}

// memoryCreep finds what kept taking more memory over the last day, as a
// leak does.
func (w *warner) memoryCreep(ctx context.Context, ds *dataStore, now time.Time) ([]Warning, error) {
	series, err := ds.metrics.Series(ctx, seriesFilter{Names: []string{MetricResMemory}})
	if err != nil {
		return nil, kindError{WarnMemoryCreep, err}
	}
	names := map[string]string{}
	for _, t := range w.m.col.lastTargets() {
		names[t.Key] = t.Name
	}
	var out []Warning
	for _, s := range series {
		if now.Sub(s.Last) > 10*time.Minute {
			continue
		}
		history, err := ds.metrics.History(ctx, seriesKey{Name: s.Name, Target: s.Target}, now.Add(-24*time.Hour))
		if err != nil {
			return out, kindError{WarnMemoryCreep, err}
		}
		from, to, ok := creeping(history)
		if !ok {
			continue
		}
		name := names[s.Target]
		if name == "" {
			name = strings.TrimPrefix(strings.TrimPrefix(s.Target, "unit:"), "slice:")
		}
		out = append(out, Warning{
			ID: warningID(WarnMemoryCreep, s.Target), Kind: WarnMemoryCreep, Target: s.Target, Scope: s.Scope, Resource: s.Resource,
			Name: name, Severity: events.SeverityWarning,
			Title: fmt.Sprintf("%s keeps taking more memory", name),
			Message: fmt.Sprintf("It went from %s to %s over the last day and kept growing, as a memory leak does. Restarting it frees the memory; "+
				"if it keeps happening, look at what it runs.", formatBytes(from), formatBytes(to)),
			Values: map[string]float64{"from": from, "to": to},
		})
	}
	return out, nil
}

// restartLoops finds services systemd keeps restarting.
func (w *warner) restartLoops(ctx context.Context, now time.Time) ([]Warning, error) {
	svc := w.m.services()
	patterns := []string{"racksail-*"}
	scopes := map[string]watched{}
	for _, t := range w.m.col.lastTargets() {
		for _, u := range t.Units {
			scopes[u] = t
			if !strings.HasPrefix(u, "racksail-") && !slices.Contains(patterns, u) && len(patterns) < 500 {
				patterns = append(patterns, u)
			}
		}
	}
	list, err := agent.ListUnits.Call(ctx, svc.Agent, agent.ListUnitsInput{Patterns: patterns}, agent.CallOptions{})
	if err != nil {
		return nil, kindError{WarnRestartLoop, err}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []Warning
	seen := map[string]bool{}
	for _, u := range list.Units {
		seen[u.Name] = true
		marks := append(w.restarts[u.Name], restartMark{At: now, Count: u.Restarts})
		// What is older than half an hour says nothing about a loop now.
		for len(marks) > 1 && now.Sub(marks[0].At) > 30*time.Minute {
			marks = marks[1:]
		}
		w.restarts[u.Name] = marks
		var recent int
		for _, mk := range marks {
			if now.Sub(mk.At) <= 15*time.Minute && u.Restarts-mk.Count > recent {
				recent = u.Restarts - mk.Count
			}
		}
		if recent < 3 && !(u.ActiveState == "failed" && u.Restarts >= 5 && recent > 0) {
			continue
		}
		t, known := scopes[u.Name]
		x := Warning{
			ID: warningID(WarnRestartLoop, u.Name), Kind: WarnRestartLoop, Target: u.Name, Scope: store.ServerScope(),
			Name: u.Name, Severity: events.SeverityError,
			Title: fmt.Sprintf("%s keeps restarting", u.Name),
			Message: fmt.Sprintf("systemd restarted it %s in the last 15 minutes, %d times since it started. It fails as soon as it runs: "+
				"its log says why.", plural(recent, "time"), u.Restarts),
			Values: map[string]float64{"restarts": float64(recent), "total": float64(u.Restarts)},
		}
		if known {
			x.Scope, x.Resource, x.Name = t.Scope, t.Resource, t.Name
			x.Title = fmt.Sprintf("%s keeps restarting", t.Name)
		}
		out = append(out, x)
	}
	for name := range w.restarts {
		if !seen[name] {
			delete(w.restarts, name)
		}
	}
	return out, nil
}

// errorSpikes compares each site's server errors of the last ten minutes
// with its usual rate over the day before.
func (w *warner) errorSpikes(ctx context.Context, ds *dataStore, s settingsOf, now time.Time) ([]Warning, error) {
	series, err := ds.metrics.Series(ctx, seriesFilter{Names: []string{MetricErrors}})
	if err != nil {
		return nil, kindError{WarnErrorSpike, err}
	}
	factor := float64(s.errorFactor())
	var out []Warning
	for _, sr := range series {
		if now.Sub(sr.Last) > 15*time.Minute {
			continue
		}
		key := seriesKey{Name: sr.Name, Target: sr.Target}
		values, err := ds.metrics.Recent(ctx, key, now.Add(-24*time.Hour))
		if err != nil {
			return out, kindError{WarnErrorSpike, err}
		}
		recent, err := ds.metrics.Recent(ctx, key, now.Add(-10*time.Minute))
		if err != nil {
			return out, kindError{WarnErrorSpike, err}
		}
		var total, last float64
		for _, v := range values {
			total += v
		}
		for _, v := range recent {
			last += v
		}
		// The usual rate leaves out the last ten minutes, and counts the
		// minutes nothing was written as none.
		usual := (total - last) / (24*60 - 10) * 10
		if last < 10 || last < factor*usual {
			continue
		}
		name := w.m.resourceName(ctx, store.ID(sr.Target))
		out = append(out, Warning{
			ID: warningID(WarnErrorSpike, sr.Target), Kind: WarnErrorSpike, Target: sr.Target, Scope: sr.Scope, Resource: sr.Resource,
			Name: name, Severity: events.SeverityWarning,
			Title: fmt.Sprintf("%s answers with many more server errors than usual", name),
			Message: fmt.Sprintf("It answered %.0f requests with an error of 500 or more in the last ten minutes, against about %.1f usually. "+
				"Its logs say what fails.", last, usual),
			Values: map[string]float64{"errors": last, "usual": usual},
		})
	}
	return out, nil
}

var sshFailure = lazyregexp.New(`(?:Failed password|Invalid user|authentication failure).* from ([0-9a-fA-F:.]+)`)

// maxLoginFailures is the most failed sign-ins the settings can count as
// an attack, the maximum of their loginFailures.
const maxLoginFailures = 100000

// signInTally counts the sign-ins to the panel that fail, minute by minute,
// as they happen. The audit log can't say how many there were of late: one
// like another only counts on the other's record, for up to an hour, and so
// does everything beyond the strangers' attempts it records one by one.
type signInTally struct {
	mu sync.Mutex
	// minutes has those of each minute since 1970 that had any, for the last
	// few.
	minutes map[int64]*failedSignIns
}

// failedSignIns is how many sign-ins failed in a minute, and how many of them
// from which address.
type failedSignIns struct {
	total   int
	sources map[string]int
}

const (
	// tallied is how many minutes a signInTally looks back.
	tallied = 10
	// maxTalliedSources is how many addresses it tells apart in a minute.
	maxTalliedSources = 1000
)

// add counts one from an address, which may be empty.
func (t *signInTally) add(at time.Time, ip string) {
	minute := at.Unix() / 60
	t.mu.Lock()
	defer t.mu.Unlock()
	f := t.minutes[minute]
	if f == nil {
		if t.minutes == nil {
			t.minutes = map[int64]*failedSignIns{}
		}
		maps.DeleteFunc(t.minutes, func(m int64, _ *failedSignIns) bool { return m < minute-tallied || m > minute })
		f = &failedSignIns{sources: map[string]int{}}
		t.minutes[minute] = f
	}
	f.total++
	if _, known := f.sources[ip]; ip != "" && (known || len(f.sources) < maxTalliedSources) {
		f.sources[ip]++
	}
}

// of returns how many there were in the last few minutes and the one that
// runs, and where from.
func (t *signInTally) of(now time.Time) (total int, sources map[string]int) {
	minute := now.Unix() / 60
	sources = map[string]int{}
	t.mu.Lock()
	defer t.mu.Unlock()
	for m, f := range t.minutes {
		if m < minute-tallied || m > minute {
			continue
		}
		total += f.total
		for ip, n := range f.sources {
			sources[ip] += n
		}
	}
	return total, sources
}

// followSignIns counts the sign-ins to the panel that fail from now on, until
// stop is called.
func (w *warner) followSignIns() (stop func()) {
	log, ok := w.m.services().Audit.(events.AuditFollower)
	if !ok {
		return func() {}
	}
	return log.FollowAudit(func(r events.AuditRecord) {
		if r.Action == events.SignInAction && r.Outcome == events.OutcomeFailed {
			w.signIns.add(w.m.now(), r.Actor.IP)
		}
	})
}

// loginAttack counts the failed sign-ins of the last ten minutes: to the
// panel, as they happened or, for those before it started, as the audit log
// has them, and over SSH, as sshd logs them.
func (w *warner) loginAttack(ctx context.Context, s settingsOf, now time.Time) ([]Warning, error) {
	svc := w.m.services()
	since := now.Add(-tallied * time.Minute)
	sources := map[string]int{}
	panel := 0
	if svc.Audit != nil {
		q := events.Query{Since: since, Types: []string{events.SignInAction}, Outcome: events.OutcomeFailed, Limit: store.MaxLimit}
		// Counting stops at the most the settings can ask for.
		for panel < maxLoginFailures {
			records, next, err := svc.Audit.QueryAudit(ctx, q)
			if err != nil {
				return nil, kindError{WarnLoginAttack, err}
			}
			for _, r := range records {
				n := 1 + r.Repeats
				panel += n
				if r.Actor.IP != "" {
					sources[r.Actor.IP] += n
				}
			}
			if next == "" {
				break
			}
			q.Cursor = next
		}
	}
	if n, from := w.signIns.of(now); n > panel {
		panel, sources = n, from
	}
	ssh := 0
	for _, grep := range []string{"Failed password", "Invalid user"} {
		page, err := agent.ReadJournal.Call(ctx, svc.Agent, agent.ReadJournalInput{Query: system.JournalQuery{
			Units: []string{"ssh.service"}, Since: since, Grep: grep, Limit: system.MaxJournalLimit,
		}}, agent.CallOptions{})
		if err != nil {
			return nil, kindError{WarnLoginAttack, err}
		}
		for _, e := range page.Entries {
			ssh++
			if m := sshFailure.FindStringSubmatch(e.Message); m != nil {
				sources[m[1]]++
			}
		}
	}
	total := panel + ssh
	if total < s.loginFailures() {
		return nil, nil
	}
	addrs := slices.Collect(maps.Keys(sources))
	sort.Slice(addrs, func(i, j int) bool {
		return sources[addrs[i]] > sources[addrs[j]] || sources[addrs[i]] == sources[addrs[j]] && addrs[i] < addrs[j]
	})
	if len(addrs) > 3 {
		addrs = addrs[:3]
	}
	msg := fmt.Sprintf("%d failed sign-ins in the last ten minutes: %d to the panel and %d over SSH.", total, panel, ssh)
	if len(addrs) > 0 {
		msg += " Most came from " + strings.Join(addrs, ", ") + "."
	}
	msg += " The firewall bans addresses that keep failing; make sure every account has a strong password or a key."
	return []Warning{{
		ID: WarnLoginAttack, Kind: WarnLoginAttack, Scope: store.ServerScope(), Severity: events.SeverityWarning,
		Title: "Someone keeps trying to sign in", Message: msg,
		Values:  map[string]float64{"failures": float64(total), "panel": float64(panel), "ssh": float64(ssh)},
		Sources: addrs,
	}}, nil
}

// mailVolume compares the mail that went out in the last hour with how
// much usually does, from the mail module's count of the messages
// mailboxes sent in the hour before each minute. What is usual is the
// average count over the day before the last hour, so a rise within the
// hour doesn't count towards it.
func (w *warner) mailVolume(ctx context.Context, ds *dataStore, s settingsOf, now time.Time) ([]Warning, error) {
	series, err := ds.metrics.Series(ctx, seriesFilter{Names: []string{mailSentHour}})
	if err != nil {
		return nil, kindError{WarnMailVolume, err}
	}
	factor := float64(s.mailFactor())
	cut := now.Add(-time.Hour)
	var out []Warning
	for _, sr := range series {
		if now.Sub(sr.Last) > 15*time.Minute {
			continue
		}
		key := seriesKey{Name: sr.Name, Target: sr.Target, Labels: labelString(sr.Labels)}
		values, err := ds.metrics.RecentTimes(ctx, key, now.Add(-24*time.Hour))
		if err != nil {
			return out, kindError{WarnMailVolume, err}
		}
		if len(values) == 0 {
			continue
		}
		latest := values[len(values)-1]
		if now.Sub(latest.T) > 15*time.Minute {
			continue
		}
		var sum float64
		var n int
		for _, v := range values {
			if !v.T.Before(cut) {
				break
			}
			sum += v.V
			n++
		}
		// Without an hour of counts before the last one, as when mail was
		// just set up, nothing is usual yet.
		if n == 0 || cut.Sub(values[0].T) < mailHistory {
			continue
		}
		usual := sum / float64(n)
		if latest.V < mailMinimum || latest.V < factor*usual {
			continue
		}
		what, name := "The server", ""
		if sr.Target != "" {
			name = w.m.resourceName(ctx, store.ID(sr.Target))
			what = name
		}
		out = append(out, Warning{
			ID: warningID(WarnMailVolume, sr.Target), Kind: WarnMailVolume, Target: sr.Target, Scope: sr.Scope, Resource: sr.Resource,
			Name: name, Severity: events.SeverityWarning,
			Title: fmt.Sprintf("%s suddenly sends much more mail", what),
			Message: fmt.Sprintf("%.0f messages went out in the last hour, against about %.0f an hour usually. A hacked site or mailbox "+
				"sending spam looks like this; the mail queue and the message trace show who sends them.", latest.V, usual),
			Values: map[string]float64{"messages": latest.V, "usual": usual},
		})
	}
	return out, nil
}

// resourceName is what a resource is called, for messages: the name what
// runs it gives it, or its spec's name, or its ID when it is gone.
func (m *Module) resourceName(ctx context.Context, id store.ID) string {
	for _, t := range m.col.lastTargets() {
		if t.Resource == id && t.Name != "" {
			return t.Name
		}
	}
	if svc := m.services(); svc != nil && svc.Store != nil && id.Valid() {
		if r, err := svc.Store.Get(ctx, id); err == nil {
			var spec struct {
				Name    string `json:"name"`
				Domains []struct {
					Name string `json:"name"`
				} `json:"domains"`
			}
			if json.Unmarshal(r.Spec, &spec) == nil {
				switch {
				case len(spec.Domains) > 0 && spec.Domains[0].Name != "":
					return spec.Domains[0].Name
				case spec.Name != "":
					return spec.Name
				}
			}
		}
	}
	return string(id)
}

// dismissible are the warnings of what happened, rather than of what
// holds now, which someone may dismiss before they clear by themselves.
var dismissible = []string{WarnKernelError}

// dismiss clears a warning of kernel errors, such as once the memory was
// tested, until the kernel reports a new error, and reports whether it
// did. A dismissal of a warning that cleared already changes nothing, so
// a repeat is safe.
func (w *warner) dismiss(ctx context.Context, id string, dryRun bool) (Warning, bool, error) {
	m := w.m
	ds, err := m.store(ctx)
	if err != nil {
		return Warning{}, false, err
	}
	w.looking.Lock()
	defer w.looking.Unlock()
	x, ok, err := warningOf(ctx, ds.db, id)
	switch {
	case err != nil:
		return Warning{}, false, err
	case !ok:
		return Warning{}, false, ErrNoWarning.New("id", id)
	case !slices.Contains(dismissible, x.Kind):
		return Warning{}, false, ErrNotDismissible.New()
	case x.Cleared != nil || dryRun:
		return x, false, nil
	}
	now := m.now()
	if err := dismissWarningAt(ctx, ds.db, x, now); err != nil {
		return Warning{}, false, err
	}
	x.Dismissed, x.Cleared = &now, &now
	m.publish(ctx, events.Event{
		Type: EventWarningCleared, Severity: events.SeverityInfo, Subject: x.Resource, Scope: x.Scope,
		Message: "Dismissed: " + x.Title + ".", Data: eventData(x),
	})
	return x, true, nil
}

// audit records something done outside the change pipeline.
func (m *Module) audit(ctx context.Context, action, summary string) {
	svc := m.services()
	actor, err := api.Actor(ctx)
	if err != nil || svc == nil || svc.Audit == nil {
		return
	}
	if err := svc.Audit.Record(context.WithoutCancel(ctx), events.AuditRecord{
		Actor: *actor, Action: action, Kind: Settings.Name(), Scope: store.ServerScope(), Outcome: events.OutcomeSuccess, Summary: summary,
	}); err != nil && svc.Log != nil {
		svc.Log.Warn("recording in the audit log", "action", action, "error", err)
	}
}

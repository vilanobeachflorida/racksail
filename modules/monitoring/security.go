package monitoring

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// While the module is on it looks for Debian's security updates waiting
// to be installed every few hours, and asks osv.dev once a day about the
// runtimes sites use. It makes no network call of its own while it is
// off: the security watch runs only between Start and Stop.

// How often the security checks run.
const (
	updatesEvery = 6 * time.Hour
	vulnsEvery   = 24 * time.Hour
)

// PendingUpdate is a package with an update waiting.
type PendingUpdate struct {
	Name      string    `json:"name" doc:"The package" example:"openssl"`
	Installed string    `json:"installed" doc:"The version installed"`
	Candidate string    `json:"candidate" doc:"The version an upgrade installs"`
	Origin    string    `json:"origin,omitempty" doc:"The archive the update comes from, as apt names it"`
	Security  bool      `json:"security" doc:"Whether it comes from Debian's security archive"`
	Seen      time.Time `json:"seen" doc:"When it was first seen waiting"`
}

// PendingUpdatesResult lists the updates waiting.
type PendingUpdatesResult struct {
	Packages []PendingUpdate `json:"packages" doc:"The packages with updates waiting, by name"`
}

// securityArchive reports whether an upgrade comes from Debian's security
// archive. apt names each archive a version comes from as label:version/
// suite, or label:suite, or the host of a repository without a release
// file, several of them separated by commas. Debian's security archive is
// labelled Debian-Security; Debian's own label with a suite ending in
// -security counts too. A third-party repository with security in its
// name, label or suite is none of these.
func securityArchive(origin string) bool {
	for entry := range strings.SplitSeq(origin, ",") {
		label, rest, ok := strings.Cut(strings.TrimSpace(entry), ":")
		if !ok {
			continue
		}
		suite := rest
		if i := strings.LastIndexByte(rest, '/'); i >= 0 {
			suite = rest[i+1:]
		}
		switch {
		case strings.EqualFold(label, "Debian-Security"):
			return true
		case strings.EqualFold(label, "Debian") && strings.HasSuffix(strings.ToLower(suite), "-security"):
			return true
		}
	}
	return false
}

// PendingUpdates lists the packages with updates waiting, saying which
// come from Debian's security archive.
var PendingUpdates = agent.Register(agent.Def[agent.Empty, PendingUpdatesResult]{
	Name:    "monitoring.PendingUpdates",
	Summary: "List the updates waiting, security updates among them",
	Description: "Lists the packages a full upgrade would update, with the version installed, the version it would install and the archive " +
		"the update comes from, marking those from Debian's security archive. It reads what apt knows and changes nothing.",
	ReadOnly: true,
	Run: func(ctx context.Context, env *agent.Env, _ agent.Empty) (PendingUpdatesResult, error) {
		out := PendingUpdatesResult{Packages: []PendingUpdate{}}
		ups, err := env.System.Packages.Upgradable(ctx, true)
		if err != nil {
			return out, err
		}
		names := make([]string, 0, len(ups))
		for _, p := range ups {
			names = append(names, p.Name)
		}
		installed := map[string]string{}
		if len(names) > 0 {
			have, err := env.System.Packages.Installed(ctx, names...)
			if err != nil {
				return out, err
			}
			for _, p := range have {
				installed[p.Name] = p.Version
			}
		}
		for _, p := range ups {
			out.Packages = append(out.Packages, PendingUpdate{
				Name: p.Name, Installed: installed[p.Name], Candidate: p.Version, Origin: p.Origin, Security: securityArchive(p.Origin),
			})
		}
		slices.SortFunc(out.Packages, func(a, b PendingUpdate) int { return strings.Compare(a.Name, b.Name) })
		return out, nil
	},
})

// securityWatch runs the security checks while the module is on.
type securityWatch struct {
	m *Module

	mu sync.Mutex
	// updates and vulns are when each was last checked since the panel
	// started.
	updates time.Time
	vulns   time.Time
	// osvErr is why osv.dev couldn't be asked last time.
	osvErr string
	// running keeps two checks from overlapping.
	running sync.Mutex
}

func newSecurityWatch(m *Module) *securityWatch { return &securityWatch{m: m} }

// run checks for updates and vulnerabilities on their schedules until ctx
// ends.
func (w *securityWatch) run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		w.due(ctx, w.m.now())
	}
}

// due runs the checks whose time has come. The updates are listed once after
// each start as well, since those that were waiting may be in: a server that
// runs from a stick gets its kernel with the image it starts.
func (w *securityWatch) due(ctx context.Context, now time.Time) {
	svc := w.m.services()
	if svc == nil {
		return
	}
	ds, err := w.m.store(ctx)
	if err != nil {
		return
	}
	s := w.m.settings(ctx)
	if !s.Security.NoUpdates {
		last, ok := cursorTime(ctx, ds.db, "security.updates")
		w.mu.Lock()
		started := w.updates.IsZero()
		w.mu.Unlock()
		if !ok || started || now.Sub(last) >= updatesEvery {
			if err := w.checkUpdates(ctx, ds, now); err != nil && ctx.Err() == nil {
				svc.Log.Warn("looking for security updates", "error", err)
			}
		}
	}
	if !s.Security.NoVulnerabilities {
		last, ok := cursorTime(ctx, ds.db, "security.vulnerabilities")
		if !ok || now.Sub(last) >= vulnsEvery {
			if err := w.checkVulnerabilities(ctx, ds, now); err != nil && ctx.Err() == nil {
				svc.Log.Warn("asking osv.dev about the runtimes", "error", err)
			}
		}
	}
}

// checkUpdates lists the updates waiting and says when security updates
// that weren't there before turn up.
func (w *securityWatch) checkUpdates(ctx context.Context, ds *dataStore, now time.Time) error {
	w.running.Lock()
	defer w.running.Unlock()
	svc := w.m.services()
	res, err := PendingUpdates.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return err
	}
	before, err := listUpdates(ctx, ds.db)
	if err != nil {
		return err
	}
	seen := map[string]PendingUpdate{}
	for _, u := range before {
		seen[u.Name] = u
	}
	var fresh []string
	security := 0
	err = ds.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_updates`); err != nil {
			return err
		}
		for _, p := range res.Packages {
			first := now
			if old, ok := seen[p.Name]; ok && old.Candidate == p.Candidate {
				first = old.Seen
			} else if p.Security {
				fresh = append(fresh, p.Name)
			}
			if p.Security {
				security++
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO monitoring_updates (name, installed, candidate, security, origin, seen) VALUES (?, ?, ?, ?, ?, ?)`,
				p.Name, p.Installed, p.Candidate, p.Security, p.Origin, store.FormatTime(first)); err != nil {
				return err
			}
		}
		return writeCursor(ctx, tx, "security.updates", store.FormatTime(now))
	})
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.updates = now
	w.mu.Unlock()
	if len(fresh) > 0 {
		w.m.publish(ctx, events.Event{
			Type: EventUpdatesFound, Severity: events.SeverityNotice, Scope: store.ServerScope(),
			Message: fmt.Sprintf("%s waiting to be installed: %s.", plural(security, "Debian security update"), strings.Join(fresh, ", ")),
			Data:    eventData(UpdatesData{Security: security, Total: len(res.Packages), New: fresh}),
		})
	}
	return nil
}

// listUpdates returns the updates waiting, as last listed.
func listUpdates(ctx context.Context, db *store.DB) ([]PendingUpdate, error) {
	rows, err := db.Reader().QueryContext(ctx, `SELECT name, installed, candidate, security, origin, seen FROM monitoring_updates ORDER BY security DESC, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PendingUpdate{}
	for rows.Next() {
		var u PendingUpdate
		var seen string
		if err := rows.Scan(&u.Name, &u.Installed, &u.Candidate, &u.Security, &u.Origin, &seen); err != nil {
			return nil, err
		}
		u.Seen, _ = store.ParseTime(seen)
		out = append(out, u)
	}
	return out, rows.Err()
}

// Vulnerability is a known vulnerability of a runtime sites use.
type Vulnerability struct {
	ID        string    `json:"id" doc:"The vulnerability's ID at osv.dev" example:"CVE-2026-1234"`
	Runtime   string    `json:"runtime" doc:"The runtime it is in, by its name and line, such as php/8.4"`
	Package   string    `json:"package" doc:"The package osv.dev knows the runtime by"`
	Ecosystem string    `json:"ecosystem" doc:"Where osv.dev knows the package from, such as Bitnami or Debian:13"`
	Version   string    `json:"version" doc:"The version installed"`
	Summary   string    `json:"summary,omitempty" doc:"What it is"`
	Severity  string    `json:"severity,omitempty" doc:"How severe it is, as its advisory rates it, such as HIGH or a CVSS vector"`
	Aliases   []string  `json:"aliases,omitempty" doc:"Its other IDs, such as its CVE"`
	Fixed     string    `json:"fixed,omitempty" doc:"The first version that fixes it, when osv.dev says"`
	Seen      time.Time `json:"seen" doc:"When it was first found"`
}

// listVulnerabilities returns the vulnerabilities known, as osv.dev last
// answered.
func listVulnerabilities(ctx context.Context, db *store.DB) ([]Vulnerability, error) {
	rows, err := db.Reader().QueryContext(ctx, `SELECT id, runtime, package, ecosystem, version, summary, severity, aliases, fixed, seen FROM monitoring_vulns ORDER BY runtime, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Vulnerability{}
	for rows.Next() {
		var v Vulnerability
		var aliases, seen string
		if err := rows.Scan(&v.ID, &v.Runtime, &v.Package, &v.Ecosystem, &v.Version, &v.Summary, &v.Severity, &aliases, &v.Fixed, &seen); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(aliases), &v.Aliases)
		v.Seen, _ = store.ParseTime(seen)
		out = append(out, v)
	}
	return out, rows.Err()
}

// checkVulnerabilities asks osv.dev about the runtimes sites use, keeps
// what it knows and says when it knows something new.
func (w *securityWatch) checkVulnerabilities(ctx context.Context, ds *dataStore, now time.Time) error {
	w.running.Lock()
	defer w.running.Unlock()
	inv, err := w.m.runtimeInventory(ctx)
	if err != nil {
		return err
	}
	found, err := w.m.queryOSV(ctx, inv)
	w.mu.Lock()
	w.osvErr = ""
	if err != nil {
		w.osvErr = err.Error()
	}
	w.mu.Unlock()
	if err != nil {
		// What osv.dev said before stands until it answers again.
		_ = setCursor(ctx, ds.db, "security.vulnerabilities", store.FormatTime(now.Add(-vulnsEvery+time.Hour)))
		return err
	}
	before, err := listVulnerabilities(ctx, ds.db)
	if err != nil {
		return err
	}
	known := map[string]time.Time{}
	for _, v := range before {
		known[v.ID+"|"+v.Runtime] = v.Seen
	}
	var fresh []Vulnerability
	err = ds.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_vulns`); err != nil {
			return err
		}
		for _, v := range found {
			if seen, ok := known[v.ID+"|"+v.Runtime]; ok {
				v.Seen = seen
			} else {
				v.Seen = now
				fresh = append(fresh, v)
			}
			aliases, _ := json.Marshal(v.Aliases)
			if _, err := tx.ExecContext(ctx, `INSERT INTO monitoring_vulns (id, runtime, package, ecosystem, version, summary, severity, aliases, fixed, seen)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id, runtime) DO NOTHING`,
				v.ID, v.Runtime, v.Package, v.Ecosystem, v.Version, v.Summary, v.Severity, string(aliases), v.Fixed, store.FormatTime(v.Seen)); err != nil {
				return err
			}
		}
		return writeCursor(ctx, tx, "security.vulnerabilities", store.FormatTime(now))
	})
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.vulns = now
	w.mu.Unlock()
	for _, v := range fresh {
		msg := fmt.Sprintf("osv.dev knows %s in %s %s", v.ID, v.Runtime, v.Version)
		if v.Summary != "" {
			msg += ": " + strings.TrimSuffix(v.Summary, ".")
		}
		w.m.publish(ctx, events.Event{
			Type: EventVulnerability, Severity: events.SeverityNotice, Scope: store.ServerScope(), Message: msg + ".",
			Data: eventData(VulnerabilityData{ID: v.ID, Runtime: v.Runtime, Version: v.Version, Summary: v.Summary, Severity: v.Severity, Fixed: v.Fixed}),
		})
	}
	return nil
}

// SecurityEvent is something that happened that matters to the server's
// security.
type SecurityEvent struct {
	Time     time.Time       `json:"time" doc:"When it happened"`
	Kind     string          `json:"kind" enum:"sign_in,lockout,ban,ssh,firewall,waf,malware,alert" doc:"What it is: failed sign-ins to the panel, a lockout, a ban, an SSH sign-in, a firewall change, requests the web application firewall stopped, malware found, or an early warning"`
	Severity events.Severity `json:"severity" enum:"info,notice,warning,error,critical" doc:"How urgent it is"`
	Message  string          `json:"message" doc:"What happened, in English"`
	Source   string          `json:"source,omitempty" doc:"The address it came from, when known"`
	Count    int             `json:"count,omitempty" doc:"How many times it happened, for what is counted together"`
	Subject  store.ID        `json:"subject,omitempty" doc:"The resource it is about"`
}

// SecurityReport is the server's security at a glance.
type SecurityReport struct {
	Events          []SecurityEvent `json:"events" doc:"What happened that matters to security, newest first"`
	Updates         []PendingUpdate `json:"updates" doc:"Package updates waiting, security updates first"`
	UpdatesChecked  *time.Time      `json:"updatesChecked,omitempty" doc:"When the updates were last listed"`
	Vulnerabilities []Vulnerability `json:"vulnerabilities" doc:"Known vulnerabilities in the runtimes sites use"`
	VulnsChecked    *time.Time      `json:"vulnerabilitiesChecked,omitempty" doc:"When osv.dev was last asked"`
	VulnsError      string          `json:"vulnerabilitiesError,omitempty" doc:"Why osv.dev couldn't be asked last time"`
	Runtimes        []RuntimeInfo   `json:"runtimes" doc:"The runtimes osv.dev is asked about, and those it can't be"`
	// UpdatesOff and VulnerabilitiesOff say which checks the settings turn
	// off, so a screen doesn't offer to run them.
	UpdatesOff         bool `json:"updatesOff,omitempty" doc:"Whether the monitoring settings turn off looking for updates"`
	VulnerabilitiesOff bool `json:"vulnerabilitiesOff,omitempty" doc:"Whether the monitoring settings turn off asking osv.dev about vulnerabilities"`
}

// securityTypes are the event types the security view shows.
var securityTypes = map[string]string{
	"core.user.locked_out":         "lockout",
	"core.user.recovery_code_used": "sign_in",
	"core.user.impersonated":       "sign_in",
	"network.ban.added":            "ban",
	"network.ban.lifted":           "ban",
	"network.firewall.updated":     "firewall",
	"network.firewall.banned":      "ban",
	"network.firewall.unbanned":    "ban",
	EventWarningRaised:             "alert",
}

// securityEvents gathers what happened in a window that matters to
// security: from the timeline, the audit log's failed sign-ins, and the
// SSH sign-ins sshd logged.
func (m *Module) securityEvents(ctx context.Context, since time.Time) ([]SecurityEvent, error) {
	svc := m.services()
	var out []SecurityEvent
	if log, ok := svc.Events.(events.Timeline); ok {
		types := make([]string, 0, len(securityTypes)+2)
		for t := range securityTypes {
			types = append(types, t)
		}
		types = append(types, "security.*")
		list, _, err := log.QueryEvents(ctx, events.Query{Since: since, Types: types, Limit: store.MaxLimit})
		if err != nil {
			return nil, err
		}
		for _, e := range list {
			kind := securityTypes[e.Type]
			switch {
			case strings.HasPrefix(e.Type, "security."):
				kind = "malware"
			case e.Type == EventWarningRaised && !strings.Contains(string(e.Data), WarnLoginAttack):
				continue
			}
			out = append(out, SecurityEvent{Time: e.Time, Kind: kind, Severity: e.Severity, Message: e.Message, Subject: e.Subject})
		}
	}
	if svc.Audit != nil {
		records, _, err := svc.Audit.QueryAudit(ctx, events.Query{Since: since, Types: []string{events.SignInAction, events.FailuresAction}, Outcome: events.OutcomeFailed, Limit: store.MaxLimit})
		if err != nil {
			return nil, err
		}
		for _, r := range records {
			if r.Action == events.FailuresAction && r.Actor.Name != events.Strangers {
				// Something else someone who is signed in keeps trying.
				continue
			}
			msg := r.Summary
			if r.Action == events.SignInAction && r.Reason != "" {
				msg += ": " + r.Reason
			}
			out = append(out, SecurityEvent{Time: r.Time, Kind: "sign_in", Severity: events.SeverityNotice, Message: msg, Source: r.Actor.IP, Count: 1 + r.Repeats})
		}
	}
	waf, err := m.firewallStops(ctx, since)
	if err != nil {
		return nil, err
	}
	out = append(out, waf...)
	if svc.Agent != nil {
		page, err := agent.ReadJournal.Call(ctx, svc.Agent, agent.ReadJournalInput{Query: system.JournalQuery{
			Units: []string{"ssh.service"}, Since: since, Limit: 1000, Newest: true,
		}}, agent.CallOptions{})
		if err == nil {
			for _, e := range page.Entries {
				ev, ok := sshEvent(e)
				if ok {
					out = append(out, ev)
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b SecurityEvent) int { return b.Time.Compare(a.Time) })
	if len(out) > 500 {
		out = out[:500]
	}
	return out, nil
}

// sshEvent reads an sshd line that matters to security.
func sshEvent(e system.JournalEntry) (SecurityEvent, bool) {
	ev := SecurityEvent{Time: e.Time, Kind: "ssh", Message: e.Message}
	switch {
	case strings.HasPrefix(e.Message, "Accepted "):
		ev.Severity = events.SeverityInfo
	case strings.HasPrefix(e.Message, "Failed password"), strings.HasPrefix(e.Message, "Invalid user"):
		ev.Severity = events.SeverityNotice
	default:
		return ev, false
	}
	var from string
	if m := sshFailure.FindStringSubmatch(e.Message); m != nil {
		from = m[1]
	} else if i := strings.Index(e.Message, " from "); i >= 0 {
		from, _, _ = strings.Cut(e.Message[i+6:], " ")
	}
	// A user name can say " from " too, so only an address is a source.
	if a, err := netip.ParseAddr(from); err == nil {
		ev.Source = a.String()
	}
	return ev, true
}

// firewallStops sums up, by site and day, the requests the web application
// firewall detected or blocked, as the edge's access log has them.
func (m *Module) firewallStops(ctx context.Context, since time.Time) ([]SecurityEvent, error) {
	ds, err := m.store(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := ds.db.Reader().QueryContext(ctx, `SELECT site, day, key, hits FROM monitoring_site_days WHERE dim = ? AND day >= ? ORDER BY day DESC, site, key`,
		DimWAF, since.UTC().Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SecurityEvent
	for rows.Next() {
		var site, day, action string
		var hits int64
		if err := rows.Scan(&site, &day, &action, &hits); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.DateOnly, day)
		if err != nil || hits == 0 {
			continue
		}
		name := m.resourceName(ctx, store.ID(site))
		verb := "detected"
		sev := events.SeverityNotice
		if action == "blocked" {
			verb, sev = "blocked", events.SeverityWarning
		}
		out = append(out, SecurityEvent{
			Time: at, Kind: "waf", Severity: sev, Subject: store.ID(site), Count: int(hits),
			Message: fmt.Sprintf("The web application firewall %s %s to %s on %s.", verb, plural(int(hits), "attack request"), name, day),
		})
	}
	return out, rows.Err()
}

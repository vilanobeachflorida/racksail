package inbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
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
)

// Permissions of the items that aren't about a resource or a job.
const (
	// PermServerRead covers the server itself: its updates and the
	// certificates no resource owns.
	PermServerRead auth.Permission = "core.server.read"
	// PermModuleRead covers the modules and suggestions about them.
	PermModuleRead auth.Permission = "core.module.read"
	// PermEventRead covers alerts, as it covers the timeline they come from.
	PermEventRead auth.Permission = "core.event.read"
)

// version makes an item's version from what makes it what it is.
func version(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// objectsOf returns the resources an actor holds grants on one at a time,
// so sources can still narrow what they read for someone whose grants
// cover no whole owner.
func objectsOf(a *auth.Actor) []store.ID {
	if a == nil {
		return nil
	}
	var ids []store.ID
	for _, g := range a.Grants {
		if g.Object != "" {
			ids = append(ids, g.Object)
		}
	}
	return ids
}

// FailedJobs finds the work that failed recently and wasn't run again or
// undone since.
type FailedJobs struct {
	Queue jobs.Queue
	// ChangeSets reads change sets, so the failed change of a change set
	// that was undone, or carried out by a retry, drops out. Nil keeps
	// them.
	ChangeSets func(ctx context.Context, id store.ID) (*changeset.ChangeSet, error)
	// Window is how far back to look; a week when zero.
	Window time.Duration
}

// Items implements Source.
func (f FailedJobs) Items(ctx context.Context, q Query) ([]Item, error) {
	window := f.Window
	if window <= 0 {
		window = 7 * 24 * time.Hour
	}
	var visible *jobs.Visibility
	if !q.All {
		visible = &jobs.Visibility{Scopes: q.Scopes, Person: jobs.Of(q.Actor)}
	}
	// The latest jobs of any state tell which failed ones ran again.
	recent, _, err := f.Queue.List(ctx, jobs.Filter{Visible: visible, Limit: 500})
	if err != nil {
		return nil, err
	}
	retried := map[store.ID]bool{}
	for _, j := range recent {
		if j.RetryOf != "" {
			retried[j.RetryOf] = true
		}
	}
	failed, _, err := f.Queue.List(ctx, jobs.Filter{State: jobs.StateFailed, Visible: visible, Limit: 100})
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, j := range failed {
		when := j.CreatedAt
		if j.FinishedAt != nil {
			when = *j.FinishedAt
		}
		if q.Now.Sub(when) > window || retried[j.ID] {
			continue
		}
		undo := false
		if j.ChangeSet != "" && f.ChangeSets != nil {
			cs, err := f.ChangeSets(ctx, j.ChangeSet)
			switch {
			case i18n.CodeOf(err) == i18n.ErrNotFound.Code:
				// No longer kept, so nothing about it can be done here.
				continue
			case err != nil:
				return nil, err
			case cs.State != changeset.StateFailed:
				continue
			}
			undo = len(cs.Changes) > 0
		}
		message := ""
		if j.Error != nil {
			message = j.Error.Message
		}
		it := Item{
			ID: "job:" + string(j.ID), Category: CategoryJob, Severity: events.SeverityError,
			Code: "job_failed", Params: map[string]string{"title": j.Title, "error": message},
			Title: j.Title + " failed", Message: message, Time: when,
			Subject: j.Resource, Scope: j.Scope, Job: j.ID, ChangeSet: j.ChangeSet,
			Version: string(j.ID), Access: Access{Job: j},
		}
		it.Actions = append(it.Actions, Action{Type: ActionRetryJob, Title: "Retry", Target: string(j.ID)})
		if undo {
			it.Actions = append(it.Actions, Action{Type: ActionUndoChangeSet, Title: "Undo the change", Target: string(j.ChangeSet)})
		}
		it.Actions = append(it.Actions, Action{Type: ActionOpenJob, Title: "Show the log", Target: string(j.ID)})
		out = append(out, it)
	}
	return out, nil
}

// SecondStep asks people who see to the server to add a second step to their
// sign-in, once the panel can be opened from the internet and a password is
// all that keeps others from signing in as them.
type SecondStep struct {
	// Open says since when people on the internet can open the panel, and
	// false when they can't.
	Open func() (since time.Time, open bool)
	// PasswordAlone reports whether a user's password is all it takes to
	// sign in as them, from anywhere.
	PasswordAlone func(ctx context.Context, user store.ID) (bool, error)
}

// Items implements Source.
func (s SecondStep) Items(ctx context.Context, q Query) ([]Item, error) {
	since, open := s.Open()
	// Whoever views the panel as someone else can't change how they sign in.
	if !open || q.Actor == nil || q.Actor.Person() == "" || q.Actor.Impersonator != "" {
		return nil, nil
	}
	alone, err := s.PasswordAlone(ctx, q.Actor.Person())
	if store.ErrNotFound.Is(err) {
		// Not everything that acts is someone who signs in.
		return nil, nil
	}
	if err != nil || !alone {
		return nil, err
	}
	return []Item{{
		ID: "sign-in:second-step", Category: CategoryAlert, Severity: events.SeverityWarning, Code: "sign_in_password_alone",
		Title:   "Your password is all that protects your sign-in",
		Message: "The panel can be opened from the internet, and whoever gets hold of your password can do all that you can. Add an authenticator app or a passkey as a second step.",
		Time:    since, Scope: store.ServerScope(), Version: "1",
		Access: Access{Permission: PermServerRead, Scope: store.ServerScope()},
		Actions: []Action{
			{Type: ActionOpenSettings, Title: "Add a second step", Target: "security"},
			{Type: ActionDocs, Title: "A panel on the internet", Target: "security/public-panel"},
		},
	}}, nil
}

// Resources finds resources whose reconciler reports that they fail or
// work only in part.
type Resources struct {
	Store store.Reader
	Kinds *store.KindRegistry
	// Limit bounds how many of each kind are shown; 100 when zero.
	Limit int
}

// Items implements Source.
func (r Resources) Items(ctx context.Context, q Query) ([]Item, error) {
	limit := r.Limit
	if limit <= 0 {
		limit = 100
	}
	base := store.Query{Phases: []store.Phase{store.PhaseFailed, store.PhaseDegraded}, Sort: "-" + store.SortUpdatedAt, Limit: limit}
	if !q.All {
		base.Scopes = q.Scopes
		if len(q.Scopes) == 0 {
			if base.IDs = objectsOf(q.Actor); len(base.IDs) == 0 {
				return nil, nil
			}
		}
	}
	var out []Item
	for _, k := range r.Kinds.All() {
		info := k.Info()
		query := base
		query.Kind = info.Name
		page, err := r.Store.List(ctx, query)
		if err != nil {
			return nil, err
		}
		for _, res := range page.Items {
			out = append(out, resourceItem(info, res))
		}
	}
	return out, nil
}

// The codes of the items about resources that fail or work only in part.
const (
	codeResourceFailed   = "resource_failed"
	codeResourceDegraded = "resource_degraded"
)

// resourceItem describes a resource that needs attention.
func resourceItem(info *store.KindInfo, res *store.Resource) Item {
	st, _ := res.CommonStatus()
	name := info.TitleOf(res.ID, res.Spec)
	it := Item{
		ID: "resource:" + string(res.ID), Category: CategoryResource, Severity: events.SeverityError,
		Code: codeResourceFailed, Params: map[string]string{"kind": info.Title, "name": name, "message": st.Message},
		Title: info.Title + " " + name + " isn't working", Message: st.Message, MessageCode: st.Code, MessageParams: st.Params, Time: res.UpdatedAt,
		Subject: res.ID, Kind: res.Kind, Scope: res.Scope,
		Version: version(string(st.Phase), string(st.Code), st.Message, strconv.FormatInt(st.ObservedGeneration, 10)),
		Access:  Access{Resource: &res.Meta},
	}
	if st.Phase == store.PhaseDegraded {
		it.Severity, it.Code, it.Title = events.SeverityWarning, codeResourceDegraded, info.Title+" "+name+" works only in part"
	}
	// The time it stopped working is when its Ready condition last changed.
	if c, ok := st.Condition("Ready"); ok && !c.LastTransitionTime.IsZero() {
		it.Time = c.LastTransitionTime
	}
	if !info.UI.Hidden {
		it.Actions = append(it.Actions, Action{Type: ActionOpenResource, Title: "Open", Target: string(res.ID)})
	}
	it.Actions = append(it.Actions, Action{Type: ActionOpenEvents, Title: "Show its events", Target: string(res.ID)})
	return it
}

// EventLog is the part of the timeline alerts read.
type EventLog interface {
	QueryEvents(ctx context.Context, q events.Query) ([]events.Event, string, error)
}

// Alerts finds recent events that are warnings or worse, one item for each
// type and what they are about: their subject, and what tells apart the
// things one subject has when their type says so. An alert stays until a
// later event ends it, as a disk that is healthy again ends its failing.
// Failures of resources and change sets are left to the sources that know
// whether they still matter.
type Alerts struct {
	Events EventLog
	// Types lists the event types, which say what their events are about
	// and which others they end; nil has every event about its subject
	// alone and none end another.
	Types func() []events.Type
	// Store reads the resources drift was reported on, so the drift drops
	// out once a reconcile finds the server as the resource has it again,
	// whether or not it had to put anything back; nil keeps drift until
	// Racksail says it put the settings back.
	Store store.Reader
	// Window is how far back to look; three days when zero.
	Window time.Duration
}

// Items implements Source.
func (a Alerts) Items(ctx context.Context, q Query) ([]Item, error) {
	window := a.Window
	if window <= 0 {
		window = 72 * time.Hour
	}
	query := events.Query{Since: q.Now.Add(-window), MinSeverity: events.SeverityWarning, Limit: store.MaxLimit}
	if !q.All {
		if len(q.Scopes) == 0 {
			return nil, nil
		}
		query.Scopes = q.Scopes
	}
	list, _, err := a.Events.QueryEvents(ctx, query)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	known := typesOf(a.Types)
	// What ends an alert is often no warning itself, such as a service
	// that works again, so it is read apart, from the oldest alert on.
	if enders := known.enders(); len(enders) > 0 {
		query.MinSeverity, query.Types, query.After = "", enders, list[len(list)-1].Seq
		later, _, err := a.Events.QueryEvents(ctx, query)
		if err != nil {
			return nil, err
		}
		list = newestFirst(list, later)
	}
	byKey := map[string]*Item{}
	var order []string
	// What the agent saw change on a resource before Racksail last put its
	// settings back was put right with them, so only drift since counts.
	putBack := map[store.ID]bool{}
	// ended holds what later events ended: a type, and what its event was
	// about.
	ended := map[string]bool{}
	for i := range list {
		e := list[i]
		about := known.about(e)
		for _, t := range known.ends[e.Type] {
			ended[t+"\x00"+about] = true
		}
		if d, ok := driftOf(e); ok && e.Subject != "" && (putBack[e.Subject] || d.Corrected) {
			putBack[e.Subject] = true
			continue
		}
		if !e.Severity.AtLeast(events.SeverityWarning) || ended[e.Type+"\x00"+about] || !alertWorthy(e) {
			continue
		}
		key := "alert:" + e.Type
		if e.Subject != "" {
			key += ":" + string(e.Subject)
		}
		if len(known.fields[e.Type]) > 0 {
			key += ":" + version(about)
		}
		it, ok := byKey[key]
		if !ok {
			// Events come newest first, so the first one is the latest.
			it = &Item{
				ID: key, Category: CategoryAlert, Severity: e.Severity, Code: "alert",
				Title: e.Message, Time: e.Time, Subject: e.Subject, Kind: e.Kind, Scope: e.Scope,
				Job: e.Job, ChangeSet: e.ChangeSet, Event: &e, Version: string(e.ID),
				Access: Access{Permission: PermEventRead, Scope: e.Scope},
			}
			if e.Subject != "" {
				it.Actions = append(it.Actions, Action{Type: ActionOpenResource, Title: "Open", Target: string(e.Subject)})
			}
			if e.Job != "" {
				it.Actions = append(it.Actions, Action{Type: ActionOpenJob, Title: "Show the log", Target: string(e.Job)})
			}
			target := e.Type
			if e.Subject != "" {
				target = string(e.Subject)
			}
			it.Actions = append(it.Actions, Action{Type: ActionOpenEvents, Title: "Show the events", Target: target})
			byKey[key] = it
			order = append(order, key)
		}
		it.Count++
		if e.Severity.AtLeast(it.Severity) {
			it.Severity = e.Severity
		}
	}
	out := make([]Item, 0, len(order))
	for _, key := range order {
		it := byKey[key]
		if _, drift := driftOf(*it.Event); drift && !a.stillDrifted(ctx, it.Subject) {
			continue
		}
		out = append(out, *it)
	}
	return out, nil
}

// stillDrifted reports whether a resource drift was reported on is still
// marked drifted. A reconcile that finds the server as the resource has
// it clears the mark, even when it had nothing to put back, as when what
// drifted was a unit of the resource's that failed, which the resource's
// own status then says. One that is gone has nothing left to put back. A
// resource that can't be read keeps its drift.
func (a Alerts) stillDrifted(ctx context.Context, id store.ID) bool {
	if a.Store == nil {
		return true
	}
	res, err := a.Store.Get(ctx, id)
	switch {
	case store.ErrNotFound.Is(err):
		return false
	case err != nil:
		return true
	case res.Deleted():
		return false
	}
	st, err := res.CommonStatus()
	return err != nil || st.IsTrue(reconcile.ConditionDrifted)
}

// eventTypes is what the event types say of how events end each other.
type eventTypes struct {
	// fields are the fields of the data that tell apart what events of a
	// type are about, beyond their subject.
	fields map[string][]string
	// ends are the types events of a type end.
	ends map[string][]string
}

func typesOf(list func() []events.Type) eventTypes {
	known := eventTypes{fields: map[string][]string{}, ends: map[string][]string{}}
	if list == nil {
		return known
	}
	for _, t := range list() {
		if len(t.About) > 0 {
			known.fields[t.Name] = t.About
		}
		if len(t.Ends) > 0 {
			known.ends[t.Name] = t.Ends
		}
	}
	return known
}

// enders lists the types that end others.
func (k eventTypes) enders() []string {
	out := make([]string, 0, len(k.ends))
	for t := range k.ends {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

// about says what an event is about: its subject, and the fields of its
// data its type names, as JSON.
func (k eventTypes) about(e events.Event) string {
	fields := k.fields[e.Type]
	if len(fields) == 0 {
		return string(e.Subject)
	}
	var data map[string]any
	_ = json.Unmarshal(e.Data, &data)
	parts := make([]string, 0, len(fields)+1)
	parts = append(parts, string(e.Subject))
	for _, f := range fields {
		raw, _ := json.Marshal(data[f])
		parts = append(parts, string(raw))
	}
	return strings.Join(parts, "\x00")
}

// newestFirst merges two lists of events that are each newest first into
// one, without the events both have.
func newestFirst(a, b []events.Event) []events.Event {
	out := make([]events.Event, 0, len(a)+len(b))
	seen := make(map[store.ID]bool, len(a)+len(b))
	add := func(e events.Event) {
		if e.ID == "" || !seen[e.ID] {
			seen[e.ID] = true
			out = append(out, e)
		}
	}
	for len(a) > 0 || len(b) > 0 {
		if len(b) == 0 || (len(a) > 0 && newer(a[0], b[0])) {
			add(a[0])
			a = a[1:]
			continue
		}
		add(b[0])
		b = b[1:]
	}
	return out
}

// newer reports whether a came after b, as the timeline stored them.
func newer(a, b events.Event) bool {
	if a.Seq != 0 && b.Seq != 0 {
		return a.Seq > b.Seq
	}
	return a.Time.After(b.Time)
}

// alertWorthy leaves out the events other sources cover: failures of
// resources, which show while the resource still fails, failed change sets,
// which show with their job, and drift Racksail already put right.
func alertWorthy(e events.Event) bool {
	switch {
	case e.Type == events.ChangeSetFailed.Name:
		return false
	case e.Kind != "" && e.Type == e.Kind+".failed":
		return false
	}
	if d, ok := driftOf(e); ok {
		return !d.Corrected
	}
	return true
}

// driftOf reads a resource's drift event, which says whether Racksail put
// its settings back.
func driftOf(e events.Event) (events.Drift, bool) {
	var d events.Drift
	if e.Kind == "" || e.Type != e.Kind+".drifted" || json.Unmarshal(e.Data, &d) != nil {
		return d, false
	}
	return d, true
}

// Updates finds packages waiting to be upgraded on the server, a new
// kernel, and a restart that would finish installing updates.
type Updates struct {
	Agent agent.Client
}

// Items implements Source.
func (u Updates) Items(ctx context.Context, q Query) ([]Item, error) {
	server := Access{Permission: PermServerRead, Scope: store.ServerScope()}
	docs := Action{Type: ActionDocs, Title: "How updates work", Target: "install/updates"}
	plain, err := agent.UpgradablePackages.Call(ctx, u.Agent, agent.UpgradableInput{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	full, err := agent.UpgradablePackages.Call(ctx, u.Agent, agent.UpgradableInput{Full: true}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	reboot, err := agent.RebootStatus.Call(ctx, u.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	var out []Item
	if len(plain.Packages) > 0 {
		it := packagesItem(plain.Packages)
		it.Time, it.Access, it.Actions = q.Now, server, []Action{docs}
		out = append(out, it)
	}
	for _, p := range full.Packages {
		if !strings.HasPrefix(p.Name, "linux-image-") || slices.ContainsFunc(plain.Packages, func(q system.Package) bool { return q.Name == p.Name }) {
			continue
		}
		out = append(out, Item{
			ID: "updates:kernel", Category: CategoryUpdate, Severity: events.SeverityNotice, Code: "kernel_available",
			Params: map[string]string{"version": p.Version},
			Title:  "A new Linux kernel, " + p.Version + ", is available", Message: "Installing it means restarting the server.",
			Time: q.Now, Scope: store.ServerScope(), Version: version(p.Name, p.Version), Access: server, Actions: []Action{docs},
		})
		break
	}
	if reboot.Required {
		it := Item{
			ID: "updates:restart", Category: CategoryUpdate, Severity: events.SeverityWarning, Code: "restart_needed",
			Params: map[string]string{"reasons": strings.Join(reboot.Reasons, "; ")},
			Title:  "Restart the server to finish installing updates", Message: capitalize(strings.Join(reboot.Reasons, "; ")) + ".",
			Time: q.Now, Scope: store.ServerScope(), Version: version(append([]string{reboot.Newest}, reboot.Reasons...)...),
			Access: server, Actions: []Action{docs},
		}
		if reboot.Scheduled != nil {
			at := reboot.Scheduled.UTC()
			it.Severity, it.Code = events.SeverityInfo, "restart_scheduled"
			it.Params["time"] = at.Format(time.RFC3339)
			it.Title = "The server restarts at " + at.Format("2006-01-02 15:04 UTC") + " to finish installing updates"
			it.Version = version(it.Version, at.Format(time.RFC3339))
		}
		out = append(out, it)
	}
	return out, nil
}

// packagesItem describes the package updates waiting to be installed,
// more urgent when some of them fix security problems.
func packagesItem(pkgs []system.Package) Item {
	n, security := len(pkgs), 0
	names := make([]string, 0, n)
	for _, p := range pkgs {
		if strings.Contains(strings.ToLower(p.Origin), "security") {
			security++
		}
		names = append(names, p.Name+"="+p.Version)
	}
	it := Item{
		ID: "updates:packages", Category: CategoryUpdate, Severity: events.SeverityNotice, Code: "updates_available",
		Params:  map[string]string{"count": strconv.Itoa(n), "security": strconv.Itoa(security)},
		Title:   plural(n, "A package update is available", "%d package updates are available"),
		Scope:   store.ServerScope(),
		Version: version(names...),
	}
	if security > 0 {
		it.Severity = events.SeverityWarning
		it.Message = plural(security, "One of them fixes security problems.", "%d of them fix security problems.")
		// Translations can't compare two numbers, so they're told.
		it.Params["all"] = strconv.FormatBool(security == n)
		if security == n {
			it.Message = plural(n, "It fixes security problems.", "They all fix security problems.")
		}
	}
	return it
}

// plural picks the singular text for one and fills the plural one with n
// otherwise, for English titles; the UI has its own messages.
func plural(n int, one, other string) string {
	if n == 1 {
		return one
	}
	if strings.Contains(other, "%d") {
		return fmt.Sprintf(other, n)
	}
	return other
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Certificates finds certificates that couldn't be obtained or renewed,
// expired, or expire soon: those the edge serves and those installed for
// other services, such as mail.
type Certificates struct {
	// Edge lists the edge's certificates; nil when there is no edge to ask.
	Edge func(ctx context.Context) ([]edge.Certificate, error)
	// Agent lists the certificates installed on the server; nil leaves
	// them out.
	Agent agent.Client
	// Store finds the resources that use a certificate, for who may see it.
	Store store.Reader
	// Soon is how close to expiring a certificate gets an item; two weeks
	// when zero. Certificates Racksail obtains renew a month before.
	Soon time.Duration
}

// Items implements Source.
func (c Certificates) Items(ctx context.Context, q Query) ([]Item, error) {
	soon := c.Soon
	if soon <= 0 {
		soon = 14 * 24 * time.Hour
	}
	var out []Item
	// The edge reads the certificates uploaded for sites from where the
	// agent installs them, under the names it lists them by.
	reported := map[string]bool{}
	if c.Edge != nil {
		certs, err := c.Edge(ctx)
		if err != nil {
			return nil, err
		}
		for _, cert := range certs {
			reported[cert.Subject] = true
			it, ok := c.edgeItem(ctx, cert, q.Now, soon)
			if ok {
				out = append(out, it)
			}
		}
	}
	if c.Agent != nil {
		installed, err := agent.ListCertificates.Call(ctx, c.Agent, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		for _, cert := range installed.Certificates {
			left := cert.NotAfter.Sub(q.Now)
			// As for the edge's own, the local CA's certificates renew
			// themselves well before they expire, so only one that expired
			// anyway needs attention. One the edge serves has its item,
			// with the sites that use it, already.
			if left > soon || (left > 0 && edge.IssuedByLocalCA(cert.IssuerName)) || reported[cert.Name] {
				continue
			}
			// A certificate installed under the ID of the resource it came
			// from, as one uploaded for sites is, is that resource's, and
			// named by what it is for.
			owner, name := c.resource(ctx, store.ID(cert.Name)), cert.Name
			if owner != nil && len(cert.DNSNames) > 0 {
				name = cert.DNSNames[0]
			}
			it := certificateItem("certificate:installed:"+cert.Name, name, cert.NotAfter, q.Now)
			it.Version = version(cert.FingerprintSHA256)
			it.Access = Access{Permission: PermServerRead, Scope: store.ServerScope()}
			about(&it, owner)
			out = append(out, it)
		}
	}
	return out, nil
}

// resource is the resource an item is about, nil when there is none.
func (c Certificates) resource(ctx context.Context, id store.ID) *store.Resource {
	if c.Store == nil || id == "" || id == edge.PanelOwner {
		return nil
	}
	res, err := c.Store.Get(ctx, id)
	if err != nil {
		return nil
	}
	return res
}

// about makes an item about a resource, which whoever may read it sees.
func about(it *Item, res *store.Resource) {
	if res == nil {
		return
	}
	meta := res.Meta
	it.Subject, it.Kind, it.Scope, it.Access = res.ID, res.Kind, res.Scope, Access{Resource: &meta}
	it.Actions = append(it.Actions, Action{Type: ActionOpenResource, Title: "Open", Target: string(res.ID)})
}

// edgeItem describes a certificate of the edge that needs attention.
func (c Certificates) edgeItem(ctx context.Context, cert edge.Certificate, now time.Time, soon time.Duration) (Item, bool) {
	// An uploaded certificate is kept under the name it is installed by,
	// which says nothing to people; what it is for does.
	name := cert.Subject
	if cert.Source == "uploaded" && len(cert.Names) > 0 {
		name = cert.Names[0]
	}
	var it Item
	switch {
	case cert.Status == edge.CertFailed:
		it = Item{
			ID: "certificate:" + cert.Subject, Category: CategoryCertificate, Severity: events.SeverityError, Code: "certificate_failed",
			Params: map[string]string{"name": name, "error": cert.Error},
			Title:  "The certificate for " + name + " couldn't be obtained", Message: cert.Error, Time: now,
		}
	case cert.Status == edge.CertExpired || (cert.Status == edge.CertValid && cert.NotAfter.Sub(now) <= soon):
		// Certificates from the local CA renew themselves well before they
		// expire, and only names nobody outside reaches use them, such as a
		// mail server's private name, whose installed copy is left out in
		// the same way.
		if cert.Source == "local" && cert.Status != edge.CertExpired {
			return Item{}, false
		}
		it = certificateItem("certificate:"+cert.Subject, name, cert.NotAfter, now)
	default:
		return Item{}, false
	}
	it.Version = version(cert.Status, cert.NotAfter.UTC().Format(time.RFC3339), cert.Error)
	it.Scope = store.ServerScope()
	it.Access = Access{Permission: PermServerRead, Scope: store.ServerScope()}
	// Whoever may read a resource that uses the certificate may see it.
	for _, owner := range cert.Owners {
		if res := c.resource(ctx, owner); res != nil {
			about(&it, res)
			break
		}
	}
	return it, true
}

// certificateItem describes a certificate that expired or expires soon.
func certificateItem(id, name string, notAfter, now time.Time) Item {
	it := Item{
		ID: id, Category: CategoryCertificate, Scope: store.ServerScope(), Time: now,
		Params: map[string]string{"name": name, "date": notAfter.UTC().Format(time.RFC3339)},
	}
	if !notAfter.After(now) {
		it.Severity, it.Code = events.SeverityError, "certificate_expired"
		it.Title = "The certificate for " + name + " has expired"
		return it
	}
	days := int(notAfter.Sub(now).Hours() / 24)
	it.Severity, it.Code = events.SeverityWarning, "certificate_expiring"
	it.Params["days"] = strconv.Itoa(days)
	it.Title = "The certificate for " + name + " expires " + plural(days, "tomorrow", "in %d days")
	if days == 0 {
		it.Title = "The certificate for " + name + " expires today"
	}
	return it
}

// ModuleState is what suggestions know of a module.
type ModuleState struct {
	ID    string
	Name  string
	State string
}

// Suggestions finds modules that are off and would help, going by what the
// server holds and has. It reads the modules' states for every request, so
// a suggestion goes as soon as its module is turned on.
type Suggestions struct {
	// Modules lists the modules and their states.
	Modules func() []ModuleState
	// Store and Kinds tell whether anything is kept that backups would
	// cover.
	Store store.Reader
	Kinds *store.KindRegistry
	// UnusedDisks counts the disks nothing uses yet, for storage; nil
	// leaves that out.
	UnusedDisks func(ctx context.Context) (int, error)
}

// Items implements Source.
func (s Suggestions) Items(ctx context.Context, q Query) ([]Item, error) {
	states := map[string]ModuleState{}
	busy := false
	for _, m := range s.Modules() {
		states[m.ID] = m
		if m.ID != "network" && (m.State == "on" || m.State == "active") {
			busy = true
		}
	}
	off := func(id string) bool {
		m, ok := states[id]
		return ok && m.State == "off"
	}
	suggest := func(id, code, title, message string, params map[string]string) Item {
		return Item{
			ID: "suggestion:" + id, Category: CategorySuggestion, Severity: events.SeverityInfo, Code: code, Params: params,
			Title: title, Message: message, Time: q.Now, Scope: store.ServerScope(), Version: id,
			Access:  Access{Permission: PermModuleRead, Scope: store.ServerScope()},
			Actions: []Action{{Type: ActionDocs, Title: "About " + states[id].Name, Target: "modules/" + id}},
		}
	}
	var out []Item
	if off("backups") {
		kept, err := s.holdsData(ctx)
		if err != nil {
			return nil, err
		}
		if kept {
			it := suggest("backups", "suggest_backups", "Nothing on this server is backed up",
				"Turn on Backups to keep snapshots and copies of your sites, mail and data, and restore them when something goes wrong.", nil)
			it.Severity = events.SeverityNotice
			out = append(out, it)
		}
	}
	if off("storage") && s.UnusedDisks != nil {
		unused, err := s.UnusedDisks(ctx)
		if err != nil {
			return nil, err
		}
		if unused > 0 {
			out = append(out, suggest("storage", "suggest_storage",
				plural(unused, "A disk isn't used yet", "%d disks aren't used yet"),
				"Turn on Storage to pool them, keep an eye on their health and use them for shares, backups and apps.",
				map[string]string{"count": strconv.Itoa(unused)}))
		}
	}
	if off("monitoring") && busy {
		out = append(out, suggest("monitoring", "suggest_monitoring", "Nothing watches the server's health",
			"Turn on Monitoring for charts of what the server and your sites use, and alerts before a disk fills up or a service stops.", nil))
	}
	return out, nil
}

// holdsData reports whether the server keeps a resource of a module whose
// data backups would cover.
func (s Suggestions) holdsData(ctx context.Context) (bool, error) {
	if s.Store == nil || s.Kinds == nil {
		return false, nil
	}
	for _, k := range s.Kinds.All() {
		info := k.Info()
		if info.Module() == "core" || info.Backup.Exclude {
			continue
		}
		page, err := s.Store.List(ctx, store.Query{Kind: info.Name, Limit: 1})
		if err != nil {
			return false, err
		}
		if len(page.Items) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// UnusedDisks returns a function that counts the server's disks nothing
// uses: not the system's, not removable, and without a partition, a
// filesystem, a mount or a device built on them. It asks the agent at most
// once every keep.
func UnusedDisks(client agent.Client, keep time.Duration) func(ctx context.Context) (int, error) {
	var mu sync.Mutex
	var count int
	var checked time.Time
	return func(ctx context.Context) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		if !checked.IsZero() && time.Since(checked) < keep {
			return count, nil
		}
		disks, err := agent.ListDisks.Call(ctx, client, agent.Empty{}, agent.CallOptions{})
		if err != nil {
			return 0, err
		}
		count = 0
		for _, d := range disks.Disks {
			if !d.System && !d.Removable && d.FSType == "" && len(d.Partitions) == 0 && len(d.Holders) == 0 && len(d.MountPoints) == 0 {
				count++
			}
		}
		checked = time.Now()
		return count, nil
	}
}

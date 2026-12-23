package containers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// What the checks for newer images found is kept in the module while the
// panel runs, and goes into each app's status the next time it is
// reconciled, which is also where the module finds it again after a
// restart. Only reconcilers write statuses, so nothing they write is lost
// to a check that ran meanwhile.

// updateInfo is what the last check found of one image.
type updateInfo struct {
	Image   string
	Latest  string
	Checked time.Time
	Err     string
}

// updateCache keeps what checks found, by resource and service; an app's
// service is "".
type updateCache struct {
	mu       sync.Mutex
	by       map[store.ID]map[string]updateInfo
	notified map[string]string
}

func newUpdateCache() *updateCache {
	return &updateCache{by: map[store.ID]map[string]updateInfo{}, notified: map[string]string{}}
}

func (c *updateCache) set(id store.ID, service string, info updateInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by[id] == nil {
		c.by[id] = map[string]updateInfo{}
	}
	c.by[id][service] = info
}

func (c *updateCache) get(id store.ID, service string) (updateInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, ok := c.by[id][service]
	return info, ok
}

// seed takes what a status says the last check found, after a restart.
func (c *updateCache) seed(id store.ID, service string, u UpdateState, current []string) {
	if u.Latest == "" || u.CheckedAt == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.by[id][service]; ok {
		return
	}
	if c.by[id] == nil {
		c.by[id] = map[string]updateInfo{}
	}
	c.by[id][service] = updateInfo{Image: u.Image, Latest: u.Latest, Checked: *u.CheckedAt, Err: u.Error}
	if !slices.Contains(current, u.Latest) {
		c.notified[string(id)+"/"+service] = u.Latest
	}
}

// notify reports whether a newer image is news, once per digest.
func (c *updateCache) notify(id store.ID, service, latest string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := string(id) + "/" + service
	if c.notified[key] == latest {
		return false
	}
	c.notified[key] = latest
	return true
}

// remove forgets a resource that is gone.
func (c *updateCache) remove(id store.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.by, id)
	for key := range c.notified {
		if strings.HasPrefix(key, string(id)+"/") {
			delete(c.notified, key)
		}
	}
}

// state is what a status says of updates, from what the checks found and
// what the app runs now: image, by its tag, and the digests it is known
// by. A check of another image, as before the app moved to another tag,
// says nothing about the one it runs.
func (c *updateCache) state(id store.ID, service, image string, current []string, prev UpdateState) UpdateState {
	info, ok := c.get(id, service)
	if !ok {
		if otherImage(prev.Image, image) {
			return UpdateState{}
		}
		prev.Available = newer(prev.Latest, current)
		return prev
	}
	if otherImage(info.Image, image) {
		return UpdateState{}
	}
	t := info.Checked
	return UpdateState{Image: info.Image, Latest: info.Latest, Available: newer(info.Latest, current), CheckedAt: &t, Error: info.Err}
}

// latest is the newest digest the last check found of the image a
// resource runs now, by its tag; nothing when the check was of another.
func (c *updateCache) latest(id store.ID, service, image string) string {
	info, ok := c.get(id, service)
	if !ok || otherImage(info.Image, image) {
		return ""
	}
	return info.Latest
}

// otherImage reports whether a check was of another image than the one
// named, when both are known.
func otherImage(checked, image string) bool {
	return checked != "" && image != "" && checked != image
}

// checkedImage is an image by its tag, as checks name it, so an app pinned
// to a digest by a rollback still compares with the tag it follows.
func checkedImage(image string) string {
	r, err := system.ParseImageRef(image)
	if err != nil {
		return image
	}
	return r.Tagged()
}

// target says what an update goes to, for the snapshot it takes first:
// the digest the last check of the image, by its tag, found, when it
// found one. service "*" means any service of a stack, whatever its image.
func (c *updateCache) target(id store.ID, service, image string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for svc, info := range c.by[id] {
		if (svc == service || service == "*") && info.Latest != "" {
			if service == "*" {
				return " to its newest images"
			}
			if otherImage(info.Image, image) {
				return ""
			}
			return " to " + shortDigest(info.Latest)
		}
	}
	return ""
}

// shortDigest is the start of a digest, as people compare them.
func shortDigest(d string) string {
	_, hex, ok := strings.Cut(d, ":")
	if !ok {
		hex = d
	}
	if len(hex) > 12 {
		hex = hex[:12]
	}
	return hex
}

// UpdateCheck is what a check of a resource's images found.
type UpdateCheck struct {
	Service   string    `json:"service,omitempty" doc:"For a stack, the service"`
	Image     string    `json:"image" doc:"The image"`
	Current   string    `json:"current,omitempty" doc:"The digest it runs"`
	Latest    string    `json:"latest,omitempty" doc:"The digest its tag points to in the registry"`
	Available bool      `json:"available" doc:"Whether a newer image is out"`
	CheckedAt time.Time `json:"checkedAt" doc:"When the registry was asked"`
	Error     string    `json:"error,omitempty" doc:"Why the registry couldn't be asked"`
}

// checkApp asks the registry of an app's image for its newest digest.
func (m *Module) checkApp(ctx context.Context, svc serviceSet, app *store.Object[AppSpec, AppStatus]) (UpdateCheck, error) {
	eng, err := engineOf(ctx, svc.store, app.Scope)
	if err != nil {
		return UpdateCheck{}, err
	}
	r, err := system.ParseImageRef(app.Spec.Image)
	if err != nil {
		return UpdateCheck{}, err
	}
	in := DigestsInput{Engine: eng, Images: []string{r.Tagged()}}
	if reg := app.Spec.Registry; reg != nil {
		if in.Auth, err = loginOf(ctx, svc, reg); err != nil {
			return UpdateCheck{}, err
		}
	}
	client, err := svc.agentOn(ctx, app.Server)
	if err != nil {
		return UpdateCheck{}, err
	}
	out, err := ImageDigests.Call(ctx, client, in, agent.CallOptions{Owner: app.ID})
	if err != nil {
		return UpdateCheck{}, err
	}
	now := time.Now().UTC()
	d := out.Images[0]
	check := UpdateCheck{Image: r.Tagged(), Current: app.Status.Image.Digest, Latest: d.Latest, CheckedAt: now, Error: d.Error}
	known := app.Status.Image.known()
	if len(known) == 0 {
		known = d.Local
	}
	if check.Current == "" && len(known) > 0 {
		check.Current = known[0]
	}
	// An app pinned to a digest, as after a rollback, has the tag's newest
	// image as its update all the same.
	check.Available = newer(check.Latest, known)
	m.updates.set(app.ID, "", updateInfo{Image: check.Image, Latest: check.Latest, Checked: now, Err: check.Error})
	svc.recordCheck(app.ID)
	if check.Available && m.updates.notify(app.ID, "", check.Latest) {
		m.publish(ctx, svc, events.Event{
			Type: EventAppUpdateAvailable.Name, Severity: EventAppUpdateAvailable.Severity, Subject: app.ID, Kind: AppKind.Name(), Scope: app.Scope,
			Message: fmt.Sprintf("A newer image of %s is out for the app %s.", r.Familiar(), app.Spec.Name),
		}, UpdateNotice{Image: check.Image, Current: check.Current, Latest: check.Latest})
	}
	return check, nil
}

// loginOf is how the background work signs in to a private registry.
func loginOf(ctx context.Context, svc serviceSet, reg *RegistryLogin) (*system.RegistryAuth, error) {
	auth := &system.RegistryAuth{Server: reg.Server, Username: reg.Username}
	if reg.Password != "" && svc.secrets != nil {
		value, err := svc.secrets.Get(ctx, secrets.Ref(reg.Password))
		if err != nil {
			return nil, err
		}
		auth.Password = string(value)
	}
	return auth, nil
}

// checkStack asks the registries of a stack's images for their newest
// digests.
func (m *Module) checkStack(ctx context.Context, svc serviceSet, st *store.Object[StackSpec, StackStatus]) ([]UpdateCheck, error) {
	eng, err := engineOf(ctx, svc.store, st.Scope)
	if err != nil {
		return nil, err
	}
	p, err := ParseCompose([]byte(st.Spec.Compose), stackVars(st.Spec))
	if err != nil {
		return nil, ErrComposeInvalid.New("reason", err.Error())
	}
	var images []string
	var services []string
	for _, s := range p.Services {
		r, err := system.ParseImageRef(s.Image)
		if err != nil || r.Digest != "" {
			continue
		}
		images, services = append(images, r.Tagged()), append(services, s.Name)
	}
	if len(images) == 0 {
		return nil, nil
	}
	in := DigestsInput{Engine: eng, Images: images}
	if reg := st.Spec.Registry; reg != nil {
		if in.Auth, err = loginOf(ctx, svc, reg); err != nil {
			return nil, err
		}
	}
	client, err := svc.agentOn(ctx, st.Server)
	if err != nil {
		return nil, err
	}
	out, err := ImageDigests.Call(ctx, client, in, agent.CallOptions{Owner: st.ID})
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var checks []UpdateCheck
	for i, d := range out.Images {
		service := services[i]
		known := d.Local
		for _, s := range st.Status.Services {
			if s.Name == service && len(s.Image.known()) > 0 {
				known = s.Image.known()
			}
		}
		c := UpdateCheck{Service: service, Image: images[i], Latest: d.Latest, CheckedAt: now, Error: d.Error}
		if len(known) > 0 {
			c.Current = known[0]
		}
		c.Available = newer(c.Latest, known)
		m.updates.set(st.ID, service, updateInfo{Image: c.Image, Latest: c.Latest, Checked: now, Err: c.Error})
		if c.Available && m.updates.notify(st.ID, service, c.Latest) {
			m.publish(ctx, svc, events.Event{
				Type: EventStackUpdateAvailable.Name, Severity: EventStackUpdateAvailable.Severity, Subject: st.ID, Kind: StackKind.Name(), Scope: st.Scope,
				Message: fmt.Sprintf("A newer image of the %s service of the stack %s is out.", service, st.Spec.Name),
			}, UpdateNotice{Service: service, Image: c.Image, Current: c.Current, Latest: c.Latest})
		}
		checks = append(checks, c)
	}
	svc.recordCheck(st.ID)
	return checks, nil
}

// serviceSet is what the background work needs of the panel.
type serviceSet struct {
	store   store.Store
	agent   agent.Client
	caps    *capabilities.Registry
	secrets secrets.Store
	bus     events.Bus
	pipe    changeset.Pipeline
	modules *modules.Manager
}

// recordCheck has an owner whose images were just checked reconciled
// again, which writes what the check found to its status: the pages that
// show an app or a stack read it there, and would otherwise show the
// check before until the next resync.
func (svc serviceSet) recordCheck(id store.ID) {
	svc.modules.Enqueue(id, "its images were checked for updates")
}

func (m *Module) serviceSet() (serviceSet, error) {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil {
		return serviceSet{}, errNoServices
	}
	return serviceSet{store: svc.Store, agent: svc.Agent, caps: svc.Capabilities, secrets: svc.Secrets, bus: svc.Events, pipe: svc.Pipeline, modules: svc.Modules}, nil
}

// publish sends an event with its data.
func (m *Module) publish(ctx context.Context, svc serviceSet, ev events.Event, data any) {
	if svc.bus == nil {
		return
	}
	if data != nil {
		raw, err := jsonRaw(data)
		if err == nil {
			ev.Data = raw
		}
	}
	if err := svc.bus.Publish(ctx, ev); err != nil {
		if s := m.services(); s != nil && s.Log != nil {
			s.Log.Warn("publishing an event", "type", ev.Type, "error", err)
		}
	}
}

// checkAll checks the images of every app and stack whose policy wants
// it, or every one when asked to.
func (m *Module) checkAll(ctx context.Context, everything bool) error {
	svc, err := m.serviceSet()
	if err != nil {
		return err
	}
	apps, err := listAll(ctx, svc.store, AppKind, store.Query{})
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range apps {
		if a.Deleted() {
			continue
		}
		applyUpdateDefaults(&a.Spec.Updates)
		m.updates.seed(a.ID, "", a.Status.Update, a.Status.Image.known())
		if !everything && a.Spec.Updates.Policy == UpdateManual {
			continue
		}
		if _, err := m.checkApp(ctx, svc, a); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Spec.Name, err))
		}
	}
	stacks, err := listAll(ctx, svc.store, StackKind, store.Query{})
	if err != nil {
		return err
	}
	for _, s := range stacks {
		if s.Deleted() {
			continue
		}
		applyUpdateDefaults(&s.Spec.Updates)
		for _, svcState := range s.Status.Services {
			m.updates.seed(s.ID, svcState.Name, svcState.Update, svcState.Image.known())
		}
		if !everything && s.Spec.Updates.Policy == UpdateManual {
			continue
		}
		if _, err := m.checkStack(ctx, svc, s); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.Spec.Name, err))
		}
	}
	return errors.Join(errs...)
}

// clockMinutes reads a time of day written HH:MM as minutes after
// midnight.
func clockMinutes(s string) (int, bool) {
	h, m, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok {
		return 0, false
	}
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

// windowOpened reports whether a time is in an update window written
// HH:MM-HH:MM, which may run past midnight, and when that opening of the
// window began, which tells one night's window from the next.
func windowOpened(window string, now time.Time) (time.Time, bool) {
	from, to, ok := strings.Cut(window, "-")
	if !ok {
		return time.Time{}, false
	}
	a, okA := clockMinutes(from)
	b, okB := clockMinutes(to)
	if !okA || !okB || a == b {
		return time.Time{}, false
	}
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	opened := func(d time.Time) time.Time { return d.Add(time.Duration(a) * time.Minute) }
	t := now.Hour()*60 + now.Minute()
	switch {
	case a < b && t >= a && t < b:
		return opened(day), true
	case a > b && t >= a:
		return opened(day), true
	case a > b && t < b:
		// Past midnight, the window opened the evening before.
		return opened(day.AddDate(0, 0, -1)), true
	}
	return time.Time{}, false
}

// autoTries remembers which automatic updates were submitted, by resource:
// the images they went to and the opening of the window they were tried
// in, so one that failed isn't tried again until the next window or a
// newer image.
type autoTries struct {
	mu    sync.Mutex
	tried map[store.ID]string
}

func newAutoTries() *autoTries { return &autoTries{tried: map[store.ID]string{}} }

// try records an attempt and reports whether it is a new one.
func (a *autoTries) try(id store.ID, target string, window time.Time) bool {
	key := target + "@" + window.UTC().Format(time.RFC3339)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tried[id] == key {
		return false
	}
	a.tried[id] = key
	return true
}

// forget drops what was tried for a resource that is gone.
func (a *autoTries) forget(id store.ID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.tried, id)
}

// busy reports whether a change of a resource is still on its way to the
// machine: its settings changed and weren't reconciled yet, or a change
// set that touches it is still being applied, as an update is while it
// pulls. An automatic update waits for it rather than ask again.
func busy(ctx context.Context, pipe changeset.Pipeline, meta store.Meta, observed int64) (bool, error) {
	if meta.Generation != observed {
		return true, nil
	}
	list, _, err := pipe.List(ctx, changeset.ListQuery{State: changeset.StateApplying, Resource: meta.ID, Limit: 1})
	if err != nil {
		return false, err
	}
	return len(list) > 0, nil
}

// autoUpdate updates, while the engine's update window is open, the apps
// and stacks that want automatic updates and have one waiting, each as a
// change set of its own that can be undone or rolled back. It runs every
// round of the background work: what is being updated, by it or by
// someone, is left to finish, and an update that failed is tried again in
// the next window, or once a newer image is out.
func (m *Module) autoUpdate(ctx context.Context, settings EngineSpec, now time.Time) error {
	applyEngineDefaults(&settings)
	window, open := windowOpened(settings.UpdateWindow, now)
	if !open {
		return nil
	}
	svc, err := m.serviceSet()
	if err != nil || svc.pipe == nil {
		return err
	}
	actor := auth.System("containers")
	submit := func(kind string, id store.ID, title string) error {
		_, err := svc.pipe.Submit(ctx, changeset.Request{
			Actor: actor, Title: title,
			Changes: []changeset.Change{{Op: changeset.OpAction, Kind: kind, ID: id, Action: "apply_update"}},
		})
		return err
	}
	var errs []error
	apps, err := listAll(ctx, svc.store, AppKind, store.Query{})
	if err != nil {
		return err
	}
	for _, a := range apps {
		if a.Deleted() || a.Spec.Stopped || a.Spec.Updates.Policy != UpdateAuto || a.Spec.Digest != "" {
			continue
		}
		latest := m.updates.latest(a.ID, "", checkedImage(a.Spec.Image))
		if !newer(latest, a.Status.Image.known()) {
			continue
		}
		if b, err := busy(ctx, svc.pipe, a.Meta, a.Status.ObservedGeneration); err != nil || b {
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if !m.autos.try(a.ID, latest, window) {
			continue
		}
		if err := submit(AppKind.Name(), a.ID, "Update "+a.Spec.Name+" automatically"); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Spec.Name, err))
		}
	}
	stacks, err := listAll(ctx, svc.store, StackKind, store.Query{})
	if err != nil {
		return err
	}
	for _, s := range stacks {
		if s.Deleted() || s.Spec.Stopped || s.Spec.Updates.Policy != UpdateAuto || len(s.Spec.Digests) > 0 {
			continue
		}
		var targets []string
		for _, state := range s.Status.Services {
			if latest := m.updates.latest(s.ID, state.Name, checkedImage(state.Image.Reference)); newer(latest, state.Image.known()) {
				targets = append(targets, state.Name+"="+latest)
			}
		}
		if len(targets) == 0 {
			continue
		}
		if b, err := busy(ctx, svc.pipe, s.Meta, s.Status.ObservedGeneration); err != nil || b {
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if !m.autos.try(s.ID, strings.Join(targets, ","), window) {
			continue
		}
		if err := submit(StackKind.Name(), s.ID, "Update the stack "+s.Spec.Name+" automatically"); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.Spec.Name, err))
		}
	}
	return errors.Join(errs...)
}

// healthWatch remembers how containers were the last time the module
// looked, so a container that stops, keeps stopping or turns unhealthy on
// its own is told once, and once more when it works again.
type healthWatch struct {
	mu   sync.Mutex
	seen map[string]watched
	// now is the watch's clock.
	now func() time.Time

	// loops are the containers the watch looked at, with those that keep
	// stopping, and remadeKeys those an apply made again since, which
	// reconciles read and write while the watch looks.
	loopMu     sync.Mutex
	loops      map[string]*restartLoop
	remadeKeys map[string]bool
}

type watched struct {
	state, health string
	finished      time.Time
	// restarts are how often the engine had started the container again
	// when the watch looked, oldest first, and loop says it keeps
	// stopping.
	restarts []restartMark
	loop     *restartLoop
	// told says the watch said the container stopped, keeps stopping or
	// fails its health check, and has yet to say it works again.
	told bool
}

func newHealthWatch() *healthWatch {
	return &healthWatch{seen: map[string]watched{}, now: time.Now, loops: map[string]*restartLoop{}, remadeKeys: map[string]bool{}}
}

// watch looks at every engine's containers: it says when one that should
// run stopped, keeps stopping or turned unhealthy, and removes the
// containers of apps and stacks that are gone.
func (m *Module) watch(ctx context.Context) error {
	svc, err := m.serviceSet()
	if err != nil {
		return err
	}
	engines, err := placedEngines(ctx, svc.store)
	if err != nil {
		return err
	}
	type owned struct {
		kind    string
		scope   store.Scope
		name    string
		stopped bool
		// restarting is the container the owner's status says keeps
		// stopping, as a panel that ran before this one found, and
		// unhealthy the one it says fails its health check.
		restarting, unhealthy string
		loop                  *restartLoop
	}
	// What a restore stopped to put its data back didn't stop on its own.
	// One may stop it, or be done with it, while the engines are asked.
	waiting, err := capabilities.AllAwaiting(ctx, svc.caps, svc.store)
	if err != nil {
		return err
	}
	owners := map[string]owned{}
	apps, err := listAll(ctx, svc.store, AppKind, store.Query{IncludeDeleted: true})
	if err != nil {
		return err
	}
	for _, a := range apps {
		restarting, loop := restartingOf(a.Status.Status)
		owners[string(a.ID)] = owned{kind: AppKind.Name(), scope: a.Scope, name: a.Spec.Name, stopped: a.Spec.Stopped || a.Deleted() || waiting[a.ID], restarting: restarting, unhealthy: unhealthyOf(a.Status.Status), loop: loop}
	}
	stacks, err := listAll(ctx, svc.store, StackKind, store.Query{IncludeDeleted: true})
	if err != nil {
		return err
	}
	for _, s := range stacks {
		restarting, loop := restartingOf(s.Status.Status)
		owners[string(s.ID)] = owned{kind: StackKind.Name(), scope: s.Scope, name: s.Spec.Name, stopped: s.Spec.Stopped || s.Deleted() || waiting[s.ID], restarting: restarting, unhealthy: unhealthyOf(s.Status.Status), loop: loop}
	}
	m.health.mu.Lock()
	defer m.health.mu.Unlock()
	now := m.health.now()
	inUse, inspected, current := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, p := range engines {
		e := p.EngineRef
		inUse[e.String()] = true
		client, err := svc.agentOn(ctx, p.Server)
		if err != nil {
			continue
		}
		out, err := InspectContainers.Call(ctx, client, InspectInput{Engine: e}, agent.CallOptions{})
		if err != nil || !out.Running {
			continue
		}
		inspected[e.String()] = true
		for _, c := range out.Containers {
			ownerID := c.Labels[system.LabelOwner]
			o, known := owners[ownerID]
			if !known {
				// A container of an app or a stack that is gone, as when it
				// was deleted while its engine didn't run.
				if id := store.ID(ownerID); id.Valid() && (id.Prefix() == AppKind.Info().Prefix || id.Prefix() == StackKind.Info().Prefix) {
					if _, err := svc.store.Get(ctx, id); store.ErrNotFound.Is(err) {
						_, _ = RemoveContainer.Call(ctx, client, ContainerInput{Engine: e, Name: c.Name}, agent.CallOptions{Owner: id})
					}
				}
				continue
			}
			key := loopKey(e, c.Name)
			current[key] = true
			before, had := m.health.seen[key]
			if !o.stopped && had && before.state == "running" && c.State != "running" {
				if o.stopped, err = capabilities.AwaitsData(ctx, svc.caps, svc.store, store.ID(ownerID)); err != nil {
					return err
				}
			}
			w := watched{state: c.State, health: c.Health, finished: c.FinishedAt, restarts: before.restarts, loop: before.loop, told: before.told}
			switch {
			case o.stopped || m.health.takeRemade(key):
				// What it counted is of a container that is stopped, or that
				// an apply made again since.
				w.restarts, w.loop = nil, nil
			case !had && o.restarting == c.Name:
				// It kept stopping when the panel last looked, and goes on
				// doing so until a whole window passes without.
				w.loop, w.told = o.loop, true
			case !had && o.unhealthy == c.Name:
				// Its health check failed when the panel last looked, which
				// was told then, so one that passes now passes again.
				w.health, w.told = "unhealthy", true
			}
			recent, whole := w.restarted(c.RestartCount, now)
			keeps := !o.stopped && looping(w.loop != nil, recent, whole)
			found, ended := keeps && w.loop == nil, !keeps && w.loop != nil
			switch {
			case found:
				w.loop = &restartLoop{said: lastSaid(ctx, client, e, c.Name, store.ID(ownerID))}
			case ended:
				w.loop = nil
			}
			m.health.seen[key] = w
			m.health.setLoop(key, w.loop)
			if !had || o.stopped {
				continue
			}
			// The owner's status says whether its containers keep stopping
			// and whether they pass their health checks, and only its
			// reconcile writes it, so a container that starts or stops doing
			// either has the owner reconciled again rather than wait for the
			// next resync.
			if found || ended {
				reason := "the container " + c.Name + " stays up again"
				if found {
					reason = "the container " + c.Name + " keeps stopping"
				}
				if all := m.services(); all != nil {
					all.Modules.Enqueue(store.ID(ownerID), reason)
				}
			}
			if failing := c.Health == "unhealthy"; failing != (before.health == "unhealthy") {
				reason := "the health check of " + c.Name + " passes again"
				if failing {
					reason = "the health check of " + c.Name + " fails"
				}
				if all := m.services(); all != nil {
					all.Modules.Enqueue(store.ID(ownerID), reason)
				}
			}
			service := c.Labels[system.LabelService]
			notice := ContainerNotice{Container: c.Name, Service: service, ExitCode: c.ExitCode}
			crashed, unhealthy, recovered := EventAppCrashed, EventAppUnhealthy, EventAppRecovered
			if o.kind == StackKind.Name() {
				crashed, unhealthy, recovered = EventStackCrashed, EventStackUnhealthy, EventStackRecovered
			}
			switch {
			case found:
				m.publish(ctx, svc, events.Event{
					Type: crashed.Name, Severity: crashed.Severity, Subject: store.ID(ownerID), Kind: o.kind, Scope: o.scope,
					Message: fmt.Sprintf("The container %s of %s keeps stopping: the engine started it again %d times in the last 15 minutes.", c.Name, o.name, recent),
				}, notice)
				w.told = true
			case w.loop == nil && (c.State == "exited" || c.State == "dead") && (before.state == "running" || !c.FinishedAt.Equal(before.finished)):
				// The crashes of one that keeps stopping were told when it was
				// found to.
				m.publish(ctx, svc, events.Event{
					Type: crashed.Name, Severity: crashed.Severity, Subject: store.ID(ownerID), Kind: o.kind, Scope: o.scope,
					Message: fmt.Sprintf("The container %s of %s stopped on its own with exit code %d.", c.Name, o.name, c.ExitCode),
				}, notice)
				w.told = true
			case c.Health == "unhealthy" && before.health != "unhealthy":
				m.publish(ctx, svc, events.Event{
					Type: unhealthy.Name, Severity: unhealthy.Severity, Subject: store.ID(ownerID), Kind: o.kind, Scope: o.scope,
					Message: fmt.Sprintf("The health check of %s fails.", c.Name),
				}, notice)
				w.told = true
			case w.told && works(c, w):
				// What was told is over, which ends its alerts.
				message := fmt.Sprintf("The container %s of %s runs again.", c.Name, o.name)
				switch {
				case ended:
					message = fmt.Sprintf("The container %s of %s stays up again.", c.Name, o.name)
				case before.health == "unhealthy":
					message = fmt.Sprintf("The health check of %s passes again.", c.Name)
				}
				m.publish(ctx, svc, events.Event{
					Type: recovered.Name, Severity: recovered.Severity, Subject: store.ID(ownerID), Kind: o.kind, Scope: o.scope,
					Message: message,
				}, ContainerNotice{Container: c.Name, Service: service})
				w.told = false
			}
			m.health.seen[key] = w
		}
	}
	// Containers that are gone, and engines no longer used, are forgotten,
	// so what the watch keeps doesn't grow as apps come and go. Engines
	// that couldn't be asked keep theirs until they can.
	for key := range m.health.seen {
		engine := key[:strings.LastIndex(key, "/")]
		if !inUse[engine] || (inspected[engine] && !current[key]) {
			delete(m.health.seen, key)
			m.health.forgetLoop(key)
		}
	}
	return nil
}

// works reports whether a container works as the watch sees it: it runs,
// passes its health check when it has one, and doesn't keep stopping.
func works(c system.ContainerInfo, w watched) bool {
	return c.State == "running" && c.Health != "unhealthy" && c.Health != "starting" && w.loop == nil
}

// unhealthyOf returns the container a status says fails its health check.
func unhealthyOf(st store.Status) string {
	if st.Code != ErrUnhealthy.Code {
		return ""
	}
	name, _ := st.Params["container"].(string)
	return name
}

// lastSaid is the end of what a container wrote, which says why it keeps
// stopping; nothing when it can't be read.
func lastSaid(ctx context.Context, client agent.Client, e system.EngineRef, name string, owner store.ID) string {
	out, err := ContainerLogs.Call(ctx, client, LogsInput{Engine: e, Name: name, Tail: 5}, agent.CallOptions{Owner: owner})
	if err != nil {
		return ""
	}
	return joinLines(out.Lines)
}

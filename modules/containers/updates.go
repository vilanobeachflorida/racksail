package containers

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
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
func (c *updateCache) seed(id store.ID, service string, u UpdateState, current string) {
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
	if u.Latest != current {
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
// what the app runs now: image, by its tag, and the digest current. A
// check of another image, as before the app moved to another tag, says
// nothing about the one it runs.
func (c *updateCache) state(id store.ID, service, image, current string, prev UpdateState) UpdateState {
	info, ok := c.get(id, service)
	if !ok {
		if otherImage(prev.Image, image) {
			return UpdateState{}
		}
		prev.Available = prev.Latest != "" && current != "" && prev.Latest != current
		return prev
	}
	if otherImage(info.Image, image) {
		return UpdateState{}
	}
	t := info.Checked
	return UpdateState{Image: info.Image, Latest: info.Latest, Available: info.Latest != "" && current != "" && info.Latest != current, CheckedAt: &t, Error: info.Err}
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
		auth := &system.RegistryAuth{Server: reg.Server, Username: reg.Username}
		if reg.Password != "" && svc.secrets != nil {
			value, err := svc.secrets.Get(ctx, secrets.Ref(reg.Password))
			if err != nil {
				return UpdateCheck{}, err
			}
			auth.Password = string(value)
		}
		in.Auth = auth
	}
	out, err := ImageDigests.Call(ctx, svc.agent, in, agent.CallOptions{Owner: app.ID})
	if err != nil {
		return UpdateCheck{}, err
	}
	now := time.Now().UTC()
	d := out.Images[0]
	check := UpdateCheck{Image: r.Tagged(), Current: app.Status.Image.Digest, Latest: d.Latest, CheckedAt: now, Error: d.Error}
	if check.Current == "" {
		check.Current = d.Local
	}
	// An app pinned to a digest, as after a rollback, has the tag's newest
	// image as its update all the same.
	check.Available = check.Latest != "" && check.Current != "" && check.Latest != check.Current
	m.updates.set(app.ID, "", updateInfo{Image: check.Image, Latest: check.Latest, Checked: now, Err: check.Error})
	if check.Available && m.updates.notify(app.ID, "", check.Latest) {
		m.publish(ctx, svc, events.Event{
			Type: EventAppUpdateAvailable.Name, Severity: EventAppUpdateAvailable.Severity, Subject: app.ID, Kind: AppKind.Name(), Scope: app.Scope,
			Message: fmt.Sprintf("A newer image of %s is out for the app %s.", r.Familiar(), app.Spec.Name),
		}, UpdateNotice{Image: check.Image, Current: check.Current, Latest: check.Latest})
	}
	return check, nil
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
	out, err := ImageDigests.Call(ctx, svc.agent, DigestsInput{Engine: eng, Images: images}, agent.CallOptions{Owner: st.ID})
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var checks []UpdateCheck
	for i, d := range out.Images {
		service := services[i]
		current := d.Local
		for _, s := range st.Status.Services {
			if s.Name == service && s.Image.Digest != "" {
				current = s.Image.Digest
			}
		}
		c := UpdateCheck{Service: service, Image: images[i], Current: current, Latest: d.Latest, CheckedAt: now, Error: d.Error}
		c.Available = c.Latest != "" && c.Current != "" && c.Latest != c.Current
		m.updates.set(st.ID, service, updateInfo{Image: c.Image, Latest: c.Latest, Checked: now, Err: c.Error})
		if c.Available && m.updates.notify(st.ID, service, c.Latest) {
			m.publish(ctx, svc, events.Event{
				Type: EventStackUpdateAvailable.Name, Severity: EventStackUpdateAvailable.Severity, Subject: st.ID, Kind: StackKind.Name(), Scope: st.Scope,
				Message: fmt.Sprintf("A newer image of the %s service of the stack %s is out.", service, st.Spec.Name),
			}, UpdateNotice{Service: service, Image: c.Image, Current: c.Current, Latest: c.Latest})
		}
		checks = append(checks, c)
	}
	return checks, nil
}

// serviceSet is what the background work needs of the panel.
type serviceSet struct {
	store   store.Store
	agent   agent.Client
	secrets secrets.Store
	bus     events.Bus
	pipe    changeset.Pipeline
}

func (m *Module) serviceSet() (serviceSet, error) {
	svc := m.services()
	if svc == nil || svc.Store == nil || svc.Agent == nil {
		return serviceSet{}, errNoServices
	}
	return serviceSet{store: svc.Store, agent: svc.Agent, secrets: svc.Secrets, bus: svc.Events, pipe: svc.Pipeline}, nil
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
		m.updates.seed(a.ID, "", a.Status.Update, a.Status.Image.Digest)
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
			m.updates.seed(s.ID, svcState.Name, svcState.Update, svcState.Image.Digest)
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

// inWindow reports whether a time of day is in an update window written
// HH:MM-HH:MM, which may run past midnight.
func inWindow(window string, now time.Time) bool {
	from, to, ok := strings.Cut(window, "-")
	if !ok {
		return false
	}
	minutes := func(s string) int {
		h, m, _ := strings.Cut(s, ":")
		hh, _ := strconv.Atoi(h)
		mm, _ := strconv.Atoi(m)
		return hh*60 + mm
	}
	a, b, t := minutes(from), minutes(to), now.Hour()*60+now.Minute()
	if a <= b {
		return t >= a && t < b
	}
	return t >= a || t < b
}

// autoUpdate updates, in the engine's update window, the apps and stacks
// that want automatic updates and have one waiting, each as a change set
// of its own that can be undone or rolled back.
func (m *Module) autoUpdate(ctx context.Context, settings EngineSpec, now time.Time) error {
	applyEngineDefaults(&settings)
	if !inWindow(settings.UpdateWindow, now) {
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
		if latest := m.updates.latest(a.ID, "", checkedImage(a.Spec.Image)); latest != "" && latest != a.Status.Image.Digest && a.Status.Image.Digest != "" {
			if err := submit(AppKind.Name(), a.ID, "Update "+a.Spec.Name+" automatically"); err != nil {
				errs = append(errs, err)
			}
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
		for _, state := range s.Status.Services {
			if latest := m.updates.latest(s.ID, state.Name, checkedImage(state.Image.Reference)); latest != "" && state.Image.Digest != "" && latest != state.Image.Digest {
				if err := submit(StackKind.Name(), s.ID, "Update the stack "+s.Spec.Name+" automatically"); err != nil {
					errs = append(errs, err)
				}
				break
			}
		}
	}
	return errors.Join(errs...)
}

// healthWatch remembers how containers were the last time the module
// looked, so a container that stops or turns unhealthy on its own is told
// once.
type healthWatch struct {
	mu   sync.Mutex
	seen map[string]watched
}

type watched struct {
	state, health string
	finished      time.Time
}

func newHealthWatch() *healthWatch { return &healthWatch{seen: map[string]watched{}} }

// watch looks at every engine's containers: it says when one that should
// run stopped or turned unhealthy, and removes the containers of apps and
// stacks that are gone.
func (m *Module) watch(ctx context.Context) error {
	svc, err := m.serviceSet()
	if err != nil {
		return err
	}
	engines, err := enginesInUse(ctx, svc.store)
	if err != nil {
		return err
	}
	type owned struct {
		kind    string
		scope   store.Scope
		name    string
		stopped bool
	}
	owners := map[string]owned{}
	apps, err := listAll(ctx, svc.store, AppKind, store.Query{IncludeDeleted: true})
	if err != nil {
		return err
	}
	for _, a := range apps {
		owners[string(a.ID)] = owned{kind: AppKind.Name(), scope: a.Scope, name: a.Spec.Name, stopped: a.Spec.Stopped || a.Deleted()}
	}
	stacks, err := listAll(ctx, svc.store, StackKind, store.Query{IncludeDeleted: true})
	if err != nil {
		return err
	}
	for _, s := range stacks {
		owners[string(s.ID)] = owned{kind: StackKind.Name(), scope: s.Scope, name: s.Spec.Name, stopped: s.Spec.Stopped || s.Deleted()}
	}
	m.health.mu.Lock()
	defer m.health.mu.Unlock()
	for _, e := range engines {
		out, err := InspectContainers.Call(ctx, svc.agent, InspectInput{Engine: e}, agent.CallOptions{})
		if err != nil || !out.Running {
			continue
		}
		for _, c := range out.Containers {
			ownerID := c.Labels[system.LabelOwner]
			o, known := owners[ownerID]
			if !known {
				// A container of an app or a stack that is gone, as when it
				// was deleted while its engine didn't run.
				if id := store.ID(ownerID); id.Valid() && (id.Prefix() == AppKind.Info().Prefix || id.Prefix() == StackKind.Info().Prefix) {
					if _, err := svc.store.Get(ctx, id); store.ErrNotFound.Is(err) {
						_, _ = RemoveContainer.Call(ctx, svc.agent, ContainerInput{Engine: e, Name: c.Name}, agent.CallOptions{Owner: id})
					}
				}
				continue
			}
			key := e.String() + "/" + c.Name
			before, had := m.health.seen[key]
			m.health.seen[key] = watched{state: c.State, health: c.Health, finished: c.FinishedAt}
			if !had || o.stopped {
				continue
			}
			service := c.Labels[system.LabelService]
			notice := ContainerNotice{Container: c.Name, Service: service, ExitCode: c.ExitCode}
			crashed, unhealthy := EventAppCrashed, EventAppUnhealthy
			if o.kind == StackKind.Name() {
				crashed, unhealthy = EventStackCrashed, EventStackUnhealthy
			}
			switch {
			case (c.State == "exited" || c.State == "dead") && (before.state == "running" || !c.FinishedAt.Equal(before.finished)):
				m.publish(ctx, svc, events.Event{
					Type: crashed.Name, Severity: crashed.Severity, Subject: store.ID(ownerID), Kind: o.kind, Scope: o.scope,
					Message: fmt.Sprintf("The container %s of %s stopped on its own with exit code %d.", c.Name, o.name, c.ExitCode),
				}, notice)
			case c.Health == "unhealthy" && before.health != "unhealthy":
				m.publish(ctx, svc, events.Event{
					Type: unhealthy.Name, Severity: unhealthy.Severity, Subject: store.ID(ownerID), Kind: o.kind, Scope: o.scope,
					Message: fmt.Sprintf("The health check of %s fails.", c.Name),
				}, notice)
			}
		}
	}
	return nil
}

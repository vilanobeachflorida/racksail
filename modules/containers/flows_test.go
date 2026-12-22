package containers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/capabilities/capabilitiestest"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// create makes one resource and returns its ID.
func create(t *testing.T, e *modulestest.Env, kind string, scope store.Scope, v any, secrets map[string]string) store.ID {
	t.Helper()
	cs := e.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: kind, Scope: scope, Spec: spec(t, v), Secrets: secrets,
	}}})
	return cs.Changes[0].ID
}

// refusal is the error a change can't be planned with.
func refusal(t *testing.T, e *modulestest.Env, ch changeset.Change) error {
	t.Helper()
	_, err := e.Submit(t, changeset.Request{Changes: []changeset.Change{ch}})
	if err == nil {
		t.Fatalf("%s %s was accepted", ch.Op, ch.Kind)
	}
	return err
}

// has reports whether an error, or one of the problems with its fields,
// has the code.
func has(err error, def *i18n.Def) bool {
	if def.Is(err) {
		return true
	}
	e := i18n.From(err)
	return slices.ContainsFunc(e.Fields, func(f i18n.FieldError) bool { return f.Code == def.Code })
}

func action(t *testing.T, e *modulestest.Env, kind string, id store.ID, name string, input any) *changeset.ChangeSet {
	t.Helper()
	ch := changeset.Change{Op: changeset.OpAction, Kind: kind, ID: id, Action: name}
	if input != nil {
		ch.Input = spec(t, input)
	}
	return e.MustApply(t, changeset.Request{Changes: []changeset.Change{ch}})
}

func TestStackRunsAComposeFile(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	// The files the stack mounts read-only are there already.
	for _, dir := range []string{"/mnt", "/mnt/racksail", "/mnt/racksail/tank", "/mnt/racksail/tank/files"} {
		if err := e.Machine.Backend().Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	// Without a start period, the app counts as healthy as soon as it runs.
	compose := strings.Replace(nextcloud, "      start_period: 2m\n", "", 1)
	id := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "cloud", Compose: compose, SecretEnvNames: []string{"DB_PASSWORD"},
		Web:      []StackWeb{{Service: "app", Port: 80, Publish: true, Host: "cloud.example.com", Access: AccessPanel}},
		Openings: []StackOpening{{Port: 3478, Protocol: "udp"}},
	}, map[string]string{"secretEnv": "DB_PASSWORD=hunter2"})
	st, err := StackKind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status.Phase != store.PhaseReady {
		t.Fatalf("status %+v", st.Status)
	}
	if len(st.Status.Services) != 3 {
		t.Fatalf("services %+v", st.Status.Services)
	}
	for _, name := range []string{"cloud-app", "cloud-db", "cloud-redis"} {
		c, ok := e.Machine.ContainerState(docker, name)
		if !ok || c.State != "running" {
			t.Errorf("%s: %+v", name, c)
		}
	}
	db, _ := e.Machine.ContainerSpecOf(docker, "cloud-db")
	if !slices.Contains(db.Env, "POSTGRES_PASSWORD=hunter2") {
		t.Errorf("the secret variable didn't reach the database: %v", db.Env)
	}
	if strings.Contains(string(st.Spec.SecretEnv), "hunter2") {
		t.Error("the secret is in the stack's settings")
	}
	for _, dir := range []string{"volumes/db", "volumes/html", "config"} {
		p := path.Join(st.Spec.DataDir, dir)
		if info, err := e.Machine.Backend().Files.Stat(ctx, p); err != nil || !info.IsDir() {
			t.Errorf("%s: %v", p, err)
		}
	}
	if len(st.Status.Web) != 1 || st.Status.Web[0].URL != "https://cloud.example.com" {
		t.Errorf("web %+v", st.Status.Web)
	}
	if !f.firewall.Opened("udp", 3478) || f.firewall.Opened("tcp", 8080) {
		t.Error("the firewall opened other ports than the stack's openings")
	}
	// The file changes: a service goes, and its container with it.
	trimmed := strings.Replace(compose, "  redis:\n    image: redis:7\n    command: redis-server --save \"\" --appendonly no\n    tmpfs:\n      - /tmp:size=64m\n    networks: [back]\n", "", 1)
	trimmed = strings.Replace(trimmed, "      redis:\n        condition: service_started\n", "", 1)
	next := st.Spec
	next.Compose = trimmed
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: StackKind.Name(), ID: id, Spec: spec(t, next)}}})
	if _, ok := e.Machine.ContainerState(docker, "cloud-redis"); ok {
		t.Error("the service the file no longer has still runs")
	}
	// Removing the stack removes its containers, networks and data.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: StackKind.Name(), ID: id}}})
	if _, ok := e.Machine.ContainerState(docker, "cloud-app"); ok {
		t.Error("the stack's container outlived it")
	}
	if _, err := e.Machine.Backend().Files.Stat(ctx, st.Spec.DataDir); err == nil {
		t.Error("the stack's data outlived it")
	}
}

func TestUpdateAndRollBack(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "web", Image: "nginx:1.27", Volumes: []AppVolume{{Name: "html", Path: "/usr/share/nginx/html"}},
	}, nil)
	app, _ := AppKind.Get(ctx, e.Store, id)
	first := app.Status.Image.Digest
	if first == "" {
		t.Fatalf("status %+v", app.Status)
	}
	ctx = auth.WithActor(ctx, e.Admin)
	// Nothing is out yet.
	m := moduleOf(t, e)
	got, ferr := m.workloadUpdates(ctx, e.Services, AppKind.Name(), id, true)
	if ferr != nil || len(got) != 1 || got[0].Available {
		t.Fatalf("checks %+v: %v", got, ferr)
	}
	// The publisher releases a new image under the tag.
	second, perr := e.Machine.PublishImage("nginx:1.27")
	if perr != nil {
		t.Fatal(perr)
	}
	got, ferr = m.workloadUpdates(ctx, e.Services, AppKind.Name(), id, true)
	if ferr != nil || !got[0].Available || got[0].Latest != second || got[0].Current != first {
		t.Fatalf("checks %+v: %v", got, ferr)
	}
	items, ierr := m.updateItems(ctx)
	if ierr != nil || len(items) != 1 || items[0].Code != "update_available" || items[0].Subject != id {
		t.Fatalf("inbox %+v: %v", items, ierr)
	}
	if items[0].Params["snapshot"] != "yes" || !strings.Contains(items[0].Message, "snapshot") {
		t.Errorf("with the backups module on, the inbox says %q %v", items[0].Message, items[0].Params)
	}
	action(t, e, AppKind.Name(), id, "apply_update", nil)
	app, _ = AppKind.Get(ctx, e.Store, id)
	if app.Status.Image.Digest != second || len(app.Status.Image.Previous) != 1 || app.Status.Image.Previous[0] != first {
		t.Fatalf("after the update: %+v", app.Status.Image)
	}
	snaps, _ := f.snapshots.Snapshots(ctx, e.Store, id)
	if len(snaps) != 1 || !strings.Contains(snaps[0].Reason, "Before updating") {
		t.Errorf("snapshots %+v", snaps)
	}
	if items, _ := m.updateItems(ctx); len(items) != 0 {
		t.Errorf("the inbox still has %+v", items)
	}
	// Back to the image before, with its data as the snapshot had it.
	action(t, e, AppKind.Name(), id, "roll_back", RollbackInput{RestoreData: true})
	app, _ = AppKind.Get(ctx, e.Store, id)
	if app.Spec.Digest != first || app.Status.Image.Digest != first {
		t.Fatalf("after rolling back: spec %q, status %+v", app.Spec.Digest, app.Status.Image)
	}
	if restored := f.snapshots.Restored(); len(restored) != 1 || restored[0] != snaps[0].ID {
		t.Errorf("restored %v", restored)
	}
	c, _ := e.Machine.ContainerState(docker, "web")
	if !strings.HasSuffix(c.Image, first) && c.ImageID == "" {
		t.Errorf("the container runs %+v", c)
	}
	// Updating again follows the tag once more.
	action(t, e, AppKind.Name(), id, "apply_update", nil)
	app, _ = AppKind.Get(ctx, e.Store, id)
	if app.Spec.Digest != "" || app.Status.Image.Digest != second {
		t.Errorf("after updating again: spec %q, status %+v", app.Spec.Digest, app.Status.Image)
	}
}

// Without the backups module an update takes no snapshot first, and the
// inbox doesn't promise one.
func TestUpdatesWithoutBackupsTakeNoSnapshot(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := auth.WithActor(context.Background(), e.Admin)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	m := moduleOf(t, e)
	if _, err := e.Machine.PublishImage("nginx:1.27"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.workloadUpdates(ctx, e.Services, AppKind.Name(), id, true); err != nil {
		t.Fatal(err)
	}
	e.SetAvailable(t, "backups", false)
	if m.takesSnapshots() {
		t.Fatal("updates take snapshots without the backups module")
	}
	items, err := m.updateItems(ctx)
	if err != nil || len(items) != 1 || items[0].Params["snapshot"] != "no" || strings.Contains(items[0].Message, "snapshot") {
		t.Fatalf("inbox %+v: %v", items, err)
	}
	action(t, e, AppKind.Name(), id, "apply_update", nil)
	if snaps, _ := f.snapshots.Snapshots(ctx, e.Store, id); len(snaps) != 0 {
		t.Errorf("the update took snapshots %+v", snaps)
	}
	if app, _ := AppKind.Get(ctx, e.Store, id); len(app.Status.Image.Previous) != 1 {
		t.Errorf("the update kept no image to roll back to: %+v", app.Status.Image)
	}
}

func TestAnotherTagForgetsTheCheckOfTheOldOne(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := auth.WithActor(context.Background(), e.Admin)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	m := moduleOf(t, e)
	// The tag the app ran was checked, with a newer image out for it.
	if _, err := e.Machine.PublishImage("nginx:1.27"); err != nil {
		t.Fatal(err)
	}
	if got, err := m.workloadUpdates(ctx, e.Services, AppKind.Name(), id, true); err != nil || !got[0].Available {
		t.Fatalf("checks %+v: %v", got, err)
	}
	// The app moves to another tag: what the check found of the old one
	// isn't an update of the new one, nor what an update would go to.
	app, _ := AppKind.Get(ctx, e.Store, id)
	next := app.Spec
	next.Image = "nginx:1.28"
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: id, Spec: spec(t, next)}}})
	app, _ = AppKind.Get(ctx, e.Store, id)
	if app.Status.Update.Available || app.Status.Update.Latest != "" || app.Status.Update.CheckedAt != nil {
		t.Errorf("the status kept the old tag's check: %+v", app.Status.Update)
	}
	got, err := m.workloadUpdates(ctx, e.Services, AppKind.Name(), id, false)
	if err != nil || len(got) != 1 || got[0].Available || got[0].Latest != "" {
		t.Errorf("updates %+v: %v", got, err)
	}
	if items, _ := m.updateItems(ctx); len(items) != 0 {
		t.Errorf("the inbox offers %+v", items)
	}
	if target := m.updates.target(id, "", checkedImage(next.Image)); target != "" {
		t.Errorf("an update would go %q", target)
	}
	// Checking the new tag finds it current, and says which image it checked.
	if got, err := m.workloadUpdates(ctx, e.Services, AppKind.Name(), id, true); err != nil || got[0].Available || got[0].Image != "docker.io/library/nginx:1.28" {
		t.Errorf("checks of the new tag %+v: %v", got, err)
	}
}

// moduleOf is the containers module the environment runs.
func moduleOf(t *testing.T, e *modulestest.Env) *Module {
	t.Helper()
	got, ok := e.Registry.Get("containers")
	if !ok {
		t.Fatal("the containers module isn't registered")
	}
	m, ok := got.(*Module)
	if !ok {
		t.Fatalf("containers is a %T", got)
	}
	return m
}

func TestAccountAppsRunInTheirOwnPodman(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	scope := e.Account(t)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	slug := acct.Spec.Slug
	home := system.AccountDir(slug)
	if err := e.Machine.Backend().Users.CreateUser(ctx, system.User{Name: slug, UID: 20001, Home: home, Shell: "/usr/sbin/nologin"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Machine.Backend().Files.Mkdir(ctx, home, 0o750, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	// What only the server's apps may have is refused.
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: scope, Spec: spec(t, AppSpec{
		Name: "tool", Image: "alpine:3.20", Privileged: true, AcceptRisks: []string{RiskPrivileged},
	})})
	if !has(err, ErrServerOnlyPrivileged) {
		t.Errorf("a privileged account app: %v", err)
	}
	id := create(t, e, AppKind.Name(), scope, AppSpec{
		Name: "notes", Image: "ghcr.io/example/notes:2", Volumes: []AppVolume{{Name: "data", Path: "/data"}},
		Ports: []AppPort{{Container: 3000, Host: 57300}},
	}, nil)
	app, _ := AppKind.Get(ctx, e.Store, id)
	if app.Status.Phase != store.PhaseReady {
		t.Fatalf("status %+v", app.Status)
	}
	if app.Status.Engine != "podman:"+slug {
		t.Errorf("engine %q", app.Status.Engine)
	}
	if want := path.Join(home, "apps", "notes"); app.Spec.DataDir != want {
		t.Errorf("data dir %q, want %q", app.Spec.DataDir, want)
	}
	rootless := system.EngineRef{Runtime: system.RuntimePodman, User: slug, UID: 20001}
	if c, ok := e.Machine.ContainerState(rootless, "notes"); !ok || c.State != "running" {
		t.Errorf("the account's container: %+v", c)
	}
	if _, ok := e.Machine.ContainerState(docker, "notes"); ok {
		t.Error("the account's app runs in the server's engine")
	}
	// A directory of the server that isn't the account's can't be mounted.
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: scope, Spec: spec(t, AppSpec{
		Name: "peek", Image: "alpine:3.20", Volumes: []AppVolume{{Type: VolumeHost, Source: "/srv/racksail/apps", Path: "/x"}},
	})})
	if !has(err, ErrPathOutsideAccount) {
		t.Errorf("mounting another directory: %v", err)
	}
	// An account publishes only in the accounts' range: not a site's port,
	// not a service's, not an account's database server's, not one below
	// 1024, and not one the web interfaces' loopback range has.
	for _, p := range []AppPort{
		{Container: 80, Host: 30032, Address: "127.0.0.1"}, {Container: 80, Host: 30032}, {Container: 3306, Host: 3306},
		{Container: 5432, Host: 25432}, {Container: 80, Host: 80}, {Container: 80, Host: 56000, Address: "127.0.0.1"},
	} {
		err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: scope, Spec: spec(t, AppSpec{
			Name: "grab", Image: "nginx", Ports: []AppPort{p},
		})})
		if !has(err, ErrAccountPort) {
			t.Errorf("an account app on %s:%d: %v", p.Address, p.Host, err)
		}
	}
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: scope, Spec: spec(t, StackSpec{
		Name: "grab", Compose: "services:\n  web:\n    image: nginx\n    ports: ['127.0.0.1:30032:80']\n",
	})})
	if !has(err, ErrAccountPort) {
		t.Errorf("an account stack on a site's port: %v", err)
	}
	stack := create(t, e, StackKind.Name(), scope, StackSpec{
		Name: "pad", Compose: "services:\n  web:\n    image: nginx\n    ports: ['57080:80']\n",
	}, nil)
	if st, _ := StackKind.Get(ctx, e.Store, stack); st.Status.Phase != store.PhaseReady {
		t.Errorf("a stack in the accounts' range: %+v", st.Status)
	}
}

// An account's apps and stacks open their ports as the server's do, to
// everyone or the networks named. Their openings name no address, so the
// network module opens them on the addresses the account is reached at,
// and the account's Podman publishes an open port on every address for
// the firewall to decide; a port that isn't open stays on the loopback
// address.
func TestAccountsOpenTheirPortsToNetworks(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	scope := accountOnServer(t, e, 20001)
	acct, err := account.Kind.Get(ctx, e.Store, scope.ID)
	if err != nil {
		t.Fatal(err)
	}
	office := netip.MustParsePrefix("10.8.0.0/24")
	app := create(t, e, AppKind.Name(), scope, AppSpec{
		Name: "notes", Image: "ghcr.io/example/notes:2",
		Ports: []AppPort{{Container: 3000, Host: 57300, Open: true, From: []string{"10.8.0.0/24"}}, {Container: 3001, Host: 57301}},
	}, nil)
	openings, err := f.firewall.Openings(ctx, e.Store, app)
	if err != nil {
		t.Fatal(err)
	}
	if len(openings) != 1 || openings[0].Port != 57300 || !slices.Equal(openings[0].From, []netip.Prefix{office}) || len(openings[0].To) != 0 {
		t.Fatalf("the account's app opens %+v", openings)
	}
	rootless := system.EngineRef{Runtime: system.RuntimePodman, User: acct.Spec.Slug, UID: 20001}
	cs, ok := e.Machine.ContainerSpecOf(rootless, "notes")
	if !ok {
		t.Fatal("the account's container isn't there")
	}
	bound := map[uint16]string{}
	for _, p := range cs.Ports {
		bound[p.HostPort] = p.HostIP
	}
	if ip, ok := bound[57300]; !ok || ip != "" {
		t.Errorf("the open port is published on %q", ip)
	}
	if bound[57301] != "127.0.0.1" {
		t.Errorf("the closed port is published on %q", bound[57301])
	}

	stack := create(t, e, StackKind.Name(), scope, StackSpec{
		Name: "pad", Compose: "services:\n  web:\n    image: nginx\n    ports: ['57080:80', '57081:81']\n",
		Openings: []StackOpening{{Port: 57080, Protocol: "tcp", From: []string{"10.8.0.0/24"}}},
	}, nil)
	openings, err = f.firewall.Openings(ctx, e.Store, stack)
	if err != nil {
		t.Fatal(err)
	}
	if len(openings) != 1 || openings[0].Port != 57080 || !slices.Equal(openings[0].From, []netip.Prefix{office}) || len(openings[0].To) != 0 {
		t.Fatalf("the account's stack opens %+v", openings)
	}
	cs, _ = e.Machine.ContainerSpecOf(rootless, "pad-web")
	bound = map[uint16]string{}
	for _, p := range cs.Ports {
		bound[p.HostPort] = p.HostIP
	}
	if bound[57080] != "" || bound[57081] != "127.0.0.1" {
		t.Errorf("the stack's ports are published on %v", bound)
	}
	// A network that isn't one is refused where it is.
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: scope, Spec: spec(t, AppSpec{
		Name: "board", Image: "nginx", Ports: []AppPort{{Container: 80, Host: 57400, Open: true, From: []string{"the office"}}},
	})})
	if !slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool { return f.Path == "spec.ports[0].from[0]" }) {
		t.Errorf("a network that isn't one: %v", err)
	}
}

// A port published on one address is let in only from networks of that
// address's family; networks of the other family would let nobody in.
func TestOpenPortsNameNetworksTheirAddressIsReachedFrom(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	app := func(from ...string) AppSpec {
		return AppSpec{Name: "board", Image: "nginx", Ports: []AppPort{{Container: 80, Host: 8088, Address: "192.168.1.10", Open: true, From: from}}}
	}
	err := refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, app("2001:db8:1::/48"))})
	if !slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool { return f.Path == "spec.ports[0].from" }) {
		t.Errorf("IPv6 networks for a port on an IPv4 address: %v", err)
	}
	id := create(t, e, AppKind.Name(), store.ServerScope(), app("2001:db8:1::/48", "192.168.1.0/24"), nil)
	openings, err := f.firewall.Openings(context.Background(), e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(openings) != 1 || len(openings[0].From) != 2 || !slices.Equal(openings[0].To, []netip.Addr{netip.MustParseAddr("192.168.1.10")}) {
		t.Errorf("the port opens %+v", openings)
	}
}

// A port higher than any there is gets refused on its own field, so a form
// can show which one it is.
func TestPortsHigherThanAny(t *testing.T) {
	e := newEnv(t, newFakes())
	err := refusal(t, e, changeset.Change{
		Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(),
		Spec: json.RawMessage(`{"name": "board", "image": "nginx", "ports": [{"container": 80, "host": 70000}]}`),
	})
	if f := i18n.From(err).Fields; len(f) != 1 || f[0].Path != "spec.ports[0].host" || !strings.Contains(f[0].Message, "65535") {
		t.Errorf("port 70000 is refused with %+v", f)
	}
}

func TestAccountEnginesPublishOnlyTheirPorts(t *testing.T) {
	rootless := system.EngineRef{Runtime: system.RuntimePodman, User: "acme"}
	for _, c := range []struct {
		port system.PortBinding
		ok   bool
	}{
		{system.PortBinding{HostPort: 57000, ContainerPort: 80, Protocol: "tcp"}, true},
		{system.PortBinding{HostIP: "127.0.0.1", HostPort: 61999, ContainerPort: 80, Protocol: "tcp"}, true},
		{system.PortBinding{HostIP: "127.0.0.1", HostPort: 56000, ContainerPort: 80, Protocol: "tcp"}, true},
		{system.PortBinding{HostIP: "::1", HostPort: 56999, ContainerPort: 80, Protocol: "tcp"}, true},
		{system.PortBinding{HostPort: 56000, ContainerPort: 80, Protocol: "tcp"}, false},
		{system.PortBinding{HostIP: "127.0.0.1", HostPort: 30032, ContainerPort: 80, Protocol: "tcp"}, false},
		{system.PortBinding{HostPort: 23306, ContainerPort: 3306, Protocol: "tcp"}, false},
		{system.PortBinding{HostIP: "127.0.0.1", HostPort: 25432, ContainerPort: 5432, Protocol: "tcp"}, false},
		{system.PortBinding{HostPort: 5432, ContainerPort: 5432, Protocol: "tcp"}, false},
		{system.PortBinding{HostPort: 0, ContainerPort: 80, Protocol: "tcp"}, false},
	} {
		in := EnsureContainerInput{Engine: rootless, Name: "app", Spec: system.ContainerSpec{Name: "app", Image: "nginx", Network: "bridge", Ports: []system.PortBinding{c.port}}}
		if err := in.Validate(); (err == nil) != c.ok {
			t.Errorf("%s:%d: %v", c.port.HostIP, c.port.HostPort, err)
		}
		// The server's engine publishes what the server's apps choose.
		in.Engine = docker
		if err := in.Validate(); err != nil {
			t.Errorf("the server's engine, %s:%d: %v", c.port.HostIP, c.port.HostPort, err)
		}
	}
}

func TestSecretVariablesNeedValues(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	compose := "services:\n  db:\n    image: postgres:16\n    environment:\n      POSTGRES_PASSWORD: ${DB_PASSWORD}\n"
	err := refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: store.ServerScope(), Spec: spec(t, StackSpec{
		Name: "db", Compose: compose, SecretEnvNames: []string{"DB_PASSWORD"},
	})})
	if !slices.ContainsFunc(i18n.From(err).Fields, func(f i18n.FieldError) bool { return f.Path == "spec.secretEnvNames" }) {
		t.Errorf("a secret named and never set: %v", err)
	}
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: store.ServerScope(), Spec: spec(t, StackSpec{
		Name: "db", Compose: compose, SecretEnvNames: []string{"DB_PASSWORD"},
	}), Secrets: map[string]string{"secretEnv": "OTHER=x"}})
	if !has(err, ErrSecretUnset) {
		t.Errorf("a stack's secret without a value: %v", err)
	}
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
		Name: "db", Image: "postgres:16", SecretEnvNames: []string{"POSTGRES_PASSWORD"},
	}), Secrets: map[string]string{"secretEnv": "OTHER=x"}})
	if !has(err, ErrSecretUnset) {
		t.Errorf("an app's secret without a value: %v", err)
	}
	// A stack that needs its secret still counts in the checks of ports.
	create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "web", Compose: "services:\n  web:\n    image: nginx\n    ports: ['8080:80']\n    environment:\n      KEY: ${KEY:?the key}\n",
		SecretEnvNames: []string{"KEY"},
	}, map[string]string{"secretEnv": "KEY=s3cret"})
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
		Name: "other", Image: "nginx", Ports: []AppPort{{Container: 80, Host: 8080}},
	})})
	if !has(err, ErrPortTaken) {
		t.Errorf("a port a stack with a required secret publishes: %v", err)
	}
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
		Name: "web-web", Image: "nginx",
	})})
	if !has(err, ErrNameClash) && !has(err, ErrNameTaken) {
		t.Errorf("the name of a service of a stack with a required secret: %v", err)
	}
}

func TestSettingsThatNeedCare(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	for _, c := range []struct {
		name string
		app  AppSpec
		risk *i18n.Def
	}{
		{"privileged", AppSpec{Name: "a", Image: "alpine", Privileged: true}, ErrRiskPrivileged},
		{"the engine's socket", AppSpec{Name: "b", Image: "portainer/portainer-ce", DockerSocket: true}, ErrRiskDockerSocket},
		{"the server's network", AppSpec{Name: "c", Image: "pihole/pihole", Network: AppNetwork{Mode: NetworkHost}}, ErrRiskHostNetwork},
		{"a capability with power over the server", AppSpec{Name: "d", Image: "alpine", CapAdd: []string{"SYS_ADMIN"}}, ErrRiskCapability},
	} {
		err := refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, c.app)})
		if !has(err, c.risk) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	err := refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: store.ServerScope(), Spec: spec(t, StackSpec{
		Name: "agent", Compose: "services:\n  agent:\n    image: portainer/agent\n    volumes: [/var/run/docker.sock:/var/run/docker.sock]\n",
	})})
	if !has(err, ErrRiskDockerSocket) {
		t.Errorf("a stack mounting the socket: %v", err)
	}
	// The service's name is in the warning, as a name, never in words.
	if f := i18n.From(err); len(f.Fields) == 0 || f.Fields[0].Params["name"] != "agent" {
		t.Errorf("the refusal's fields: %+v", f.Fields)
	}
	// The engine's socket could take the server over, so root on the
	// server allows such apps as well.
	allowPrivileged(t, e)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "portainer", Image: "portainer/portainer-ce", DockerSocket: true, AcceptRisks: []string{RiskDockerSocket},
	}, nil)
	c, ok := e.Machine.ContainerSpecOf(docker, "portainer")
	if !ok || !slices.ContainsFunc(c.Mounts, func(m system.ContainerMount) bool { return m.Target == hostSocket && m.Source == system.DockerSocket }) {
		t.Errorf("the accepted socket isn't mounted: %+v", c)
	}
	app, _ := AppKind.Get(context.Background(), e.Store, id)
	if app.Spec.AcceptRisks[0] != RiskDockerSocket {
		t.Errorf("accepted %v", app.Spec.AcceptRisks)
	}
}

func TestPortsAndNamesArentShared(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "one", Image: "nginx", Ports: []AppPort{{Container: 80, Host: 8080}}}, nil)
	err := refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
		Name: "two", Image: "nginx", Ports: []AppPort{{Container: 80, Host: 8080}},
	})})
	if !has(err, ErrPortTaken) || i18n.From(err).Params["name"] != "one" {
		t.Errorf("a port taken: %v", err)
	}
	// A port another owner publishes is taken all the same, but who has it
	// isn't the account's to know.
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "kept", Image: "nginx", Ports: []AppPort{{Container: 80, Host: 57100}}}, nil)
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: e.Account(t), Spec: spec(t, AppSpec{
		Name: "mine", Image: "nginx", Ports: []AppPort{{Container: 80, Host: 57100}},
	})})
	if !has(err, ErrPortTakenElsewhere) || strings.Contains(err.Error(), "kept") || i18n.From(err).Params["name"] != nil {
		t.Errorf("a port another owner publishes: %v", err)
	}
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: StackKind.Name(), Scope: store.ServerScope(), Spec: spec(t, StackSpec{
		Name: "one", Compose: "services:\n  web:\n    image: nginx\n",
	})})
	if !has(err, ErrNameClash) && !has(err, ErrNameTaken) {
		t.Errorf("a stack named as an app: %v", err)
	}
}

// A host someone else publishes is refused with the edge's own answer
// however often it's asked for, as previews anyone may send are. Refusing
// isn't failing, so the hook that publishes apps stays on for everyone and
// goes on refusing the host.
func TestAHostSomeoneElsePublishesIsRefused(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	web := func(name string) AppSpec {
		return AppSpec{Name: name, Image: "jellyfin/jellyfin:10.10", Web: &AppWeb{Port: 8096, Publish: true, Access: AccessPublic, Host: "media.example.com"}}
	}
	create(t, e, AppKind.Name(), store.ServerScope(), web("media"), nil)
	taken := changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: e.Account(t), Spec: spec(t, web("mine"))}
	for i := range hooks.BreakerThreshold + 1 {
		_, err := e.Submit(t, changeset.Request{Title: "Add an app", DryRun: i < hooks.BreakerThreshold, Changes: []changeset.Change{taken}})
		if !capabilities.ErrHostTaken.Is(err) || errors.Is(err, hooks.ErrHookFailed) || i18n.From(err).Status != http.StatusConflict {
			t.Fatalf("asking for the host the %d. time: %v", i+1, err)
		}
	}
	point := hooks.KindPoint(AppKind.Name(), "create", changeset.StagePlan)
	if off := e.Hooks.Registry.Disabled(); len(off) != 0 || len(e.Hooks.Registry.For(point, hooks.Modify)) == 0 {
		t.Errorf("refusals switched hooks off: %+v", off)
	}
}

func TestLANNetwork(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	netID := create(t, e, NetworkKind.Name(), store.ServerScope(), NetworkSpec{
		Name: "lan", Driver: "macvlan", Subnet: "192.168.1.0/24", Gateway: "192.168.1.1", IPRange: "192.168.1.192/27",
	}, nil)
	n, _ := NetworkKind.Get(ctx, e.Store, netID)
	if n.Status.Phase != store.PhaseReady || n.Status.Parent == "" {
		t.Fatalf("network %+v", n.Status)
	}
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "homeassistant", Image: "ghcr.io/home-assistant/home-assistant:stable",
		Network: AppNetwork{Mode: NetworkCustom, Network: netID, IPv4: "192.168.1.200"},
	}, nil)
	app, _ := AppKind.Get(ctx, e.Store, id)
	if app.Status.Container == nil || app.Status.Container.Addresses["lan"] != "192.168.1.200" {
		t.Errorf("container %+v", app.Status.Container)
	}
	// Its interface is at its LAN address, which the edge can't reach.
	next := app.Spec
	next.Web = &AppWeb{Port: 8123, Publish: true, Access: AccessPublic}
	err := refusal(t, e, changeset.Change{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: id, Spec: spec(t, next)})
	if !has(err, ErrWebUnreachable) {
		t.Errorf("publishing a LAN app: %v", err)
	}
	// The network can't go while the app is on it.
	err = refusal(t, e, changeset.Change{Op: changeset.OpDelete, Kind: NetworkKind.Name(), ID: netID})
	if !has(err, ErrNetworkInUse) {
		t.Errorf("removing a network in use: %v", err)
	}
}

func TestEngineSettings(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	engID := create(t, e, EngineKind.Name(), store.ServerScope(), EngineSpec{LogMaxSizeMB: 20, RegistryMirrors: []string{"https://mirror.gcr.io"}}, nil)
	create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx"}, nil)
	daemon, err := e.Machine.Backend().Files.ReadFile(ctx, "/etc/docker/daemon.json", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(daemon, &doc); err != nil || doc["registry-mirrors"] == nil {
		t.Errorf("daemon.json = %s (%v)", daemon, err)
	}
	eng, _ := EngineKind.Get(ctx, e.Store, engID)
	next := eng.Spec
	next.Runtime = system.RuntimePodman
	err = refusal(t, e, changeset.Change{Op: changeset.OpUpdate, Kind: EngineKind.Name(), ID: engID, Spec: spec(t, next)})
	if !has(err, ErrRuntimeInUse) {
		t.Errorf("changing the engine under the apps: %v", err)
	}
	// Removing unused images keeps those apps run.
	if _, err := PruneImages.Call(ctx, e.Agent, PruneInput{Engine: docker}, agent.CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if c, ok := e.Machine.ContainerState(docker, "web"); !ok || c.State != "running" {
		t.Errorf("the app after pruning: %+v", c)
	}
	action(t, e, EngineKind.Name(), engID, "prune", nil)
}

// shareSpec and shareStatus are the file shares of the test's shares
// module, which apps mount.
type shareSpec struct {
	Name string `json:"name" doc:"The share's name"`
}

type shareStatus struct{ store.Status }

var testShareKind = store.Define[shareSpec, shareStatus](store.KindInfo{
	Name: shareKind, Prefix: "share", Scope: store.ScopeAccount, Levels: []store.ScopeLevel{store.ScopeServer},
	Title: "Share", Plural: "shares", Description: "A file share of the test's shares module.",
})

// sharesModule stands in for the shares module with its kind of shares,
// which it puts in the portable account archive as its archive says.
type sharesModule struct {
	modules.Base
	archive *capabilitiestest.Archive
}

func (sharesModule) Kinds() []store.Kind { return []store.Kind{testShareKind} }

func (m sharesModule) Capabilities(*modules.Services) []capabilities.Provision {
	return []capabilities.Provision{capabilities.Archive.Provide(m.archive)}
}

func newSharesModule(archive *capabilitiestest.Archive) sharesModule {
	return sharesModule{archive: archive, Base: modules.NewBase([]byte("id: shares\nname: Shares\ndescription: Takes the place of the shares module in tests.\n" +
		"version: 0.0.0\nlicense: AGPL-3.0-or-later\ncategory: storage\ndependencies: {}\nprofiles: [all-in-one]\n" +
		"hardware: {arch: [amd64, arm64]}\ncost: {idleMemoryMB: 0, activeMemoryMB: 0, diskMB: 0}\nupstream: []\n" +
		"capabilities: {provides: [accounts.archive]}\n"))}
}

func TestAppsMountShares(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	media := create(t, e, shareKind, store.ServerScope(), shareSpec{Name: "media"}, nil)
	// The share's volume, as the shares module has the storage module make it.
	vol, err := f.storage.Allocate(ctx, e.Store, capabilities.VolumeRequest{
		Owner: capabilities.Owner{ID: media, Kind: shareKind, Scope: store.ServerScope()}, Name: "media", Purpose: capabilities.VolumeShare,
	})
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for dir := vol.Volume.Path; dir != "/"; dir = path.Dir(dir) {
		dirs = append([]string{dir}, dirs...)
	}
	for _, dir := range dirs {
		if err := e.Machine.Backend().Files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "jellyfin", Image: "jellyfin/jellyfin:10.10",
		Volumes: []AppVolume{{Type: VolumeShare, Share: media, Path: "/media", ReadOnly: true}},
	}, nil)
	app, _ := AppKind.Get(ctx, e.Store, id)
	c, _ := e.Machine.ContainerSpecOf(docker, "jellyfin")
	if !slices.ContainsFunc(c.Mounts, func(m system.ContainerMount) bool {
		return m.Source == vol.Volume.Path && m.Target == "/media" && m.ReadOnly
	}) {
		t.Errorf("the container mounts %+v, not the share at %s", c.Mounts, vol.Volume.Path)
	}
	// The archive names the share as the module that keeps shares puts it
	// in the archive, by the key its export gives the share's item.
	f.shares.Exported(media, capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{{
		Type: capabilities.ItemShare, Key: "share:media-library", Title: "Media library", Resource: media,
		Share: &capabilities.ShareItem{Name: "Media library", Protocols: []string{"smb"}},
	}}})
	res, err := e.Store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	archive := &appArchive{m: moduleOf(t, e)}
	out, err := archive.Export(ctx, e.Store, res, "/srv/racksail/archive")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || !slices.Contains(out.Items[0].App.Volumes, capabilities.AppVolume{Share: "share:media-library", Path: "/media", ReadOnly: true}) {
		t.Errorf("the archive names the share as %+v", out.Items)
	}
	// A share the archive keeps nothing of, as one that is gone, is left out
	// rather than named as an item the archive doesn't have.
	f.shares.Exported(media, capabilities.ArchiveExport{})
	if out, err = archive.Export(ctx, e.Store, res, "/srv/racksail/archive"); err != nil || len(out.Items) != 1 || len(out.Items[0].App.Volumes) != 0 {
		t.Errorf("the archive names a share it doesn't keep: %+v, %v", out.Items, err)
	}
	if app.Spec.Volumes[0].Share != media {
		t.Errorf("the app mounts %+v", app.Spec.Volumes)
	}
	// Imported from the archive, it mounts the share imported for the one
	// it mounted, which has another ID here, or isn't imported without it.
	f.shares.Exported(media, capabilities.ArchiveExport{Items: []capabilities.ArchiveItem{{
		Type: capabilities.ItemShare, Key: "share:media-library", Title: "Media library", Resource: media,
		Share: &capabilities.ShareItem{Name: "Media library", Protocols: []string{"smb"}},
	}}})
	if out, err = archive.Export(ctx, e.Store, res, "/srv/racksail/archive"); err != nil {
		t.Fatal(err)
	}
	req := capabilities.ArchiveImport{
		Scope: store.ServerScope(), Source: capabilities.ArchiveSource{Product: capabilities.ProductRacksail}, Items: out.Items,
		Resources: map[store.ID]capabilities.ArchivedResource{id: {Kind: AppKind.Name(), ID: id, Spec: res.Spec}},
	}
	plan, err := archive.Import(ctx, e.Store, req)
	if err != nil || len(plan.Changes) != 0 || len(plan.Skipped) != 1 || !strings.Contains(plan.Skipped[0].Reason, "/media") {
		t.Errorf("importing it without its share: %+v, %v", plan, err)
	}
	imported := store.NewID("share")
	req.IDs = map[string]store.ID{"share:media-library": imported}
	if plan, err = archive.Import(ctx, e.Store, req); err != nil || len(plan.Changes) != 1 {
		t.Fatalf("importing it with its share: %+v, %v", plan, err)
	}
	var made AppSpec
	if err := json.Unmarshal(plan.Changes[0].Spec, &made); err != nil {
		t.Fatal(err)
	}
	if len(made.Volumes) != 1 || made.Volumes[0].Share != imported || made.Volumes[0].Path != "/media" || !made.Volumes[0].ReadOnly {
		t.Errorf("the imported app mounts %+v", made.Volumes)
	}
	// An account's import leaves it out: an account's apps mount no shares.
	req.Scope = e.Account(t)
	if plan, err = archive.Import(ctx, e.Store, req); err != nil || len(plan.Changes) != 0 || len(plan.Skipped) != 1 || !strings.Contains(plan.Skipped[0].Reason, "file share") {
		t.Errorf("an account's import of it: %+v, %v", plan, err)
	}

	// An account's apps run in its rootless Podman as the account's user,
	// who can't reach a share's files, so they mount none, neither the
	// server's nor the account's own; and a volume names a share, not
	// anything else.
	scope := req.Scope
	own := create(t, e, shareKind, scope, shareSpec{Name: "notes"}, nil)
	for _, share := range []store.ID{media, own} {
		err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: scope, Spec: spec(t, AppSpec{
			Name: "player", Image: "jellyfin/jellyfin:10.10", Volumes: []AppVolume{{Type: VolumeShare, Share: share, Path: "/media"}},
		})})
		if !has(err, ErrServerOnlyShares) {
			t.Errorf("an account's app mounted the share %s: %v", share, err)
		}
	}
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
		Name: "other", Image: "nginx:1.27", Volumes: []AppVolume{{Type: VolumeShare, Share: id, Path: "/data"}},
	})})
	if !has(err, ErrNotAShare) {
		t.Errorf("an app mounted another app as a share: %v", err)
	}
}

// A stack's services read env files and secrets from its data directory,
// .env being the stack's own variables, and one runs on another's network.
func TestStackReadsFilesNextToItsComposeFile(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	compose := `services:
  vpn:
    image: qmcgaw/gluetun:v3
    ports: ["8888:8888"]
  app:
    image: nginx:1.27
    network_mode: service:vpn
    environment: {MODE: app}
    env_file:
      - .env
      - path: app.env
        required: false
    secrets: [token]
secrets:
  token: {file: ./secrets/token.txt}
`
	// The secret's file is in the stack's data directory, as it would be
	// next to the compose file.
	files := e.Machine.Backend().Files
	for _, dir := range []string{"/srv/racksail/apps", "/srv/racksail/apps/tunnel", "/srv/racksail/apps/tunnel/secrets"} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			t.Fatal(err)
		}
	}
	if err := files.WriteFile(ctx, "/srv/racksail/apps/tunnel/secrets/token.txt", []byte("t0ken"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	id := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "tunnel", Compose: compose, Env: map[string]string{"REGION": "nl", "MODE": "stack"}, SecretEnvNames: []string{"KEY"},
	}, map[string]string{"secretEnv": "KEY=s3cret"})
	st, err := StackKind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status.Phase != store.PhaseReady {
		t.Fatalf("status %+v", st.Status)
	}
	app, ok := e.Machine.ContainerSpecOf(docker, "tunnel-app")
	if !ok {
		t.Fatal("the app service has no container")
	}
	if app.Network != "container:tunnel-vpn" || len(app.Ports) != 0 {
		t.Errorf("the app isn't on the vpn's network: %q %+v", app.Network, app.Ports)
	}
	for _, kv := range []string{"REGION=nl", "KEY=s3cret", "MODE=app"} {
		if !slices.Contains(app.Env, kv) {
			t.Errorf("the app's environment %v has no %s", app.Env, kv)
		}
	}
	secret := path.Join(st.Spec.DataDir, "secrets/token.txt")
	if !slices.ContainsFunc(app.Mounts, func(m system.ContainerMount) bool {
		return m.Source == secret && m.Target == "/run/secrets/token" && m.ReadOnly
	}) {
		t.Errorf("the secret isn't mounted: %+v", app.Mounts)
	}
	if info, err := files.Stat(ctx, secret); err != nil || info.IsDir() {
		t.Errorf("the secret's file became %+v: %v", info, err)
	}
	// The env file appears; the next apply reads it, below the service's
	// own variables.
	if err := files.WriteFile(ctx, path.Join(st.Spec.DataDir, "app.env"), []byte("# the app's own\nexport LEVEL=\"debug\"\nMODE=file\n"), 0o600, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	next := st.Spec
	next.Description = "Downloads through the tunnel"
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: StackKind.Name(), ID: id, Spec: spec(t, next)}}})
	app, _ = e.Machine.ContainerSpecOf(docker, "tunnel-app")
	if !slices.Contains(app.Env, "LEVEL=debug") || !slices.Contains(app.Env, "MODE=app") {
		t.Errorf("the env file wasn't read below the service's variables: %v", app.Env)
	}
	if strings.Contains(string(spec(t, st.Spec)), "s3cret") {
		t.Error("the secret is in the stack's settings")
	}
}

func TestStackWritesSecretsAndConfigsItHasTheContentsOf(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	compose := `services:
  db:
    image: postgres:16
    environment: {POSTGRES_PASSWORD_FILE: /run/secrets/db}
    secrets: [db]
    configs: [{source: init, target: /docker-entrypoint-initdb.d/init.sql}]
secrets:
  db: {environment: DB_PASSWORD}
configs:
  init: {content: "CREATE DATABASE app;"}
`
	id := create(t, e, StackKind.Name(), store.ServerScope(), StackSpec{
		Name: "pg", Compose: compose, SecretEnvNames: []string{"DB_PASSWORD"},
	}, map[string]string{"secretEnv": "DB_PASSWORD=hunter2"})
	st, err := StackKind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if st.Status.Phase != store.PhaseReady {
		t.Fatalf("status %+v", st.Status)
	}
	files := e.Machine.Backend().Files
	for file, want := range map[string]string{".compose/secrets/db": "hunter2", ".compose/configs/init": "CREATE DATABASE app;"} {
		got, err := files.ReadFile(ctx, path.Join(st.Spec.DataDir, file), 1<<20)
		if err != nil || string(got) != want {
			t.Errorf("%s holds %q, %v", file, got, err)
		}
	}
	db, _ := e.Machine.ContainerSpecOf(docker, "pg-db")
	for source, target := range map[string]string{".compose/secrets/db": "/run/secrets/db", ".compose/configs/init": "/docker-entrypoint-initdb.d/init.sql"} {
		if !slices.ContainsFunc(db.Mounts, func(m system.ContainerMount) bool {
			return m.Source == path.Join(st.Spec.DataDir, source) && m.Target == target && m.ReadOnly
		}) {
			t.Errorf("%s isn't mounted at %s: %+v", source, target, db.Mounts)
		}
	}
	// A new value of the variable is written over the old one.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{
		Op: changeset.OpUpdate, Kind: StackKind.Name(), ID: id, Spec: spec(t, st.Spec),
		Secrets: map[string]string{"secretEnv": "DB_PASSWORD=correct horse"},
	}}})
	if got, _ := files.ReadFile(ctx, path.Join(st.Spec.DataDir, ".compose/secrets/db"), 1<<20); string(got) != "correct horse" {
		t.Errorf("the secret's file holds %q", got)
	}
}

// An app that asks for a database gets one through the databases module,
// in the same change set, and reaches it through its variables; it gives
// it back when it goes.
func TestAppsGetDatabases(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	ctx := context.Background()
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "paperless", Image: "ghcr.io/paperless-ngx/paperless-ngx:2",
		Env: map[string]string{"PAPERLESS_DBENGINE": "postgresql"},
		Database: &AppDatabase{Name: "paperless", Family: "postgresql", Env: map[string]string{
			"PAPERLESS_DBHOST": "host", "PAPERLESS_DBNAME": "database", "PAPERLESS_DBUSER": "username", "PAPERLESS_DBPASS": "password",
		}},
	}, nil)
	app, err := AppKind.Get(ctx, e.Store, id)
	if err != nil {
		t.Fatal(err)
	}
	if app.Spec.Database == nil || app.Spec.Database.ID == "" {
		t.Fatalf("no database was named in the app's settings: %+v", app.Spec.Database)
	}
	reqs := f.databases.Requests()
	if len(reqs) == 0 || reqs[0].Owner.ID != id || reqs[0].Family != capabilities.DatabasePostgreSQL || reqs[0].Name != "paperless" {
		t.Fatalf("the databases module was asked %+v", reqs)
	}
	conn, err := f.databases.Connection(ctx, e.Store, app.Spec.Database.ID)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := e.Machine.ContainerSpecOf(docker, "paperless")
	if !ok {
		t.Fatal("the app has no container")
	}
	for _, kv := range []string{"PAPERLESS_DBHOST=" + conn.Host, "PAPERLESS_DBNAME=" + conn.Database, "PAPERLESS_DBUSER=" + conn.Username, "PAPERLESS_DBPASS=db-pass", "PAPERLESS_DBENGINE=postgresql"} {
		if !slices.Contains(c.Env, kv) {
			t.Errorf("the app's environment %v has no %s", c.Env, kv)
		}
	}
	// The server's socket would let a container in as the database's
	// administrator, so it isn't mounted.
	if slices.ContainsFunc(c.Mounts, func(m system.ContainerMount) bool { return strings.HasPrefix(conn.Socket, m.Source) }) {
		t.Errorf("the database's socket is mounted: %+v", c.Mounts)
	}
	// A database offered only through its server's socket isn't one a
	// container may reach.
	f.passwords.socketOnly = true
	next := app.Spec
	next.Description = "Documents"
	err = refusal(t, e, changeset.Change{Op: changeset.OpUpdate, Kind: AppKind.Name(), ID: id, Spec: spec(t, next)})
	if !has(err, ErrDatabaseUnreachable) {
		t.Errorf("an app was given a database through its socket: %v", err)
	}
	f.passwords.socketOnly = false
	// Without the databases module, an app can't ask for one.
	e.TurnOff(t, "databases")
	err = refusal(t, e, changeset.Change{Op: changeset.OpCreate, Kind: AppKind.Name(), Scope: store.ServerScope(), Spec: spec(t, AppSpec{
		Name: "wiki", Image: "requarks/wiki:2", Database: &AppDatabase{Name: "wiki", Family: "postgresql"},
	})})
	if !has(err, ErrDatabasesOff) {
		t.Errorf("an app asked for a database without the module: %v", err)
	}
	e.TurnOn(t, "databases")
	// Removing the app gives its database back.
	e.MustApply(t, changeset.Request{Changes: []changeset.Change{{Op: changeset.OpDelete, Kind: AppKind.Name(), ID: id}}})
	if _, err := f.databases.Connection(ctx, e.Store, app.Spec.Database.ID); err == nil {
		t.Error("the app's database outlived it")
	}
}

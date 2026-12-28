package containers

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/edge/publishing"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Risks a person accepts for settings that weaken isolation.
const (
	RiskPrivileged   = "privileged"
	RiskDockerSocket = "docker-socket"
	RiskHostNetwork  = "host-network"
)

var allRisks = []string{RiskPrivileged, RiskDockerSocket, RiskHostNetwork}

// The ports Racksail hands out are in ranges of their own, so nothing it
// hands out takes another's: the databases module's accounts' servers have
// 20000-29999, sites' applications 30000-45999 and their previews
// 46000-55999, and the mail module listens on a few loopback ports below
// 20000. Apps and stacks take the next ranges, and what is published
// through the edge at a port in place of a name the one after those.

// The ports the server's loopback address keeps for apps' web interfaces,
// which the edge reaches them at.
const (
	firstLocalPort = 56000
	lastLocalPort  = 56999
)

// The ports accounts' apps and stacks publish on the server. An account's
// engine binds them as the account's user, outside the sandbox that holds
// sites to their own ports, so accounts get a range the panel hands out to
// nothing else: an account's app is never given a port that a site, a
// service, a database server or another account's app is reached at. It
// holds what the panel allocates; a program an account runs outside the
// panel can still listen on a port of the range that is free at the time,
// as on any free port.
const (
	firstAccountPort = 57000
	lastAccountPort  = 61999
)

// accountPort reports whether an account's apps may publish a port.
func accountPort(port uint16) bool {
	return port >= firstAccountPort && port <= lastAccountPort
}

func accountPortError(at string) i18n.FieldError {
	return ErrAccountPort.New("first", strconv.Itoa(firstAccountPort), "last", strconv.Itoa(lastAccountPort)).At(at)
}

// Where apps keep their data when the server's engine has no pool for it,
// and below an account's directory.
const (
	serverAppsDir  = "/srv/racksail/apps"
	accountAppsDir = "apps"
)

var (
	devicePattern   = lazyregexp.New(`^/dev/(dri(/(card|renderD)[0-9]+)?|tty(USB|ACM|AMA|S)[0-9]+|serial/by-(id|path)/[A-Za-z0-9._:+@-]+|bus/usb(/[0-9]{3}(/[0-9]{3})?)?|snd|net/tun|kvm|video[0-9]+|hidraw[0-9]+|apex_[0-9]+|uinput|input/event[0-9]+|fuse)$`)
	hostnamePattern = lazyregexp.New(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	domainPattern   = lazyregexp.New(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,62}$`)
	ifacePattern    = lazyregexp.New(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,14}$`)
	userPattern     = lazyregexp.New(`^[a-zA-Z0-9_.-]{1,64}(:[a-zA-Z0-9_.-]{1,64})?$`)
	labelKeyPattern = lazyregexp.New(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,127}$`)
	digestPattern   = lazyregexp.New(`^sha256:[a-f0-9]{64}$`)
)

// riskyCapabilities give a container power over the server, as privileged
// does, so they need the same risk accepted.
var riskyCapabilities = capabilities.RiskyCapabilities

// engineSockets are the server's engines' sockets, which a container that
// mounts them can control every container with.
var engineSockets = []string{"/var/run/docker.sock", "/run/docker.sock", "/run/podman/podman.sock", "/var/run/podman/podman.sock"}

// readOnlyHostFiles may be mounted read-only into any app, as many images
// expect the server's time zone that way.
var readOnlyHostFiles = []string{"/etc/localtime", "/etc/timezone"}

// listAll reads every resource of a kind a query matches.
func listAll[S, T any](ctx context.Context, rd store.Reader, kind *store.KindOf[S, T], q store.Query) ([]*store.Object[S, T], error) {
	var out []*store.Object[S, T]
	q.Limit = store.MaxLimit
	for {
		page, next, err := kind.List(ctx, rd, q)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if next == "" {
			return out, nil
		}
		q.Cursor = next
	}
}

// accountSlug returns the slug of the account a scope belongs to.
func accountSlug(ctx context.Context, rd store.Reader, scope store.Scope) (string, error) {
	if scope.Level != store.ScopeAccount {
		return "", nil
	}
	acct, err := account.Kind.Get(ctx, rd, scope.ID)
	if err != nil {
		return "", err
	}
	return acct.Spec.Slug, nil
}

// engineSettings returns the server's engine settings, or the defaults
// while nobody changed them.
func engineSettings(ctx context.Context, rd store.Reader) (*store.Object[EngineSpec, EngineStatus], error) {
	server := store.ServerScope()
	list, _, err := EngineKind.List(ctx, rd, store.Query{Scope: &server, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		obj := EngineKind.New(server, EngineSpec{})
		applyEngineDefaults(&obj.Spec)
		return obj, nil
	}
	applyEngineDefaults(&list[0].Spec)
	return list[0], nil
}

// defaultDataDir is where a new app or stack keeps its data: in its
// account's directory, or where the server's apps do.
func defaultDataDir(ctx context.Context, rd store.Reader, scope store.Scope, name string) (string, error) {
	if scope.Level == store.ScopeAccount {
		slug, err := accountSlug(ctx, rd, scope)
		if err != nil {
			return "", err
		}
		return path.Join(system.AccountDir(slug), accountAppsDir, name), nil
	}
	if rd != nil {
		eng, err := engineSettings(ctx, rd)
		if err != nil {
			return "", err
		}
		if eng.Spec.DataPath != "" {
			return path.Join(eng.Spec.DataPath, name), nil
		}
	}
	return path.Join(serverAppsDir, name), nil
}

// under reports whether p is below dir, not dir itself.
func under(p, dir string) bool { return strings.HasPrefix(p, dir+"/") }

// checkDataDir holds a data directory to where its owner may keep data:
// below its account's directory, or for the server's own below
// /srv/racksail or a data disk, out of every account's.
func checkDataDir(ctx context.Context, rd store.Reader, scope store.Scope, dir string) error {
	if !path.IsAbs(dir) || path.Clean(dir) != dir {
		return ErrPathNotClean.New("path", dir)
	}
	if scope.Level == store.ScopeAccount {
		slug, err := accountSlug(ctx, rd, scope)
		if err != nil {
			return err
		}
		if !under(dir, system.AccountDir(slug)) {
			return ErrPathOutsideAccount.New("path", dir)
		}
		return nil
	}
	switch {
	case under(dir, system.AccountsDir) || dir == system.AccountsDir:
		return ErrPathInAccount.New("path", dir)
	case under(dir, "/srv/racksail") || under(dir, system.DataDisksDir):
		return nil
	}
	return ErrPathOutsideData.New("path", dir)
}

// accountKept are the names in an account's directory Racksail keeps for
// itself: the account's apps and its sites, besides hidden ones such as
// .trash.
var accountKept = []string{accountAppsDir, "sites"}

// ownDataDir reports whether dir is a place a new app or stack may keep
// a data directory of its own, which deleting it removes with everything
// in it: for the server's, inside the app data location, on the system
// disk or the pool the engine's settings name; for an account's, inside
// the account's apps directory, or a directory of its own right in the
// account's directory, named as none Racksail keeps there. Never a pool,
// a share, a site or anything else of the server's or the account's. It
// also returns where such directories usually are.
func ownDataDir(ctx context.Context, rd store.Reader, scope store.Scope, dir string) (bool, string, error) {
	if scope.Level == store.ScopeAccount {
		slug, err := accountSlug(ctx, rd, scope)
		if err != nil {
			return false, "", err
		}
		home := system.AccountDir(slug)
		apps := path.Join(home, accountAppsDir)
		name := path.Base(dir)
		own := under(dir, apps) || (path.Dir(dir) == home && !slices.Contains(accountKept, name) && !strings.HasPrefix(name, "."))
		return own, apps, nil
	}
	roots := []string{serverAppsDir}
	eng, err := engineSettings(ctx, rd)
	if err != nil {
		return false, "", err
	}
	if p := eng.Spec.DataPath; p != "" && p != serverAppsDir {
		roots = append([]string{p}, roots...)
	}
	return slices.ContainsFunc(roots, func(r string) bool { return under(dir, r) }), roots[0], nil
}

// overlaps reports whether two directories are one, or one holds the
// other.
func overlaps(a, b string) bool { return a == b || under(a, b) || under(b, a) }

// dataDirUser returns the name of another app or stack of the scope whose
// data directory is dir, is in it or holds it.
func dataDirUser(ctx context.Context, rd store.Reader, scope store.Scope, self store.ID, dir string) (string, bool, error) {
	apps, err := listAll(ctx, rd, AppKind, store.Query{Scope: &scope})
	if err != nil {
		return "", false, err
	}
	for _, a := range apps {
		if a.ID != self && !a.Deleted() && a.Spec.DataDir != "" && overlaps(dir, a.Spec.DataDir) {
			return a.Spec.Name, true, nil
		}
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{Scope: &scope})
	if err != nil {
		return "", false, err
	}
	for _, s := range stacks {
		if s.ID != self && !s.Deleted() && s.Spec.DataDir != "" && overlaps(dir, s.Spec.DataDir) {
			return s.Spec.Name, true, nil
		}
	}
	return "", false, nil
}

// checkNewDataDir holds a new app's or stack's data directory to one of
// its own, apart from every other app's and stack's, since deleting the
// app or stack removes it with everything in it.
func checkNewDataDir(ctx context.Context, rd store.Reader, scope store.Scope, self store.ID, dir string, isNew bool) error {
	if !isNew || dir == "" {
		return nil
	}
	own, root, err := ownDataDir(ctx, rd, scope, dir)
	if err != nil {
		return err
	}
	if !own {
		return i18n.Invalid(ErrDataDirPlace.New("path", dir, "root", root).At("spec.dataDir"))
	}
	name, used, err := dataDirUser(ctx, rd, scope, self, dir)
	if err != nil {
		return err
	}
	if used {
		return i18n.Invalid(ErrDataDirInUse.New("path", dir, "name", name).At("spec.dataDir"))
	}
	return nil
}

// removableDataDir reports whether deleting an app or a stack may remove
// its data directory with everything in it: one of its own, which no other
// app or stack uses. One accepted before that was checked is kept.
func removableDataDir(ctx context.Context, rd store.Reader, scope store.Scope, self store.ID, dir string) bool {
	if own, _, err := ownDataDir(ctx, rd, scope, dir); err != nil || !own {
		return false
	}
	_, used, err := dataDirUser(ctx, rd, scope, self, dir)
	return err == nil && !used
}

// checkHostPath holds a directory of the server an app mounts to what its
// owner may reach: an account's own directory, and for the server's apps,
// which its engine running as root mounts, what is below /srv/racksail or
// on a data disk, out of every account's directory, where an account could
// put a link to anywhere.
func checkHostPath(ctx context.Context, rd store.Reader, scope store.Scope, p string, readOnly bool) error {
	if !path.IsAbs(p) || path.Clean(p) != p {
		return ErrPathNotClean.New("path", p)
	}
	if readOnly && slices.Contains(readOnlyHostFiles, p) {
		return nil
	}
	if slices.Contains(engineSockets, p) {
		return nil
	}
	if under(p, system.RunDir) || p == system.RunDir {
		return ErrPathReserved.New("path", p)
	}
	if scope.Level == store.ScopeAccount {
		slug, err := accountSlug(ctx, rd, scope)
		if err != nil {
			return err
		}
		if !under(p, system.AccountDir(slug)) {
			return ErrPathOutsideAccount.New("path", p)
		}
		return nil
	}
	switch {
	case p == system.AccountsDir || under(p, system.AccountsDir):
		return ErrPathInAccount.New("path", p)
	case under(p, "/srv/racksail") || under(p, system.DataDisksDir):
		return nil
	}
	return ErrPathOutsideData.New("path", p)
}

// checkShare holds the share a server app's volume names to one of the
// server's file shares that is there, since the server's apps mount no
// account's data. An account's apps mount no shares at all: they run in
// the account's rootless Podman as the account's user, and a share's files
// are for the shares' group alone. It reads only what every resource has,
// its kind, scope and whether it is being deleted, never the share's
// settings, which are the shares module's own.
func checkShare(ctx context.Context, rd store.Reader, id store.ID) error {
	r, err := rd.Get(ctx, id)
	if err != nil || r.Kind != shareKind || r.Deleted() || r.Scope.Level != store.ScopeServer {
		return ErrNotAShare.New("share", string(id))
	}
	return nil
}

func field(path string, err error) i18n.FieldError {
	var e *i18n.Error
	if errors.As(err, &e) {
		return e.At(path)
	}
	return i18n.Field(path, i18n.ErrBadValue, "reason", err.Error())
}

func badValue(path, reason string, args ...any) i18n.FieldError {
	return i18n.Field(path, i18n.ErrBadValue, "reason", fmt.Sprintf(reason, args...))
}

// accepted reports whether a risk was accepted.
func accepted(risks []string, risk string) bool { return slices.Contains(risks, risk) }

func defaultApp(ctx context.Context, obj *store.Object[AppSpec, AppStatus]) error {
	s := &obj.Spec
	if s.Restart == "" {
		s.Restart = "unless-stopped"
	}
	if s.Network.Mode == "" {
		s.Network.Mode = NetworkBridge
	}
	applyUpdateDefaults(&s.Updates)
	for i := range s.Ports {
		if s.Ports[i].Protocol == "" {
			s.Ports[i].Protocol = "tcp"
		}
	}
	for i := range s.Volumes {
		if s.Volumes[i].Type == "" {
			s.Volumes[i].Type = VolumeData
		}
	}
	rd, _ := store.ReaderFrom(ctx)
	// The local port and the data directory chosen when the app was made
	// stay when new settings leave them out.
	if was, ok := store.Previous(ctx, obj); ok {
		if s.Web != nil && s.Web.LocalPort == 0 && was.Web != nil {
			s.Web.LocalPort = was.Web.LocalPort
		}
		if s.DataDir == "" {
			s.DataDir = was.DataDir
		}
	}
	if s.Web != nil {
		if s.Web.Scheme == "" {
			s.Web.Scheme = "http"
		}
		if s.Web.LocalPort == 0 && s.Network.Mode != NetworkHost && rd != nil {
			port, err := freeLocalPort(ctx, rd, obj.ID)
			if err != nil {
				return err
			}
			s.Web.LocalPort = port
		}
	}
	if s.DataDir == "" && s.Name != "" && (rd != nil || obj.Scope.Level == store.ScopeServer) {
		dir, err := defaultDataDir(ctx, rd, obj.Scope, s.Name)
		if err != nil {
			return err
		}
		s.DataDir = dir
	}
	return nil
}

func applyUpdateDefaults(u *AppUpdates) {
	if u.Policy == "" {
		u.Policy = UpdateNotify
	}
	if u.KeepImages == 0 {
		u.KeepImages = 2
	}
}

func validateApp(ctx context.Context, obj, old *store.Object[AppSpec, AppStatus]) error {
	s := obj.Spec
	rd, _ := store.ReaderFrom(ctx)
	server := obj.Scope.Level == store.ScopeServer
	var fields []i18n.FieldError
	if old != nil && old.Spec.Name != s.Name {
		fields = append(fields, badValue("spec.name", "an app's name can't change"))
	}
	if old != nil && old.Spec.DataDir != s.DataDir {
		fields = append(fields, badValue("spec.dataDir", "where an app keeps its data can't change"))
	}
	if _, err := system.ParseImageRef(s.Image); err != nil {
		fields = append(fields, ErrBadImage.New("image", s.Image).At("spec.image"))
	}
	fields = append(fields, checkEnv("spec.env", s.Env, s.SecretEnvNames)...)
	if s.SecretEnv == "" && len(s.SecretEnvNames) > 0 {
		fields = append(fields, badValue("spec.secretEnvNames", "secret variables are named without their values being set"))
	}
	fields = append(fields, checkPorts(s.Ports, s.Network.Mode, server)...)
	fields = append(fields, checkContainerLabels("spec.containerLabels", s.ContainerLabels)...)
	if s.DataDir == "" {
		fields = append(fields, i18n.Field("spec.dataDir", i18n.ErrRequired))
	} else if rd != nil {
		if err := checkDataDir(ctx, rd, obj.Scope, s.DataDir); err != nil {
			fields = append(fields, field("spec.dataDir", err))
		}
	}
	targets := map[string]bool{}
	names := map[string]bool{}
	for i, v := range s.Volumes {
		at := fmt.Sprintf("spec.volumes[%d]", i)
		if !path.IsAbs(v.Path) || path.Clean(v.Path) != v.Path || v.Path == "/" {
			fields = append(fields, badValue(at+".path", "use an absolute path in the container, such as /config"))
		} else if targets[v.Path] {
			fields = append(fields, badValue(at+".path", "another volume is mounted at %s", v.Path))
		}
		targets[v.Path] = true
		if v.Folder != "" {
			if v.Type != VolumeShare {
				fields = append(fields, badValue(at+".folder", "only a share volume mounts a folder of a share"))
			} else if err := checkShareFolder(v.Folder); err != nil {
				fields = append(fields, badValue(at+".folder", "name a folder in the share, such as Movies or Films/New"))
			}
		}
		switch v.Type {
		case VolumeData:
			if v.Name == "" {
				fields = append(fields, i18n.Field(at+".name", i18n.ErrRequired))
			} else if names[v.Name] {
				fields = append(fields, badValue(at+".name", "another data volume is called %s", v.Name))
			}
			names[v.Name] = true
		case VolumeShare:
			switch {
			case !server:
				fields = append(fields, ErrServerOnlyShares.New().At(at+".share"))
			case !v.Share.Valid():
				fields = append(fields, badValue(at+".share", "choose the share to mount"))
			case rd != nil:
				if err := checkShare(ctx, rd, v.Share); err != nil {
					fields = append(fields, field(at+".share", err))
				}
			}
		case VolumeHost:
			switch {
			case v.Source == "":
				fields = append(fields, i18n.Field(at+".source", i18n.ErrRequired))
			case slices.Contains(engineSockets, v.Source):
				fields = append(fields, badValue(at+".source", "give the app the engine's socket with dockerSocket"))
			case rd != nil:
				if err := checkHostPath(ctx, rd, obj.Scope, v.Source, v.ReadOnly); err != nil {
					fields = append(fields, field(at+".source", err))
				}
			}
		case VolumeTmpfs:
			if v.SizeMB < 0 {
				fields = append(fields, badValue(at+".sizeMB", "a size can't be negative"))
			}
		}
	}
	fields = append(fields, checkAppNetwork(ctx, rd, obj, server)...)
	if r := s.Resources; r.MemoryMB > 0 && r.MemoryReservationMB > r.MemoryMB {
		fields = append(fields, badValue("spec.resources.memoryReservationMB", "it can't be more than the memory the app may use"))
	}
	if h := s.HealthCheck; h != nil && !h.Disabled {
		if len(h.Command) > 0 && h.Shell != "" {
			fields = append(fields, badValue("spec.healthCheck", "give a command or a shell line, not both"))
		}
		if len(h.Command) == 0 && h.Shell == "" {
			fields = append(fields, badValue("spec.healthCheck", "give a command or a shell line that checks the app"))
		}
	}
	if w := s.Web; w != nil {
		if w.Publish && w.Access == "" {
			fields = append(fields, badValue("spec.web.access", "choose who may reach the interface: public or panel"))
		}
		if w.Host != "" && !domainPattern.MatchString(strings.ToLower(w.Host)) {
			fields = append(fields, badValue("spec.web.host", "use a host name such as media.example.com"))
		}
		if w.Path != "" && !strings.HasPrefix(w.Path, "/") {
			fields = append(fields, badValue("spec.web.path", "start it with /"))
		}
		if w.LocalPort != 0 && (w.LocalPort < firstLocalPort || w.LocalPort > lastLocalPort) && s.Network.Mode != NetworkHost {
			fields = append(fields, badValue("spec.web.localPort", "use a port from %d to %d", firstLocalPort, lastLocalPort))
		}
		if w.Publish && s.Network.Mode == NetworkNone {
			fields = append(fields, badValue("spec.web.publish", "an app without a network can't be reached"))
		}
	}
	if s.GPU && !server {
		fields = append(fields, ErrServerOnlyGPU.New().At("spec.gpu"))
	}
	for i, d := range s.Devices {
		at := fmt.Sprintf("spec.devices[%d]", i)
		switch {
		case !server:
			fields = append(fields, ErrServerOnlyDevices.New().At(at))
		case !devicePattern.MatchString(d):
			fields = append(fields, badValue(at, "%s isn't a device apps may use, such as /dev/ttyUSB0 or /dev/serial/by-id/...", d))
		}
	}
	if s.Privileged {
		switch {
		case !server:
			fields = append(fields, ErrServerOnlyPrivileged.New().At("spec.privileged"))
		case !accepted(s.AcceptRisks, RiskPrivileged):
			fields = append(fields, ErrRiskPrivileged.New("name", s.Name).At("spec.privileged"))
		}
	}
	if s.DockerSocket {
		switch {
		case !server:
			fields = append(fields, ErrServerOnlySocket.New().At("spec.dockerSocket"))
		case !accepted(s.AcceptRisks, RiskDockerSocket):
			fields = append(fields, ErrRiskDockerSocket.New("name", s.Name).At("spec.dockerSocket"))
		}
	}
	fields = append(fields, checkCapabilities("spec.capAdd", s.Name, s.CapAdd, s.AcceptRisks, server)...)
	for i, r := range s.AcceptRisks {
		if !slices.Contains(allRisks, r) {
			fields = append(fields, badValue(fmt.Sprintf("spec.acceptRisks[%d]", i), "use privileged, docker-socket or host-network"))
		}
	}
	if s.User != "" && !userPattern.MatchString(s.User) {
		fields = append(fields, badValue("spec.user", "use a user or user:group, by name or number"))
	}
	if s.Hostname != "" && !hostnamePattern.MatchString(s.Hostname) {
		fields = append(fields, badValue("spec.hostname", "use letters, digits and dashes"))
	}
	if s.WorkingDir != "" && !path.IsAbs(s.WorkingDir) {
		fields = append(fields, badValue("spec.workingDir", "use an absolute path"))
	}
	fields = append(fields, checkRegistry(s.Registry)...)
	if db := s.Database; db != nil {
		for _, name := range sortedNames(db.Env) {
			if !envNamePattern.MatchString(name) {
				fields = append(fields, badValue("spec.database.env", "%q isn't a variable's name", name))
			}
			if !slices.Contains(databaseFields, db.Env[name]) {
				fields = append(fields, badValue("spec.database.env."+name, "use host, port, database, username, password or url"))
			}
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	if rd == nil {
		return nil
	}
	if err := checkNamesAndPorts(ctx, rd, obj.ID, obj.Scope, s.Name, nil, usedPortsOfApp(obj.ID, obj.Scope, s)); err != nil {
		return err
	}
	return checkNewDataDir(ctx, rd, obj.Scope, obj.ID, s.DataDir, old == nil)
}

// checkEnv checks the names of variables.
func checkEnv(at string, env map[string]string, secretNames []string) []i18n.FieldError {
	var fields []i18n.FieldError
	for _, k := range sortedNames(env) {
		if !envNamePattern.MatchString(k) {
			fields = append(fields, badValue(at, "%q isn't a variable's name", k))
		}
		if strings.ContainsRune(env[k], 0) {
			fields = append(fields, badValue(at, "the value of %s holds a NUL byte", k))
		}
	}
	for i, k := range secretNames {
		if !envNamePattern.MatchString(k) {
			fields = append(fields, badValue(fmt.Sprintf("%sNames[%d]", strings.TrimSuffix(at, "env")+"secretEnv", i), "%q isn't a variable's name", k))
		}
	}
	return fields
}

func checkContainerLabels(at string, labels map[string]string) []i18n.FieldError {
	var fields []i18n.FieldError
	for _, k := range sortedNames(labels) {
		if !labelKeyPattern.MatchString(k) || strings.HasPrefix(k, "racksail.com/") {
			fields = append(fields, badValue(at, "%q can't be a label's name", k))
		}
	}
	return fields
}

// checkPorts checks an app's ports on their own, and holds an account's to
// the accounts' range.
func checkPorts(ports []AppPort, mode string, server bool) []i18n.FieldError {
	var fields []i18n.FieldError
	seen := map[string]bool{}
	for i, p := range ports {
		at := fmt.Sprintf("spec.ports[%d]", i)
		if mode == NetworkHost || mode == NetworkNone {
			fields = append(fields, badValue(at, "an app on the %s network publishes no ports; its own ports are the server's", mode))
			continue
		}
		var address netip.Addr
		if p.Address != "" {
			a, err := netip.ParseAddr(p.Address)
			if err != nil {
				fields = append(fields, badValue(at+".address", "%q isn't an address", p.Address))
			}
			address = a.Unmap()
		}
		reaches, bad := false, false
		for j, n := range p.From {
			network, err := netip.ParsePrefix(n)
			if err != nil {
				a, err := netip.ParseAddr(n)
				if err != nil {
					fields = append(fields, badValue(fmt.Sprintf("%s.from[%d]", at, j), "%q isn't a network such as 192.168.1.0/24", n))
					bad = true
					continue
				}
				network = netip.PrefixFrom(a, a.BitLen())
			}
			reaches = reaches || !address.IsValid() || network.Addr().Unmap().Is4() == address.Is4()
		}
		// Networks of one family reach no address of the other, so the
		// firewall would let nobody in.
		if p.Open && len(p.From) > 0 && !bad && address.IsValid() && !reaches {
			fields = append(fields, badValue(at+".from", "none of these networks can reach %s, which the port listens on", p.Address))
		}
		if !server && !accountPort(p.Host) {
			fields = append(fields, accountPortError(at+".host"))
		}
		key := fmt.Sprintf("%s %d/%s", p.Address, p.Host, p.Protocol)
		if seen[key] {
			fields = append(fields, badValue(at+".host", "the app publishes %d/%s twice", p.Host, p.Protocol))
		}
		seen[key] = true
	}
	return fields
}

// checkCapabilities holds added capabilities to names the kernel has, and
// those that give power over the server to the server's apps that accept
// the risk.
func checkCapabilities(at, name string, caps, risks []string, server bool) []i18n.FieldError {
	var fields []i18n.FieldError
	for i, c := range caps {
		at := fmt.Sprintf("%s[%d]", at, i)
		capability := strings.TrimPrefix(strings.ToUpper(c), "CAP_")
		switch {
		case !capPattern.MatchString(capability):
			fields = append(fields, badValue(at, "%q isn't a capability", c))
		case slices.Contains(riskyCapabilities, capability) && !server:
			fields = append(fields, ErrServerOnlyCapability.New("capability", capability).At(at))
		case slices.Contains(riskyCapabilities, capability) && !accepted(risks, RiskPrivileged):
			fields = append(fields, ErrRiskCapability.New("name", name, "capability", capability).At(at))
		}
	}
	return fields
}

// checkAppNetwork checks how an app reaches the network.
func checkAppNetwork(ctx context.Context, rd store.Reader, obj *store.Object[AppSpec, AppStatus], server bool) []i18n.FieldError {
	n := obj.Spec.Network
	var fields []i18n.FieldError
	switch n.Mode {
	case NetworkHost:
		switch {
		case !server:
			fields = append(fields, ErrServerOnlyHostNetwork.New().At("spec.network.mode"))
		case !accepted(obj.Spec.AcceptRisks, RiskHostNetwork):
			fields = append(fields, ErrRiskHostNetwork.New("name", obj.Spec.Name).At("spec.network.mode"))
		}
	case NetworkCustom:
		if !n.Network.Valid() {
			fields = append(fields, i18n.Field("spec.network.network", i18n.ErrRequired))
			break
		}
		if rd == nil {
			break
		}
		net, err := NetworkKind.Get(ctx, rd, n.Network)
		if err != nil || net.Deleted() || net.Scope != obj.Scope {
			fields = append(fields, ErrNetworkMissing.New("network", string(n.Network)).At("spec.network.network"))
			break
		}
		if w := obj.Spec.Web; w != nil && w.Publish && net.Spec.Driver != "bridge" {
			fields = append(fields, ErrWebUnreachable.New().At("spec.web.publish"))
		}
	}
	for _, a := range []struct{ at, addr string }{{"spec.network.ipv4", n.IPv4}, {"spec.network.ipv6", n.IPv6}} {
		if a.addr == "" {
			continue
		}
		if n.Mode != NetworkCustom {
			fields = append(fields, badValue(a.at, "only an app on a network of its own has a fixed address"))
			continue
		}
		if _, err := netip.ParseAddr(a.addr); err != nil {
			fields = append(fields, badValue(a.at, "%q isn't an address", a.addr))
		}
	}
	for i, d := range n.DNS {
		if _, err := netip.ParseAddr(d); err != nil {
			fields = append(fields, badValue(fmt.Sprintf("spec.network.dns[%d]", i), "%q isn't an address", d))
		}
	}
	for i, h := range n.ExtraHosts {
		name, addr, ok := strings.Cut(h, ":")
		if !ok || name == "" {
			fields = append(fields, badValue(fmt.Sprintf("spec.network.extraHosts[%d]", i), "use name:address"))
			continue
		}
		if _, err := netip.ParseAddr(strings.Trim(addr, "[]")); err != nil && addr != "host-gateway" {
			fields = append(fields, badValue(fmt.Sprintf("spec.network.extraHosts[%d]", i), "%q isn't an address", addr))
		}
	}
	for i, a := range n.Aliases {
		if !hostnamePattern.MatchString(a) {
			fields = append(fields, badValue(fmt.Sprintf("spec.network.aliases[%d]", i), "use letters, digits and dashes"))
		}
	}
	return fields
}

// usedPort is a port on the server a resource takes: an app or a stack,
// by its name, of a scope.
type usedPort struct {
	owner    store.ID
	scope    store.Scope
	name     string
	address  string
	port     uint16
	protocol string
}

func (p usedPort) clashes(q usedPort) bool {
	if p.port != q.port || p.protocol != q.protocol {
		return false
	}
	return p.address == q.address || everyAddress(p.address) || everyAddress(q.address)
}

// everyAddress reports whether a port published on an address is on every
// address of the server.
func everyAddress(a string) bool { return a == "" || a == "0.0.0.0" || a == "::" }

func usedPortsOfApp(id store.ID, scope store.Scope, s AppSpec) []usedPort {
	var out []usedPort
	if s.Network.Mode == NetworkBridge || s.Network.Mode == NetworkCustom {
		for _, p := range s.Ports {
			out = append(out, usedPort{owner: id, scope: scope, name: s.Name, address: p.Address, port: p.Host, protocol: p.Protocol})
		}
	}
	if s.Web != nil && s.Web.LocalPort != 0 {
		out = append(out, usedPort{owner: id, scope: scope, name: s.Name, address: "127.0.0.1", port: s.Web.LocalPort, protocol: "tcp"})
	}
	return out
}

func usedPortsOfStack(id store.ID, scope store.Scope, s StackSpec, p *Project) []usedPort {
	var out []usedPort
	if p != nil {
		for _, svc := range p.Services {
			for _, pt := range svc.Ports {
				out = append(out, usedPort{owner: id, scope: scope, name: s.Name, address: pt.HostIP, port: pt.Host, protocol: pt.Protocol})
			}
		}
	}
	for _, w := range s.Web {
		if w.LocalPort != 0 {
			out = append(out, usedPort{owner: id, scope: scope, name: s.Name, address: "127.0.0.1", port: w.LocalPort, protocol: "tcp"})
		}
	}
	return out
}

// allUsedPorts lists the ports every app and stack but one takes.
func allUsedPorts(ctx context.Context, rd store.Reader, except store.ID) ([]usedPort, error) {
	apps, err := listAll(ctx, rd, AppKind, store.Query{})
	if err != nil {
		return nil, err
	}
	var out []usedPort
	for _, a := range apps {
		if a.ID != except && !a.Deleted() {
			out = append(out, usedPortsOfApp(a.ID, a.Scope, a.Spec)...)
		}
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, st := range stacks {
		if st.ID == except || st.Deleted() {
			continue
		}
		p, _ := ParseCompose([]byte(st.Spec.Compose), stackVars(st.Spec))
		out = append(out, usedPortsOfStack(st.ID, st.Scope, st.Spec, p)...)
	}
	return out, nil
}

// UsedPorts implements modules.PortProvider: the ports apps and stacks
// publish on the server.
func (m *Module) UsedPorts(ctx context.Context, rd store.Reader) ([]int, error) {
	used, err := allUsedPorts(ctx, rd, "")
	if err != nil {
		return nil, err
	}
	var out []int
	for _, u := range used {
		if u.protocol == "tcp" {
			out = append(out, int(u.port))
		}
	}
	return out, nil
}

// freeLocalPort picks the lowest port of the web interfaces' range that
// nothing takes.
func freeLocalPort(ctx context.Context, rd store.Reader, self store.ID) (uint16, error) {
	used, err := allUsedPorts(ctx, rd, self)
	if err != nil {
		return 0, err
	}
	taken := map[uint16]bool{}
	for _, u := range used {
		if u.protocol == "tcp" {
			taken[u.port] = true
		}
	}
	for p := uint16(firstLocalPort); p <= lastLocalPort; p++ {
		if !taken[p] {
			return p, nil
		}
	}
	return 0, ErrNoLocalPort.New()
}

// freeLocalPorts picks n ports of the web interfaces' range that nothing
// takes, leaving out those given.
func freeLocalPorts(ctx context.Context, rd store.Reader, self store.ID, n int, keep []uint16) ([]uint16, error) {
	used, err := allUsedPorts(ctx, rd, self)
	if err != nil {
		return nil, err
	}
	taken := map[uint16]bool{}
	for _, u := range used {
		taken[u.port] = true
	}
	for _, p := range keep {
		taken[p] = true
	}
	var out []uint16
	for p := uint16(firstLocalPort); p <= lastLocalPort && len(out) < n; p++ {
		if !taken[p] {
			out = append(out, p)
			taken[p] = true
		}
	}
	if len(out) < n {
		return nil, ErrNoLocalPort.New()
	}
	return out, nil
}

// checkNamesAndPorts refuses an app or stack whose containers would be
// called as another's, and ports another publishes, or the edge serves one
// at, already. The port of an app or a stack of the same owner is said by
// its name; one of another owner, whose names aren't the owner's to know,
// isn't.
func checkNamesAndPorts(ctx context.Context, rd store.Reader, self store.ID, scope store.Scope, name string, services []string, ports []usedPort) error {
	containers := map[string]bool{name: true}
	for _, svc := range services {
		containers[name+"-"+svc] = true
	}
	apps, err := listAll(ctx, rd, AppKind, store.Query{Scope: &scope})
	if err != nil {
		return err
	}
	for _, a := range apps {
		if a.ID == self || a.Deleted() {
			continue
		}
		if containers[a.Spec.Name] {
			return ErrNameClash.New("name", name, "container", a.Spec.Name)
		}
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{Scope: &scope})
	if err != nil {
		return err
	}
	for _, st := range stacks {
		if st.ID == self || st.Deleted() {
			continue
		}
		if containers[st.Spec.Name] {
			return ErrNameClash.New("name", name, "container", st.Spec.Name)
		}
		if p, err := ParseCompose([]byte(st.Spec.Compose), stackVars(st.Spec)); err == nil {
			for _, svc := range p.Services {
				if containers[st.Spec.Name+"-"+svc.Name] {
					return ErrNameClash.New("name", name, "container", st.Spec.Name+"-"+svc.Name)
				}
			}
		}
	}
	used, err := allUsedPorts(ctx, rd, self)
	if err != nil {
		return err
	}
	for _, p := range ports {
		for _, u := range used {
			if !p.clashes(u) {
				continue
			}
			if u.scope == scope {
				return ErrPortTaken.New("port", p.port, "protocol", p.protocol, "name", u.name)
			}
			return ErrPortTakenElsewhere.New("port", p.port, "protocol", p.protocol)
		}
		// The edge serves apps at ports of the server too, on all of its
		// addresses.
		if p.protocol != "tcp" {
			continue
		}
		served, err := publishing.AtPort(ctx, rd, int(p.port))
		if err != nil {
			return err
		}
		if len(served) > 0 {
			return ErrPortTakenElsewhere.New("port", p.port, "protocol", p.protocol)
		}
	}
	return nil
}

func defaultStack(ctx context.Context, obj *store.Object[StackSpec, StackStatus]) error {
	s := &obj.Spec
	applyUpdateDefaults(&s.Updates)
	rd, _ := store.ReaderFrom(ctx)
	// A web interface keeps the local port chosen for it, and the stack its
	// data directory, when new settings leave them out.
	if was, ok := store.Previous(ctx, obj); ok {
		for i := range s.Web {
			for _, w := range was.Web {
				if s.Web[i].LocalPort == 0 && w.Service == s.Web[i].Service && w.Port == s.Web[i].Port {
					s.Web[i].LocalPort = w.LocalPort
				}
			}
		}
		if s.DataDir == "" {
			s.DataDir = was.DataDir
		}
	}
	var keep []uint16
	for i := range s.Web {
		if s.Web[i].Scheme == "" {
			s.Web[i].Scheme = "http"
		}
		if s.Web[i].LocalPort != 0 {
			keep = append(keep, s.Web[i].LocalPort)
		}
	}
	for i := range s.Openings {
		if s.Openings[i].Protocol == "" {
			s.Openings[i].Protocol = "tcp"
		}
	}
	if rd != nil {
		missing := 0
		for _, w := range s.Web {
			if w.LocalPort == 0 {
				missing++
			}
		}
		if missing > 0 {
			ports, err := freeLocalPorts(ctx, rd, obj.ID, missing, keep)
			if err != nil {
				return err
			}
			for i := range s.Web {
				if s.Web[i].LocalPort == 0 {
					s.Web[i].LocalPort, ports = ports[0], ports[1:]
				}
			}
		}
	}
	if s.DataDir == "" && s.Name != "" && (rd != nil || obj.Scope.Level == store.ScopeServer) {
		dir, err := defaultDataDir(ctx, rd, obj.Scope, s.Name)
		if err != nil {
			return err
		}
		s.DataDir = dir
	}
	return nil
}

// stackVars are the variables a stack's compose file is read with, its
// secret ones as names with placeholders, for validation, which never sees
// secret values.
// checkRegistry checks the login of a private registry.
func checkRegistry(r *RegistryLogin) []i18n.FieldError {
	if r == nil {
		return nil
	}
	var fields []i18n.FieldError
	if r.Server == "" || strings.ContainsAny(r.Server, "/ ") {
		fields = append(fields, badValue("spec.registry.server", "use the registry's host, such as ghcr.io"))
	}
	if r.Username == "" {
		fields = append(fields, i18n.Field("spec.registry.username", i18n.ErrRequired))
	}
	return fields
}

func stackVars(s StackSpec) map[string]string {
	vars := make(map[string]string, len(s.Env)+len(s.SecretEnvNames))
	for _, n := range s.SecretEnvNames {
		vars[n] = "secret"
	}
	for k, v := range s.Env {
		vars[k] = v
	}
	return vars
}

func validateStack(ctx context.Context, obj, old *store.Object[StackSpec, StackStatus]) error {
	s := obj.Spec
	rd, _ := store.ReaderFrom(ctx)
	server := obj.Scope.Level == store.ScopeServer
	var fields []i18n.FieldError
	if old != nil && old.Spec.Name != s.Name {
		fields = append(fields, badValue("spec.name", "a stack's name can't change"))
	}
	if old != nil && old.Spec.DataDir != s.DataDir {
		fields = append(fields, badValue("spec.dataDir", "where a stack keeps its data can't change"))
	}
	fields = append(fields, checkEnv("spec.env", s.Env, s.SecretEnvNames)...)
	if s.SecretEnv == "" && len(s.SecretEnvNames) > 0 {
		fields = append(fields, badValue("spec.secretEnvNames", "secret variables are named without their values being set"))
	}
	fields = append(fields, checkRegistry(s.Registry)...)
	if s.DataDir == "" {
		fields = append(fields, i18n.Field("spec.dataDir", i18n.ErrRequired))
	} else if rd != nil {
		if err := checkDataDir(ctx, rd, obj.Scope, s.DataDir); err != nil {
			fields = append(fields, field("spec.dataDir", err))
		}
	}
	p, err := ParseCompose([]byte(s.Compose), stackVars(s))
	if err != nil {
		fields = append(fields, ErrComposeInvalid.New("reason", err.Error()).At("spec.compose"))
		return i18n.Invalid(fields...)
	}
	fields = append(fields, checkProject(ctx, rd, obj.Scope, s, p, server)...)
	for i, w := range s.Web {
		at := fmt.Sprintf("spec.web[%d]", i)
		svc, ok := p.Service(w.Service)
		switch {
		case !ok:
			fields = append(fields, badValue(at+".service", "the compose file has no service %s", w.Service))
		case svc.NetworkMode == "none":
			fields = append(fields, badValue(at+".service", "the service %s has no network, so it can't be reached", w.Service))
		case w.Publish && w.Access == "":
			fields = append(fields, badValue(at+".access", "choose who may reach the interface: public or panel"))
		case w.Host != "" && !domainPattern.MatchString(strings.ToLower(w.Host)):
			fields = append(fields, badValue(at+".host", "use a host name such as cloud.example.com"))
		case w.LocalPort != 0 && (w.LocalPort < firstLocalPort || w.LocalPort > lastLocalPort):
			fields = append(fields, badValue(at+".localPort", "use a port from %d to %d", firstLocalPort, lastLocalPort))
		}
		if ok && w.Publish && svc.NetworkMode != "host" {
			for _, att := range svc.Networks {
				if n := projectNetwork(p, att.Network); n != nil && n.Driver != "bridge" && len(svc.Networks) == 1 {
					fields = append(fields, ErrWebUnreachable.New().At(at+".publish"))
				}
			}
		}
	}
	for i, o := range s.Openings {
		at := fmt.Sprintf("spec.openings[%d]", i)
		published := false
		for _, svc := range p.Services {
			for _, pt := range svc.Ports {
				if pt.Host == o.Port && pt.Protocol == o.Protocol {
					published = true
				}
			}
		}
		if !published {
			fields = append(fields, badValue(at+".port", "no service publishes %d/%s", o.Port, o.Protocol))
		}
		for j, n := range o.From {
			if _, err := netip.ParsePrefix(n); err != nil {
				if _, err := netip.ParseAddr(n); err != nil {
					fields = append(fields, badValue(fmt.Sprintf("%s.from[%d]", at, j), "%q isn't a network such as 192.168.1.0/24", n))
				}
			}
		}
	}
	for svc, d := range s.Digests {
		if _, ok := p.Service(svc); !ok {
			fields = append(fields, badValue("spec.digests", "the compose file has no service %s", svc))
		}
		if !digestPattern.MatchString(d) {
			fields = append(fields, badValue("spec.digests", "%q isn't a sha256 digest", d))
		}
	}
	for i, r := range s.AcceptRisks {
		if !slices.Contains(allRisks, r) {
			fields = append(fields, badValue(fmt.Sprintf("spec.acceptRisks[%d]", i), "use privileged, docker-socket or host-network"))
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	if rd == nil {
		return nil
	}
	var services []string
	for _, svc := range p.Services {
		services = append(services, svc.Name)
	}
	if err := checkNamesAndPorts(ctx, rd, obj.ID, obj.Scope, s.Name, services, usedPortsOfStack(obj.ID, obj.Scope, s, p)); err != nil {
		return err
	}
	if err := checkNewDataDir(ctx, rd, obj.Scope, obj.ID, s.DataDir, old == nil); err != nil {
		return err
	}
	return checkExternalNetworks(ctx, rd, obj.Scope, p)
}

func projectNetwork(p *Project, name string) *ComposeNetwork {
	for i := range p.Networks {
		if p.Networks[i].Name == name {
			return &p.Networks[i]
		}
	}
	return nil
}

// checkProject holds a compose file's services to what the stack's owner
// may run, and to the risks the person accepted.
func checkProject(ctx context.Context, rd store.Reader, scope store.Scope, s StackSpec, p *Project, server bool) []i18n.FieldError {
	var fields []i18n.FieldError
	at := "spec.compose"
	for _, svc := range p.Services {
		if svc.Privileged || svc.HostPID {
			switch {
			case !server:
				fields = append(fields, ErrServerOnlyPrivileged.New().At(at))
			case !accepted(s.AcceptRisks, RiskPrivileged):
				fields = append(fields, ErrRiskPrivileged.New("name", svc.Name).At(at))
			}
		}
		if svc.NetworkMode == "host" {
			switch {
			case !server:
				fields = append(fields, ErrServerOnlyHostNetwork.New().At(at))
			case !accepted(s.AcceptRisks, RiskHostNetwork):
				fields = append(fields, ErrRiskHostNetwork.New("name", svc.Name).At(at))
			}
		}
		fields = append(fields, checkCapabilities(at, svc.Name, svc.CapAdd, s.AcceptRisks, server)...)
		for _, pt := range svc.Ports {
			if !server && !accountPort(pt.Host) {
				fields = append(fields, accountPortError(at))
				break
			}
		}
		for _, d := range svc.Devices {
			switch {
			case !server:
				fields = append(fields, ErrServerOnlyDevices.New().At(at))
			case !devicePattern.MatchString(d):
				fields = append(fields, badValue(at, "%s of %s isn't a device apps may use", d, svc.Name))
			}
		}
		for _, m := range svc.Mounts {
			if m.Type != MountBind || !path.IsAbs(m.Source) {
				continue
			}
			if slices.Contains(engineSockets, m.Source) {
				switch {
				case !server:
					fields = append(fields, ErrServerOnlySocket.New().At(at))
				case !accepted(s.AcceptRisks, RiskDockerSocket):
					fields = append(fields, ErrRiskDockerSocket.New("name", svc.Name).At(at))
				}
				continue
			}
			if rd != nil {
				if err := checkHostPath(ctx, rd, scope, m.Source, m.ReadOnly); err != nil {
					fields = append(fields, field(at, err))
				}
			}
		}
		fields = append(fields, checkContainerLabels(at, svc.Labels)...)
	}
	for _, n := range p.Networks {
		if n.Driver != "bridge" && !server {
			fields = append(fields, ErrServerOnlyLAN.New().At(at))
		}
		if n.Driver != "bridge" && n.External == "" && n.Options["parent"] != "" && !ifacePattern.MatchString(n.Options["parent"]) {
			fields = append(fields, badValue(at, "the parent interface %q of the network %s isn't an interface's name", n.Options["parent"], n.Name))
		}
	}
	return fields
}

// checkExternalNetworks refuses external networks that aren't the owner's
// container networks.
func checkExternalNetworks(ctx context.Context, rd store.Reader, scope store.Scope, p *Project) error {
	var names []string
	for _, n := range p.Networks {
		if n.External != "" {
			names = append(names, n.External)
		}
	}
	if len(names) == 0 {
		return nil
	}
	nets, err := listAll(ctx, rd, NetworkKind, store.Query{Scope: &scope})
	if err != nil {
		return err
	}
	for _, name := range names {
		if name == defaultNetworkName || slices.ContainsFunc(nets, func(n *store.Object[NetworkSpec, NetworkStatus]) bool { return n.Spec.Name == name && !n.Deleted() }) {
			continue
		}
		return i18n.Invalid(ErrNetworkMissing.New("network", name).At("spec.compose"))
	}
	return nil
}

func defaultNetwork(ctx context.Context, obj *store.Object[NetworkSpec, NetworkStatus]) error {
	s := &obj.Spec
	if s.Driver == "" {
		s.Driver = "bridge"
	}
	if s.Mode == "" {
		switch s.Driver {
		case "macvlan":
			s.Mode = "bridge"
		case "ipvlan":
			s.Mode = "l2"
		}
	}
	return nil
}

func validateNetwork(ctx context.Context, obj, old *store.Object[NetworkSpec, NetworkStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if old != nil && (old.Spec.Name != s.Name || old.Spec.Driver != s.Driver) {
		fields = append(fields, badValue("spec.name", "a network's name and driver can't change; make a new network"))
	}
	if s.Name == defaultNetworkName {
		fields = append(fields, badValue("spec.name", "%s is the default network's name", defaultNetworkName))
	}
	if s.Driver != "bridge" && obj.Scope.Level != store.ScopeServer {
		fields = append(fields, ErrServerOnlyLAN.New().At("spec.driver"))
	}
	switch {
	case s.Driver == "macvlan" && s.Mode != "" && s.Mode != "bridge":
		fields = append(fields, badValue("spec.mode", "macvlan networks use the bridge mode"))
	case s.Driver == "ipvlan" && s.Mode != "" && s.Mode != "l2" && s.Mode != "l3":
		fields = append(fields, badValue("spec.mode", "ipvlan networks use l2 or l3"))
	case s.Driver == "bridge" && s.Mode != "":
		fields = append(fields, badValue("spec.mode", "a bridge network has no mode"))
	}
	if s.Driver != "bridge" && s.Subnet == "" {
		fields = append(fields, badValue("spec.subnet", "a LAN network needs the LAN's range, such as 192.168.1.0/24"))
	}
	if s.Parent != "" && (s.Driver == "bridge" || !ifacePattern.MatchString(s.Parent)) {
		fields = append(fields, badValue("spec.parent", "only a LAN network sits on an interface, named as the server names it"))
	}
	spec := networkSpec(s, "", s.Name)
	if err := spec.Validate(); err != nil {
		fields = append(fields, badValue("spec.subnet", "%s", err.Error()))
	}
	if s.IPv6 && s.Subnet6 == "" {
		fields = append(fields, badValue("spec.subnet6", "a network with IPv6 needs its IPv6 range"))
	}
	if !s.IPv6 && (s.Subnet6 != "" || s.Gateway6 != "") {
		fields = append(fields, badValue("spec.ipv6", "turn IPv6 on to give the network an IPv6 range"))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

func applyEngineDefaults(s *EngineSpec) {
	if s.Runtime == "" {
		s.Runtime = system.RuntimeDocker
	}
	if s.LogMaxSizeMB == 0 {
		s.LogMaxSizeMB = 10
	}
	if s.LogMaxFiles == 0 {
		s.LogMaxFiles = 3
	}
	if s.UpdateCheckHours == 0 && !s.NoUpdateChecks {
		s.UpdateCheckHours = 12
	}
	if s.UpdateWindow == "" {
		s.UpdateWindow = "03:00-05:00"
	}
}

func defaultEngine(ctx context.Context, obj *store.Object[EngineSpec, EngineStatus]) error {
	applyEngineDefaults(&obj.Spec)
	return nil
}

func validateEngine(ctx context.Context, obj, old *store.Object[EngineSpec, EngineStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	if s.IPv6 && s.IPv6Subnet == "" {
		fields = append(fields, badValue("spec.ipv6Subnet", "the default network needs an IPv6 range for IPv6"))
	}
	for _, sub := range []struct{ at, value string }{{"spec.ipv6Subnet", s.IPv6Subnet}, {"spec.defaultSubnet", s.DefaultSubnet}} {
		if sub.value == "" {
			continue
		}
		if _, err := netip.ParsePrefix(sub.value); err != nil {
			fields = append(fields, badValue(sub.at, "%q isn't a range such as 172.30.0.0/16", sub.value))
		}
	}
	for i, m := range s.RegistryMirrors {
		u, err := url.Parse(m)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			fields = append(fields, badValue(fmt.Sprintf("spec.registryMirrors[%d]", i), "use an https address"))
		}
	}
	if from, to, ok := strings.Cut(s.UpdateWindow, "-"); ok && from == to {
		fields = append(fields, badValue("spec.updateWindow", "the window must end at another time than it starts"))
	}
	if s.DataPath != "" && !under(s.DataPath, system.DataDisksDir) && !under(s.DataPath, "/srv/racksail") {
		fields = append(fields, badValue("spec.dataPath", "it must be on a data disk under /mnt/racksail or below /srv/racksail"))
	}
	// The storage module keeps a volume where it was made when it is asked
	// for again, so another pool would be a setting the data never follows.
	if old != nil && old.Spec.DataPool != "" && s.DataPool != "" && s.DataPool != old.Spec.DataPool {
		fields = append(fields, ErrDataPoolSet.New().At("spec.dataPool"))
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	rd, ok := store.ReaderFrom(ctx)
	if !ok {
		return nil
	}
	// The server's apps, stacks and networks run in the engine the settings
	// named before, or in Docker Engine while there were none, and they
	// can't move to another.
	current := EngineSpec{}
	if old != nil {
		current = old.Spec
	}
	applyEngineDefaults(&current)
	wanted := s
	applyEngineDefaults(&wanted)
	if wanted.Runtime != current.Runtime {
		used, err := serverInUse(ctx, rd)
		if err != nil {
			return err
		}
		if used {
			return i18n.Invalid(ErrRuntimeInUse.New("runtime", runtimeName(current.Runtime)).At("spec.runtime"))
		}
	}
	server := store.ServerScope()
	apps, err := listAll(ctx, rd, AppKind, store.Query{Scope: &server})
	if err != nil {
		return err
	}
	stacks, err := listAll(ctx, rd, StackKind, store.Query{Scope: &server})
	if err != nil {
		return err
	}
	if old != nil && old.Spec.DataPath != "" && old.Spec.DataPath != s.DataPath {
		for _, a := range apps {
			if under(a.Spec.DataDir, old.Spec.DataPath) {
				return i18n.Invalid(ErrDataPathInUse.New("path", old.Spec.DataPath).At("spec.dataPool"))
			}
		}
		for _, st := range stacks {
			if under(st.Spec.DataDir, old.Spec.DataPath) {
				return i18n.Invalid(ErrDataPathInUse.New("path", old.Spec.DataPath).At("spec.dataPool"))
			}
		}
	}
	return nil
}

// runtimeName is an engine's name for people.
func runtimeName(runtime string) string {
	if runtime == system.RuntimePodman {
		return "Podman"
	}
	return "Docker Engine"
}

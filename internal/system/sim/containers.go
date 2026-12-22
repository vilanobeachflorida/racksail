package sim

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The simulated server's container engines answer like Docker Engine and
// Podman would: images pulled from a registry whose digests change when
// PublishImage says a new version is out, containers that start, stop and
// restart by their policies, networks, logs, statistics and a small shell
// for exec. An engine only answers while it would run: Docker while
// docker.service is active, Podman as root while podman.socket is, and an
// account's rootless Podman while EnableRootless left it on.
//
// Containers outlive their engines as they do on a real server: Docker
// Engine stops its containers with it unless its daemon.json has
// live-restore, Podman runs them without a daemon, and only a reboot, or an
// account's Podman being turned off, stops them all. When an engine starts
// again, it starts what its restart policies say: Docker those that are
// always restarted, unless-stopped ones nobody stopped and on-failure ones
// it stopped itself; Podman, through podman-restart.service, those that
// are always or unless-stopped.

// simEngine is one engine's state.
type simEngine struct {
	Images     map[string]*simEngineImage   `json:"images"`
	Containers map[string]*simContainer     `json:"containers"`
	Networks   map[string]*simEngineNetwork `json:"networks"`
	// Boot is when the engine last started; containers whose restart
	// policy says so start again when it does.
	Boot time.Time `json:"boot,omitzero"`
}

type simEngineImage struct {
	ID          string    `json:"id"`
	RepoTags    []string  `json:"repoTags,omitempty"`
	RepoDigests []string  `json:"repoDigests,omitempty"`
	Size        int64     `json:"size"`
	Created     time.Time `json:"created"`
}

type simContainer struct {
	ID         string                            `json:"id"`
	Spec       system.ContainerSpec              `json:"spec"`
	ImageID    string                            `json:"imageId"`
	State      string                            `json:"state"`
	StartedAt  time.Time                         `json:"startedAt,omitzero"`
	FinishedAt time.Time                         `json:"finishedAt,omitzero"`
	ExitCode   int                               `json:"exitCode,omitempty"`
	Restarts   int                               `json:"restarts,omitempty"`
	Stopped    bool                              `json:"stopped,omitempty"`
	Networks   map[string]system.NetworkEndpoint `json:"networks,omitempty"`
	Logs       []system.LogLine                  `json:"logs,omitempty"`
	// Logged is when the running container last wrote a line, and Written
	// how many lines it wrote, the last of them those Logs keeps.
	Logged  time.Time `json:"logged,omitzero"`
	Written int       `json:"written,omitempty"`
	// Downed says the container was running when its engine or the
	// server went down, which on-failure policies start again.
	Downed bool `json:"downed,omitempty"`
	// Unhealthy makes the health check fail until the container starts
	// again.
	Unhealthy bool `json:"unhealthy,omitempty"`
}

// simCrash is how a container's program dies as it starts, as CrashLoop
// says: what it says and the code it ends with.
type simCrash struct {
	Code int    `json:"code"`
	Line string `json:"line,omitempty"`
}

type simEngineNetwork struct {
	system.NetworkInfo
	// Next is the last host number given out on the network.
	Next int `json:"next"`
}

// maxContainerLogs bounds what a simulated container keeps of its output.
const maxContainerLogs = 2000

// The images every simulated registry has, by repository and tag, are
// all of them: any name pulls. PublishImage moves a tag to a new digest.
// Each is a multi-arch image: the registry answers the digest of its list
// for the tag, and the image for the server's platform has a digest of its
// own, platformDigest.
func (m *Machine) registryDigest(repoTag string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s#%d", repoTag, m.registry[repoTag]))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// platformDigest is the digest of the platform's image of a list.
func platformDigest(list string) string {
	sum := sha256.Sum256([]byte(list + " linux"))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// PublishImage simulates the publisher of an image releasing a new version
// under the reference's tag, and returns the tag's new digest.
func (m *Machine) PublishImage(ref string) (string, error) {
	r, err := system.ParseImageRef(ref)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.registry[r.Tagged()]++
	m.changed()
	return m.registryDigest(r.Tagged()), nil
}

// RegistryDigest returns the digest the simulated registry answers for an
// image's tag.
func (m *Machine) RegistryDigest(ref string) (string, error) {
	r, err := system.ParseImageRef(ref)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.registryDigest(r.Tagged()), nil
}

// ContainerState returns how a simulated engine's container is, for tests.
func (m *Machine) ContainerState(e system.EngineRef, name string) (system.ContainerInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	eng := m.engines[e.String()]
	if eng == nil {
		return system.ContainerInfo{}, false
	}
	c, ok := eng.Containers[name]
	if !ok {
		return system.ContainerInfo{}, false
	}
	return m.containerInfo(e, eng, c), true
}

// CrashContainer stops a running container as though its program died
// with code, without its engine starting it again, so tests can exercise
// what notices crashes. It reports whether the container was running.
func (m *Machine) CrashContainer(e system.EngineRef, name string, code int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	eng := m.engines[e.String()]
	if eng == nil {
		return false
	}
	c, ok := eng.Containers[name]
	if !ok || c.State != "running" {
		return false
	}
	c.State, c.FinishedAt, c.ExitCode = "exited", m.now(), code
	c.write(c.FinishedAt, "stderr", fmt.Sprintf("exited with code %d", code))
	m.changed()
	return true
}

// CrashLoop makes the program of an engine's container called name, there
// already or made later, die with code as soon as it runs, saying line,
// until FixCrash, as a program that can't start does: the engine starts
// the container again whenever its restart policy says so, and it dies
// again. Each time something looks at the container stands in for the
// seconds between one crash and the next, so a test sees the loop go round
// without waiting for it. Its health check never passes meanwhile.
func (m *Machine) CrashLoop(e system.EngineRef, name string, code int, line string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.crashes == nil {
		m.crashes = map[string]*simCrash{}
	}
	m.crashes[e.String()+"/"+name] = &simCrash{Code: code, Line: line}
	m.changed()
}

// FixCrash lets the program of an engine's container called name run from
// its next start on, as fixing what made it crash does.
func (m *Machine) FixCrash(e system.EngineRef, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.crashes, e.String()+"/"+name)
	m.changed()
}

// crashOf is how a container's program dies as it starts, if it does. The
// caller holds m.mu.
func (m *Machine) crashOf(e system.EngineRef, c *simContainer) *simCrash {
	return m.crashes[e.String()+"/"+c.Spec.Name]
}

// crashLoop moves a container on as the time since it was last looked at
// would have: an engine starts again a container it was restarting, and
// a program that crashes as it starts dies, which the container's
// restart policy has the engine start it again for, Podman at once and
// Docker after a pause in which the container is restarting. The caller
// holds m.mu.
func (m *Machine) crashLoop(e system.EngineRef, eng *simEngine, c *simContainer) {
	crash := m.crashOf(e, c)
	switch {
	case c.State == "restarting" && !c.Stopped:
		m.startContainer(eng, c)
	case c.State == "running" && crash != nil:
		now := m.now()
		if crash.Line != "" {
			c.write(now, "stderr", crash.Line)
		}
		c.State, c.FinishedAt, c.ExitCode = "exited", now, crash.Code
		if !restartsOnExit(c) {
			return
		}
		c.Restarts++
		if e.Runtime == system.RuntimeDocker {
			c.State = "restarting"
			return
		}
		m.startContainer(eng, c)
	}
}

// restartsOnExit reports whether an engine starts again a container whose
// program ended on its own.
func restartsOnExit(c *simContainer) bool {
	switch c.Spec.Restart {
	case "always", "unless-stopped":
		return true
	case "on-failure":
		return c.ExitCode != 0 && (c.Spec.MaxRetries == 0 || c.Restarts < c.Spec.MaxRetries)
	}
	return false
}

// FailHealthCheck makes a running container's health check fail until it
// starts again. It reports whether the container runs with a check.
func (m *Machine) FailHealthCheck(e system.EngineRef, name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	eng := m.engines[e.String()]
	if eng == nil {
		return false
	}
	c, ok := eng.Containers[name]
	if !ok || c.State != "running" || c.Spec.Health == nil {
		return false
	}
	c.Unhealthy = true
	m.changed()
	return true
}

// ContainerSpecOf returns what a simulated container was created with, for
// tests that check its variables and mounts, as the container sees them: a
// pin it mounts gives the path of what the pin holds.
func (m *Machine) ContainerSpecOf(e system.EngineRef, name string) (system.ContainerSpec, bool) {
	spec, ok := m.CreatedContainerSpec(e, name)
	if !ok {
		return spec, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	spec.Mounts = slices.Clone(spec.Mounts)
	for i, mnt := range spec.Mounts {
		if src, pinned := m.pinnedSource(mnt.Source); pinned && mnt.Type == "bind" {
			spec.Mounts[i].Source = src
		}
	}
	return spec, true
}

// CreatedContainerSpec returns what a simulated container was created with,
// its pins as they are.
func (m *Machine) CreatedContainerSpec(e system.EngineRef, name string) (system.ContainerSpec, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	eng := m.engines[e.String()]
	if eng == nil {
		return system.ContainerSpec{}, false
	}
	c, ok := eng.Containers[name]
	if !ok {
		return system.ContainerSpec{}, false
	}
	return c.Spec, true
}

// socketUp reports whether a path is the socket of an engine that runs.
// The caller holds m.mu.
func (m *Machine) socketUp(p string) bool {
	for _, e := range []system.EngineRef{{Runtime: system.RuntimeDocker}, {Runtime: system.RuntimePodman}} {
		if _, up := m.engineUp(e); up && e.Socket() == p {
			return true
		}
	}
	return false
}

// engineUp reports whether an engine would answer. The caller holds m.mu.
func (m *Machine) engineUp(e system.EngineRef) (time.Time, bool) {
	if _, ok := m.packages["podman"]; e.Runtime == system.RuntimePodman && !ok {
		return time.Time{}, false
	}
	switch {
	case e.User != "":
		since, ok := m.rootless[e.User]
		return since, ok
	case e.Runtime == system.RuntimeDocker:
		if _, ok := m.packages["docker.io"]; !ok {
			return time.Time{}, false
		}
		st := m.unitState("docker.service")
		return st.ActiveSince, st.Active()
	}
	for _, u := range []string{"podman.socket", "podman.service"} {
		if st := m.unitState(u); st.Active() {
			return st.ActiveSince, true
		}
	}
	return time.Time{}, false
}

// engineSocket checks the way to an engine's socket as the server's
// backend does before it connects: nothing on it is a link, every
// directory on it belongs to root or to the engine's own user and nobody
// else may write in it, and the socket belongs to the engine's user. An
// account's socket is where its user's systemd made it, and while it isn't
// there the engine doesn't answer; the server's engines' sockets come and
// go with their units, which engineUp tells, so only what was put in their
// place is looked at. Whoever listens runs as the engine's user, root for
// the server's engines, which is what the kernel would tell the backend.
// The caller holds m.mu.
func (m *Machine) engineSocket(e system.EngineRef) error {
	socket, owner := e.Socket(), e.Owner()
	var steps []string
	for dir := path.Dir(socket); dir != "/"; dir = path.Dir(dir) {
		steps = append([]string{dir}, steps...)
	}
	for _, p := range append(steps, socket) {
		n, ok := m.files[p]
		switch {
		case !ok && e.Rootless():
			return fmt.Errorf("%s: %w", e, system.ErrEngineStopped)
		case !ok:
			continue
		}
		if err := system.CheckSocketStep(p, n.mode, n.uid, 0, owner, p == socket); err != nil {
			return fmt.Errorf("%s: %w", e, err)
		}
	}
	return nil
}

// makeRuntimeDir makes an account's runtime directory as logind does once
// its user lingers, and the socket its user's systemd listens on there for
// Podman, unless something is in their place. It reports whether anything
// was made. The caller holds m.mu.
func (m *Machine) makeRuntimeDir(u *system.User) bool {
	socket := system.EngineRef{Runtime: system.RuntimePodman, User: u.Name, UID: u.UID}.Socket()
	now := m.now()
	made := false
	for _, n := range []struct {
		path string
		node node
	}{
		{"/run/user", node{mode: fs.ModeDir | 0o755}},
		{path.Dir(path.Dir(socket)), node{mode: fs.ModeDir | 0o700, uid: u.UID, gid: u.GID}},
		{path.Dir(socket), node{mode: fs.ModeDir | 0o755, uid: u.UID, gid: u.GID}},
		{socket, node{mode: fs.ModeSocket | 0o660, uid: u.UID, gid: u.GID}},
	} {
		if _, ok := m.files[n.path]; ok {
			continue
		}
		made = true
		n.node.modTime = now
		m.files[n.path] = &n.node
	}
	return made
}

// engine returns an engine that answers, starting what its restart
// policies say to once it has started again. The caller holds m.mu.
func (m *Machine) engine(e system.EngineRef) (*simEngine, error) {
	if err := e.Reachable(); err != nil {
		return nil, err
	}
	if err := m.engineSocket(e); err != nil {
		return nil, err
	}
	since, up := m.engineUp(e)
	if !up {
		return nil, fmt.Errorf("%s: %w", e, system.ErrEngineStopped)
	}
	key := e.String()
	eng := m.engines[key]
	if eng == nil {
		eng = &simEngine{Images: map[string]*simEngineImage{}, Containers: map[string]*simContainer{}, Networks: map[string]*simEngineNetwork{}, Boot: since}
		m.engines[key] = eng
	}
	if since.After(eng.Boot) {
		eng.Boot = since
		for _, name := range sortedContainers(eng) {
			c := eng.Containers[name]
			if c.State != "exited" || !restartsWithEngine(e, c) {
				continue
			}
			if err := m.bindSources(e, c.Spec); err != nil {
				unit, ident := "docker.service", "dockerd"
				if e.Runtime == system.RuntimePodman {
					unit, ident = "podman-restart.service", "podman"
				}
				if e.Rootless() {
					unit = ""
				}
				m.logLocked(unit, ident, 0, system.PriorityError, fmt.Sprintf("failed to start container %s: %v", name, err))
				continue
			}
			m.startContainer(eng, c)
		}
	}
	return eng, nil
}

// bindSources checks that what a container's bind mounts name is there, as
// an engine does each time it starts the container: a pin taken away since,
// as at boot before the agent pins it again, stops the start. The caller
// holds m.mu.
func (m *Machine) bindSources(e system.EngineRef, spec system.ContainerSpec) error {
	for _, mnt := range spec.Mounts {
		if mnt.Type != "bind" {
			continue
		}
		n, ok := m.files[mnt.Source]
		if !ok && m.socketUp(mnt.Source) {
			// An engine's socket is there while the engine runs.
			continue
		}
		if !ok {
			return fmt.Errorf("bind source path %s doesn't exist: %w", mnt.Source, system.ErrInvalid)
		}
		if e.Rootless() && !n.mode.IsDir() && !n.mode.IsRegular() {
			return invalid("%s can't be mounted", mnt.Source)
		}
	}
	return nil
}

// restartsWithEngine reports whether an engine starts a container that
// isn't running when the engine itself starts.
func restartsWithEngine(e system.EngineRef, c *simContainer) bool {
	switch c.Spec.Restart {
	case "always":
		return true
	case "unless-stopped":
		return !c.Stopped
	case "on-failure":
		return e.Runtime == system.RuntimeDocker && c.Downed && !c.Stopped
	}
	return false
}

// sortedContainers names an engine's containers in order, so what a
// simulated engine does in turn is the same every time.
func sortedContainers(eng *simEngine) []string {
	names := make([]string, 0, len(eng.Containers))
	for name := range eng.Containers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// down stops a running container as its engine or the server going down
// does. The caller holds m.mu.
func (m *Machine) down(c *simContainer, at time.Time) {
	if c.State != "running" && c.State != "paused" && c.State != "restarting" {
		return
	}
	c.write(at, "stdout", "Received SIGTERM, shutting down")
	c.State, c.FinishedAt, c.ExitCode, c.Downed = "exited", at, 0, true
}

// liveRestore reports whether Docker Engine's settings keep containers
// running while it is stopped. The caller holds m.mu.
func (m *Machine) liveRestore() bool {
	n, ok := m.files["/etc/docker/daemon.json"]
	if !ok {
		return false
	}
	var cfg struct {
		LiveRestore bool `json:"live-restore"`
	}
	return json.Unmarshal(n.data, &cfg) == nil && cfg.LiveRestore
}

// engineUnitStopped is what a unit stopping does to containers: Docker
// Engine's service takes its containers down with it, unless live-restore
// keeps them running; Podman's units run no containers. The caller holds
// m.mu.
func (m *Machine) engineUnitStopped(unit string) {
	if unit != "docker.service" || m.liveRestore() {
		return
	}
	eng := m.engines[system.EngineRef{Runtime: system.RuntimeDocker}.String()]
	if eng == nil {
		return
	}
	now := m.now()
	for _, name := range sortedContainers(eng) {
		m.down(eng.Containers[name], now)
	}
}

// containersRebooted stops every container, as a reboot does. An
// account's rootless Podman comes back at boot while it lingers. The
// caller holds m.mu.
func (m *Machine) containersRebooted(at time.Time) {
	for _, eng := range m.engines {
		for _, name := range sortedContainers(eng) {
			m.down(eng.Containers[name], at)
		}
	}
	for user := range m.rootless {
		m.rootless[user] = at
	}
}

type simContainers struct{ m *Machine }

func (s simContainers) Ping(ctx context.Context, e system.EngineRef) (system.EngineInfo, error) {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return system.EngineInfo{}, err
	}
	defer m.mu.Unlock()
	eng, err := m.engine(e)
	if err != nil {
		return system.EngineInfo{}, err
	}
	// What the engine says of itself: an account's runs as its user, the
	// rootless Podman the backend insists on finding there.
	info := system.EngineInfo{Runtime: e.Runtime, Rootless: e.Rootless(), Containers: len(eng.Containers), Images: len(eng.Images), StorageDriver: "overlay2", CgroupDriver: "systemd"}
	switch e.Runtime {
	case system.RuntimeDocker:
		info.Version, info.APIVersion, info.DataRoot = m.packages["docker.io"].Version, "1.45", "/var/lib/docker"
	default:
		info.Version, info.APIVersion, info.DataRoot = m.packages["podman"].Version, "1.41", "/var/lib/containers/storage"
		if e.Rootless() {
			info.DataRoot = path.Join(m.homeOf(e.User), ".local/share/containers/storage")
		}
	}
	info.Version, _, _ = strings.Cut(info.Version, "+")
	for _, c := range eng.Containers {
		if c.State == "running" {
			info.Running++
		}
	}
	return info, nil
}

func (m *Machine) homeOf(user string) string {
	if u, ok := m.users[user]; ok {
		return u.Home
	}
	return "/home/" + user
}

func (s simContainers) EnableRootless(ctx context.Context, setup system.RootlessSetup) (bool, error) {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "enable_rootless", setup.User); err != nil {
		return false, err
	}
	u, ok := m.users[setup.User]
	if !ok {
		return false, notFound("user " + setup.User)
	}
	if u.UID < system.AccountUIDMin || u.UID > system.AccountUIDMax || u.UID != setup.UID {
		return false, invalid("%s isn't the account user with ID %d", setup.User, setup.UID)
	}
	if _, ok := m.packages["podman"]; !ok {
		return false, fmt.Errorf("podman isn't installed: %w", system.ErrNotFound)
	}
	made := m.makeRuntimeDir(u)
	if _, on := m.rootless[setup.User]; on {
		return made, nil
	}
	m.rootless[setup.User] = m.now()
	m.logSystemd(fmt.Sprintf("user@%d.service", u.UID), system.PriorityInfo, "Started podman.socket - Podman API Socket for %s.", setup.User)
	return true, nil
}

func (s simContainers) DisableRootless(ctx context.Context, user string, purge bool) (bool, error) {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "disable_rootless", user); err != nil {
		return false, err
	}
	u, ok := m.users[user]
	if !ok {
		return false, notFound("user " + user)
	}
	// Only an account's user has a rootless Podman, as on the server: root's
	// would be the server's own, which a purge would reset.
	ref := system.EngineRef{Runtime: system.RuntimePodman, User: user, UID: u.UID}
	if err := ref.Reachable(); err != nil {
		return false, err
	}
	changed := false
	if _, on := m.rootless[user]; on {
		delete(m.rootless, user)
		changed = true
	}
	// With nobody signed in and no lingering, logind removes the user's
	// runtime directory, its Podman's socket with it.
	dir := path.Dir(path.Dir(ref.Socket()))
	if _, ok := m.files[dir]; ok {
		m.removeTree(dir)
		changed = true
	}
	key := system.EngineRef{Runtime: system.RuntimePodman, User: user}.String()
	if eng := m.engines[key]; eng != nil {
		// The user's systemd instance stops, and their containers with it.
		now := m.now()
		for _, name := range sortedContainers(eng) {
			m.down(eng.Containers[name], now)
		}
		if purge {
			delete(m.engines, key)
			changed = true
		}
	}
	return changed, nil
}

// pull fetches an image from the simulated registry. Docker Engine keeps
// the image by the digest it pulled it by; Podman also by its platform's,
// listing them sorted. The caller holds m.mu.
func (m *Machine) pull(eng *simEngine, ref string, podman bool) (*simEngineImage, error) {
	r, err := system.ParseImageRef(ref)
	if err != nil {
		return nil, err
	}
	digest := r.Digest
	if digest == "" {
		digest = m.registryDigest(r.Tagged())
	}
	sum := sha256.Sum256([]byte(digest + " config"))
	id := "sha256:" + hex.EncodeToString(sum[:])
	img := eng.Images[id]
	if img == nil {
		img = &simEngineImage{ID: id, Size: int64(20<<20) + int64(hash(r.Repository())%(480<<20)), Created: m.now().Add(-time.Duration(hash(digest)%(30*24)) * time.Hour)}
		eng.Images[id] = img
	}
	if rd := r.WithDigest(digest); !slices.Contains(img.RepoDigests, rd) {
		img.RepoDigests = append(img.RepoDigests, rd)
	}
	if rd := r.WithDigest(platformDigest(digest)); podman && r.Digest == "" && !slices.Contains(img.RepoDigests, rd) {
		img.RepoDigests = append(img.RepoDigests, rd)
		slices.Sort(img.RepoDigests)
	}
	if r.Digest == "" {
		m.tag(eng, img, r.Tagged())
	}
	return img, nil
}

// tag points a tag at an image, taking it from whichever image had it.
// The caller holds m.mu.
func (m *Machine) tag(eng *simEngine, img *simEngineImage, tag string) {
	for _, other := range eng.Images {
		other.RepoTags = slices.DeleteFunc(other.RepoTags, func(t string) bool { return t == tag })
	}
	img.RepoTags = append(img.RepoTags, tag)
	sort.Strings(img.RepoTags)
}

// findImage resolves an image ID, tag or repository@digest. The caller
// holds m.mu.
func (eng *simEngine) findImage(ref string) (*simEngineImage, bool) {
	if img, ok := eng.Images[ref]; ok {
		return img, true
	}
	if r, err := system.ParseImageRef(ref); err == nil {
		for _, img := range eng.Images {
			if r.Digest != "" && slices.Contains(img.RepoDigests, r.WithDigest(r.Digest)) {
				return img, true
			}
			if r.Digest == "" && slices.Contains(img.RepoTags, r.Tagged()) {
				return img, true
			}
		}
	}
	return nil, false
}

func (s simContainers) PullImage(ctx context.Context, e system.EngineRef, ref string, auth *system.RegistryAuth) (system.ContainerImage, error) {
	m := s.m
	if r, err := system.ParseImageRef(ref); err == nil && m.realistic {
		// About a hundred megabytes a second.
		m.delay(ctx, "", time.Duration(int64(20<<20)+int64(hash(r.Repository())%(480<<20)))/(100<<20)*time.Second)
	}
	if err := m.lock(ctx); err != nil {
		return system.ContainerImage{}, err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "pull", ref); err != nil {
		return system.ContainerImage{}, err
	}
	eng, err := m.engine(e)
	if err != nil {
		return system.ContainerImage{}, err
	}
	img, err := m.pull(eng, ref, e.Runtime == system.RuntimePodman)
	if err != nil {
		return system.ContainerImage{}, err
	}
	return eng.imageInfo(img), nil
}

func (eng *simEngine) imageInfo(img *simEngineImage) system.ContainerImage {
	used := 0
	for _, c := range eng.Containers {
		if c.ImageID == img.ID {
			used++
		}
	}
	return system.ContainerImage{ID: img.ID, RepoTags: slices.Clone(img.RepoTags), RepoDigests: slices.Clone(img.RepoDigests), SizeBytes: img.Size, Created: img.Created, Containers: used}
}

func (s simContainers) InspectImage(ctx context.Context, e system.EngineRef, ref string) (system.ContainerImage, error) {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return system.ContainerImage{}, err
	}
	defer m.mu.Unlock()
	eng, err := m.engine(e)
	if err != nil {
		return system.ContainerImage{}, err
	}
	img, ok := eng.findImage(ref)
	if !ok {
		return system.ContainerImage{}, notFound("image " + ref)
	}
	return eng.imageInfo(img), nil
}

func (s simContainers) TagImage(ctx context.Context, e system.EngineRef, image, ref string) error {
	m := s.m
	r, err := system.ParseImageRef(ref)
	if err != nil {
		return err
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "tag", ref); err != nil {
		return err
	}
	eng, err := m.engine(e)
	if err != nil {
		return err
	}
	img, ok := eng.findImage(image)
	if !ok {
		return notFound("image " + image)
	}
	m.tag(eng, img, r.Tagged())
	return nil
}

func (s simContainers) Images(ctx context.Context, e system.EngineRef) ([]system.ContainerImage, error) {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	eng, err := m.engine(e)
	if err != nil {
		return nil, err
	}
	out := make([]system.ContainerImage, 0, len(eng.Images))
	for _, img := range eng.Images {
		out = append(out, eng.imageInfo(img))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s simContainers) RemoveImage(ctx context.Context, e system.EngineRef, image string) error {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "remove_image", image); err != nil {
		return err
	}
	eng, err := m.engine(e)
	if err != nil {
		return err
	}
	img, ok := eng.findImage(image)
	if !ok {
		return notFound("image " + image)
	}
	for _, c := range eng.Containers {
		if c.ImageID == img.ID {
			return fmt.Errorf("image %s is used by %s: %w", image, c.Spec.Name, system.ErrExists)
		}
	}
	delete(eng.Images, img.ID)
	return nil
}

func (s simContainers) RegistryDigest(ctx context.Context, e system.EngineRef, ref string, auth *system.RegistryAuth) (string, error) {
	m := s.m
	r, err := system.ParseImageRef(ref)
	if err != nil {
		return "", err
	}
	if err := m.lock(ctx); err != nil {
		return "", err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "registry_digest", ref); err != nil {
		return "", err
	}
	if r.Digest != "" {
		return r.Digest, nil
	}
	return m.registryDigest(r.Tagged()), nil
}

func (s simContainers) Networks(ctx context.Context, e system.EngineRef) ([]system.NetworkInfo, error) {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	eng, err := m.engine(e)
	if err != nil {
		return nil, err
	}
	var out []system.NetworkInfo
	for _, n := range eng.Networks {
		info := n.NetworkInfo
		info.Containers = nil
		for _, c := range eng.Containers {
			if _, on := c.Networks[n.Name]; on {
				info.Containers = append(info.Containers, c.Spec.Name)
			}
		}
		sort.Strings(info.Containers)
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s simContainers) CreateNetwork(ctx context.Context, e system.EngineRef, spec system.ContainerNetworkSpec) error {
	m := s.m
	if err := spec.Validate(); err != nil {
		return err
	}
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "create_network", spec.Name); err != nil {
		return err
	}
	eng, err := m.engine(e)
	if err != nil {
		return err
	}
	if _, ok := eng.Networks[spec.Name]; ok {
		return fmt.Errorf("network %s: %w", spec.Name, system.ErrExists)
	}
	if spec.Driver != "bridge" {
		if e.Rootless() {
			return invalid("rootless Podman can't make %s networks", spec.Driver)
		}
		parent := spec.Options["parent"]
		if !slices.ContainsFunc(m.ifaces, func(i system.Interface) bool { return i.Name == parent }) {
			return fmt.Errorf("the parent interface %q of network %s: %w", parent, spec.Name, system.ErrNotFound)
		}
	}
	n := &simEngineNetwork{NetworkInfo: system.NetworkInfo{
		ID: fmt.Sprintf("%016x%016x", hash(e.String()+spec.Name), hash(spec.Name+m.now().String())), Name: spec.Name, Driver: spec.Driver,
		Subnets: slices.Clone(spec.Subnets), IPv6: spec.IPv6, Internal: spec.Internal, Options: maps.Clone(spec.Options), Labels: maps.Clone(spec.Labels),
	}}
	if len(n.Subnets) == 0 {
		third := 18 + len(eng.Networks)
		n.Subnets = []system.NetworkSubnet{{Subnet: fmt.Sprintf("172.%d.0.0/16", third), Gateway: fmt.Sprintf("172.%d.0.1", third)}}
	}
	eng.Networks[spec.Name] = n
	return nil
}

func (s simContainers) RemoveNetwork(ctx context.Context, e system.EngineRef, name string) error {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "remove_network", name); err != nil {
		return err
	}
	eng, err := m.engine(e)
	if err != nil {
		return err
	}
	if _, ok := eng.Networks[name]; !ok {
		return notFound("network " + name)
	}
	for _, c := range eng.Containers {
		if _, on := c.Networks[name]; on {
			return fmt.Errorf("network %s has %s on it: %w", name, c.Spec.Name, system.ErrExists)
		}
	}
	delete(eng.Networks, name)
	return nil
}

// address hands out the next address of a network. The caller holds m.mu.
func (n *simEngineNetwork) address() system.NetworkEndpoint {
	n.Next++
	ep := system.NetworkEndpoint{MAC: fmt.Sprintf("02:42:%02x:%02x:%02x:%02x", byte(hash(n.Name)), byte(hash(n.Name)>>8), byte(n.Next>>8), byte(n.Next))}
	for _, s := range n.Subnets {
		p, err := netip.ParsePrefix(s.Subnet)
		if err != nil {
			continue
		}
		a := p.Addr()
		for range n.Next + 1 {
			a = a.Next()
		}
		if a.Is4() {
			ep.IPv4 = a.String()
		} else {
			ep.IPv6 = a.String()
		}
	}
	return ep
}

func (s simContainers) ConnectNetwork(ctx context.Context, e system.EngineRef, network, container string, att system.NetworkAttachment) error {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "connect", container); err != nil {
		return err
	}
	eng, err := m.engine(e)
	if err != nil {
		return err
	}
	c := eng.container(container)
	if c == nil {
		return notFound("container " + container)
	}
	return eng.join(c, network, att)
}

// join puts a container on a network. The caller holds m.mu.
func (eng *simEngine) join(c *simContainer, network string, att system.NetworkAttachment) error {
	n, ok := eng.Networks[network]
	if !ok {
		return notFound("network " + network)
	}
	ep := n.address()
	if att.IPv4 != "" {
		ep.IPv4 = att.IPv4
	}
	if att.IPv6 != "" {
		ep.IPv6 = att.IPv6
	}
	if c.Networks == nil {
		c.Networks = map[string]system.NetworkEndpoint{}
	}
	c.Networks[network] = ep
	return nil
}

// container finds a container by name or ID. The caller holds m.mu.
func (eng *simEngine) container(name string) *simContainer {
	if c, ok := eng.Containers[name]; ok {
		return c
	}
	for _, c := range eng.Containers {
		if c.ID == name || len(name) >= 12 && strings.HasPrefix(c.ID, name) {
			return c
		}
	}
	return nil
}

func (m *Machine) containerInfo(e system.EngineRef, eng *simEngine, c *simContainer) system.ContainerInfo {
	info := system.ContainerInfo{
		ID: c.ID, Name: c.Spec.Name, Image: c.Spec.Image, ImageID: c.ImageID, State: c.State, StartedAt: c.StartedAt,
		FinishedAt: c.FinishedAt, ExitCode: c.ExitCode, RestartCount: c.Restarts, Labels: maps.Clone(c.Spec.Labels),
		Networks: maps.Clone(c.Networks), Restart: c.Spec.Restart, MaxRetries: c.Spec.MaxRetries,
		Privileged: c.Spec.Privileged, CapAdd: slices.Clone(c.Spec.CapAdd), Devices: slices.Clone(c.Spec.Devices),
	}
	for _, mount := range c.Spec.Mounts {
		if mount.Type == "bind" {
			info.Binds = append(info.Binds, mount.Source)
		}
	}
	if info.Restart == "" {
		info.Restart = "no"
	}
	if other, shared := c.Spec.SharesNetworkOf(); shared {
		// It is where the container it shares the network of is, which
		// engines give by its ID.
		if o := eng.container(other); o != nil {
			info.Networks, info.NetworkOf = maps.Clone(o.Networks), o.ID
		}
	}
	if c.Spec.Health != nil && (len(c.Spec.Health.Test) == 0 || c.Spec.Health.Test[0] != "NONE") && c.State == "running" {
		// The simulated check passes as soon as the container runs, and
		// engines call a container healthy at its first passing check,
		// start period or not: the period only keeps the failures of one
		// that has yet to pass from counting.
		info.Health = "healthy"
		switch {
		case m.crashOf(e, c) != nil:
			// The program dies before its first check passes.
			info.Health = "starting"
		case c.Unhealthy:
			info.Health = "unhealthy"
		}
	}
	if c.State == "running" || c.State == "paused" {
		info.Ports = slices.Clone(c.Spec.Ports)
	}
	return info
}

func (s simContainers) ListContainers(ctx context.Context, e system.EngineRef, labels map[string]string) ([]system.ContainerInfo, error) {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	eng, err := m.engine(e)
	if err != nil {
		return nil, err
	}
	var out []system.ContainerInfo
	for _, c := range eng.Containers {
		match := true
		for k, v := range labels {
			if c.Spec.Labels[k] != v {
				match = false
			}
		}
		if match {
			m.crashLoop(e, eng, c)
			m.logActivity(c)
			out = append(out, m.containerInfo(e, eng, c))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s simContainers) InspectContainer(ctx context.Context, e system.EngineRef, name string) (system.ContainerInfo, error) {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return system.ContainerInfo{}, err
	}
	defer m.mu.Unlock()
	eng, err := m.engine(e)
	if err != nil {
		return system.ContainerInfo{}, err
	}
	c := eng.container(name)
	if c == nil {
		return system.ContainerInfo{}, notFound("container " + name)
	}
	m.crashLoop(e, eng, c)
	return m.containerInfo(e, eng, c), nil
}

func (s simContainers) CreateContainer(ctx context.Context, e system.EngineRef, spec system.ContainerSpec) (string, error) {
	m := s.m
	if err := spec.Validate(); err != nil {
		return "", err
	}
	if err := m.lock(ctx); err != nil {
		return "", err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "create", spec.Name); err != nil {
		return "", err
	}
	eng, err := m.engine(e)
	if err != nil {
		return "", err
	}
	if _, ok := eng.Containers[spec.Name]; ok {
		return "", fmt.Errorf("container %s: %w", spec.Name, system.ErrExists)
	}
	img, ok := eng.findImage(spec.Image)
	if !ok {
		return "", fmt.Errorf("image %s: %w", spec.Image, system.ErrNotFound)
	}
	if err := m.bindSources(e, spec); err != nil {
		return "", err
	}
	if spec.Privileged && e.Rootless() {
		// Rootless Podman takes it, but it only has the user's privileges.
		m.logLocked("", "podman", 0, system.PriorityWarning, "privileged in a rootless container only grants the user's own privileges")
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s %s %s", e, spec.Name, m.now().Format(time.RFC3339Nano)))
	c := &simContainer{ID: hex.EncodeToString(sum[:]), Spec: spec, ImageID: img.ID, State: "created"}
	if other, shared := spec.SharesNetworkOf(); shared {
		if eng.container(other) == nil {
			return "", fmt.Errorf("the container %s whose network %s would share: %w", other, spec.Name, system.ErrNotFound)
		}
	} else if spec.Network != "host" && spec.Network != "none" {
		if err := eng.join(c, spec.Network, *spec.FirstNetwork()); err != nil {
			return "", err
		}
		for _, att := range spec.LaterNetworks() {
			if err := eng.join(c, att.Network, att); err != nil {
				return "", err
			}
		}
	}
	eng.Containers[spec.Name] = c
	return c.ID, nil
}

// resolvedUnit answers the server's own programs on port 53 of two loopback
// addresses, which keeps anything else from having it on every address.
const resolvedUnit = "systemd-resolved.service"

// resolverListens reports whether systemd-resolved has port 53: it runs, and
// no drop-in it has read turns its listener off. The caller holds m.mu.
func (m *Machine) resolverListens() bool {
	if !m.unitState(resolvedUnit).Active() {
		return false
	}
	for name, n := range m.files {
		if path.Dir(name) == "/etc/systemd/resolved.conf.d" && bytes.Contains(n.data, []byte("\nDNSStubListener=no\n")) {
			return m.units[resolvedUnit].since.Before(n.modTime)
		}
	}
	return true
}

// portTaken finds what has a port a container publishes: the server's
// resolver, or another running container. The caller holds m.mu.
func (m *Machine) portTaken(eng *simEngine, c *simContainer) (string, bool) {
	for _, p := range c.Spec.Ports {
		if every := p.HostIP == "" || p.HostIP == "0.0.0.0"; p.HostPort == 53 && every && m.resolverListens() {
			return fmt.Sprintf("53/%s (%s has it)", p.Protocol, resolvedUnit), true
		}
	}
	return eng.portTaken(c)
}

// portTaken finds a running container that publishes a port another wants.
// The caller holds m.mu.
func (eng *simEngine) portTaken(c *simContainer) (string, bool) {
	for _, other := range eng.Containers {
		if other == c || (other.State != "running" && other.State != "paused") {
			continue
		}
		for _, p := range c.Spec.Ports {
			for _, q := range other.Spec.Ports {
				sameIP := p.HostIP == q.HostIP || p.HostIP == "" || q.HostIP == ""
				if p.HostPort != 0 && p.HostPort == q.HostPort && p.Protocol == q.Protocol && sameIP {
					return fmt.Sprintf("%d/%s (%s has it)", p.HostPort, p.Protocol, other.Spec.Name), true
				}
			}
		}
	}
	return "", false
}

// startContainer runs a container. The caller holds m.mu.
func (m *Machine) startContainer(eng *simEngine, c *simContainer) {
	c.State, c.StartedAt, c.ExitCode, c.Downed, c.Unhealthy = "running", m.now(), 0, false, false
	c.Logged = c.StartedAt
	c.write(c.StartedAt, "stdout", fmt.Sprintf("Starting %s", c.Spec.Image))
	for _, p := range c.Spec.Ports {
		c.write(c.StartedAt, "stdout", fmt.Sprintf("Listening on port %d/%s", p.ContainerPort, p.Protocol))
	}
}

// write adds a line to a container's output.
func (c *simContainer) write(t time.Time, stream, text string) {
	if c.Written < len(c.Logs) {
		c.Written = len(c.Logs)
	}
	c.Written++
	c.Logs = append(c.Logs, system.LogLine{Time: t.UTC(), Stream: stream, Text: text})
	if len(c.Logs) > maxContainerLogs {
		c.Logs = slices.Clone(c.Logs[len(c.Logs)-maxContainerLogs:])
	}
}

// logActivity writes what a running container said since it last wrote:
// a line every half minute. The caller holds m.mu.
func (m *Machine) logActivity(c *simContainer) {
	if c.State != "running" {
		return
	}
	now := m.now()
	for t := c.Logged.Add(30 * time.Second); !t.After(now); t = t.Add(30 * time.Second) {
		c.write(t, "stdout", fmt.Sprintf("GET /health 200 %dms", 1+hash(c.ID+t.String())%40))
		c.Logged = t
	}
}

func (s simContainers) StartContainer(ctx context.Context, e system.EngineRef, name string) error {
	m := s.m
	m.delay(ctx, opStart, 0)
	return s.change(ctx, e, name, "start", func(eng *simEngine, c *simContainer) error {
		switch c.State {
		case "running":
			return nil
		case "paused":
			return invalid("container %s is paused", name)
		}
		if p, taken := m.portTaken(eng, c); taken {
			return fmt.Errorf("the port %s is already allocated: %w", p, system.ErrExists)
		}
		if other, shared := c.Spec.SharesNetworkOf(); shared {
			if o := eng.container(other); o == nil || o.State != "running" {
				return fmt.Errorf("cannot join the network of %s, which isn't running: %w", other, system.ErrInvalid)
			}
		}
		if err := m.bindSources(e, c.Spec); err != nil {
			return err
		}
		c.Stopped = false
		m.startContainer(eng, c)
		return nil
	})
}

func (s simContainers) UpdateRestart(ctx context.Context, e system.EngineRef, name, policy string, maxRetries int) error {
	switch policy {
	case "", "no", "always", "unless-stopped", "on-failure":
	default:
		return invalid("restart policy %q", policy)
	}
	return s.change(ctx, e, name, "update", func(eng *simEngine, c *simContainer) error {
		if policy == "no" {
			policy = ""
		}
		c.Spec.Restart, c.Spec.MaxRetries = policy, maxRetries
		return nil
	})
}

// change runs fn on a container of an engine that answers.
func (s simContainers) change(ctx context.Context, e system.EngineRef, name, op string, fn func(eng *simEngine, c *simContainer) error) error {
	m := s.m
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", op, name); err != nil {
		return err
	}
	eng, err := m.engine(e)
	if err != nil {
		return err
	}
	c := eng.container(name)
	if c == nil {
		return notFound("container " + name)
	}
	m.logActivity(c)
	return fn(eng, c)
}

func (s simContainers) StopContainer(ctx context.Context, e system.EngineRef, name string, timeout time.Duration) error {
	m := s.m
	m.delay(ctx, opStop, 0)
	return s.change(ctx, e, name, "stop", func(eng *simEngine, c *simContainer) error {
		c.Stopped = true
		if c.State == "restarting" {
			// The engine doesn't start it again.
			c.State = "exited"
			return nil
		}
		if c.State != "running" && c.State != "paused" {
			return nil
		}
		c.State, c.FinishedAt, c.ExitCode, c.Downed = "exited", m.now(), 0, false
		c.write(c.FinishedAt, "stdout", "Received SIGTERM, shutting down")
		return nil
	})
}

func (s simContainers) RestartContainer(ctx context.Context, e system.EngineRef, name string, timeout time.Duration) error {
	m := s.m
	m.delay(ctx, opRestart, 0)
	return s.change(ctx, e, name, "restart", func(eng *simEngine, c *simContainer) error {
		if c.State == "running" || c.State == "paused" {
			c.write(m.now(), "stdout", "Received SIGTERM, shutting down")
		}
		if p, taken := m.portTaken(eng, c); taken {
			c.State = "exited"
			return fmt.Errorf("the port %s is already allocated: %w", p, system.ErrExists)
		}
		if err := m.bindSources(e, c.Spec); err != nil {
			c.State = "exited"
			return err
		}
		c.Stopped = false
		c.Restarts++
		m.startContainer(eng, c)
		return nil
	})
}

func (s simContainers) PauseContainer(ctx context.Context, e system.EngineRef, name string) error {
	return s.change(ctx, e, name, "pause", func(eng *simEngine, c *simContainer) error {
		if c.State != "running" {
			return invalid("container %s isn't running", name)
		}
		c.State = "paused"
		return nil
	})
}

func (s simContainers) UnpauseContainer(ctx context.Context, e system.EngineRef, name string) error {
	return s.change(ctx, e, name, "unpause", func(eng *simEngine, c *simContainer) error {
		if c.State != "paused" {
			return invalid("container %s isn't paused", name)
		}
		c.State = "running"
		return nil
	})
}

func (s simContainers) RemoveContainer(ctx context.Context, e system.EngineRef, name string) error {
	return s.change(ctx, e, name, "remove", func(eng *simEngine, c *simContainer) error {
		delete(eng.Containers, c.Spec.Name)
		return nil
	})
}

// linesOf are a container's lines from since on, the last tail of them
// when tail is positive. The caller holds m.mu.
func linesOf(c *simContainer, opts system.LogOptions) []system.LogLine {
	var out []system.LogLine
	for _, l := range c.Logs {
		if opts.Since.IsZero() || !l.Time.Before(opts.Since) {
			out = append(out, l)
		}
	}
	if opts.Tail > 0 && len(out) > opts.Tail {
		out = out[len(out)-opts.Tail:]
	}
	return slices.Clone(out)
}

func (s simContainers) Logs(ctx context.Context, e system.EngineRef, name string, opts system.LogOptions) ([]system.LogLine, error) {
	var out []system.LogLine
	err := s.change(ctx, e, name, "logs", func(eng *simEngine, c *simContainer) error {
		out = linesOf(c, opts)
		return nil
	})
	return out, err
}

// followEvery is how often a simulated follow looks for new lines.
const followEvery = 100 * time.Millisecond

// FollowLogs follows a container's output as a real engine does: the
// lines Logs would return, then each new one, until the container stops
// or goes, or its engine does.
func (s simContainers) FollowLogs(ctx context.Context, e system.EngineRef, name string, opts system.LogOptions, fn func(system.LogLine) error) error {
	m := s.m
	var lines []system.LogLine
	written, running := 0, false
	if opts.Tail == 0 && opts.Since.IsZero() {
		// Only what comes from now on.
		opts.Tail = -1
	}
	err := s.change(ctx, e, name, "follow_logs", func(eng *simEngine, c *simContainer) error {
		if opts.Tail >= 0 {
			lines = linesOf(c, opts)
		}
		written, running = max(c.Written, len(c.Logs)), c.State == "running" || c.State == "paused" || c.State == "restarting"
		return nil
	})
	if err != nil {
		return err
	}
	for {
		for _, l := range lines {
			if err := fn(l); err != nil {
				return err
			}
		}
		if !running {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(followEvery):
		}
		lines = nil
		if err := m.lock(ctx); err != nil {
			return err
		}
		eng, err := m.engine(e)
		var c *simContainer
		if err == nil {
			c = eng.container(name)
		}
		if c == nil {
			m.mu.Unlock()
			// The engine stopped or the container went: the follow ends.
			return nil
		}
		m.logActivity(c)
		total := max(c.Written, len(c.Logs))
		if fresh := total - written; fresh > 0 {
			lines = slices.Clone(c.Logs[max(0, len(c.Logs)-fresh):])
		}
		written, running = total, c.State == "running" || c.State == "paused" || c.State == "restarting"
		m.mu.Unlock()
	}
}

func (s simContainers) Stats(ctx context.Context, e system.EngineRef, name string) (system.ContainerStats, error) {
	m := s.m
	var out system.ContainerStats
	err := s.change(ctx, e, name, "stats", func(eng *simEngine, c *simContainer) error {
		now := m.now()
		out.Time = now
		if c.State != "running" {
			return nil
		}
		minute := now.Truncate(time.Minute).String()
		up := int64(now.Sub(c.StartedAt) / time.Second)
		out.CPUPercent = float64(hash(c.ID+minute)%800) / 100
		out.MemoryBytes = int64(40<<20) + int64(hash(c.ID)%(300<<20)) + int64(hash(minute+c.ID)%(8<<20))
		out.MemoryLimitBytes = c.Spec.MemoryBytes
		if out.MemoryLimitBytes > 0 && out.MemoryBytes > out.MemoryLimitBytes {
			out.MemoryBytes = out.MemoryLimitBytes * 9 / 10
		}
		if out.MemoryLimitBytes == 0 {
			out.MemoryLimitBytes = m.facts.MemoryBytes
		}
		out.NetRxBytes, out.NetTxBytes = up*int64(2048+hash(c.ID)%4096), up*int64(512+hash(c.ID)%2048)
		out.BlockReadBytes, out.BlockWriteBytes = int64(hash(c.ID)%(64<<20)), up*int64(128+hash(c.ID)%512)
		out.PIDs = int64(1 + hash(c.ID)%30)
		return nil
	})
	return out, err
}

// engineFiles are where the server's engines keep their images,
// containers and settings, as on a real server.
var engineFiles = map[string][]string{
	system.RuntimeDocker: {"/var/lib/docker", "/etc/docker"},
	system.RuntimePodman: {"/var/lib/containers", "/etc/containers/containers.conf.d/racksail.conf", "/etc/containers/registries.conf.d/racksail.conf"},
}

// removeEngineData forgets what an engine kept, its state and its files,
// as removing its software's data does. The caller holds m.mu.
func (m *Machine) removeEngineData(e system.EngineRef) bool {
	changed := false
	if _, ok := m.engines[e.String()]; ok {
		delete(m.engines, e.String())
		changed = true
	}
	for _, root := range engineFiles[e.Runtime] {
		for p := range m.files {
			if p == root || strings.HasPrefix(p, root+"/") {
				delete(m.files, p)
				changed = true
			}
		}
	}
	return changed
}

func (s simContainers) RemoveEngineData(ctx context.Context, e system.EngineRef) (bool, error) {
	m := s.m
	if err := e.Validate(); err != nil {
		return false, err
	}
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	if err := m.record("containers", "remove_engine_data", e.String()); err != nil {
		return false, err
	}
	if _, up := m.engineUp(e); up {
		return false, invalid("%s is running; stop it first", e)
	}
	return m.removeEngineData(e), nil
}

func (s simContainers) Exec(ctx context.Context, e system.EngineRef, name string, spec system.ExecSpec) (system.ExecSession, error) {
	m := s.m
	if len(spec.Cmd) == 0 {
		return nil, invalid("exec needs a command")
	}
	var info system.ContainerInfo
	err := s.change(ctx, e, name, "exec", func(eng *simEngine, c *simContainer) error {
		if c.State != "running" {
			return invalid("container %s isn't running", name)
		}
		info = m.containerInfo(e, eng, c)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return newSimShell(info, spec), nil
}

// simShell is the shell a simulated container runs for exec: it echoes
// what is typed, as a terminal does, and answers a few commands. What it
// writes waits in a buffer for the reader, as a terminal's does, so typing
// never waits for the output of the line before to be read.
type simShell struct {
	info system.ContainerInfo
	spec system.ExecSpec

	mu     sync.Mutex
	cond   *sync.Cond
	line   []byte
	out    bytes.Buffer
	done   chan struct{}
	exit   int
	ended  bool // the command ended; what it wrote can still be read
	closed bool // the reader closed the session
}

// maxShellOutput is how much unread output the simulated terminal holds
// before the shell waits for the reader, as a real one's buffer would.
const maxShellOutput = 1 << 20

func newSimShell(info system.ContainerInfo, spec system.ExecSpec) *simShell {
	s := &simShell{info: info, spec: spec, done: make(chan struct{})}
	s.cond = sync.NewCond(&s.mu)
	shell := slices.Contains([]string{"/bin/sh", "/bin/bash", "sh", "bash", "/bin/ash", "ash"}, spec.Cmd[0])
	s.mu.Lock()
	defer s.mu.Unlock()
	if shell && len(spec.Cmd) == 1 {
		s.emit(s.prompt())
		return s
	}
	// A command, or a shell given one with -c, runs once and ends.
	line := strings.Join(spec.Cmd, " ")
	if shell && len(spec.Cmd) == 3 && spec.Cmd[1] == "-c" {
		line = spec.Cmd[2]
	}
	out, code := "", 0
	if strings.TrimSpace(line) != "" {
		out, code = s.run(line)
	}
	if spec.Tty {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	s.emit(out)
	s.end(code)
	return s
}

// emit adds output for the reader. The caller holds s.mu.
func (s *simShell) emit(text string) {
	for s.out.Len() >= maxShellOutput && !s.closed {
		s.cond.Wait()
	}
	if s.closed || text == "" {
		return
	}
	s.out.WriteString(text)
	s.cond.Broadcast()
}

// end marks the command ended. The caller holds s.mu.
func (s *simShell) end(code int) {
	if s.ended {
		return
	}
	s.ended, s.exit = true, code
	close(s.done)
	s.cond.Broadcast()
}

func (s *simShell) prompt() string {
	if s.spec.User != "" && s.spec.User != "root" && s.spec.User != "0" {
		return "/ $ "
	}
	return "/ # "
}

func (s *simShell) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.out.Len() == 0 && !s.ended && !s.closed {
		s.cond.Wait()
	}
	if s.out.Len() == 0 {
		if s.closed {
			return 0, io.ErrClosedPipe
		}
		return 0, io.EOF
	}
	n, _ := s.out.Read(p)
	s.cond.Broadcast()
	return n, nil
}

func (s *simShell) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ended {
		return 0, io.ErrClosedPipe
	}
	// A terminal echoes what is typed and ends lines with CR LF; without
	// one, only what commands write comes back.
	tty := s.spec.Tty
	var buf bytes.Buffer
	newline := "\n"
	if tty {
		newline = "\r\n"
	}
	for _, b := range p {
		switch b {
		case '\r', '\n':
			if tty {
				buf.WriteString(newline)
			}
			cmd := strings.TrimSpace(string(s.line))
			s.line = s.line[:0]
			if fields := strings.Fields(cmd); len(fields) > 0 && fields[0] == "exit" {
				code := s.exit
				if len(fields) > 1 {
					if n, err := strconv.Atoi(fields[1]); err == nil {
						code = n & 0xff
					}
				}
				s.emit(buf.String())
				s.end(code)
				return len(p), nil
			}
			if cmd != "" {
				out, code := s.run(cmd)
				buf.WriteString(strings.ReplaceAll(out, "\n", newline))
				s.exit = code
			}
			if tty {
				buf.WriteString(s.prompt())
			}
		case 0x7f, 0x08:
			if len(s.line) > 0 {
				s.line = s.line[:len(s.line)-1]
				if tty {
					buf.WriteString("\b \b")
				}
			}
		case 0x03:
			s.line = s.line[:0]
			if tty {
				buf.WriteString("^C\r\n" + s.prompt())
			}
		case 0x04:
			if len(s.line) == 0 {
				s.emit(buf.String())
				s.end(s.exit)
				return len(p), nil
			}
		default:
			if b >= 0x20 {
				s.line = append(s.line, b)
				if tty {
					buf.WriteByte(b)
				}
			}
		}
	}
	s.emit(buf.String())
	return len(p), nil
}

// run answers one command line, its lines ending in LF. The caller holds
// s.mu.
func (s *simShell) run(line string) (string, int) {
	fields := strings.Fields(line)
	user := s.spec.User
	if user == "" {
		user = "root"
	}
	switch fields[0] {
	case "echo":
		return strings.Join(fields[1:], " ") + "\n", 0
	case "pwd":
		return "/\n", 0
	case "whoami", "id":
		return user + "\n", 0
	case "hostname":
		return s.info.ID[:12] + "\n", 0
	case "ls":
		return "bin    config  dev    etc    home   lib    proc   root   run    srv    sys    tmp    usr    var\n", 0
	case "uname":
		return "Linux " + s.info.ID[:12] + " 6.12.48+deb13-amd64 #1 SMP x86_64 GNU/Linux\n", 0
	case "true":
		return "", 0
	case "false":
		return "", 1
	case "env":
		return "HOSTNAME=" + s.info.ID[:12] + "\nHOME=/root\nPATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n", 0
	}
	return "sh: " + fields[0] + ": not found\n", 127
}

// Close ends the command, as hanging up a terminal does, and drops what
// wasn't read.
func (s *simShell) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.end(129)
	}
	s.closed = true
	s.out.Reset()
	s.cond.Broadcast()
	return nil
}

func (s *simShell) Resize(ctx context.Context, cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return invalid("a terminal needs a size")
	}
	return nil
}

func (s *simShell) ExitCode(ctx context.Context) (int, error) {
	select {
	case <-s.done:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.exit, nil
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

package linux

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The engines' API version Racksail speaks: Docker Engine 20.10 and later,
// and Podman's compatible API, all answer it.
const engineAPI = "/v1.41"

// progPodman runs the rootless engines; loginctl keeps them running.
const progPodman = "/usr/bin/podman"

// Bounds on what is read from an engine.
const (
	maxEngineAnswer = 32 << 20
	maxLogBytes     = 8 << 20
)

// containers speaks the Docker Engine API, which Podman answers as well,
// over the engines' Unix sockets.
type containers struct {
	h     *host
	units *units
	// dial connects to an engine; tests answer it themselves.
	dial func(ctx context.Context, e system.EngineRef) (net.Conn, error)
	// ids are who may own the way to an engine's socket and who must
	// listen on it: root, and the engine's own user. Tests, which can
	// make files and listen only as themselves, stand in for both.
	ids func(e system.EngineRef) (root, owner int)
	// peer is who listens at the other end of a connection, as the kernel
	// tells it; tests stand in for a process of another user.
	peer func(conn net.Conn) (int, error)
}

func newContainers(h *host, u *units) *containers {
	c := &containers{h: h, units: u, ids: func(e system.EngineRef) (int, int) { return 0, e.Owner() }, peer: peerUID}
	c.dial = c.dialEngine
	return c
}

// dialEngine connects to an engine's socket without trusting what an
// account can change on the way, since the agent runs as root and an
// account owns its runtime directory, where its Podman listens: the way is
// opened one directory at a time without following a link, each held to
// root and the engine's own user (system.CheckSocketStep), the socket is
// reached through the last of them, and the process listening on it must
// run as the engine's user, as the kernel tells it, so neither a link nor
// a socket swapped in meanwhile hands the call to another engine, such as
// the server's own.
func (c *containers) dialEngine(ctx context.Context, e system.EngineRef) (net.Conn, error) {
	root, owner := c.ids(e)
	socket := e.Socket()
	dir, name, err := c.socketDir(socket, root, owner)
	if err != nil {
		return nil, err
	}
	defer dir.close()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socketAddress(c.h, dir, name))
	if err != nil {
		return nil, err
	}
	uid, err := c.peer(conn)
	if err == nil {
		err = system.CheckEnginePeer(socket, uid, owner)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// socketDir opens the directory an engine's socket is in, from the
// machine's root and without following a link, checking each directory
// and then the socket. A step that isn't there means the engine doesn't
// listen. The caller closes the directory.
func (c *containers) socketDir(socket string, root, owner int) (*fdDir, string, error) {
	fd, err := unix.Open(c.h.path("/"), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", mapErr("open", "/", err)
	}
	where := "/"
	var st unix.Stat_t
	for _, part := range strings.Split(strings.Trim(path.Dir(socket), "/"), "/") {
		next, err := unix.Openat(fd, part, dirFlags, 0)
		full := path.Join(where, part)
		if err != nil {
			if errors.Is(err, unix.ENOENT) {
				err = fmt.Errorf("%s isn't there: %w", full, system.ErrEngineStopped)
			} else {
				err = componentError(fd, part, full, err)
			}
			unix.Close(fd)
			return nil, "", err
		}
		unix.Close(fd)
		fd, where = next, full
		if err := unix.Fstat(fd, &st); err != nil {
			unix.Close(fd)
			return nil, "", mapErr("stat", where, err)
		}
		if err := system.CheckSocketStep(where, statMode(&st), int(st.Uid), root, owner, false); err != nil {
			unix.Close(fd)
			return nil, "", err
		}
	}
	name := path.Base(socket)
	if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		unix.Close(fd)
		if errors.Is(err, unix.ENOENT) {
			return nil, "", fmt.Errorf("%s isn't there: %w", socket, system.ErrEngineStopped)
		}
		return nil, "", mapErr("stat", socket, err)
	}
	if err := system.CheckSocketStep(socket, statMode(&st), int(st.Uid), root, owner, true); err != nil {
		unix.Close(fd)
		return nil, "", err
	}
	return &fdDir{h: c.h, fd: fd, path: where}, name, nil
}

// engineError is what an engine answered when it refused a call.
type engineError struct {
	Status  int
	Message string
}

func (e *engineError) Error() string { return e.Message }

func (e *engineError) Unwrap() error {
	switch e.Status {
	case http.StatusNotFound:
		return system.ErrNotFound
	case http.StatusConflict:
		return system.ErrExists
	case http.StatusBadRequest:
		return system.ErrInvalid
	}
	return nil
}

func (c *containers) client(e system.EngineRef, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return c.dial(ctx, e) },
			// One connection per call: engines hijack some of them.
			DisableKeepAlives: true,
		},
	}
}

// call sends one request to an engine and decodes its JSON answer into out,
// unless out is nil. A 304 answer counts as done.
func (c *containers) call(ctx context.Context, e system.EngineRef, method, path string, q url.Values, body []byte, header http.Header, out any) error {
	resp, err := c.send(ctx, e, method, path, q, body, header, 10*time.Minute)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxEngineAnswer))
		return nil
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxEngineAnswer))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%s %s: reading the answer: %w", method, path, err)
	}
	return nil
}

// send sends a request and returns the answer once it is known to be good.
func (c *containers) send(ctx context.Context, e system.EngineRef, method, path string, q url.Values, body []byte, header http.Header, timeout time.Duration) (*http.Response, error) {
	if err := e.Reachable(); err != nil {
		return nil, err
	}
	target := "http://engine" + engineAPI + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, r)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client(e, timeout).Do(req)
	if err != nil {
		var errno syscall.Errno
		if errors.Is(err, system.ErrEngineStopped) || errors.As(err, &errno) && (errno == syscall.ENOENT || errno == syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("%s: %w", e, system.ErrEngineStopped)
		}
		return nil, fmt.Errorf("%s: %w", e, err)
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var p struct {
			Message string `json:"message"`
		}
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &p) == nil && p.Message != "" {
			msg = p.Message
		}
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("%s: %w", e, &engineError{Status: resp.StatusCode, Message: msg})
	}
	return resp, nil
}

func (c *containers) Ping(ctx context.Context, e system.EngineRef) (system.EngineInfo, error) {
	var v struct {
		Version    string `json:"Version"`
		APIVersion string `json:"ApiVersion"`
	}
	if err := c.call(ctx, e, http.MethodGet, "/version", nil, nil, nil, &v); err != nil {
		return system.EngineInfo{}, err
	}
	var info struct {
		Containers        int      `json:"Containers"`
		ContainersRunning int      `json:"ContainersRunning"`
		Images            int      `json:"Images"`
		Driver            string   `json:"Driver"`
		DockerRootDir     string   `json:"DockerRootDir"`
		CgroupDriver      string   `json:"CgroupDriver"`
		SecurityOptions   []string `json:"SecurityOptions"`
		// Rootless is how Podman says it; Docker Engine lists a security
		// option instead.
		Rootless bool `json:"Rootless"`
	}
	if err := c.call(ctx, e, http.MethodGet, "/info", nil, nil, nil, &info); err != nil {
		return system.EngineInfo{}, err
	}
	out := system.EngineInfo{
		Runtime: e.Runtime, Version: v.Version, APIVersion: v.APIVersion, Containers: info.Containers, Running: info.ContainersRunning,
		Images: info.Images, StorageDriver: info.Driver, DataRoot: info.DockerRootDir, CgroupDriver: info.CgroupDriver,
		Rootless: info.Rootless || slices.ContainsFunc(info.SecurityOptions, rootlessOption),
	}
	// An engine with root's privileges behind an account's socket would make
	// the account's containers with them.
	if e.Rootless() && !out.Rootless {
		return system.EngineInfo{}, fmt.Errorf("%s doesn't run rootless, so it isn't the account's Podman: %w", e, system.ErrInvalid)
	}
	return out, nil
}

// rootlessOption reports whether a security option an engine lists, such
// as name=seccomp,profile=builtin, says that it runs rootless.
func rootlessOption(o string) bool {
	return slices.Contains(strings.Split(o, ","), "name=rootless")
}

// rootlessDropIn is where the account's slice is given to its user's
// systemd instance, so the account's limits cover its containers.
func rootlessDropIn(uid int) string {
	return fmt.Sprintf("%s/user@%d.service.d/racksail-slice.conf", system.UnitDir, uid)
}

func lingerFile(user string) string { return "/var/lib/systemd/linger/" + user }

func (c *containers) EnableRootless(ctx context.Context, s system.RootlessSetup) (bool, error) {
	ref := system.EngineRef{Runtime: system.RuntimePodman, User: s.User, UID: s.UID}
	if err := ref.Validate(); err != nil {
		return false, err
	}
	if s.UID == 0 || s.Slice != system.AccountSlice(s.User) {
		return false, fmt.Errorf("rootless Podman of %s needs its user ID and its account's slice: %w", s.User, system.ErrInvalid)
	}
	f := &files{c.h}
	changed := false
	dropIn := rootlessDropIn(s.UID)
	content := []byte("[Service]\nSlice=" + s.Slice + "\n")
	if current, err := f.ReadFile(ctx, dropIn, 4096); err != nil || !bytes.Equal(current, content) {
		if err := f.Mkdir(ctx, dropIn[:strings.LastIndexByte(dropIn, '/')], 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
			return false, err
		}
		if err := f.WriteFile(ctx, dropIn, content, 0o644, system.Owner{}); err != nil {
			return false, err
		}
		if err := c.units.systemd.DaemonReload(ctx); err != nil {
			return false, err
		}
		changed = true
	}
	if _, err := f.Stat(ctx, lingerFile(s.User)); err != nil {
		if _, err := c.h.exec(ctx, progLoginctl, "enable-linger", s.User); err != nil {
			return false, err
		}
		changed = true
	}
	manager := fmt.Sprintf("user@%d.service", s.UID)
	if st, err := c.units.Status(ctx, manager); err != nil {
		return false, err
	} else if !st.Active() {
		if err := c.units.systemd.Start(ctx, manager); err != nil {
			return false, err
		}
		changed = true
	}
	machine := "--machine=" + s.User + "@"
	if _, err := c.h.exec(ctx, progSystemctl, "--user", machine, "is-active", "--quiet", "podman.socket"); err != nil {
		if _, err := c.h.exec(ctx, progSystemctl, "--user", machine, "enable", "--now", "podman.socket"); err != nil {
			return false, err
		}
		changed = true
	}
	// Podman has no daemon to start containers when the server boots; its
	// restart service does, for the user's systemd that lingers.
	if _, err := c.h.exec(ctx, progSystemctl, "--user", machine, "is-enabled", "--quiet", "podman-restart.service"); err != nil {
		if _, err := c.h.exec(ctx, progSystemctl, "--user", machine, "enable", "podman-restart.service"); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

func (c *containers) DisableRootless(ctx context.Context, user string, purge bool) (bool, error) {
	u, err := (&users{c.h}).LookupUser(ctx, user)
	if err != nil {
		return false, err
	}
	// Only an account's user has a rootless Podman here: root's would be
	// the server's own, which a purge would reset.
	ref := system.EngineRef{Runtime: system.RuntimePodman, User: user, UID: u.UID}
	if err := ref.Reachable(); err != nil {
		return false, err
	}
	f := &files{c.h}
	changed := false
	machine := "--machine=" + user + "@"
	if _, err := c.h.exec(ctx, progSystemctl, "--user", machine, "is-enabled", "--quiet", "podman.socket"); err == nil {
		if _, err := c.h.exec(ctx, progSystemctl, "--user", machine, "disable", "--now", "podman.socket", "podman.service"); err != nil {
			return false, err
		}
		changed = true
	}
	if purge {
		// The user's own Podman removes its images and containers, which
		// it stores as the user's subordinate IDs.
		cmd := system.Command{
			Path: progPodman, Args: []string{"system", "reset", "--force"}, User: user, Dir: u.Home,
			Env: []string{"HOME=" + u.Home, "XDG_RUNTIME_DIR=/run/user/" + strconv.Itoa(u.UID)}, Timeout: 30 * time.Minute,
		}
		if _, err := c.h.run.Run(ctx, cmd); err != nil {
			return false, err
		}
		changed = true
	}
	if _, err := f.Stat(ctx, lingerFile(user)); err == nil {
		if _, err := c.h.exec(ctx, progLoginctl, "disable-linger", user); err != nil {
			return false, err
		}
		changed = true
	}
	dropIn := rootlessDropIn(u.UID)
	if _, err := f.Stat(ctx, dropIn); err == nil {
		if err := f.RemoveAll(ctx, dropIn[:strings.LastIndexByte(dropIn, '/')]); err != nil {
			return false, err
		}
		if err := c.units.systemd.DaemonReload(ctx); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

// engineData are where the server's engines keep their images, containers
// and settings.
var engineData = map[string][]string{
	system.RuntimeDocker: {"/var/lib/docker", "/etc/docker"},
	system.RuntimePodman: {"/var/lib/containers", "/etc/containers/containers.conf.d/racksail.conf", "/etc/containers/registries.conf.d/racksail.conf"},
}

// engineScopes are the systemd scopes the server's engines run their
// containers in, with the systemd cgroup driver Debian's engines use.
var engineScopes = map[string][]string{
	system.RuntimeDocker: {"docker-*.scope"},
	system.RuntimePodman: {"libpod-*.scope", "libpod-conmon-*.scope"},
}

// engineUnits are the units that run the server's engines.
var engineUnits = map[string][]string{
	system.RuntimeDocker: {"docker.service", "docker.socket"},
	system.RuntimePodman: {"podman.service", "podman.socket"},
}

func (c *containers) RemoveEngineData(ctx context.Context, e system.EngineRef) (bool, error) {
	if err := e.Validate(); err != nil {
		return false, err
	}
	if e.Rootless() {
		return false, fmt.Errorf("an account's Podman keeps its data in the account: %w", system.ErrInvalid)
	}
	for _, u := range engineUnits[e.Runtime] {
		st, err := c.units.Status(ctx, u)
		if err != nil {
			return false, err
		}
		if st.Active() {
			return false, fmt.Errorf("%s is running; stop it first: %w", u, system.ErrInvalid)
		}
	}
	// Containers keep running without their engine: Docker Engine's while
	// it is stopped with live-restore on, and Podman's, which needs no
	// daemon. Whatever still runs in its scopes is stopped before the data
	// it runs on goes.
	changed := false
	scopes, err := c.units.List(ctx, engineScopes[e.Runtime]...)
	if err != nil {
		return false, err
	}
	for _, sc := range scopes {
		if !sc.Active() && sc.ActiveState != "activating" && sc.ActiveState != "deactivating" {
			continue
		}
		if err := c.units.Stop(ctx, sc.Name); err != nil {
			return false, fmt.Errorf("stopping the container in %s: %w", sc.Name, err)
		}
		changed = true
	}
	f := &files{c.h}
	for _, p := range engineData[e.Runtime] {
		if _, err := f.Stat(ctx, p); err != nil {
			continue
		}
		if err := f.RemoveAll(ctx, p); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// registryAuthHeader encodes credentials the way engines take them.
func registryAuthHeader(auth *system.RegistryAuth) http.Header {
	if auth == nil {
		return nil
	}
	raw, _ := json.Marshal(map[string]string{"username": auth.Username, "password": auth.Password, "serveraddress": auth.Server})
	return http.Header{"X-Registry-Auth": {base64.URLEncoding.EncodeToString(raw)}}
}

// pullWaits are the pauses before a pull is tried again that failed for
// something that passes.
var pullWaits = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}

// passingFailure matches what an engine says of a pull that a registry was
// too busy for, or that the network broke off. Engines only try some of
// these again by themselves.
var passingFailure = lazyregexp.New(`(?i)toomanyrequests|too many requests|internal server error|bad gateway|service unavailable|time-?out|connection reset|unexpected EOF|temporary failure`)

// hubLimit is in what Docker Hub says once a server has pulled all it may
// for some hours.
const hubLimit = "pull rate limit"

func (c *containers) PullImage(ctx context.Context, e system.EngineRef, ref string, auth *system.RegistryAuth) (system.ContainerImage, error) {
	for _, wait := range pullWaits {
		img, err := c.pullOnce(ctx, e, ref, auth)
		var failed *engineError
		if !errors.As(err, &failed) || !passingFailure.MatchString(failed.Message) || strings.Contains(failed.Message, hubLimit) {
			return img, err
		}
		select {
		case <-ctx.Done():
			return system.ContainerImage{}, err
		case <-time.After(wait):
		}
	}
	return c.pullOnce(ctx, e, ref, auth)
}

func (c *containers) pullOnce(ctx context.Context, e system.EngineRef, ref string, auth *system.RegistryAuth) (system.ContainerImage, error) {
	r, err := system.ParseImageRef(ref)
	if err != nil {
		return system.ContainerImage{}, err
	}
	q := url.Values{"fromImage": {r.Repository()}}
	if r.Digest != "" {
		q.Set("tag", r.Digest)
	} else {
		q.Set("tag", r.Tag)
	}
	resp, err := c.send(ctx, e, http.MethodPost, "/images/create", q, nil, registryAuthHeader(auth), 2*time.Hour)
	if err != nil {
		return system.ContainerImage{}, err
	}
	defer resp.Body.Close()
	// The answer is a stream of progress messages; a failure part way is
	// one of them.
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxEngineAnswer))
	for {
		var msg struct {
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := dec.Decode(&msg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return system.ContainerImage{}, fmt.Errorf("pulling %s: %w", ref, err)
		}
		if msg.Error != "" {
			return system.ContainerImage{}, fmt.Errorf("pulling %s: %w", ref, &engineError{Status: http.StatusBadGateway, Message: msg.Error})
		}
	}
	name := r.Tagged()
	if r.Digest != "" {
		name = r.WithDigest(r.Digest)
	}
	return c.InspectImage(ctx, e, name)
}

type engineImage struct {
	ID          string   `json:"Id"`
	RepoTags    []string `json:"RepoTags"`
	RepoDigests []string `json:"RepoDigests"`
	Size        int64    `json:"Size"`
	Created     any      `json:"Created"`
	Containers  *int     `json:"Containers"`
}

func (i engineImage) info() system.ContainerImage {
	out := system.ContainerImage{ID: i.ID, RepoTags: i.RepoTags, RepoDigests: i.RepoDigests, SizeBytes: i.Size, Containers: -1}
	switch v := i.Created.(type) {
	case string:
		out.Created, _ = time.Parse(time.RFC3339Nano, v)
	case float64:
		out.Created = time.Unix(int64(v), 0).UTC()
	}
	if i.Containers != nil {
		out.Containers = *i.Containers
	}
	return out
}

func (c *containers) InspectImage(ctx context.Context, e system.EngineRef, ref string) (system.ContainerImage, error) {
	var img engineImage
	if err := c.call(ctx, e, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil, nil, nil, &img); err != nil {
		return system.ContainerImage{}, err
	}
	return img.info(), nil
}

func (c *containers) TagImage(ctx context.Context, e system.EngineRef, image, ref string) error {
	r, err := system.ParseImageRef(ref)
	if err != nil {
		return err
	}
	q := url.Values{"repo": {r.Repository()}, "tag": {r.Tag}}
	return c.call(ctx, e, http.MethodPost, "/images/"+url.PathEscape(image)+"/tag", q, nil, nil, nil)
}

func (c *containers) Images(ctx context.Context, e system.EngineRef) ([]system.ContainerImage, error) {
	var list []engineImage
	if err := c.call(ctx, e, http.MethodGet, "/images/json", nil, nil, nil, &list); err != nil {
		return nil, err
	}
	out := make([]system.ContainerImage, 0, len(list))
	for _, i := range list {
		out = append(out, i.info())
	}
	return out, nil
}

func (c *containers) RemoveImage(ctx context.Context, e system.EngineRef, image string) error {
	return c.call(ctx, e, http.MethodDelete, "/images/"+url.PathEscape(image), nil, nil, nil, nil)
}

// The media types of manifests and indexes, which registries answer with
// the digest Racksail compares against what an engine pulled.
var manifestTypes = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// RegistryDigest asks the registry for the digest a tag points to, with a
// HEAD request of the distribution API, which Docker Hub doesn't count as a
// pull. Registries that want a token say where to get one.
func (c *containers) RegistryDigest(ctx context.Context, e system.EngineRef, ref string, auth *system.RegistryAuth) (string, error) {
	r, err := system.ParseImageRef(ref)
	if err != nil {
		return "", err
	}
	host := r.Domain
	if host == system.DockerHub {
		host = "registry-1.docker.io"
	}
	ident := r.Tag
	if r.Digest != "" {
		ident = r.Digest
	}
	target := "https://" + host + "/v2/" + r.Path + "/manifests/" + url.PathEscape(ident)
	hc := &http.Client{Timeout: time.Minute, Transport: c.h.http.Transport}
	ask := func(method, authz string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, target, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", manifestTypes)
		if authz != "" {
			req.Header.Set("Authorization", authz)
		}
		return hc.Do(req)
	}
	resp, err := ask(http.MethodHead, "")
	if err != nil {
		return "", fmt.Errorf("asking %s about %s: %w", host, ref, err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		authz, err := c.registryAuthorization(ctx, hc, resp.Header.Get("WWW-Authenticate"), auth)
		if err != nil {
			return "", fmt.Errorf("signing in to %s: %w", host, err)
		}
		if resp, err = ask(http.MethodHead, authz); err != nil {
			return "", fmt.Errorf("asking %s about %s: %w", host, ref, err)
		}
		resp.Body.Close()
		if d := resp.Header.Get("Docker-Content-Digest"); resp.StatusCode == http.StatusOK && d != "" {
			return d, nil
		}
		if resp.StatusCode == http.StatusOK {
			return c.digestByGet(ask, authz)
		}
	} else if resp.StatusCode == http.StatusOK {
		if d := resp.Header.Get("Docker-Content-Digest"); d != "" {
			return d, nil
		}
		return c.digestByGet(ask, "")
	}
	if resp.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("%s has no %s: %w", host, ref, system.ErrNotFound)
	}
	return "", fmt.Errorf("%s answered %s about %s", host, resp.Status, ref)
}

// digestByGet works the digest out of the manifest itself, for registries
// that don't say it.
func (c *containers) digestByGet(ask func(method, authz string) (*http.Response, error), authz string) (string, error) {
	resp, err := ask(http.MethodGet, authz)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the registry answered %s", resp.Status)
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(resp.Body, 4<<20)); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// registryAuthorization follows a registry's challenge: a bearer token
// from the realm it names, with the credentials when there are some, or
// basic authentication.
func (c *containers) registryAuthorization(ctx context.Context, hc *http.Client, challenge string, auth *system.RegistryAuth) (string, error) {
	scheme, params := parseChallenge(challenge)
	switch strings.ToLower(scheme) {
	case "basic":
		if auth == nil {
			return "", errors.New("the registry needs credentials")
		}
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(auth.Username+":"+auth.Password)), nil
	case "bearer":
	default:
		return "", fmt.Errorf("the registry asks for %q authentication", scheme)
	}
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Scheme != "https" {
		return "", fmt.Errorf("the registry's token service %q isn't an https address", params["realm"])
	}
	q := realm.Query()
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	if s := params["scope"]; s != "" {
		q.Set("scope", s)
	}
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	if auth != nil {
		req.SetBasicAuth(auth.Username, auth.Password)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the token service answered %s", resp.Status)
	}
	var tok struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok); err != nil {
		return "", err
	}
	if tok.Token == "" {
		tok.Token = tok.AccessToken
	}
	if tok.Token == "" {
		return "", errors.New("the token service gave no token")
	}
	return "Bearer " + tok.Token, nil
}

// parseChallenge reads a WWW-Authenticate header: its scheme and its
// parameters, whose values may be quoted.
func parseChallenge(h string) (string, map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	params := map[string]string{}
	for rest != "" {
		rest = strings.TrimLeft(rest, " ,")
		key, after, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		key = strings.ToLower(strings.TrimSpace(key))
		var value string
		if strings.HasPrefix(after, `"`) {
			end := strings.IndexByte(after[1:], '"')
			if end < 0 {
				value, rest = after[1:], ""
			} else {
				value, rest = after[1:end+1], after[end+2:]
			}
		} else {
			value, rest, _ = strings.Cut(after, ",")
		}
		params[key] = strings.TrimSpace(value)
	}
	return scheme, params
}

type engineNetwork struct {
	ID         string            `json:"Id"`
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	EnableIPv6 bool              `json:"EnableIPv6"`
	Internal   bool              `json:"Internal"`
	Options    map[string]string `json:"Options"`
	Labels     map[string]string `json:"Labels"`
	IPAM       struct {
		Config []struct {
			Subnet  string `json:"Subnet"`
			Gateway string `json:"Gateway"`
			IPRange string `json:"IPRange"`
		} `json:"Config"`
	} `json:"IPAM"`
	Containers map[string]struct {
		Name string `json:"Name"`
	} `json:"Containers"`
}

func (n engineNetwork) info() system.NetworkInfo {
	out := system.NetworkInfo{ID: n.ID, Name: n.Name, Driver: n.Driver, IPv6: n.EnableIPv6, Internal: n.Internal, Options: n.Options, Labels: n.Labels}
	for _, cfg := range n.IPAM.Config {
		out.Subnets = append(out.Subnets, system.NetworkSubnet{Subnet: cfg.Subnet, Gateway: cfg.Gateway, IPRange: cfg.IPRange})
	}
	for _, ctr := range n.Containers {
		out.Containers = append(out.Containers, ctr.Name)
	}
	return out
}

func (c *containers) Networks(ctx context.Context, e system.EngineRef) ([]system.NetworkInfo, error) {
	var list []engineNetwork
	if err := c.call(ctx, e, http.MethodGet, "/networks", nil, nil, nil, &list); err != nil {
		return nil, err
	}
	out := make([]system.NetworkInfo, 0, len(list))
	for _, n := range list {
		// Lists leave out who is attached; the network's own answer says.
		var full engineNetwork
		if err := c.call(ctx, e, http.MethodGet, "/networks/"+url.PathEscape(n.ID), nil, nil, nil, &full); err == nil {
			n = full
		}
		out = append(out, n.info())
	}
	return out, nil
}

func (c *containers) CreateNetwork(ctx context.Context, e system.EngineRef, spec system.ContainerNetworkSpec) error {
	body, err := spec.CreateBody()
	if err != nil {
		return err
	}
	return c.call(ctx, e, http.MethodPost, "/networks/create", nil, body, nil, nil)
}

func (c *containers) RemoveNetwork(ctx context.Context, e system.EngineRef, name string) error {
	return c.call(ctx, e, http.MethodDelete, "/networks/"+url.PathEscape(name), nil, nil, nil, nil)
}

func (c *containers) ConnectNetwork(ctx context.Context, e system.EngineRef, network, container string, att system.NetworkAttachment) error {
	ep := map[string]any{}
	if len(att.Aliases) > 0 {
		ep["Aliases"] = att.Aliases
	}
	if att.IPv4 != "" || att.IPv6 != "" {
		ipam := map[string]string{}
		if att.IPv4 != "" {
			ipam["IPv4Address"] = att.IPv4
		}
		if att.IPv6 != "" {
			ipam["IPv6Address"] = att.IPv6
		}
		ep["IPAMConfig"] = ipam
	}
	body, _ := json.Marshal(map[string]any{"Container": container, "EndpointConfig": ep})
	return c.call(ctx, e, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", nil, body, nil, nil)
}

type engineContainer struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Image  string `json:"Image"`
	Config struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
		Tty    bool              `json:"Tty"`
	} `json:"Config"`
	State struct {
		Status     string `json:"Status"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
		ExitCode   int    `json:"ExitCode"`
		Health     *struct {
			Status string `json:"Status"`
			Log    []struct {
				ExitCode int    `json:"ExitCode"`
				Output   string `json:"Output"`
			} `json:"Log"`
		} `json:"Health"`
	} `json:"State"`
	RestartCount int `json:"RestartCount"`
	HostConfig   struct {
		RestartPolicy struct {
			Name              string `json:"Name"`
			MaximumRetryCount int    `json:"MaximumRetryCount"`
		} `json:"RestartPolicy"`
		NetworkMode string   `json:"NetworkMode"`
		Privileged  bool     `json:"Privileged"`
		CapAdd      []string `json:"CapAdd"`
		Devices     []struct {
			PathOnHost string `json:"PathOnHost"`
		} `json:"Devices"`
	} `json:"HostConfig"`
	// Mounts lists what it mounts however it was asked for, as binds or as
	// mounts.
	Mounts []struct {
		Type   string `json:"Type"`
		Source string `json:"Source"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"Ports"`
		Networks map[string]struct {
			IPAddress         string `json:"IPAddress"`
			GlobalIPv6Address string `json:"GlobalIPv6Address"`
			MacAddress        string `json:"MacAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

func engineTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Year() < 2000 {
		return time.Time{}
	}
	return t.UTC()
}

func (c engineContainer) info() system.ContainerInfo {
	out := system.ContainerInfo{
		ID: c.ID, Name: strings.TrimPrefix(c.Name, "/"), Image: c.Config.Image, ImageID: c.Image, State: c.State.Status,
		StartedAt: engineTime(c.State.StartedAt), FinishedAt: engineTime(c.State.FinishedAt), ExitCode: c.State.ExitCode,
		RestartCount: c.RestartCount, Labels: c.Config.Labels,
		Restart: c.HostConfig.RestartPolicy.Name, MaxRetries: c.HostConfig.RestartPolicy.MaximumRetryCount,
		Privileged: c.HostConfig.Privileged, CapAdd: c.HostConfig.CapAdd,
	}
	if other, ok := strings.CutPrefix(c.HostConfig.NetworkMode, "container:"); ok {
		out.NetworkOf = other
	}
	for _, m := range c.Mounts {
		if m.Type == "bind" {
			out.Binds = append(out.Binds, m.Source)
		}
	}
	for _, d := range c.HostConfig.Devices {
		out.Devices = append(out.Devices, d.PathOnHost)
	}
	if out.Restart == "" {
		out.Restart = "no"
	}
	if h := c.State.Health; h != nil {
		out.Health = h.Status
		// The engine keeps the check's last few runs, the newest last.
		if n := len(h.Log); n > 0 && h.Log[n-1].ExitCode != 0 {
			out.HealthOutput = strings.TrimSpace(h.Log[n-1].Output)
		}
	}
	for key, bindings := range c.NetworkSettings.Ports {
		port, proto, _ := strings.Cut(key, "/")
		cp, _ := strconv.Atoi(port)
		for _, b := range bindings {
			hp, _ := strconv.Atoi(b.HostPort)
			out.Ports = append(out.Ports, system.PortBinding{HostIP: b.HostIP, HostPort: uint16(hp), ContainerPort: uint16(cp), Protocol: proto})
		}
	}
	if len(c.NetworkSettings.Networks) > 0 {
		out.Networks = map[string]system.NetworkEndpoint{}
		for name, n := range c.NetworkSettings.Networks {
			out.Networks[name] = system.NetworkEndpoint{IPv4: n.IPAddress, IPv6: n.GlobalIPv6Address, MAC: n.MacAddress}
		}
	}
	return out
}

func (c *containers) ListContainers(ctx context.Context, e system.EngineRef, labels map[string]string) ([]system.ContainerInfo, error) {
	q := url.Values{"all": {"true"}}
	if len(labels) > 0 {
		var filter []string
		for _, k := range system.SortedLabels(labels) {
			filter = append(filter, k+"="+labels[k])
		}
		raw, _ := json.Marshal(map[string][]string{"label": filter})
		q.Set("filters", string(raw))
	}
	var list []struct {
		ID string `json:"Id"`
	}
	if err := c.call(ctx, e, http.MethodGet, "/containers/json", q, nil, nil, &list); err != nil {
		return nil, err
	}
	out := make([]system.ContainerInfo, 0, len(list))
	for _, l := range list {
		info, err := c.InspectContainer(ctx, e, l.ID)
		if errors.Is(err, system.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}

func (c *containers) inspect(ctx context.Context, e system.EngineRef, name string) (engineContainer, error) {
	var ctr engineContainer
	err := c.call(ctx, e, http.MethodGet, "/containers/"+url.PathEscape(name)+"/json", nil, nil, nil, &ctr)
	return ctr, err
}

func (c *containers) InspectContainer(ctx context.Context, e system.EngineRef, name string) (system.ContainerInfo, error) {
	ctr, err := c.inspect(ctx, e, name)
	if err != nil {
		return system.ContainerInfo{}, err
	}
	return ctr.info(), nil
}

func (c *containers) CreateContainer(ctx context.Context, e system.EngineRef, spec system.ContainerSpec) (string, error) {
	body, err := spec.CreateBody(spec.Image)
	if err != nil {
		return "", err
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.call(ctx, e, http.MethodPost, "/containers/create", url.Values{"name": {spec.Name}}, body, nil, &created); err != nil {
		return "", err
	}
	for _, n := range spec.LaterNetworks() {
		if err := c.ConnectNetwork(ctx, e, n.Network, created.ID, n); err != nil {
			return created.ID, err
		}
	}
	return created.ID, nil
}

func (c *containers) control(ctx context.Context, e system.EngineRef, name, verb string, timeout time.Duration) error {
	var q url.Values
	if timeout > 0 {
		q = url.Values{"t": {strconv.Itoa(int(timeout / time.Second))}}
	}
	return c.call(ctx, e, http.MethodPost, "/containers/"+url.PathEscape(name)+"/"+verb, q, nil, nil, nil)
}

func (c *containers) StartContainer(ctx context.Context, e system.EngineRef, name string) error {
	return c.control(ctx, e, name, "start", 0)
}

func (c *containers) StopContainer(ctx context.Context, e system.EngineRef, name string, timeout time.Duration) error {
	return c.control(ctx, e, name, "stop", timeout)
}

func (c *containers) RestartContainer(ctx context.Context, e system.EngineRef, name string, timeout time.Duration) error {
	return c.control(ctx, e, name, "restart", timeout)
}

func (c *containers) PauseContainer(ctx context.Context, e system.EngineRef, name string) error {
	return c.control(ctx, e, name, "pause", 0)
}

func (c *containers) UnpauseContainer(ctx context.Context, e system.EngineRef, name string) error {
	return c.control(ctx, e, name, "unpause", 0)
}

func (c *containers) RemoveContainer(ctx context.Context, e system.EngineRef, name string) error {
	return c.call(ctx, e, http.MethodDelete, "/containers/"+url.PathEscape(name), url.Values{"force": {"true"}}, nil, nil, nil)
}

// logQuery is what the engine's log call is asked: both streams with their
// timestamps, the last lines, the lines since a time, and whether to follow.
func logQuery(opts system.LogOptions, follow bool) url.Values {
	q := url.Values{"stdout": {"true"}, "stderr": {"true"}, "timestamps": {"true"}}
	if opts.Tail > 0 {
		q.Set("tail", strconv.Itoa(opts.Tail))
	} else if follow && opts.Since.IsZero() {
		// Only what is written from now on; with since, everything after it.
		q.Set("tail", "0")
	}
	if !opts.Since.IsZero() {
		q.Set("since", strconv.FormatFloat(float64(opts.Since.UnixNano())/1e9, 'f', 9, 64))
	}
	if follow {
		q.Set("follow", "true")
	}
	return q
}

func (c *containers) Logs(ctx context.Context, e system.EngineRef, name string, opts system.LogOptions) ([]system.LogLine, error) {
	ctr, err := c.inspect(ctx, e, name)
	if err != nil {
		return nil, err
	}
	resp, err := c.send(ctx, e, http.MethodGet, "/containers/"+url.PathEscape(name)+"/logs", logQuery(opts, false), nil, nil, time.Minute)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return readLogs(io.LimitReader(resp.Body, maxLogBytes), ctr.Config.Tty, opts.Since)
}

// FollowLogs follows the engine's own log stream, which it ends when the
// container stops.
func (c *containers) FollowLogs(ctx context.Context, e system.EngineRef, name string, opts system.LogOptions, fn func(system.LogLine) error) error {
	ctr, err := c.inspect(ctx, e, name)
	if err != nil {
		return err
	}
	resp, err := c.send(ctx, e, http.MethodGet, "/containers/"+url.PathEscape(name)+"/logs", logQuery(opts, true), nil, nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// The answer ends when ctx does only once the connection is closed.
	stop := context.AfterFunc(ctx, func() { resp.Body.Close() })
	defer stop()
	err = decodeLogs(resp.Body, ctr.Config.Tty, opts.Since, fn)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// readLogs reads an engine's log answer: lines with timestamps in front,
// as frames that say which stream they come from, or as they are for
// containers with a terminal.
func readLogs(r io.Reader, tty bool, since time.Time) ([]system.LogLine, error) {
	var out []system.LogLine
	err := decodeLogs(r, tty, since, func(l system.LogLine) error {
		out = append(out, l)
		return nil
	})
	return out, err
}

// maxLogLine bounds a line the engine sends; longer ones are cut there.
const maxLogLine = 1 << 20

// decodeLogs reads an engine's log answer as it comes, calling fn for
// each whole line. Lines without a timestamp keep a zero time. A line at
// since itself is the engine's own answer to since, so it is kept.
func decodeLogs(r io.Reader, tty bool, since time.Time, fn func(system.LogLine) error) error {
	emit := func(stream string, line []byte) error {
		text := strings.TrimSuffix(string(line), "\r")
		ts, rest, _ := strings.Cut(text, " ")
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			t, rest = time.Time{}, text
		}
		if !since.IsZero() && !t.IsZero() && t.Before(since) {
			return nil
		}
		return fn(system.LogLine{Time: t.UTC(), Stream: stream, Text: rest})
	}
	partial := map[string][]byte{}
	// lines hands each whole line of data to emit and keeps what follows
	// the last newline for the next part.
	lines := func(stream string, data []byte) error {
		buf := append(partial[stream], data...)
		for {
			i := bytes.IndexByte(buf, '\n')
			if i < 0 {
				break
			}
			if err := emit(stream, buf[:i]); err != nil {
				return err
			}
			buf = buf[i+1:]
		}
		if len(buf) > maxLogLine {
			if err := emit(stream, buf[:maxLogLine]); err != nil {
				return err
			}
			buf = nil
		}
		partial[stream] = append([]byte(nil), buf...)
		return nil
	}
	flush := func() error {
		for _, stream := range []string{"stdout", "stderr"} {
			if rest := partial[stream]; len(rest) > 0 {
				partial[stream] = nil
				if err := emit(stream, rest); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if tty {
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				if err := lines("stdout", buf[:n]); err != nil {
					return err
				}
			}
			if errors.Is(err, io.EOF) {
				return flush()
			}
			if err != nil {
				return err
			}
		}
	}
	br := bufio.NewReader(r)
	for {
		var header [8]byte
		if _, err := io.ReadFull(br, header[:]); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return flush()
		} else if err != nil {
			return err
		}
		size := binary.BigEndian.Uint32(header[4:])
		if size > maxLogLine {
			return fmt.Errorf("the engine sent a frame of %d bytes", size)
		}
		frame := make([]byte, size)
		if _, err := io.ReadFull(br, frame); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return flush()
			}
			return err
		}
		stream := "stdout"
		if header[0] == 2 {
			stream = "stderr"
		}
		if err := lines(stream, frame); err != nil {
			return err
		}
	}
}

func (c *containers) UpdateRestart(ctx context.Context, e system.EngineRef, name, policy string, maxRetries int) error {
	switch policy {
	case "", "no", "always", "unless-stopped", "on-failure":
	default:
		return fmt.Errorf("restart policy %q: %w", policy, system.ErrInvalid)
	}
	if policy == "" {
		policy = "no"
	}
	body, _ := json.Marshal(map[string]any{"RestartPolicy": map[string]any{"Name": policy, "MaximumRetryCount": maxRetries}})
	return c.call(ctx, e, http.MethodPost, "/containers/"+url.PathEscape(name)+"/update", nil, body, nil, nil)
}

func (c *containers) Stats(ctx context.Context, e system.EngineRef, name string) (system.ContainerStats, error) {
	var s struct {
		Read     string `json:"read"`
		CPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemUsage uint64 `json:"system_cpu_usage"`
			OnlineCPUs  int    `json:"online_cpus"`
		} `json:"cpu_stats"`
		PreCPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemUsage uint64 `json:"system_cpu_usage"`
		} `json:"precpu_stats"`
		MemoryStats struct {
			Usage int64            `json:"usage"`
			Limit int64            `json:"limit"`
			Stats map[string]int64 `json:"stats"`
		} `json:"memory_stats"`
		Networks map[string]struct {
			RxBytes int64 `json:"rx_bytes"`
			TxBytes int64 `json:"tx_bytes"`
		} `json:"networks"`
		BlkioStats struct {
			IOServiceBytesRecursive []struct {
				Op    string `json:"op"`
				Value int64  `json:"value"`
			} `json:"io_service_bytes_recursive"`
		} `json:"blkio_stats"`
		PidsStats struct {
			Current int64 `json:"current"`
		} `json:"pids_stats"`
	}
	q := url.Values{"stream": {"false"}}
	if err := c.call(ctx, e, http.MethodGet, "/containers/"+url.PathEscape(name)+"/stats", q, nil, nil, &s); err != nil {
		return system.ContainerStats{}, err
	}
	out := system.ContainerStats{Time: engineTime(s.Read), MemoryLimitBytes: s.MemoryStats.Limit, PIDs: s.PidsStats.Current}
	if out.Time.IsZero() {
		out.Time = time.Now().UTC()
	}
	cpu := float64(s.CPUStats.CPUUsage.TotalUsage) - float64(s.PreCPUStats.CPUUsage.TotalUsage)
	sys := float64(s.CPUStats.SystemUsage) - float64(s.PreCPUStats.SystemUsage)
	if cpu > 0 && sys > 0 {
		cpus := s.CPUStats.OnlineCPUs
		if cpus == 0 {
			cpus = 1
		}
		out.CPUPercent = cpu / sys * float64(cpus) * 100
	}
	// Memory the kernel can take back at once isn't counted, as docker
	// stats doesn't.
	out.MemoryBytes = s.MemoryStats.Usage - s.MemoryStats.Stats["inactive_file"]
	if out.MemoryBytes < 0 {
		out.MemoryBytes = s.MemoryStats.Usage
	}
	for _, n := range s.Networks {
		out.NetRxBytes += n.RxBytes
		out.NetTxBytes += n.TxBytes
	}
	for _, b := range s.BlkioStats.IOServiceBytesRecursive {
		switch strings.ToLower(b.Op) {
		case "read":
			out.BlockReadBytes += b.Value
		case "write":
			out.BlockWriteBytes += b.Value
		}
	}
	return out, nil
}

func (c *containers) Exec(ctx context.Context, e system.EngineRef, name string, spec system.ExecSpec) (system.ExecSession, error) {
	if len(spec.Cmd) == 0 {
		return nil, fmt.Errorf("exec needs a command: %w", system.ErrInvalid)
	}
	create := map[string]any{
		"AttachStdin": true, "AttachStdout": true, "AttachStderr": true, "Tty": spec.Tty, "Cmd": spec.Cmd,
	}
	if spec.User != "" {
		create["User"] = spec.User
	}
	if len(spec.Env) > 0 {
		create["Env"] = spec.Env
	}
	if spec.Cols > 0 && spec.Rows > 0 {
		create["ConsoleSize"] = []uint16{spec.Rows, spec.Cols}
	}
	body, _ := json.Marshal(create)
	var made struct {
		ID string `json:"Id"`
	}
	if err := c.call(ctx, e, http.MethodPost, "/containers/"+url.PathEscape(name)+"/exec", nil, body, nil, &made); err != nil {
		return nil, err
	}
	start, _ := json.Marshal(map[string]any{"Detach": false, "Tty": spec.Tty})
	header := http.Header{"Connection": {"Upgrade"}, "Upgrade": {"tcp"}}
	resp, err := c.send(ctx, e, http.MethodPost, "/exec/"+url.PathEscape(made.ID)+"/start", nil, start, header, 0)
	if err != nil {
		return nil, err
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if resp.StatusCode != http.StatusSwitchingProtocols || !ok {
		resp.Body.Close()
		return nil, fmt.Errorf("%s didn't hand over the connection to the command (%s)", e, resp.Status)
	}
	s := &execSession{c: c, e: e, id: made.ID, conn: rwc, tty: spec.Tty}
	if !spec.Tty {
		s.reader = &demuxReader{r: bufio.NewReader(rwc)}
	}
	return s, nil
}

// execSession is a command running in a container, over the connection the
// engine handed over.
type execSession struct {
	c      *containers
	e      system.EngineRef
	id     string
	conn   io.ReadWriteCloser
	tty    bool
	reader io.Reader
}

func (s *execSession) Read(p []byte) (int, error) {
	if s.reader != nil {
		return s.reader.Read(p)
	}
	return s.conn.Read(p)
}

func (s *execSession) Write(p []byte) (int, error) { return s.conn.Write(p) }

func (s *execSession) Close() error { return s.conn.Close() }

func (s *execSession) Resize(ctx context.Context, cols, rows uint16) error {
	q := url.Values{"h": {strconv.Itoa(int(rows))}, "w": {strconv.Itoa(int(cols))}}
	return s.c.call(ctx, s.e, http.MethodPost, "/exec/"+url.PathEscape(s.id)+"/resize", q, nil, nil, nil)
}

func (s *execSession) ExitCode(ctx context.Context) (int, error) {
	for {
		var st struct {
			Running  bool `json:"Running"`
			ExitCode int  `json:"ExitCode"`
		}
		if err := s.c.call(ctx, s.e, http.MethodGet, "/exec/"+url.PathEscape(s.id)+"/json", nil, nil, nil, &st); err != nil {
			return -1, err
		}
		if !st.Running {
			return st.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// demuxReader reads the output of a command without a terminal, which the
// engine sends in frames that say which stream they come from.
type demuxReader struct {
	r    *bufio.Reader
	left uint32
}

func (d *demuxReader) Read(p []byte) (int, error) {
	for d.left == 0 {
		var header [8]byte
		if _, err := io.ReadFull(d.r, header[:]); err != nil {
			return 0, err
		}
		d.left = binary.BigEndian.Uint32(header[4:])
	}
	if uint32(len(p)) > d.left {
		p = p[:d.left]
	}
	n, err := d.r.Read(p)
	d.left -= uint32(n)
	return n, err
}

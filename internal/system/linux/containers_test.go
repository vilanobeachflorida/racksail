package linux

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// fakeEngine answers the Docker Engine API from handlers by method and
// path, without the API version, and records what it was sent.
type fakeEngine struct {
	mu      sync.Mutex
	routes  map[string]http.HandlerFunc
	calls   []string
	bodies  map[string][]byte
	sockets []string
}

func (f *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/v1.41")
	key := r.Method + " " + p
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, key)
	f.bodies[key] = body
	f.mu.Unlock()
	if h, ok := f.routes[key]; ok {
		h(w, r)
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"no such thing: `+p+`"}`)
}

func (f *fakeEngine) body(key string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[key]
}

// engineBackend is a backend whose engines are the fake, wherever their
// sockets are.
func engineBackend(t *testing.T, routes map[string]http.HandlerFunc) (*system.Backend, *fakeEngine, *fakeRunner, *fakeSystemd, string) {
	t.Helper()
	b, runner, sd, root := newTestBackend(t, nil)
	f := &fakeEngine{routes: routes, bodies: map[string][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := b.Containers.(*containers)
	c.dial = func(ctx context.Context, e system.EngineRef) (net.Conn, error) {
		f.mu.Lock()
		f.sockets = append(f.sockets, e.Socket())
		f.mu.Unlock()
		var d net.Dialer
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	return b, f, runner, sd, root
}

func answer(v any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
}

var dockerRef = system.EngineRef{Runtime: system.RuntimeDocker}

func TestContainersPingAndImages(t *testing.T) {
	ctx := context.Background()
	b, f, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"GET /version": answer(map[string]any{"Version": "5.4.2", "ApiVersion": "1.41"}),
		"GET /info": answer(map[string]any{
			"Containers": 3, "ContainersRunning": 2, "Images": 5, "Driver": "overlay",
			"DockerRootDir": "/home/acme/.local/share/containers/storage", "CgroupDriver": "systemd",
			"SecurityOptions": []string{"name=seccomp", "name=rootless"},
		}),
		"GET /images/json": answer([]map[string]any{
			{"Id": "sha256:aaa", "RepoTags": []string{"nginx:1.27"}, "RepoDigests": []string{"nginx@sha256:bbb"}, "Size": 70_000_000, "Created": 1_760_000_000, "Containers": 1},
			{"Id": "sha256:ccc", "RepoTags": nil, "Size": 10, "Created": "2026-10-01T10:00:00Z"},
		}),
	})
	rootless := system.EngineRef{Runtime: system.RuntimePodman, User: "acme", UID: 20001}
	info, err := b.Containers.Ping(ctx, rootless)
	if err != nil {
		t.Fatal(err)
	}
	want := system.EngineInfo{
		Runtime: system.RuntimePodman, Version: "5.4.2", APIVersion: "1.41", Containers: 3, Running: 2, Images: 5,
		StorageDriver: "overlay", DataRoot: "/home/acme/.local/share/containers/storage", CgroupDriver: "systemd", Rootless: true,
	}
	if info != want {
		t.Errorf("info = %+v\nwant %+v", info, want)
	}
	if f.sockets[0] != "/run/user/20001/podman/podman.sock" {
		t.Errorf("the rootless engine was reached at %s", f.sockets[0])
	}
	images, err := b.Containers.Images(ctx, dockerRef)
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 || images[0].Containers != 1 || images[0].Created.Unix() != 1_760_000_000 || images[1].Containers != -1 || images[1].Created.IsZero() {
		t.Errorf("images = %+v", images)
	}
	if d := images[0].Digest("docker.io/library/nginx"); d != "sha256:bbb" {
		t.Errorf("digest = %q", d)
	}
	if f.sockets[len(f.sockets)-1] != system.DockerSocket {
		t.Errorf("Docker Engine was reached at %s", f.sockets[len(f.sockets)-1])
	}
}

func TestContainersEngineStopped(t *testing.T) {
	b, _, _, _ := newTestBackend(t, nil)
	// No engine listens: its socket isn't there, or nothing answers on it.
	for _, errno := range []syscall.Errno{syscall.ENOENT, syscall.ECONNREFUSED} {
		b.Containers.(*containers).dial = func(ctx context.Context, e system.EngineRef) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", errno)}
		}
		if _, err := b.Containers.Ping(context.Background(), dockerRef); !errors.Is(err, system.ErrEngineStopped) {
			t.Errorf("%v: %v", errno, err)
		}
	}
}

func TestContainersPull(t *testing.T) {
	ctx := context.Background()
	var auth string
	b, f, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"POST /images/create": func(w http.ResponseWriter, r *http.Request) {
			auth = r.Header.Get("X-Registry-Auth")
			if r.URL.Query().Get("tag") == "broken" {
				_, _ = io.WriteString(w, `{"status":"Pulling"}`+"\n"+`{"error":"manifest unknown","errorDetail":{"message":"manifest unknown"}}`+"\n")
				return
			}
			_, _ = io.WriteString(w, `{"status":"Pulling from library/nginx"}`+"\n"+`{"status":"Download complete"}`+"\n")
		},
		"GET /images/docker.io/library/nginx:1.27/json": answer(map[string]any{
			"Id": "sha256:aaa", "RepoTags": []string{"nginx:1.27"}, "RepoDigests": []string{"nginx@sha256:bbb"}, "Size": 70_000_000,
		}),
	})
	img, err := b.Containers.PullImage(ctx, dockerRef, "nginx:1.27", &system.RegistryAuth{Server: "docker.io", Username: "me", Password: "token"})
	if err != nil {
		t.Fatal(err)
	}
	if img.ID != "sha256:aaa" {
		t.Errorf("image = %+v", img)
	}
	raw, err := base64.URLEncoding.DecodeString(auth)
	if err != nil || !strings.Contains(string(raw), `"username":"me"`) || !strings.Contains(string(raw), `"password":"token"`) {
		t.Errorf("the registry's credentials went as %q", raw)
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "POST /images/create") {
		t.Errorf("calls = %v", f.calls)
	}
	if _, err := b.Containers.PullImage(ctx, dockerRef, "nginx:broken", nil); err == nil || !strings.Contains(err.Error(), "manifest unknown") {
		t.Errorf("a pull that failed part way: %v", err)
	}
	if _, err := b.Containers.PullImage(ctx, dockerRef, "Not An Image", nil); err == nil {
		t.Error("a reference that isn't one was pulled")
	}
}

// A registry that is too busy for a moment, as GitHub's says it is at
// times, doesn't fail a pull. One that has no such image does at once, and
// so does Docker Hub for a server that has pulled all it may.
func TestPullsAreTriedAgain(t *testing.T) {
	defer func(was []time.Duration) { pullWaits = was }(pullWaits)
	pullWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	for _, tc := range []struct {
		answers []string
		tries   int
		failure string
	}{
		{[]string{"", "toomanyrequests: retry-after: 1.207351ms, allowed: 44000/minute", "received unexpected HTTP status: 503 Service Unavailable", "net/http: TLS handshake timeout"}, 4, ""},
		{[]string{"unexpected status from HEAD request to https://ghcr.io/v2/shop/app/manifests/1: 429 Too Many Requests"}, 4, "429 Too Many Requests"},
		{[]string{"manifest unknown"}, 1, "manifest unknown"},
		{[]string{"toomanyrequests: You have reached your unauthenticated pull rate limit."}, 1, "pull rate limit"},
	} {
		// The last of the answers comes first, as the body of the engine's own
		// refusal, and the others part way through a pull.
		left := tc.answers
		b, f, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
			"POST /images/create": func(w http.ResponseWriter, r *http.Request) {
				say := left[len(left)-1]
				switch {
				case say == "":
					_, _ = io.WriteString(w, `{"status":"Download complete"}`+"\n")
				case len(left) == len(tc.answers):
					w.WriteHeader(http.StatusInternalServerError)
					_ = json.NewEncoder(w).Encode(map[string]string{"message": say})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"error": say, "errorDetail": map[string]string{"message": say}})
				}
				left = left[:max(1, len(left)-1)]
			},
			"GET /images/docker.io/library/nginx:1.27/json": answer(map[string]any{"Id": "sha256:aaa"}),
		})
		img, err := b.Containers.PullImage(t.Context(), dockerRef, "nginx:1.27", nil)
		tries := 0
		for _, c := range f.calls {
			if c == "POST /images/create" {
				tries++
			}
		}
		if tries != tc.tries || (err == nil) != (tc.failure == "") || err != nil && !strings.Contains(err.Error(), tc.failure) || err == nil && img.ID != "sha256:aaa" {
			t.Errorf("%q: %d tries, %+v, %v", tc.answers, tries, img, err)
		}
	}
	// Nobody waits for a change that was stopped.
	pullWaits = []time.Duration{time.Hour}
	ctx, cancel := context.WithCancel(t.Context())
	b, _, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"POST /images/create": func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"error":"toomanyrequests: retry-after: 1s"}`+"\n")
			time.AfterFunc(10*time.Millisecond, cancel)
		},
	})
	if _, err := b.Containers.PullImage(ctx, dockerRef, "nginx:1.27", nil); err == nil {
		t.Error("a pull that was stopped went through")
	}
}

func TestContainersCreateRunAndRemove(t *testing.T) {
	ctx := context.Background()
	inspected := map[string]any{
		"Id": "c1", "Name": "/jellyfin", "Image": "sha256:aaa",
		"Config": map[string]any{"Image": "docker.io/jellyfin/jellyfin:10.10", "Labels": map[string]string{system.LabelOwner: "app_1"}},
		"State": map[string]any{
			"Status": "running", "StartedAt": "2026-10-19T10:00:00.5Z", "FinishedAt": "0001-01-01T00:00:00Z", "ExitCode": 0,
			"Health": map[string]any{"Status": "healthy", "Log": []map[string]any{
				{"ExitCode": 7, "Output": "curl: (7) Failed to connect"}, {"ExitCode": 0, "Output": "fine"},
			}},
		},
		"RestartCount": 2,
		"NetworkSettings": map[string]any{
			"Ports":    map[string]any{"8096/tcp": []map[string]string{{"HostIp": "127.0.0.1", "HostPort": "20001"}}},
			"Networks": map[string]any{"racksail": map[string]string{"IPAddress": "172.30.0.5", "MacAddress": "02:42:ac:1e:00:05"}},
		},
	}
	b, f, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"POST /containers/create": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("name") != "jellyfin" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			answer(map[string]string{"Id": "c1"})(w, r)
		},
		"POST /networks/lan/connect":     func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) },
		"POST /containers/c1/start":      func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) },
		"POST /containers/jellyfin/stop": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotModified) },
		"GET /containers/json": func(w http.ResponseWriter, r *http.Request) {
			answer([]map[string]string{{"Id": "c1"}, {"Id": "gone"}})(w, r)
		},
		"GET /containers/c1/json":       answer(inspected),
		"GET /containers/jellyfin/json": answer(inspected),
		"DELETE /containers/jellyfin": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("force") != "true" {
				w.WriteHeader(http.StatusBadRequest)
			}
		},
		"DELETE /containers/missing": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"No such container: missing"}`)
		},
	})
	spec := system.ContainerSpec{
		Name: "jellyfin", Image: "docker.io/jellyfin/jellyfin:10.10", Network: "racksail",
		Networks: []system.NetworkAttachment{{Network: "racksail"}, {Network: "lan", IPv4: "192.168.1.40", Aliases: []string{"films"}}},
		Ports:    []system.PortBinding{{HostIP: "127.0.0.1", HostPort: 20001, ContainerPort: 8096, Protocol: "tcp"}},
	}
	id, err := b.Containers.CreateContainer(ctx, dockerRef, spec)
	if err != nil || id != "c1" {
		t.Fatalf("created %q: %v", id, err)
	}
	want, _ := spec.CreateBody(spec.Image)
	if got := f.body("POST /containers/create"); string(got) != string(want) {
		t.Errorf("create body = %s\nwant %s", got, want)
	}
	var connect struct {
		Container      string
		EndpointConfig struct {
			Aliases    []string
			IPAMConfig map[string]string
		}
	}
	if err := json.Unmarshal(f.body("POST /networks/lan/connect"), &connect); err != nil || connect.Container != "c1" || connect.EndpointConfig.IPAMConfig["IPv4Address"] != "192.168.1.40" {
		t.Errorf("connect = %+v (%v)", connect, err)
	}
	if err := b.Containers.StartContainer(ctx, dockerRef, "c1"); err != nil {
		t.Error(err)
	}
	// Stopping a container that is stopped already is done.
	if err := b.Containers.StopContainer(ctx, dockerRef, "jellyfin", 10*time.Second); err != nil {
		t.Error(err)
	}
	list, err := b.Containers.ListContainers(ctx, dockerRef, map[string]string{system.LabelOwner: "app_1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("list = %+v", list)
	}
	c := list[0]
	if c.Name != "jellyfin" || c.State != "running" || c.Health != "healthy" || c.HealthOutput != "" || c.RestartCount != 2 || c.StartedAt.IsZero() || !c.FinishedAt.IsZero() ||
		len(c.Ports) != 1 || c.Ports[0].HostPort != 20001 || c.Networks["racksail"].IPv4 != "172.30.0.5" {
		t.Errorf("container = %+v", c)
	}
	calls := strings.Join(f.calls, "\n")
	if !strings.Contains(calls, "GET /containers/json") {
		t.Errorf("calls = %s", calls)
	}
	if err := b.Containers.RemoveContainer(ctx, dockerRef, "jellyfin"); err != nil {
		t.Error(err)
	}
	if err := b.Containers.RemoveContainer(ctx, dockerRef, "missing"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("removing a container that isn't there: %v", err)
	}
}

// frame is one frame of an engine's multiplexed output.
func frame(stream byte, text string) []byte {
	head := make([]byte, 8)
	head[0] = stream
	binary.BigEndian.PutUint32(head[4:], uint32(len(text)))
	return append(head, text...)
}

func TestContainersLogsAndStats(t *testing.T) {
	ctx := context.Background()
	b, _, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"GET /containers/web/json": answer(map[string]any{"Id": "c1", "Name": "/web", "Config": map[string]any{"Tty": false}}),
		"GET /containers/web/logs": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("timestamps") != "true" || r.URL.Query().Get("tail") != "50" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			// A line may arrive over two frames.
			_, _ = w.Write(frame(1, "2026-10-19T10:00:00.000000001Z started\n2026-10-19T10:00:01Z listen"))
			_, _ = w.Write(frame(1, "ing on :80\n"))
			_, _ = w.Write(frame(2, "2026-10-19T10:00:02Z warning: no TLS\n"))
		},
		"GET /containers/web/stats": answer(map[string]any{
			"read":         "2026-10-19T10:00:05Z",
			"cpu_stats":    map[string]any{"cpu_usage": map[string]any{"total_usage": 300}, "system_cpu_usage": 2000, "online_cpus": 4},
			"precpu_stats": map[string]any{"cpu_usage": map[string]any{"total_usage": 100}, "system_cpu_usage": 1000},
			"memory_stats": map[string]any{"usage": 600, "limit": 1000, "stats": map[string]int64{"inactive_file": 100}},
			"networks":     map[string]any{"eth0": map[string]int64{"rx_bytes": 10, "tx_bytes": 20}, "eth1": map[string]int64{"rx_bytes": 1, "tx_bytes": 2}},
			"blkio_stats":  map[string]any{"io_service_bytes_recursive": []map[string]any{{"op": "Read", "value": 7}, {"op": "Write", "value": 9}}},
			"pids_stats":   map[string]int64{"current": 12},
		}),
	})
	lines, err := b.Containers.Logs(ctx, dockerRef, "web", system.LogOptions{Tail: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 || lines[0].Text != "started" || lines[1].Text != "listening on :80" || lines[2].Stream != "stderr" || lines[2].Time.Second() != 2 {
		t.Errorf("lines = %+v", lines)
	}
	// Lines from the time asked for on, as the engine's own since keeps
	// them, that one included.
	since, _ := time.Parse(time.RFC3339, "2026-10-19T10:00:01Z")
	lines, err = b.Containers.Logs(ctx, dockerRef, "web", system.LogOptions{Tail: 50, Since: since})
	if err != nil || len(lines) != 2 || lines[0].Text != "listening on :80" || lines[1].Text != "warning: no TLS" {
		t.Errorf("lines since = %+v (%v)", lines, err)
	}
	stats, err := b.Containers.Stats(ctx, dockerRef, "web")
	if err != nil {
		t.Fatal(err)
	}
	if stats.CPUPercent != 80 || stats.MemoryBytes != 500 || stats.MemoryLimitBytes != 1000 || stats.NetRxBytes != 11 || stats.NetTxBytes != 22 ||
		stats.BlockReadBytes != 7 || stats.BlockWriteBytes != 9 || stats.PIDs != 12 {
		t.Errorf("stats = %+v", stats)
	}
}

func TestContainersFollowLogs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	more := make(chan string)
	b, _, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"GET /containers/web/json": answer(map[string]any{"Id": "c1", "Name": "/web", "Config": map[string]any{"Tty": false}}),
		"GET /containers/web/logs": func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Get("follow") != "true" || q.Get("timestamps") != "true" || q.Get("tail") != "2" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rc := http.NewResponseController(w)
			_, _ = w.Write(frame(1, "2026-10-19T10:00:00Z one\n2026-10-19T10:00:00Z two\n"))
			_ = rc.Flush()
			// The engine sends each line as the container writes it, and
			// ends once it stops.
			for text := range more {
				_, _ = w.Write(frame(2, text))
				_ = rc.Flush()
			}
		},
	})
	var got []system.LogLine
	done := make(chan error, 1)
	go func() {
		done <- b.Containers.FollowLogs(ctx, dockerRef, "web", system.LogOptions{Tail: 2}, func(l system.LogLine) error {
			got = append(got, l)
			if len(got) == 2 {
				more <- "2026-10-19T10:00:00Z three, at the same time as the others\n"
			}
			if len(got) == 3 {
				close(more)
			}
			return nil
		})
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Text != "one" || got[2].Stream != "stderr" || got[2].Text != "three, at the same time as the others" {
		t.Errorf("followed %+v", got)
	}
}

func TestContainersUpdateRestart(t *testing.T) {
	ctx := context.Background()
	b, f, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"POST /containers/web/update": answer(map[string]any{"Warnings": []string{}}),
		"GET /containers/web/json": answer(map[string]any{
			"Id": "c1", "Name": "/web", "HostConfig": map[string]any{"RestartPolicy": map[string]any{"Name": "on-failure", "MaximumRetryCount": 3}},
		}),
	})
	if err := b.Containers.UpdateRestart(ctx, dockerRef, "web", "no", 0); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	_ = json.Unmarshal(f.body("POST /containers/web/update"), &body)
	if policy, _ := body["RestartPolicy"].(map[string]any); policy["Name"] != "no" {
		t.Errorf("asked for %v", body)
	}
	if err := b.Containers.UpdateRestart(ctx, dockerRef, "web", "sometimes", 0); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("an unknown policy: %v", err)
	}
	info, err := b.Containers.InspectContainer(ctx, dockerRef, "web")
	if err != nil || info.Restart != "on-failure" || info.MaxRetries != 3 {
		t.Errorf("inspected %+v (%v)", info, err)
	}
}

// Inspecting a container says what of the server it was given, binds and
// mounts alike, and its devices, so the agent can tell one that could take
// the server over.
func TestContainersInspectWhatTheyWereGiven(t *testing.T) {
	ctx := context.Background()
	b, _, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"GET /containers/tools/json": answer(map[string]any{
			"Id": "c2", "Name": "/tools",
			"HostConfig": map[string]any{"Privileged": false, "CapAdd": []string{"NET_ADMIN", "sys_admin"}},
			"Mounts": []map[string]any{
				{"Type": "bind", "Source": "/var/run/docker.sock", "Destination": "/var/run/docker.sock"},
				{"Type": "volume", "Source": "/var/lib/docker/volumes/x/_data", "Destination": "/data"},
				{"Type": "bind", "Source": "/srv/racksail/apps/tools", "Destination": "/config"},
			},
		}),
		"GET /containers/web/json": answer(map[string]any{"Id": "c1", "Name": "/web", "HostConfig": map[string]any{"Privileged": true}}),
		"GET /containers/kiosk/json": answer(map[string]any{
			"Id": "c3", "Name": "/kiosk",
			"HostConfig": map[string]any{"Devices": []map[string]any{
				{"PathOnHost": "/dev/dri/renderD128", "PathInContainer": "/dev/dri/renderD128", "CgroupPermissions": "rwm"},
				{"PathOnHost": "/dev/input/event2", "PathInContainer": "/dev/input/event0", "CgroupPermissions": "rwm"},
			}},
		}),
		"GET /containers/media/json": answer(map[string]any{
			"Id": "c4", "Name": "/media",
			"HostConfig": map[string]any{"Devices": []map[string]any{{"PathOnHost": "/dev/dri", "PathInContainer": "/dev/dri", "CgroupPermissions": "rwm"}}},
		}),
		"GET /containers/torrent/json": answer(map[string]any{"Id": "c5", "Name": "/torrent", "HostConfig": map[string]any{"NetworkMode": "container:c6"}}),
		"GET /containers/vpn/json":     answer(map[string]any{"Id": "c6", "Name": "/vpn", "HostConfig": map[string]any{"NetworkMode": "bridge"}}),
	})
	info, err := b.Containers.InspectContainer(ctx, dockerRef, "tools")
	if err != nil || info.Privileged || !slices.Equal(info.CapAdd, []string{"NET_ADMIN", "sys_admin"}) ||
		!slices.Equal(info.Binds, []string{"/var/run/docker.sock", "/srv/racksail/apps/tools"}) {
		t.Fatalf("inspected %+v (%v)", info, err)
	}
	if got := info.TakesServer(); !strings.Contains(got, "socket") {
		t.Errorf("the engine's socket could take the server over: %q", got)
	}
	if info, err := b.Containers.InspectContainer(ctx, dockerRef, "web"); err != nil || !info.Privileged || info.TakesServer() == "" {
		t.Errorf("inspected %+v (%v)", info, err)
	}
	info, err = b.Containers.InspectContainer(ctx, dockerRef, "kiosk")
	if err != nil || !slices.Equal(info.Devices, []string{"/dev/dri/renderD128", "/dev/input/event2"}) {
		t.Fatalf("inspected %+v (%v)", info, err)
	}
	if got := info.TakesServer(); !strings.Contains(got, "/dev/input/event2") {
		t.Errorf("the server's keyboard could take the server over: %q", got)
	}
	if info, err := b.Containers.InspectContainer(ctx, dockerRef, "media"); err != nil || !slices.Equal(info.Devices, []string{"/dev/dri"}) || info.TakesServer() != "" {
		t.Errorf("a GPU can't take the server over: %+v, %q (%v)", info, info.TakesServer(), err)
	}
	for name, want := range map[string]string{"torrent": "c6", "vpn": ""} {
		if info, err := b.Containers.InspectContainer(ctx, dockerRef, name); err != nil || info.NetworkOf != want {
			t.Errorf("%s uses the network of %q, want %q (%v)", name, info.NetworkOf, want, err)
		}
	}
}

// An unhealthy container comes with what its check printed last.
func TestContainersTellWhyACheckFails(t *testing.T) {
	b, _, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"GET /containers/browser/json": answer(map[string]any{
			"Id": "c5", "Name": "/browser",
			"State": map[string]any{"Status": "running", "Health": map[string]any{"Status": "unhealthy", "FailingStreak": 2, "Log": []map[string]any{
				{"ExitCode": -1, "Output": "Health check exceeded timeout (10s)"}, {"ExitCode": 1, "Output": "/bin/sh: 1: curl: not found\n"},
			}}},
		}),
	})
	info, err := b.Containers.InspectContainer(context.Background(), dockerRef, "browser")
	if err != nil || info.Health != "unhealthy" || info.HealthOutput != "/bin/sh: 1: curl: not found" {
		t.Errorf("inspected %+v (%v)", info, err)
	}
}

func TestContainersExec(t *testing.T) {
	ctx := context.Background()
	b, _, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"POST /containers/web/exec": func(w http.ResponseWriter, r *http.Request) {
			answer(map[string]string{"Id": "e1"})(w, r)
		},
		"POST /exec/e1/start": func(w http.ResponseWriter, r *http.Request) {
			conn, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			_ = rw.Flush()
			// The shell echoes what it is sent, until it is sent exit.
			r2 := bufio.NewReader(rw)
			for {
				line, err := r2.ReadString('\n')
				if err != nil || strings.TrimSpace(line) == "exit" {
					return
				}
				_, _ = rw.WriteString("echo: " + line)
				_ = rw.Flush()
			}
		},
		"POST /exec/e1/resize": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("w") != "120" || r.URL.Query().Get("h") != "40" {
				w.WriteHeader(http.StatusBadRequest)
			}
		},
		"GET /exec/e1/json": answer(map[string]any{"Running": false, "ExitCode": 3}),
	})
	session, err := b.Containers.Exec(ctx, dockerRef, "web", system.ExecSpec{Cmd: []string{"sh"}, Tty: true, User: "root", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if _, err := io.WriteString(session, "ls\n"); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 64)
	n, err := session.Read(got)
	if err != nil || string(got[:n]) != "echo: ls\n" {
		t.Errorf("read %q: %v", got[:n], err)
	}
	if err := session.Resize(ctx, 120, 40); err != nil {
		t.Error(err)
	}
	_, _ = io.WriteString(session, "exit\n")
	if code, err := session.ExitCode(ctx); err != nil || code != 3 {
		t.Errorf("exit code %d: %v", code, err)
	}
	if _, err := b.Containers.Exec(ctx, dockerRef, "web", system.ExecSpec{}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a command-less exec: %v", err)
	}
}

func TestContainersNetworks(t *testing.T) {
	ctx := context.Background()
	b, f, _, _, _ := engineBackend(t, map[string]http.HandlerFunc{
		"POST /networks/create": func(w http.ResponseWriter, r *http.Request) { answer(map[string]string{"Id": "n1"})(w, r) },
		"GET /networks":         answer([]map[string]any{{"Id": "n1", "Name": "lan", "Driver": "macvlan"}}),
		"GET /networks/n1": answer(map[string]any{
			"Id": "n1", "Name": "lan", "Driver": "macvlan", "EnableIPv6": true, "Options": map[string]string{"parent": "br0"},
			"IPAM":       map[string]any{"Config": []map[string]string{{"Subnet": "192.168.1.0/24", "Gateway": "192.168.1.1", "IPRange": "192.168.1.192/27"}}},
			"Containers": map[string]any{"c1": map[string]string{"Name": "homeassistant"}},
		}),
	})
	spec := system.ContainerNetworkSpec{Name: "lan", Driver: "macvlan", Subnets: []system.NetworkSubnet{{Subnet: "192.168.1.0/24", Gateway: "192.168.1.1", IPRange: "192.168.1.192/27"}}, Options: map[string]string{"parent": "br0"}}
	if err := b.Containers.CreateNetwork(ctx, dockerRef, spec); err != nil {
		t.Fatal(err)
	}
	want, _ := spec.CreateBody()
	if got := f.body("POST /networks/create"); string(got) != string(want) {
		t.Errorf("network body = %s", got)
	}
	nets, err := b.Containers.Networks(ctx, dockerRef)
	if err != nil {
		t.Fatal(err)
	}
	if len(nets) != 1 || nets[0].Containers[0] != "homeassistant" || nets[0].Subnets[0].IPRange != "192.168.1.192/27" || !nets[0].IPv6 {
		t.Errorf("networks = %+v", nets)
	}
	if err := b.Containers.CreateNetwork(ctx, dockerRef, system.ContainerNetworkSpec{Name: "x", Driver: "overlay"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("an overlay network: %v", err)
	}
}

// redirect sends every request to a test server, whatever its address,
// as a registry and its token service would be reached.
type redirect struct{ to *url.URL }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.URL.Scheme, out.URL.Host = r.to.Scheme, r.to.Host
	return http.DefaultTransport.RoundTrip(out)
}

func TestRegistryDigest(t *testing.T) {
	ctx := context.Background()
	digest := "sha256:" + strings.Repeat("d", 64)
	var tokenAsked url.Values
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			tokenAsked = r.URL.Query()
			if user, pass, ok := r.BasicAuth(); ok && (user != "me" || pass != "secret") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			answer(map[string]string{"token": "t0k"})(w, r)
		case r.URL.Path == "/v2/library/nginx/manifests/1.27":
			if r.Header.Get("Authorization") != "Bearer t0k" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/nginx:pull"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if !strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json") {
				w.WriteHeader(http.StatusNotAcceptable)
				return
			}
			if r.Method != http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Docker-Content-Digest", digest)
		case r.URL.Path == "/v2/owner/app/manifests/2":
			// A registry that doesn't say the digest, which the manifest's
			// own bytes give.
			_, _ = io.WriteString(w, `{"schemaVersion":2}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(registry.Close)
	to, _ := url.Parse(registry.URL)
	b2 := NewWith(Options{Root: testRoot(t), Runner: &fakeRunner{}, Systemd: &fakeSystemd{props: map[string]map[string]any{}}, HTTP: &http.Client{Transport: redirect{to}}})
	got, err := b2.Containers.RegistryDigest(ctx, dockerRef, "nginx:1.27", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != digest {
		t.Errorf("digest = %s", got)
	}
	if tokenAsked.Get("service") != "registry.docker.io" || tokenAsked.Get("scope") != "repository:library/nginx:pull" {
		t.Errorf("the token was asked for with %v", tokenAsked)
	}
	got, err = b2.Containers.RegistryDigest(ctx, dockerRef, "ghcr.io/owner/app:2", nil)
	if err != nil || got != "sha256:"+sha256hex(`{"schemaVersion":2}`) {
		t.Errorf("digest from the manifest = %s: %v", got, err)
	}
	if _, err := b2.Containers.RegistryDigest(ctx, dockerRef, "ghcr.io/owner/missing:1", nil); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a tag the registry doesn't have: %v", err)
	}
}

func sha256hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestRootlessPodman(t *testing.T) {
	ctx := context.Background()
	b, _, runner, sd, root := engineBackend(t, nil)
	runner.handler = func(cmd system.Command) (system.Output, error) {
		// podman.socket isn't on yet, nor its restart service enabled.
		if args := strings.Join(cmd.Args, " "); cmd.Path == progSystemctl && (strings.Contains(args, "is-active") || strings.Contains(args, "is-enabled")) {
			return system.Output{}, errors.New("inactive")
		}
		return system.Output{}, nil
	}
	changed, err := b.Containers.EnableRootless(ctx, system.RootlessSetup{User: "blog", UID: 20001, Slice: system.AccountSlice("blog")})
	if err != nil || !changed {
		t.Fatalf("changed %v: %v", changed, err)
	}
	dropIn, err := os.ReadFile(filepath.Join(root, rootlessDropIn(20001)))
	if err != nil || string(dropIn) != "[Service]\nSlice="+system.AccountSlice("blog")+"\n" {
		t.Errorf("drop-in = %q (%v)", dropIn, err)
	}
	argv := strings.Join(runner.argv(), "\n")
	for _, want := range []string{"/usr/bin/loginctl enable-linger blog", "--user --machine=blog@ enable --now podman.socket", "--user --machine=blog@ enable podman-restart.service"} {
		if !strings.Contains(argv, want) {
			t.Errorf("no %q in:\n%s", want, argv)
		}
	}
	if !strings.Contains(strings.Join(sd.ops, "\n"), "start user@20001.service") {
		t.Errorf("systemd = %v", sd.ops)
	}
	if _, err := b.Containers.EnableRootless(ctx, system.RootlessSetup{User: "blog", UID: 20001, Slice: "system.slice"}); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a rootless engine outside the account's slice: %v", err)
	}
	// Root's Podman is the server's own, which a purge would reset; no
	// other user than an account's has one here either.
	before := len(runner.argv())
	for _, user := range []string{"root", "tester"} {
		if _, err := b.Containers.DisableRootless(ctx, user, true); !errors.Is(err, system.ErrInvalid) {
			t.Errorf("disabling the rootless Podman of %s: %v", user, err)
		}
	}
	if ran := runner.argv()[before:]; len(ran) != 0 {
		t.Errorf("ran %v", ran)
	}
}

func TestRemoveEngineDataStopsWhatStillRuns(t *testing.T) {
	ctx := context.Background()
	b, _, _, sd, root := engineBackend(t, nil)
	sd.props["docker.service"] = map[string]any{"LoadState": "loaded", "ActiveState": "inactive", "SubState": "dead"}
	sd.props["docker.socket"] = map[string]any{"LoadState": "loaded", "ActiveState": "inactive", "SubState": "dead"}
	// A container live-restore kept running after its engine stopped, and
	// one that ended.
	sd.props["docker-c1.scope"] = map[string]any{"LoadState": "loaded", "ActiveState": "active", "SubState": "running"}
	sd.props["docker-c2.scope"] = map[string]any{"LoadState": "loaded", "ActiveState": "inactive", "SubState": "dead"}
	if err := os.MkdirAll(filepath.Join(root, "var/lib/docker/containers"), 0o755); err != nil {
		t.Fatal(err)
	}
	changed, err := b.Containers.RemoveEngineData(ctx, dockerRef)
	if err != nil || !changed {
		t.Fatalf("changed %v: %v", changed, err)
	}
	ops := strings.Join(sd.ops, "\n")
	if !strings.Contains(ops, "stop docker-c1.scope") || strings.Contains(ops, "stop docker-c2.scope") {
		t.Errorf("systemd = %v", sd.ops)
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/docker")); !os.IsNotExist(err) {
		t.Errorf("the engine's data stayed: %v", err)
	}
	// An engine that runs keeps its data.
	sd.props["docker.service"]["ActiveState"] = "active"
	if _, err := b.Containers.RemoveEngineData(ctx, dockerRef); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("removing the data of a running engine: %v", err)
	}
}

// A follow asks for what comes from now on, or for everything since a
// time when it is given one, which tail=0 would leave out.
func TestLogQuery(t *testing.T) {
	since := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		opts   system.LogOptions
		follow bool
		want   string
	}{
		{system.LogOptions{Tail: 20}, false, "stderr=true&stdout=true&tail=20&timestamps=true"},
		{system.LogOptions{}, true, "follow=true&stderr=true&stdout=true&tail=0&timestamps=true"},
		{system.LogOptions{Since: since}, true, "follow=true&since=1792411200.000000000&stderr=true&stdout=true&timestamps=true"},
		{system.LogOptions{Tail: 5, Since: since}, true, "follow=true&since=1792411200.000000000&stderr=true&stdout=true&tail=5&timestamps=true"},
	} {
		if got := logQuery(c.opts, c.follow).Encode(); got != c.want {
			t.Errorf("%+v follow=%v: %s, want %s", c.opts, c.follow, got, c.want)
		}
	}
}

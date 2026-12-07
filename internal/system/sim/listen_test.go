package sim

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func init() {
	RegisterService("listen-test.service", "tcp", "127.0.0.1:8099", func(m *Machine, w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s from %s on %s", r.URL.Path, r.RemoteAddr, m.hostname)
	})
	RegisterService("listen-test-all.service", "tcp", "0.0.0.0:8098", func(_ *Machine, w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "every address")
	})
	RegisterService("listen-test.service", "unix", "/run/listen-test.sock", func(_ *Machine, w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "on the socket")
	})
	RegisterStream("listen-test-echo.service", "tcp", "0.0.0.0:7007", func(m *Machine, conn net.Conn) {
		fmt.Fprintf(conn, "hello from %s to %s\n", m.hostname, conn.RemoteAddr())
		line, _ := bufio.NewReader(conn).ReadString('\n')
		fmt.Fprint(conn, strings.ToUpper(line))
	})
}

// machineAddress is the address a new machine's network interface has.
const machineAddress = "203.0.113.10"

// visitor makes requests to what the machine runs, as a program on it.
func visitor(m *Machine, network string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
		if network == "unix" {
			return m.Connect(ctx, "unix", "/run/listen-test.sock")
		}
		return m.Connect(ctx, "tcp", addr)
	}}}
}

func get(t *testing.T, client *http.Client, url string) (int, string, error) {
	t.Helper()
	res, err := client.Get(url)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	return res.StatusCode, string(body), err
}

func TestConnectReachesAUnitsServerWhileItRuns(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	client := visitor(m, "tcp")
	if _, err := m.Connect(ctx, "tcp", "127.0.0.1:8099"); !errors.Is(err, system.ErrNotFound) {
		t.Fatalf("before the unit exists: %v", err)
	}
	unit := []byte("[Unit]\nDescription=Listens\n[Service]\nExecStart=/usr/bin/true\n")
	for _, name := range []string{"listen-test.service", "listen-test-all.service"} {
		if err := b.Units.WriteUnit(ctx, name, unit); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Connect(ctx, "tcp", "127.0.0.1:8099"); !errors.Is(err, system.ErrNotFound) {
		t.Fatalf("before the unit starts: %v", err)
	}
	for _, name := range []string{"listen-test.service", "listen-test-all.service"} {
		if err := b.Units.Start(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	code, body, err := get(t, client, "http://127.0.0.1:8099/page")
	if err != nil || code != http.StatusOK || !strings.HasPrefix(body, "/page from 127.0.0.1:") || !strings.HasSuffix(body, " on test") {
		t.Errorf("the unit's server: %d %q %v", code, body, err)
	}
	if code, body, err := get(t, client, "http://localhost:8099/"); err != nil || code != http.StatusOK {
		t.Errorf("at localhost: %d %q %v", code, body, err)
	}
	// It listens on loopback alone, and the other on every address.
	public := machineAddress
	if _, _, err := get(t, client, "http://"+public+":8099/"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("at the machine's own address: %v", err)
	}
	if code, body, err := get(t, client, "http://"+public+":8098/"); err != nil || body != "every address" {
		t.Errorf("listening on every address: %d %q %v", code, body, err)
	}
	if _, err := m.Connect(ctx, "tcp", "192.0.2.80:8098"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("an address of another machine: %v", err)
	}
	if code, body, err := get(t, visitor(m, "unix"), "http://socket/"); err != nil || body != "on the socket" {
		t.Errorf("on the unit's socket: %d %q %v", code, body, err)
	}
	// A frozen service doesn't answer, nor one that stopped.
	if err := b.Units.Freeze(ctx, "listen-test.service"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Connect(ctx, "tcp", "127.0.0.1:8099"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("while frozen: %v", err)
	}
	if err := b.Units.Thaw(ctx, "listen-test.service"); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Stop(ctx, "listen-test.service"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Connect(ctx, "tcp", "127.0.0.1:8099"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("once stopped: %v", err)
	}
	if !strings.Contains(fmt.Sprint(m.Calls()), "probe.connect tcp 127.0.0.1:8099") {
		t.Errorf("connections aren't recorded: %v", m.Calls())
	}
}

// A unit's server that doesn't speak HTTP gets the connection itself, on
// every address it listens on, while the unit runs.
func TestConnectReachesAServerOfAnotherProtocol(t *testing.T) {
	ctx := context.Background()
	m, b := newMachine(t)
	if _, err := m.Connect(ctx, "tcp", "127.0.0.1:7007"); !errors.Is(err, system.ErrNotFound) {
		t.Fatalf("before the unit runs: %v", err)
	}
	unit := []byte("[Unit]\nDescription=Echoes\n[Service]\nExecStart=/usr/bin/true\n")
	if err := b.Units.WriteUnit(ctx, "listen-test-echo.service", unit); err != nil {
		t.Fatal(err)
	}
	if err := b.Units.Start(ctx, "listen-test-echo.service"); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"127.0.0.1", machineAddress} {
		conn, err := m.Connect(ctx, "tcp", net.JoinHostPort(host, "7007"))
		if err != nil {
			t.Fatalf("at %s: %v", host, err)
		}
		r := bufio.NewReader(conn)
		greeting, err := r.ReadString('\n')
		if err != nil || !strings.HasPrefix(greeting, "hello from test to "+host+":") {
			t.Errorf("at %s, the server greets with %q, %v", host, greeting, err)
		}
		fmt.Fprint(conn, "quit\n")
		if answer, err := r.ReadString('\n'); err != nil || answer != "QUIT\n" {
			t.Errorf("at %s, the server answers %q, %v", host, answer, err)
		}
		// Once the server is done, it hangs up.
		if _, err := r.ReadByte(); !errors.Is(err, io.EOF) {
			t.Errorf("at %s, the connection stays open: %v", host, err)
		}
		conn.Close()
	}
	if err := b.Units.Stop(ctx, "listen-test-echo.service"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Connect(ctx, "tcp", "127.0.0.1:7007"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("once stopped: %v", err)
	}
}

// whoamiMachine is a machine whose Docker Engine has pulled whoami and has
// a network for containers.
func whoamiMachine(t *testing.T) (*Machine, *system.Backend, system.EngineRef) {
	t.Helper()
	ctx := context.Background()
	m, b := newMachine(t)
	docker := system.EngineRef{Runtime: system.RuntimeDocker}
	if err := b.Packages.Install(ctx, system.PackageRequest{Name: "docker.io"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Containers.PullImage(ctx, docker, "traefik/whoami:v1.10", nil); err != nil {
		t.Fatal(err)
	}
	if err := b.Containers.CreateNetwork(ctx, docker, system.ContainerNetworkSpec{
		Name: "apps", Driver: "bridge", Subnets: []system.NetworkSubnet{{Subnet: "172.30.0.0/24", Gateway: "172.30.0.1"}},
	}); err != nil {
		t.Fatal(err)
	}
	return m, b, docker
}

func TestWhoamiAnswersOnThePortItPublishes(t *testing.T) {
	ctx := context.Background()
	m, b, docker := whoamiMachine(t)
	client := visitor(m, "tcp")
	spec := system.ContainerSpec{
		Name: "whoami", Image: "traefik/whoami:v1.10", Network: "apps", Hostname: "whoami-app",
		Ports: []system.PortBinding{{HostIP: "127.0.0.1", HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}},
	}
	if _, err := b.Containers.CreateContainer(ctx, docker, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Connect(ctx, "tcp", "127.0.0.1:8080"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("before it starts: %v", err)
	}
	if err := b.Containers.StartContainer(ctx, docker, "whoami"); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/hello?x=1", nil)
	req.Host = "whoami.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	for _, want := range []string{
		"Hostname: whoami-app\n", "IP: 127.0.0.1\n", "IP: 172.30.0.", "RemoteAddr: 172.30.0.1:",
		"GET /hello?x=1 HTTP/1.1\r\n", "Host: whoami.example.com\r\n", "X-Forwarded-Proto: https\r\n",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("whoami's answer lacks %q:\n%s", want, body)
		}
	}
	code, api, err := get(t, client, "http://127.0.0.1:8080/api")
	var answer struct {
		Hostname string   `json:"hostname"`
		IP       []string `json:"ip"`
		Method   string   `json:"method"`
	}
	if err != nil || code != http.StatusOK || json.Unmarshal([]byte(api), &answer) != nil || answer.Hostname != "whoami-app" || len(answer.IP) != 2 || answer.Method != "GET" {
		t.Errorf("whoami's API: %d %s %v", code, api, err)
	}
	// It publishes on loopback alone.
	if _, err := m.Connect(ctx, "tcp", machineAddress+":8080"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("at the machine's own address: %v", err)
	}
	if err := b.Containers.StopContainer(ctx, docker, "whoami", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Connect(ctx, "tcp", "127.0.0.1:8080"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("once stopped: %v", err)
	}
}

// whoami answers on the port it listens on, which a published port that
// leads elsewhere in the container doesn't reach.
func TestWhoamiListensWhereItsSettingsSay(t *testing.T) {
	ctx := context.Background()
	m, b, docker := whoamiMachine(t)
	for _, spec := range []system.ContainerSpec{
		{Name: "elsewhere", Image: "traefik/whoami:v1.10", Network: "apps", Env: []string{"WHOAMI_PORT_NUMBER=8000"},
			Ports: []system.PortBinding{{HostPort: 8081, ContainerPort: 80, Protocol: "tcp"}}},
		{Name: "flagged", Image: "docker.io/traefik/whoami:v1.10", Network: "apps", Command: []string{"--port", "8000", "--name", "second"},
			Ports: []system.PortBinding{{HostPort: 8082, ContainerPort: 8000, Protocol: "tcp"}}},
		{Name: "host", Image: "traefik/whoami:v1.10", Network: "host", Env: []string{"WHOAMI_PORT_NUMBER=8083"}},
		{Name: "other", Image: "nginx:1.27", Network: "apps", Ports: []system.PortBinding{{HostPort: 8084, ContainerPort: 80, Protocol: "tcp"}}},
	} {
		if _, err := b.Containers.PullImage(ctx, docker, spec.Image, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Containers.CreateContainer(ctx, docker, spec); err != nil {
			t.Fatal(err)
		}
		if err := b.Containers.StartContainer(ctx, docker, spec.Name); err != nil {
			t.Fatal(err)
		}
	}
	client := visitor(m, "tcp")
	if _, _, err := get(t, client, "http://127.0.0.1:8081/"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("a published port nothing listens behind: %v", err)
	}
	if code, body, err := get(t, client, "http://"+machineAddress+":8082/"); err != nil || code != http.StatusOK || !strings.Contains(body, "Name: second\n") {
		t.Errorf("whoami on the port its flag gives: %d %q %v", code, body, err)
	}
	if code, body, err := get(t, client, "http://127.0.0.1:8083/"); err != nil || !strings.Contains(body, "Hostname: test\n") || !strings.Contains(body, "RemoteAddr: 127.0.0.1:") {
		t.Errorf("whoami on the host's network: %d %q %v", code, body, err)
	}
	if code, _, err := get(t, client, "http://127.0.0.1:8083/health"); err != nil || code != http.StatusOK {
		t.Errorf("whoami's health: %d %v", code, err)
	}
	if _, _, err := get(t, client, "http://127.0.0.1:8084/"); !errors.Is(err, system.ErrNotFound) {
		t.Errorf("an image nothing simulates: %v", err)
	}
}

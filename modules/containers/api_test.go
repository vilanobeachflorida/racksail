package containers

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/vilanobeachflorida/racksail/internal/api/websocket"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// apiServer serves the module's operations as the actor, who is signed in
// for every request.
func apiServer(t *testing.T, e *modulestest.Env, actor *auth.Actor) string {
	t.Helper()
	mux := http.NewServeMux()
	a := humago.New(mux, huma.DefaultConfig("Racksail", "test"))
	moduleOf(t, e).RegisterAPI(a, e.Services)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(auth.WithActor(r.Context(), actor)))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// call sends a request with a JSON body, when there is one, and decodes
// the answer into out.
func call(t *testing.T, method, target string, body, out any) int {
	t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, target, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s answered %d: %s", method, target, resp.StatusCode, raw)
		}
	}
	return resp.StatusCode
}

func TestAPIReadsWhatAppsDo(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{
		Name: "web", Image: "nginx:1.27", Ports: []AppPort{{Container: 80, Host: 8080}},
	}, nil)
	base := apiServer(t, e, e.Admin) + "/api/v1/containers"

	var logs struct{ Lines []LogLine }
	if code := call(t, http.MethodGet, base+"/apps/"+string(id)+"/logs?tail=10", nil, &logs); code != http.StatusOK {
		t.Fatalf("logs: %d", code)
	}
	if len(logs.Lines) == 0 || !strings.Contains(logs.Lines[0].Text, "nginx:1.27") || logs.Lines[0].Stream != "stdout" {
		t.Errorf("logs %+v", logs.Lines)
	}
	var stats struct{ Containers []ContainerUse }
	if code := call(t, http.MethodGet, base+"/apps/"+string(id)+"/stats", nil, &stats); code != http.StatusOK || len(stats.Containers) != 1 || stats.Containers[0].Container != "web" {
		t.Errorf("stats %d: %+v", code, stats)
	}
	var updates struct {
		Updates   []UpdateCheck
		Snapshots bool
	}
	if code := call(t, http.MethodGet, base+"/apps/"+string(id)+"/updates?check=true", nil, &updates); code != http.StatusOK || len(updates.Updates) != 1 || updates.Updates[0].Available {
		t.Errorf("updates %d: %+v", code, updates)
	}
	// The backups module is on, so an update takes a snapshot first, and
	// without it none.
	if !updates.Snapshots {
		t.Error("the updates say no snapshot is taken while the backups module is on")
	}
	e.SetAvailable(t, "backups", false)
	updates.Snapshots = true
	if code := call(t, http.MethodGet, base+"/apps/"+string(id)+"/updates", nil, &updates); code != http.StatusOK || updates.Snapshots {
		t.Errorf("updates without the backups module %d: %+v", code, updates)
	}
	e.SetAvailable(t, "backups", true)
	var images struct {
		Engine  string
		Running bool
		Images  []ImageView
	}
	if code := call(t, http.MethodGet, base+"/images", nil, &images); code != http.StatusOK || !images.Running || len(images.Images) == 0 {
		t.Fatalf("images %d: %+v", code, images)
	}
	if used := images.Images[0].UsedBy; len(used) != 1 || used[0] != "web" {
		t.Errorf("used by %v", used)
	}
	var engines struct{ Engines []EngineView }
	if code := call(t, http.MethodGet, base+"/runtimes", nil, &engines); code != http.StatusOK || len(engines.Engines) != 1 || engines.Engines[0].Engine != "docker" || !engines.Engines[0].Running {
		t.Errorf("engines %d: %+v", code, engines)
	}
	// Someone who may not read the server's apps reads none of it.
	nobody := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "nobody", Source: auth.SourceUI}
	other := apiServer(t, e, nobody) + "/api/v1/containers"
	if code := call(t, http.MethodGet, other+"/apps/"+string(id)+"/logs", nil, nil); code != http.StatusNotFound && code != http.StatusForbidden {
		t.Errorf("logs for nobody: %d", code)
	}
	if code := call(t, http.MethodGet, other+"/runtimes", nil, nil); code != http.StatusForbidden {
		t.Errorf("engines for nobody: %d", code)
	}
}

func TestAPIReadsComposeFilesAndTemplates(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	base := apiServer(t, e, e.Admin) + "/api/v1/containers"
	var summary ComposeSummary
	code := call(t, http.MethodPost, base+"/compose/parse", map[string]any{
		"compose": nextcloud, "secretNames": []string{"DB_PASSWORD"}, "scope": store.ServerScope(),
	}, &summary)
	if code != http.StatusOK || len(summary.Services) != 3 || summary.Services[2].Name != "app" {
		t.Fatalf("summary %d: %+v", code, summary)
	}
	// A web interface is on a port published over TCP, never one over UDP.
	if ports := summary.Services[2].WebPorts; len(ports) != 1 || ports[0] != 80 {
		t.Errorf("web ports %v", ports)
	}
	if ports := summary.Services[2].Ports; len(ports) != 2 || ports[1].Protocol != "udp" || ports[1].Host != 3478 {
		t.Errorf("ports %+v", ports)
	}
	// A port published on one address says which.
	code = call(t, http.MethodPost, base+"/compose/parse", map[string]any{
		"compose": "services:\n  admin:\n    image: nginx\n    ports: ['127.0.0.1:9000:80', '[::1]:9001:80']\n", "scope": store.ServerScope(),
	}, &summary)
	if want := []ComposePort{{HostIP: "127.0.0.1", Host: 9000, Container: 80, Protocol: "tcp"}, {HostIP: "::1", Host: 9001, Container: 80, Protocol: "tcp"}}; code != http.StatusOK || !slices.Equal(summary.Services[0].Ports, want) {
		t.Errorf("ports on one address: %d %+v", code, summary.Services)
	}
	var problem struct{ Code, Detail string }
	code = call(t, http.MethodPost, base+"/compose/parse", map[string]any{
		"compose": "services:\n  web:\n    build: .\n", "scope": store.ServerScope(),
	}, &problem)
	if code != http.StatusUnprocessableEntity || problem.Code != "containers.compose_invalid" {
		t.Errorf("a file that builds: %d %+v", code, problem)
	}
	var app ImportedApp
	if code := call(t, http.MethodPost, base+"/templates/unraid", map[string]any{"template": plexTemplate, "scope": store.ServerScope()}, &app); code != http.StatusOK || !app.Spec.GPU {
		t.Fatalf("template %d: %+v", code, app)
	}
	// For an account, what only the server's apps may have goes.
	scope := e.Account(t)
	app = ImportedApp{}
	if code := call(t, http.MethodPost, base+"/templates/unraid", map[string]any{"template": plexTemplate, "scope": scope}, &app); code != http.StatusOK {
		t.Fatalf("template for an account: %d", code)
	}
	if app.Spec.GPU || len(app.Spec.Devices) > 0 || !slices.ContainsFunc(app.Warnings, func(w Warning) bool { return w.Code == "account.gpu" }) {
		t.Errorf("an account's app from the template: %+v", app)
	}
}

func TestAPIFollowsLogs(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	base := apiServer(t, e, e.Admin) + "/api/v1/containers"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/apps/"+string(id)+"/logs/stream?tail=5", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("content type %q", resp.Header.Get("Content-Type"))
	}
	events := make(chan []LogLine)
	go func() {
		defer close(events)
		sc := bufio.NewScanner(resp.Body)
		var event string
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "event: ") {
				event = strings.TrimPrefix(line, "event: ")
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok && event == "lines" {
				var got struct{ Lines []LogLine }
				if json.Unmarshal([]byte(data), &got) != nil {
					return
				}
				events <- got.Lines
			}
		}
	}()
	starts := 0
	count := func(lines []LogLine) {
		for _, l := range lines {
			if strings.HasPrefix(l.Text, "Starting ") {
				starts++
			}
		}
	}
	first, ok := <-events
	if !ok || len(first) == 0 {
		t.Fatal("the stream sent no lines first")
	}
	count(first)
	// The container stops and starts again: the stream carries on with
	// what it writes then, and sends nothing twice.
	docker := system.EngineRef{Runtime: system.RuntimeDocker}
	b := e.Machine.Backend()
	if err := b.Containers.StopContainer(ctx, docker, "web", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := b.Containers.StartContainer(ctx, docker, "web"); err != nil {
		t.Fatal(err)
	}
	for starts < 2 {
		select {
		case more, ok := <-events:
			if !ok {
				t.Fatal("the stream ended with the container")
			}
			count(more)
		case <-ctx.Done():
			t.Fatalf("the stream sent %d starts", starts)
		}
	}
	select {
	case more := <-events:
		count(more)
	case <-time.After(3 * time.Second):
	}
	if starts != 2 {
		t.Errorf("the stream sent %d starts for two", starts)
	}
}

// wsClient is the client's side of a WebSocket, enough to drive the
// console: it masks what it sends, as browsers do.
type wsClient struct {
	conn net.Conn
	r    *bufio.Reader
}

// wsClose is the opcode of the frame that closes a WebSocket.
const wsClose = 0x8

func dialWebSocket(t *testing.T, target string) (*wsClient, *http.Response) {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	req := "GET " + u.RequestURI() + " HTTP/1.1\r\nHost: " + u.Host + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + base64.StdEncoding.EncodeToString(key) + "\r\nOrigin: http://" + u.Host + "\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &wsClient{conn: conn, r: r}, resp
}

func (c *wsClient) send(t *testing.T, text string) {
	t.Helper()
	payload := []byte(text)
	frame := []byte{0x81, 0x80 | byte(len(payload))}
	if len(payload) >= 126 {
		t.Fatal("the test sends short messages only")
	}
	mask := []byte{1, 2, 3, 4}
	frame = append(frame, mask...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	if _, err := c.conn.Write(frame); err != nil {
		t.Fatal(err)
	}
}

// read returns the next frame's opcode and payload.
func (c *wsClient) read(t *testing.T) (byte, []byte) {
	t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var head [2]byte
	if _, err := io.ReadFull(c.r, head[:]); err != nil {
		t.Fatal(err)
	}
	n := uint64(head[1] & 0x7f)
	switch n {
	case 126:
		var ext [2]byte
		_, _ = io.ReadFull(c.r, ext[:])
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		_, _ = io.ReadFull(c.r, ext[:])
		n = binary.BigEndian.Uint64(ext[:])
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(c.r, payload); err != nil {
		t.Fatal(err)
	}
	return head[0] & 0x0f, payload
}

func TestAPIOpensAShell(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	base := apiServer(t, e, e.Admin) + "/api/v1/containers"
	// Without a WebSocket, the operation says what it needs.
	var problem struct{ Code string }
	if code := call(t, http.MethodGet, base+"/apps/"+string(id)+"/exec", nil, &problem); code != http.StatusUpgradeRequired || problem.Code != "containers.websocket_required" {
		t.Errorf("exec without a WebSocket: %d %+v", code, problem)
	}
	ws, resp := dialWebSocket(t, base+"/apps/"+string(id)+"/exec?shell=sh&cols=80&rows=24")
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake: %s", resp.Status)
	}
	ws.send(t, `{"type":"resize","cols":120,"rows":40}`)
	ws.send(t, `{"type":"input","data":"echo hello\r"}`)
	var out strings.Builder
	for !strings.Contains(out.String(), "hello\r\n") {
		op, payload := ws.read(t)
		if op != byte(websocket.BinaryMessage) {
			t.Fatalf("frame %d: %q", op, payload)
		}
		out.Write(payload)
	}
	ws.send(t, `{"type":"input","data":"exit\r"}`)
	for {
		op, payload := ws.read(t)
		if op == wsClose {
			if code := binary.BigEndian.Uint16(payload); code != 1000 || string(payload[2:]) != "exit 0" {
				t.Errorf("closed with %d %q", code, payload[2:])
			}
			break
		}
	}
	// A page of another site can't open the console with the person's
	// cookie, and nothing starts in the container for it.
	execs := func() int {
		n := 0
		for _, c := range e.Machine.Calls() {
			if c.Area == "containers" && c.Op == "exec" {
				n++
			}
		}
		return n
	}
	before := execs()
	if before == 0 {
		t.Fatal("the shell started no command")
	}
	u, _ := url.Parse(base)
	conn, _ := net.Dial("tcp", u.Host)
	defer conn.Close()
	_, _ = io.WriteString(conn, "GET /api/v1/containers/apps/"+string(id)+"/exec HTTP/1.1\r\nHost: "+u.Host+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: "+base64.StdEncoding.EncodeToString(make([]byte, 16))+"\r\nOrigin: https://evil.example\r\n\r\n")
	other, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if other.StatusCode == http.StatusSwitchingProtocols {
		t.Error("another site's page opened a shell")
	}
	if execs() != before {
		t.Error("a refused request started a command in the container")
	}
	// A container that stopped on its own has no shell to run, which the
	// WebSocket says as it closes.
	if err := e.Machine.Backend().Containers.StopContainer(context.Background(), docker, "web", time.Second); err != nil {
		t.Fatal(err)
	}
	stopped, resp := dialWebSocket(t, base+"/apps/"+string(id)+"/exec?shell=sh")
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake with a stopped container: %s", resp.Status)
	}
	op, payload := stopped.read(t)
	if op != wsClose || binary.BigEndian.Uint16(payload) != websocket.CloseError || !strings.Contains(string(payload[2:]), "running") {
		t.Errorf("the shell of a stopped container ended with %d %q", op, payload)
	}
}

func TestAPIFollowsWhatAnAppUses(t *testing.T) {
	f := newFakes()
	e := newEnv(t, f)
	id := create(t, e, AppKind.Name(), store.ServerScope(), AppSpec{Name: "web", Image: "nginx:1.27"}, nil)
	w, err := loadWorkload(auth.WithActor(context.Background(), e.Admin), e.Services, AppKind.Name(), id)
	if err != nil {
		t.Fatal(err)
	}
	// The stream measures at once, then again at every tick.
	mux := http.NewServeMux()
	a := humago.New(mux, huma.DefaultConfig("Racksail", "test"))
	huma.Register(a, huma.Operation{OperationID: "stats", Method: http.MethodGet, Path: "/stats"}, func(ctx context.Context, _ *struct{}) (*huma.StreamResponse, error) {
		return &huma.StreamResponse{Body: func(hc huma.Context) { streamStats(hc.Context(), hc, e.Services, w, 50*time.Millisecond) }}, nil
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/stats", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("content type %q", resp.Header.Get("Content-Type"))
	}
	sc := bufio.NewScanner(resp.Body)
	var event string
	seen := 0
	for sc.Scan() && seen < 2 {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			event = strings.TrimPrefix(line, "event: ")
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			if event != "stats" {
				t.Fatalf("%s: %s", event, data)
			}
			var got struct{ Containers []ContainerUse }
			if err := json.Unmarshal([]byte(data), &got); err != nil || len(got.Containers) != 1 || got.Containers[0].Container != "web" {
				t.Fatalf("stats %s: %v", data, err)
			}
			seen++
		}
	}
	if seen < 2 {
		t.Fatalf("the stream measured %d times: %v", seen, sc.Err())
	}
	// Through the panel's API, the stream is for who may read the app.
	base := apiServer(t, e, e.Admin) + "/api/v1/containers"
	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel2()
	req, _ = http.NewRequestWithContext(ctx2, http.MethodGet, base+"/apps/"+string(id)+"/stats/stream", nil)
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || resp2.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("the panel's stream answered %s", resp2.Status)
	}
	nobody := &auth.Actor{Type: auth.ActorUser, ID: store.NewID("user"), Name: "nobody", Source: auth.SourceUI}
	other := apiServer(t, e, nobody) + "/api/v1/containers"
	if code := call(t, http.MethodGet, other+"/apps/"+string(id)+"/stats/stream", nil, nil); code != http.StatusNotFound && code != http.StatusForbidden {
		t.Errorf("stats for nobody: %d", code)
	}
}

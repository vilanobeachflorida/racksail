package containers

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/gorilla/websocket"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// apiTags group the module's operations in the API reference.
var apiTags = []string{"Containers"}

// workload is an app or a stack, as the operations that read containers
// see it: its containers, by service.
type workload struct {
	meta     store.Meta
	name     string
	engine   system.EngineRef
	services map[string]string
	stopped  bool
}

// containerOf returns the container of a service; an app's is "".
func (w workload) containerOf(service string) (string, error) {
	if c, ok := w.services[service]; ok {
		return c, nil
	}
	return "", ErrServiceUnknown.New("stack", w.name, "service", service)
}

// loadWorkload reads an app or a stack the signed-in person may see.
func loadWorkload(ctx context.Context, svc *modules.Services, kind string, id store.ID) (workload, error) {
	if svc == nil || svc.Store == nil {
		return workload{}, i18n.ErrUnavailable.New("what", "The panel's store")
	}
	switch kind {
	case AppKind.Name():
		obj, err := AppKind.Get(ctx, svc.Store, id)
		if err != nil {
			return workload{}, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, obj.Meta); err != nil {
			return workload{}, err
		}
		e, err := engineOf(ctx, svc.Store, obj.Scope)
		if err != nil {
			return workload{}, err
		}
		return workload{meta: obj.Meta, name: obj.Spec.Name, engine: e, services: map[string]string{"": obj.Spec.Name}, stopped: obj.Spec.Stopped}, nil
	default:
		obj, err := StackKind.Get(ctx, svc.Store, id)
		if err != nil {
			return workload{}, err
		}
		if err := api.AuthorizeRead(ctx, svc.Authorizer, obj.Meta); err != nil {
			return workload{}, err
		}
		e, err := engineOf(ctx, svc.Store, obj.Scope)
		if err != nil {
			return workload{}, err
		}
		w := workload{meta: obj.Meta, name: obj.Spec.Name, engine: e, services: map[string]string{}, stopped: obj.Spec.Stopped}
		if p, err := ParseCompose([]byte(obj.Spec.Compose), stackVars(obj.Spec)); err == nil {
			for _, s := range p.Services {
				w.services[s.Name] = obj.Spec.Name + "-" + s.Name
			}
		}
		for _, s := range obj.Status.Services {
			w.services[s.Name] = obj.Spec.Name + "-" + s.Name
		}
		return w, nil
	}
}

// LogLine is a line a container wrote.
type LogLine struct {
	Service string    `json:"service,omitempty" doc:"For a stack, the service whose container wrote it"`
	Time    time.Time `json:"time" doc:"When it was written"`
	Stream  string    `json:"stream" enum:"stdout,stderr" doc:"stdout or stderr"`
	Text    string    `json:"text" doc:"The line"`
}

type logsInput struct {
	ID      store.ID  `path:"id" doc:"The app's or stack's ID"`
	Service string    `query:"service" doc:"For a stack, the service whose output to read; every service when left out"`
	Tail    int       `query:"tail" minimum:"0" maximum:"5000" doc:"How many of the last lines; 200 when left out"`
	Since   time.Time `query:"since" doc:"Only lines written after this time"`
}

type logsOutput struct {
	Body struct {
		Lines []LogLine `json:"lines" doc:"The lines, oldest first"`
	}
}

// readLogs reads the output of a workload's containers.
func readLogs(ctx context.Context, svc *modules.Services, w workload, service string, tail int, since time.Time) ([]LogLine, error) {
	if tail <= 0 {
		tail = 200
	}
	services := []string{service}
	if service == "" && w.meta.Kind == StackKind.Name() {
		services = sortedNames(w.services)
	}
	client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, w.meta.Server)
	if err != nil {
		return nil, err
	}
	var out []LogLine
	for _, s := range services {
		name, err := w.containerOf(s)
		if err != nil {
			return nil, err
		}
		res, err := ContainerLogs.Call(ctx, client, LogsInput{Engine: w.engine, Name: name, Tail: tail, Since: since}, agent.CallOptions{Owner: w.meta.ID})
		if err != nil {
			if strings.Contains(i18n.From(err).Message, "not found") {
				continue
			}
			return nil, err
		}
		for _, l := range res.Lines {
			out = append(out, LogLine{Service: s, Time: l.Time, Stream: l.Stream, Text: l.Text})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	if len(out) > tail {
		out = out[len(out)-tail:]
	}
	if out == nil {
		out = []LogLine{}
	}
	return out, nil
}

// ContainerUse is what one container uses now.
type ContainerUse struct {
	Service   string                `json:"service,omitempty" doc:"For a stack, the service"`
	Container string                `json:"container" doc:"The container"`
	Stats     system.ContainerStats `json:"stats" doc:"What it uses"`
}

type statsInput struct {
	ID store.ID `path:"id" doc:"The app's or stack's ID"`
}

type statsOutput struct {
	Body struct {
		Containers []ContainerUse `json:"containers" doc:"What each running container uses"`
	}
}

func readStats(ctx context.Context, svc *modules.Services, w workload) ([]ContainerUse, error) {
	var names []string
	byName := map[string]string{}
	for s, c := range w.services {
		names = append(names, c)
		byName[c] = s
	}
	sort.Strings(names)
	out := []ContainerUse{}
	if len(names) == 0 {
		return out, nil
	}
	client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, w.meta.Server)
	if err != nil {
		return nil, err
	}
	res, err := ContainerStats.Call(ctx, client, StatsInput{Engine: w.engine, Names: names}, agent.CallOptions{Owner: w.meta.ID})
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		if s, ok := res.Stats[n]; ok {
			out = append(out, ContainerUse{Service: byName[n], Container: n, Stats: s})
		}
	}
	return out, nil
}

type updatesInput struct {
	ID    store.ID `path:"id" doc:"The app's or stack's ID"`
	Check bool     `query:"check" doc:"Ask the registries now rather than say what the last check found"`
}

type updatesOutput struct {
	Body struct {
		Updates []UpdateCheck `json:"updates" doc:"Each image and whether a newer one is out"`
		// Snapshots says whether updating takes a snapshot of the data
		// first, which needs the backups module.
		Snapshots bool `json:"snapshots" doc:"Whether an update takes a snapshot of the data first, as it does while the Backups module is on"`
	}
}

type execInput struct {
	ID      store.ID `path:"id" doc:"The app's or stack's ID"`
	Service string   `query:"service" doc:"For a stack, the service whose container the shell runs in"`
	Shell   string   `query:"shell" enum:"sh,bash,ash" default:"sh" doc:"The shell to run: sh, bash or ash"`
	User    string   `query:"user" doc:"Who the shell runs as in the container; the container's own user when left out"`
	Cols    int      `query:"cols" minimum:"0" maximum:"1000" doc:"The terminal's width, in columns"`
	Rows    int      `query:"rows" minimum:"0" maximum:"1000" doc:"The terminal's height, in rows"`
	Upgrade string   `header:"Upgrade" doc:"websocket, as a WebSocket client sends it"`
}

// terminalMessage is what the panel's terminal sends: input, what it
// answers a program by itself, or its new size.
type terminalMessage struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// How a shell's WebSocket is held: what the browser sends in one message,
// and how long one message to it may take.
const (
	shellMaxMessage   = 1 << 20
	shellWriteTimeout = 30 * time.Second
)

// shellUpgrader takes a request for a shell over as a WebSocket. Its
// origin check is the library's own: a page of another site can't open a
// shell with the person's cookie, while clients that send no origin, such
// as the command line, can. A refused handshake is answered as the API
// answers problems.
var shellUpgrader = websocket.Upgrader{
	ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10,
	Error: func(w http.ResponseWriter, _ *http.Request, _ int, reason error) {
		writeProblem(w, i18n.ErrBadRequest.New("reason", reason.Error()))
	},
}

// hijackable lets the WebSocket library take over the connection of a
// response the panel's handlers wrap, as http.ResponseController finds it.
type hijackable struct{ http.ResponseWriter }

func (h hijackable) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(h.ResponseWriter).Hijack()
}

// closeShell says why a shell's WebSocket ends, and closes it. A close
// frame's reason fits in 123 bytes, so a longer one is cut between
// characters.
func closeShell(ws *websocket.Conn, code int, reason string) {
	for len(reason) > 120 {
		_, size := utf8.DecodeLastRuneInString(reason)
		reason = reason[:len(reason)-size]
	}
	_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	_ = ws.Close()
}

// signInEnded is what a shell closed because whoever opened it couldn't
// open it again tells them.
const signInEnded = "Your sign-in ended or what you may do changed."

// bridge carries a terminal between a WebSocket and a command in a
// container, until either ends, or follow does (api.Following), which
// closes the WebSocket saying why.
func bridge(follow context.Context, ws *websocket.Conn, stream agent.ExecStream) {
	ws.SetReadLimit(shellMaxMessage)
	unwatch := context.AfterFunc(follow, func() {
		why := "The panel is stopping."
		if errors.Is(context.Cause(follow), api.ErrSignInEnded) {
			why = signInEnded
		}
		closeShell(ws, websocket.CloseGoingAway, why)
		stream.Close()
	})
	defer unwatch()
	go func() {
		defer stream.Close()
		for {
			kind, msg, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if kind == websocket.BinaryMessage {
				if stream.Send(msg) != nil {
					return
				}
				continue
			}
			var m terminalMessage
			if json.Unmarshal(msg, &m) != nil {
				continue
			}
			switch m.Type {
			case "input", "answer":
				if stream.Send([]byte(m.Data)) != nil {
					return
				}
			case "resize":
				if m.Cols > 0 && m.Rows > 0 && m.Cols <= 1000 && m.Rows <= 1000 {
					_ = stream.Resize(uint16(m.Cols), uint16(m.Rows))
				}
			}
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := stream.Read(buf)
		if n > 0 {
			_ = ws.SetWriteDeadline(time.Now().Add(shellWriteTimeout))
			if ws.WriteMessage(websocket.BinaryMessage, buf[:n]) != nil {
				stream.Close()
				closeShell(ws, websocket.CloseGoingAway, "")
				return
			}
		}
		if err != nil {
			break
		}
	}
	code, err := stream.Wait()
	if err != nil {
		closeShell(ws, websocket.CloseInternalServerErr, err.Error())
		return
	}
	closeShell(ws, websocket.CloseNormalClosure, fmt.Sprintf("exit %d", code))
}

// How a stream of a workload's output follows its containers.
const (
	// followSettle is how long the lines each container wrote before come
	// in, to be sent together in order.
	followSettle = 300 * time.Millisecond
	// followBatch gathers new lines into one event at most this often.
	followBatch = 100 * time.Millisecond
	// followRetry is how long a follow waits before it looks again for a
	// container that stopped or isn't there; it doubles while the
	// container stays away, up to followRetryMax.
	followRetry    = 2 * time.Second
	followRetryMax = 30 * time.Second
)

// eventStream writes Server-Sent Events.
type eventStream struct {
	out io.Writer
	rc  *http.ResponseController
}

// startEvents answers with a stream of Server-Sent Events.
func startEvents(hc huma.Context) (*eventStream, error) {
	_, rw := humago.Unwrap(hc)
	hc.SetHeader("Content-Type", "text/event-stream")
	hc.SetHeader("Cache-Control", "no-store")
	hc.SetHeader("X-Accel-Buffering", "no")
	hc.SetStatus(http.StatusOK)
	s := &eventStream{out: hc.BodyWriter(), rc: http.NewResponseController(rw)}
	return s, s.comment("connected")
}

func (s *eventStream) comment(text string) error {
	if _, err := io.WriteString(s.out, ": "+text+"\n\n"); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *eventStream) send(event string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.out, "event: %s\ndata: %s\n\n", event, raw); err != nil {
		return err
	}
	return s.rc.Flush()
}

// problem tells the stream's client what went wrong.
func (s *eventStream) problem(err error) error {
	e := i18n.From(err)
	return s.send("problem", map[string]any{"code": e.Code, "status": e.Status, "detail": e.Message})
}

// streamLines follows a workload's output as Server-Sent Events, through
// the engine's own follow of each container: the last lines they wrote,
// then each line as it comes. A container that stops or is created again,
// as an update does, is followed again once it runs, from where its last
// line was.
func streamLines(ctx context.Context, hc huma.Context, f agent.ContainerLogFollower, w workload, service string, tail int) {
	ctx, stop := api.Following(ctx)
	defer stop()
	out, err := startEvents(hc)
	if err != nil {
		return
	}
	if tail <= 0 {
		tail = 200
	}
	services := []string{service}
	if service == "" && w.meta.Kind == StackKind.Name() {
		services = sortedNames(w.services)
	}
	run, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	lines := make(chan LogLine, 256)
	problems := make(chan error, len(services))
	for _, s := range services {
		name, err := w.containerOf(s)
		if err != nil {
			_ = out.problem(err)
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			followContainer(run, f, w.engine, w.meta.ID, s, name, tail, lines, problems)
		}()
	}
	var batch []LogLine
	settled := false
	flush := func() error {
		if !settled {
			// What the containers wrote before, together and in order.
			sort.SliceStable(batch, func(i, j int) bool { return batch[i].Time.Before(batch[j].Time) })
			if len(batch) > tail {
				batch = batch[len(batch)-tail:]
			}
			settled = true
		} else if len(batch) == 0 {
			return nil
		}
		if batch == nil {
			batch = []LogLine{}
		}
		err := out.send("lines", map[string]any{"lines": batch})
		batch = nil
		return err
	}
	settle := time.NewTimer(followSettle)
	defer settle.Stop()
	gather := time.NewTicker(followBatch)
	defer gather.Stop()
	beat := time.NewTicker(20 * time.Second)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case l := <-lines:
			batch = append(batch, l)
			if settled && len(batch) >= 1000 && flush() != nil {
				return
			}
		case err := <-problems:
			if out.problem(err) != nil {
				return
			}
		case <-settle.C:
			if flush() != nil {
				return
			}
		case <-gather.C:
			if settled && flush() != nil {
				return
			}
		case <-beat.C:
			if out.comment("keep-alive") != nil {
				return
			}
		}
	}
}

// followContainer follows one container's output into lines until ctx
// ends: first its last tail lines, then, each time the follow ends with
// the container, again from the last line it sent, without sending that
// line twice. What keeps the container from being followed goes to
// problems once, unless it just isn't there yet.
func followContainer(ctx context.Context, f agent.ContainerLogFollower, e system.EngineRef, owner store.ID, service, name string, tail int, lines chan<- LogLine, problems chan<- error) {
	var last time.Time
	// The lines at last, which a follow from last sends again.
	atLast := map[string]int{}
	ended := time.Time{}
	wait := followRetry
	told := false
	for ctx.Err() == nil {
		in := agent.FollowContainerLogsInput{Engine: e, Name: name}
		switch {
		case ended.IsZero():
			in.Tail = tail
		case !last.IsZero():
			in.Since = last
		default:
			in.Since = ended
		}
		again := map[string]int{}
		if !last.IsZero() && !ended.IsZero() {
			maps.Copy(again, atLast)
		}
		sent := false
		err := f.FollowContainerLogs(ctx, in, func(l system.LogLine) error {
			key := l.Stream + "\x00" + l.Text
			if !l.Time.IsZero() && !last.IsZero() {
				if l.Time.Before(last) {
					return nil
				}
				if l.Time.Equal(last) && again[key] > 0 {
					again[key]--
					return nil
				}
			}
			if !l.Time.Equal(last) {
				last, atLast = l.Time, map[string]int{}
			}
			if len(atLast) < 1000 {
				atLast[key]++
			}
			sent = true
			select {
			case lines <- LogLine{Service: service, Time: l.Time, Stream: l.Stream, Text: l.Text}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		ended = time.Now()
		if ctx.Err() != nil {
			return
		}
		if err != nil && !told && !store.ErrNotFound.Is(err) && i18n.From(err).Status != http.StatusNotFound {
			told = true
			select {
			case problems <- err:
			default:
			}
		}
		if sent {
			wait, told = followRetry, false
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, followRetryMax)
	}
}

// statsEvery is how often a stream of what containers use measures again.
const statsEvery = 5 * time.Second

// streamStats follows what a workload's containers use as Server-Sent
// Events: what they use now, then again every so often. A measurement
// that fails is told as a problem, and the next one tried all the same,
// as an engine that restarts answers again.
func streamStats(ctx context.Context, hc huma.Context, svc *modules.Services, w workload, every time.Duration) {
	ctx, stop := api.Following(ctx)
	defer stop()
	out, err := startEvents(hc)
	if err != nil {
		return
	}
	measure := func() error {
		use, err := readStats(ctx, svc, w)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return out.problem(err)
		}
		return out.send("stats", map[string]any{"containers": use})
	}
	if measure() != nil {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	beat := time.NewTicker(20 * time.Second)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-beat.C:
			if out.comment("keep-alive") != nil {
				return
			}
		case <-tick.C:
			if measure() != nil {
				return
			}
		}
	}
}

// statsResponse documents the stream of what a workload uses.
func statsResponse() map[string]*huma.Response {
	return map[string]*huma.Response{"200": {
		Description: "A stream of Server-Sent Events: stats events carry what each running container uses, as {\"containers\": [...]}, and a problem event says why a measurement failed",
		Content:     map[string]*huma.MediaType{"text/event-stream": {Schema: &huma.Schema{Type: huma.TypeString, Description: "Server-Sent Events, one JSON document per event"}}},
	}}
}

// linesResponse documents the stream of a workload's output.
func linesResponse() map[string]*huma.Response {
	return map[string]*huma.Response{"200": {
		Description: "A stream of Server-Sent Events: lines events carry what the containers wrote, as {\"lines\": [...]}, and a problem event says why the stream ended early",
		Content:     map[string]*huma.MediaType{"text/event-stream": {Schema: &huma.Schema{Type: huma.TypeString, Description: "Server-Sent Events, one JSON document per event"}}},
	}}
}

// ComposeParseRequest is a compose file to read before it becomes a stack.
type ComposeParseRequest struct {
	Compose string            `json:"compose" minLength:"1" maxLength:"262144" doc:"The compose file"`
	Env     map[string]string `json:"env,omitempty" doc:"The variables it refers to"`
	// SecretNames are variables whose values are secret, which the check
	// fills with placeholders.
	SecretNames []string    `json:"secretNames,omitempty" doc:"Variables whose values stay secret; the check reads them as placeholders"`
	Scope       store.Scope `json:"scope" doc:"Who the stack would belong to: the server or an account"`
}

// ComposeSummary is what a stack would run.
type ComposeSummary struct {
	Services []ComposeServiceSummary `json:"services" doc:"The services, in the order they start"`
	Networks []string                `json:"networks,omitempty" doc:"The networks it makes or joins"`
	Volumes  []string                `json:"volumes,omitempty" doc:"Its named volumes, which become directories of the stack"`
	Warnings []Warning               `json:"warnings,omitempty" doc:"What the file asks for that the stack does without"`
}

// ComposeServiceSummary is one service of a compose file.
type ComposeServiceSummary struct {
	Name      string        `json:"name" doc:"The service"`
	Image     string        `json:"image" doc:"Its image"`
	Ports     []ComposePort `json:"ports,omitempty" doc:"The ports it publishes on the server, on the address the file gives, every one when it gives none"`
	Mounts    []string      `json:"mounts,omitempty" doc:"What it mounts, as source:target"`
	DependsOn []string      `json:"dependsOn,omitempty" doc:"The services it starts after"`
	// WebPorts lists the container's TCP ports a web interface might be on.
	WebPorts   []uint16 `json:"webPorts,omitempty" maximum:"65535" doc:"Ports of the container that a web interface may listen on, those it publishes over TCP"`
	Privileged bool     `json:"privileged,omitempty" doc:"Whether it asks to run privileged"`
	HostNet    bool     `json:"hostNetwork,omitempty" doc:"Whether it asks for the server's own network"`
}

// summarize says what a stack would run, for its preview.
func summarize(p *Project) ComposeSummary {
	out := ComposeSummary{Volumes: p.Volumes, Warnings: p.Warnings, Services: []ComposeServiceSummary{}}
	for _, n := range p.Networks {
		name := n.Name
		if n.External != "" {
			name = n.External
		}
		out.Networks = append(out.Networks, name)
	}
	for _, s := range p.Services {
		sum := ComposeServiceSummary{Name: s.Name, Image: s.Image, DependsOn: s.DependsOn, Privileged: s.Privileged, HostNet: s.NetworkMode == "host"}
		sum.Ports = slices.Clone(s.Ports)
		for _, pt := range s.Ports {
			if pt.Protocol == "tcp" {
				sum.WebPorts = append(sum.WebPorts, pt.Container)
			}
		}
		for _, m := range s.Mounts {
			src := m.Source
			if src == "" {
				src = m.Type
			}
			sum.Mounts = append(sum.Mounts, src+":"+m.Target)
		}
		slices.Sort(sum.WebPorts)
		sum.WebPorts = slices.Compact(sum.WebPorts)
		out.Services = append(out.Services, sum)
	}
	return out
}

type composeInput struct {
	Body ComposeParseRequest
}

type composeOutput struct {
	Body ComposeSummary
}

// TemplateRequest is an Unraid template to turn into an app's settings.
type TemplateRequest struct {
	Template string      `json:"template" minLength:"1" maxLength:"1048576" doc:"The template's XML, as Unraid keeps it in /boot/config/plugins/dockerMan/templates-user"`
	Scope    store.Scope `json:"scope" doc:"Who the app would belong to: the server or an account"`
}

type templateInput struct {
	Body TemplateRequest
}

type templateOutput struct {
	Body ImportedApp
}

// ImageView is an image an engine keeps.
type ImageView struct {
	system.ContainerImage
	// UsedBy and KeptBy are the apps and stacks that run the image, and
	// those that keep it to roll back to.
	UsedBy []string `json:"usedBy,omitempty" doc:"The apps and stacks that run it"`
	KeptBy []string `json:"keptBy,omitempty" doc:"The apps and stacks that keep it to roll back to"`
}

type imagesInput struct {
	Account store.ID `query:"account" doc:"The account whose rootless Podman's images to list; the server's engine when left out"`
}

type imagesOutput struct {
	Body struct {
		Engine  string      `json:"engine" doc:"The engine"`
		Running bool        `json:"running" doc:"Whether the engine runs"`
		Images  []ImageView `json:"images" doc:"The images it keeps"`
	}
}

// EngineView is one of the server's container engines.
type EngineView struct {
	Engine  string            `json:"engine" doc:"The engine: docker, podman, or podman:<account> for an account's own"`
	Runtime string            `json:"runtime" enum:"docker,podman" doc:"docker or podman"`
	Account store.ID          `json:"account,omitempty" doc:"The account whose rootless Podman it is"`
	Running bool              `json:"running" doc:"Whether it runs"`
	Info    system.EngineInfo `json:"info,omitzero" doc:"What it is and holds, when it runs"`
}

type enginesOutput struct {
	Body struct {
		Engines []EngineView `json:"engines" doc:"The engines the caller may see"`
	}
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	for _, kind := range []struct {
		name, plural, title, id string
	}{
		{AppKind.Name(), "apps", "an app", "App"},
		{StackKind.Name(), "stacks", "a stack", "Stack"},
	} {
		kind := kind
		base := api.Prefix + "/containers/" + kind.plural + "/{id}"
		readPerm := string(auth.KindPermission(kind.name, "read"))

		op := huma.Operation{
			OperationID: "getContainers" + kind.id + "Logs", Method: http.MethodGet, Path: base + "/logs",
			Summary:     "Read the output of " + kind.title,
			Description: "Returns the last lines the containers of " + kind.title + " wrote to their standard output and error, oldest first; for a stack, of one service or of all of them together.",
			Tags:        apiTags, Security: api.Protected,
		}
		api.Describe(&op, api.Info{Kind: kind.name, Operation: "logs", Permission: readPerm, Risk: store.RiskRead})
		huma.Register(a, op, func(ctx context.Context, in *logsInput) (*logsOutput, error) {
			w, err := loadWorkload(ctx, svc, kind.name, in.ID)
			if err != nil {
				return nil, err
			}
			lines, err := readLogs(ctx, svc, w, in.Service, in.Tail, in.Since)
			if err != nil {
				return nil, err
			}
			out := &logsOutput{}
			out.Body.Lines = lines
			return out, nil
		})

		op = huma.Operation{
			OperationID: "streamContainers" + kind.id + "Logs", Method: http.MethodGet, Path: base + "/logs/stream",
			Summary:     "Follow the output of " + kind.title,
			Description: "Streams the last lines the containers of " + kind.title + " wrote, then each new line as they write it, as Server-Sent Events.",
			Tags:        apiTags, Security: api.Protected, Responses: linesResponse(),
		}
		api.Describe(&op, api.Info{Kind: kind.name, Operation: "logs_stream", Permission: readPerm, Risk: store.RiskRead, Stream: true})
		huma.Register(a, op, func(ctx context.Context, in *logsInput) (*huma.StreamResponse, error) {
			w, err := loadWorkload(ctx, svc, kind.name, in.ID)
			if err != nil {
				return nil, err
			}
			if in.Service != "" {
				if _, err := w.containerOf(in.Service); err != nil {
					return nil, err
				}
			}
			client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, w.meta.Server)
			if err != nil {
				return nil, err
			}
			follower, ok := client.(agent.ContainerLogFollower)
			if !ok {
				return nil, ErrFollowUnavailable.New()
			}
			return &huma.StreamResponse{Body: func(hc huma.Context) {
				streamLines(hc.Context(), hc, follower, w, in.Service, in.Tail)
			}}, nil
		})

		op = huma.Operation{
			OperationID: "getContainers" + kind.id + "Stats", Method: http.MethodGet, Path: base + "/stats",
			Summary:     "Measure what " + kind.title + " uses",
			Description: "Returns the CPU, memory, network, disk and processes each running container of " + kind.title + " uses now.",
			Tags:        apiTags, Security: api.Protected,
		}
		api.Describe(&op, api.Info{Kind: kind.name, Operation: "stats", Permission: readPerm, Risk: store.RiskRead})
		huma.Register(a, op, func(ctx context.Context, in *statsInput) (*statsOutput, error) {
			w, err := loadWorkload(ctx, svc, kind.name, in.ID)
			if err != nil {
				return nil, err
			}
			use, err := readStats(ctx, svc, w)
			if err != nil {
				return nil, err
			}
			out := &statsOutput{}
			out.Body.Containers = use
			return out, nil
		})

		op = huma.Operation{
			OperationID: "streamContainers" + kind.id + "Stats", Method: http.MethodGet, Path: base + "/stats/stream",
			Summary:     "Follow what " + kind.title + " uses",
			Description: "Streams what each running container of " + kind.title + " uses, measured again every few seconds, as Server-Sent Events.",
			Tags:        apiTags, Security: api.Protected, Responses: statsResponse(),
		}
		api.Describe(&op, api.Info{Kind: kind.name, Operation: "stats_stream", Permission: readPerm, Risk: store.RiskRead, Stream: true})
		huma.Register(a, op, func(ctx context.Context, in *statsInput) (*huma.StreamResponse, error) {
			w, err := loadWorkload(ctx, svc, kind.name, in.ID)
			if err != nil {
				return nil, err
			}
			return &huma.StreamResponse{Body: func(hc huma.Context) {
				streamStats(hc.Context(), hc, svc, w, statsEvery)
			}}, nil
		})

		op = huma.Operation{
			OperationID: "getContainers" + kind.id + "Updates", Method: http.MethodGet, Path: base + "/updates",
			Summary:     "Check " + kind.title + " for newer images",
			Description: "Says whether a newer image is out for " + kind.title + ", as the last check found, or asks the registries now with check=true. Nothing is pulled.",
			Tags:        apiTags, Security: api.Protected,
		}
		api.Describe(&op, api.Info{Kind: kind.name, Operation: "updates", Permission: readPerm, Risk: store.RiskRead})
		huma.Register(a, op, func(ctx context.Context, in *updatesInput) (*updatesOutput, error) {
			checks, err := m.workloadUpdates(ctx, svc, kind.name, in.ID, in.Check)
			if err != nil {
				return nil, err
			}
			out := &updatesOutput{}
			out.Body.Updates = checks
			out.Body.Snapshots = m.takesSnapshots()
			return out, nil
		})

		op = huma.Operation{
			OperationID: "execContainers" + kind.id, Method: http.MethodGet, Path: base + "/exec",
			Summary: "Open a shell in " + kind.title,
			Description: "Opens a shell in a running container of " + kind.title + " over a WebSocket, as the panel's console does. " +
				"Text messages are {\"type\":\"input\",\"data\":...}, {\"type\":\"answer\",\"data\":...} for what the terminal answers a program by itself, and " +
				"{\"type\":\"resize\",\"cols\":...,\"rows\":...}; the shell's output comes back as binary messages, " +
				"and the connection closes with the shell's exit code as its reason, or with why the panel closed it, as when the sign-in it was opened with stops working. " +
				"Everything the shell does in the container is as the container's user, " +
				"so who may open it is held to containers.app.exec.",
			Tags: apiTags, Security: api.Protected,
			Responses: map[string]*huma.Response{"101": {Description: "The WebSocket is open and carries the shell"}},
		}
		api.Describe(&op, api.Info{Kind: kind.name, Operation: "exec", Permission: string(PermExec), Risk: store.RiskHigh, StepUp: true})
		huma.Register(a, op, func(ctx context.Context, in *execInput) (*huma.StreamResponse, error) {
			w, err := loadWorkload(ctx, svc, kind.name, in.ID)
			if err != nil {
				return nil, err
			}
			if err := api.Authorize(ctx, svc.Authorizer, PermExec, auth.Target{Scope: w.meta.Scope, Object: w.meta.ID}); err != nil {
				return nil, err
			}
			container, err := w.containerOf(in.Service)
			if err != nil {
				return nil, err
			}
			if !strings.EqualFold(in.Upgrade, "websocket") {
				return nil, ErrWebSocket.New()
			}
			client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, w.meta.Server)
			if err != nil {
				return nil, err
			}
			execer, ok := client.(agent.ContainerExec)
			if !ok {
				return nil, ErrExecUnavailable.New()
			}
			if w.stopped {
				return nil, ErrNotRunning.New("name", w.name)
			}
			shell := in.Shell
			if shell == "" {
				shell = "sh"
			}
			if in.User != "" && !userPattern.MatchString(in.User) {
				return nil, i18n.Invalid(badValue("user", "use a user or user:group, by name or number"))
			}
			actor, _ := api.Actor(ctx)
			return &huma.StreamResponse{Body: func(hc huma.Context) {
				r, rw := humago.Unwrap(hc)
				// The handshake, and with it the check that the panel's own
				// page asks, comes first: nothing runs in the container for a
				// request that is refused.
				ws, err := shellUpgrader.Upgrade(hijackable{rw}, r, nil)
				if err != nil {
					return
				}
				// The server's deadlines for requests don't apply to a
				// connection that stays open; writes get deadlines of their
				// own.
				_ = ws.NetConn().SetDeadline(time.Time{})
				// The shell acts for whoever opened it, as a live stream
				// does, so it lasts only while they could open it again, and
				// until the panel stops.
				follow, unfollow := api.Following(r.Context())
				defer unfollow()
				run, cancel := context.WithCancel(context.WithoutCancel(follow))
				defer cancel()
				stream, err := execer.ExecContainer(run, agent.ExecContainerInput{
					Engine: w.engine, Name: container, Command: []string{shell}, User: in.User, Tty: true, Cols: uint16(in.Cols), Rows: uint16(in.Rows),
				})
				if err != nil {
					closeShell(ws, websocket.CloseInternalServerErr, i18n.From(err).Message)
					return
				}
				if svc.Audit != nil && actor != nil {
					_ = svc.Audit.Record(run, events.AuditRecord{
						Actor: *actor, Action: string(PermExec), Kind: w.meta.Kind, Subject: w.meta.ID, Scope: w.meta.Scope,
						Outcome: events.OutcomeSuccess, Summary: "Opened a shell in " + container,
					})
				}
				bridge(follow, ws, stream)
			}}, nil
		})
	}

	op := huma.Operation{
		OperationID: "parseContainersCompose", Method: http.MethodPost, Path: api.Prefix + "/containers/compose/parse",
		Summary:     "Read a compose file",
		Description: "Reads a compose file as a stack would run it, and says what it runs and what it does without, or why it can't be used. Nothing is created.",
		Tags:        apiTags, Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: StackKind.Name(), Operation: "parse", Permission: string(auth.KindPermission(StackKind.Name(), "create")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *composeInput) (*composeOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(StackKind.Name(), "create"), auth.Target{Scope: in.Body.Scope}); err != nil {
			return nil, err
		}
		vars := map[string]string{}
		for _, n := range in.Body.SecretNames {
			vars[n] = "secret"
		}
		for k, v := range in.Body.Env {
			vars[k] = v
		}
		p, err := ParseCompose([]byte(in.Body.Compose), vars)
		if err != nil {
			return nil, ErrComposeInvalid.New("reason", err.Error())
		}
		return &composeOutput{Body: summarize(p)}, nil
	})

	op = huma.Operation{
		OperationID: "importContainersUnraidTemplate", Method: http.MethodPost, Path: api.Prefix + "/containers/templates/unraid",
		Summary: "Read an Unraid template",
		Description: "Turns an Unraid Docker template into an app's settings for this server, to review before creating the app: appdata paths become the app's data volumes, " +
			"masked variables secret ones, and the template's extra parameters the settings they stand for. Nothing is created.",
		Tags: apiTags, Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: AppKind.Name(), Operation: "import_template", Permission: string(auth.KindPermission(AppKind.Name(), "create")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *templateInput) (*templateOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(AppKind.Name(), "create"), auth.Target{Scope: in.Body.Scope}); err != nil {
			return nil, err
		}
		app, err := ParseUnraidTemplate([]byte(in.Body.Template))
		if err != nil {
			return nil, err
		}
		if in.Body.Scope.Level == store.ScopeAccount {
			restrictForAccount(app)
		}
		return &templateOutput{Body: *app}, nil
	})

	op = huma.Operation{
		OperationID: "listContainersImages", Method: http.MethodGet, Path: api.Prefix + "/containers/images",
		Summary:     "List an engine's images",
		Description: "Lists the images the server's engine keeps, or an account's rootless Podman, with what runs or keeps each one to roll back to.",
		Tags:        apiTags, Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: EngineKind.Name(), Operation: "images", Permission: string(auth.KindPermission(EngineKind.Name(), "read")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *imagesInput) (*imagesOutput, error) {
		scope := store.ServerScope()
		perm := auth.KindPermission(EngineKind.Name(), "read")
		if in.Account != "" {
			scope, perm = store.AccountScope(in.Account), auth.KindPermission(AppKind.Name(), "read")
		}
		if err := api.Authorize(ctx, svc.Authorizer, perm, auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		return m.listImages(ctx, svc, scope)
	})

	op = huma.Operation{
		OperationID: "listContainersRuntimes", Method: http.MethodGet, Path: api.Prefix + "/containers/runtimes",
		Summary:     "List the container engines",
		Description: "Lists the server's container engine and the rootless Podman of each account that runs containers, those the caller may see, with whether each runs, its version and what it holds.",
		Tags:        apiTags, Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: EngineKind.Name(), Operation: "engines", Permission: string(auth.KindPermission(AppKind.Name(), "read")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*enginesOutput, error) {
		return m.listEngines(ctx, svc)
	})
}

// writeProblem answers a request that failed before its WebSocket opened.
func writeProblem(w http.ResponseWriter, err error) {
	e := i18n.From(err)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "status": e.Status, "code": e.Code, "detail": e.Message, "params": e.Params})
}

// restrictForAccount turns off what only the server's apps may have in an
// app made from a template for an account, saying so.
func restrictForAccount(app *ImportedApp) {
	s := &app.Spec
	note := func(code string, params ...any) {
		app.Warnings = append(app.Warnings, warning(code, params...))
	}
	if s.Privileged {
		s.Privileged = false
		note("account.privileged")
	}
	if s.GPU {
		s.GPU = false
		note("account.gpu")
	}
	if len(s.Devices) > 0 {
		s.Devices = nil
		note("account.devices")
	}
	if s.Network.Mode == NetworkHost || s.Network.Mode == NetworkCustom {
		s.Network = AppNetwork{Mode: NetworkBridge}
		note("account.network")
	}
	var volumes []AppVolume
	for _, v := range s.Volumes {
		if v.Type == VolumeHost {
			note("account.mount", "path", v.Source)
			continue
		}
		volumes = append(volumes, v)
	}
	s.Volumes = volumes
}

// workloadUpdates says what the checks found of an app's or a stack's
// images, checking now when asked.
func (m *Module) workloadUpdates(ctx context.Context, svc *modules.Services, kind string, id store.ID, check bool) ([]UpdateCheck, error) {
	if _, err := loadWorkload(ctx, svc, kind, id); err != nil {
		return nil, err
	}
	set := serviceSet{store: svc.Store, agent: svc.Agent, caps: svc.Capabilities, secrets: svc.Secrets, bus: svc.Events, modules: svc.Modules}
	out := []UpdateCheck{}
	if kind == AppKind.Name() {
		app, err := AppKind.Get(ctx, svc.Store, id)
		if err != nil {
			return nil, err
		}
		if check {
			c, err := m.checkApp(ctx, set, app)
			if err != nil {
				return nil, err
			}
			return append(out, c), nil
		}
		u := m.updates.state(app.ID, "", checkedImage(app.Spec.Image), app.Status.Image.known(), app.Status.Update)
		c := UpdateCheck{Image: app.Spec.Image, Current: app.Status.Image.Digest, Latest: u.Latest, Available: u.Available, Error: u.Error}
		if u.CheckedAt != nil {
			c.CheckedAt = *u.CheckedAt
		}
		return append(out, c), nil
	}
	st, err := StackKind.Get(ctx, svc.Store, id)
	if err != nil {
		return nil, err
	}
	if check {
		checks, err := m.checkStack(ctx, set, st)
		if err != nil {
			return nil, err
		}
		return append(out, checks...), nil
	}
	for _, s := range st.Status.Services {
		u := m.updates.state(st.ID, s.Name, checkedImage(s.Image.Reference), s.Image.known(), s.Update)
		c := UpdateCheck{Service: s.Name, Image: s.Image.Reference, Current: s.Image.Digest, Latest: u.Latest, Available: u.Available, Error: u.Error}
		if u.CheckedAt != nil {
			c.CheckedAt = *u.CheckedAt
		}
		out = append(out, c)
	}
	return out, nil
}

// listImages lists the images of an owner's engine with what uses them.
func (m *Module) listImages(ctx context.Context, svc *modules.Services, scope store.Scope) (*imagesOutput, error) {
	e, err := engineOf(ctx, svc.Store, scope)
	if err != nil {
		return nil, err
	}
	client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, engineServer(ctx, svc.Store, scope))
	if err != nil {
		return nil, err
	}
	res, err := ListImages.Call(ctx, client, EngineInput{Engine: e}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	out := &imagesOutput{}
	out.Body.Engine, out.Body.Running, out.Body.Images = e.String(), res.Running, []ImageView{}
	used, kept := map[string][]string{}, map[string][]string{}
	apps, err := listAll(ctx, svc.Store, AppKind, store.Query{Scope: &scope})
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		if a.Status.Image.ID != "" {
			used[a.Status.Image.ID] = append(used[a.Status.Image.ID], a.Spec.Name)
		}
		for _, d := range a.Status.Image.Previous {
			kept[d] = append(kept[d], a.Spec.Name)
		}
	}
	stacks, err := listAll(ctx, svc.Store, StackKind, store.Query{Scope: &scope})
	if err != nil {
		return nil, err
	}
	for _, s := range stacks {
		for _, svcState := range s.Status.Services {
			if svcState.Image.ID != "" {
				used[svcState.Image.ID] = append(used[svcState.Image.ID], s.Spec.Name)
			}
			for _, d := range svcState.Image.Previous {
				kept[d] = append(kept[d], s.Spec.Name)
			}
		}
	}
	for _, img := range res.Images {
		v := ImageView{ContainerImage: img, UsedBy: slices.Compact(used[img.ID])}
		for _, rd := range img.RepoDigests {
			if _, d, ok := strings.Cut(rd, "@"); ok {
				v.KeptBy = append(v.KeptBy, kept[d]...)
			}
		}
		slices.Sort(v.KeptBy)
		v.KeptBy = slices.Compact(v.KeptBy)
		out.Body.Images = append(out.Body.Images, v)
	}
	return out, nil
}

// listEngines lists the engines the caller may see.
func (m *Module) listEngines(ctx context.Context, svc *modules.Services) (*enginesOutput, error) {
	actor, err := api.Actor(ctx)
	if err != nil {
		return nil, err
	}
	out := &enginesOutput{}
	out.Body.Engines = []EngineView{}
	if svc == nil || svc.Store == nil {
		return out, nil
	}
	seen := map[string]bool{}
	add := func(scope store.Scope) error {
		e, err := engineOf(ctx, svc.Store, scope)
		if err != nil {
			return err
		}
		if seen[e.String()] {
			return nil
		}
		seen[e.String()] = true
		v := EngineView{Engine: e.String(), Runtime: e.Runtime}
		if scope.Level == store.ScopeAccount {
			v.Account = scope.ID
		}
		if client, err := capabilities.AgentOf(ctx, svc.Capabilities, svc.Agent, engineServer(ctx, svc.Store, scope)); err == nil {
			if res, err := EngineInfo.Call(ctx, client, EngineInput{Engine: e}, agent.CallOptions{}); err == nil {
				v.Running, v.Info = res.Running, res.Info
			}
		}
		out.Body.Engines = append(out.Body.Engines, v)
		return nil
	}
	if svc.Authorizer != nil && svc.Authorizer.Authorize(ctx, actor, auth.KindPermission(EngineKind.Name(), "read"), auth.Target{Scope: store.ServerScope()}) == nil {
		if err := add(store.ServerScope()); err != nil {
			return nil, err
		}
	}
	// Accounts' engines are those of the accounts whose apps or stacks the
	// caller may see; asking about each refuses nothing.
	scopes := map[store.ID]bool{}
	var owners []store.Scope
	apps, err := listAll(ctx, svc.Store, AppKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, a := range apps {
		owners = append(owners, a.Scope)
	}
	stacks, err := listAll(ctx, svc.Store, StackKind, store.Query{})
	if err != nil {
		return nil, err
	}
	for _, s := range stacks {
		owners = append(owners, s.Scope)
	}
	for _, scope := range owners {
		if scope.Level != store.ScopeAccount || scopes[scope.ID] || svc.Authorizer == nil {
			continue
		}
		if svc.Authorizer.Authorize(ctx, actor, auth.KindPermission(AppKind.Name(), "read"), auth.Target{Scope: scope}) != nil {
			continue
		}
		scopes[scope.ID] = true
		if err := add(scope); err != nil && !store.ErrNotFound.Is(err) {
			return nil, err
		}
	}
	if len(out.Body.Engines) == 0 && len(scopes) == 0 {
		// Someone who may see no engine at all is refused, as the server's
		// engine would refuse them.
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(EngineKind.Name(), "read"), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
	}
	sort.Slice(out.Body.Engines, func(i, j int) bool { return out.Body.Engines[i].Engine < out.Body.Engines[j].Engine })
	return out, nil
}

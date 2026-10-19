package containers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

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
	var out []LogLine
	for _, s := range services {
		name, err := w.containerOf(s)
		if err != nil {
			return nil, err
		}
		res, err := ContainerLogs.Call(ctx, svc.Agent, LogsInput{Engine: w.engine, Name: name, Tail: tail, Since: since}, agent.CallOptions{Owner: w.meta.ID})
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
	res, err := ContainerStats.Call(ctx, svc.Agent, StatsInput{Engine: w.engine, Names: names}, agent.CallOptions{Owner: w.meta.ID})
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

// terminalMessage is what the panel's terminal sends: input, or the new
// size of the terminal.
type terminalMessage struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// bridge carries a terminal between a WebSocket and a command in a
// container, until either ends.
func bridge(ws *wsConn, stream agent.ExecStream) {
	go func() {
		defer stream.Close()
		for {
			kind, msg, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if kind == opBinary {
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
			case "input":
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
		if n > 0 && ws.WriteBinary(buf[:n]) != nil {
			stream.Close()
			ws.Close(1001, "")
			return
		}
		if err != nil {
			break
		}
	}
	code, err := stream.Wait()
	if err != nil {
		ws.Close(1011, err.Error())
		return
	}
	ws.Close(1000, fmt.Sprintf("exit %d", code))
}

// streamLines follows a workload's output as Server-Sent Events: what it
// wrote last, then each line as it comes.
func streamLines(ctx context.Context, hc huma.Context, svc *modules.Services, w workload, service string, tail int) {
	_, rw := humago.Unwrap(hc)
	rc := http.NewResponseController(rw)
	hc.SetHeader("Content-Type", "text/event-stream")
	hc.SetHeader("Cache-Control", "no-store")
	hc.SetHeader("X-Accel-Buffering", "no")
	hc.SetStatus(http.StatusOK)
	out := hc.BodyWriter()
	send := func(lines []LogLine) error {
		raw, err := json.Marshal(map[string]any{"lines": lines})
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "event: lines\ndata: %s\n\n", raw); err != nil {
			return err
		}
		return rc.Flush()
	}
	if _, err := io.WriteString(out, ": connected\n\n"); err != nil || rc.Flush() != nil {
		return
	}
	lines, err := readLogs(ctx, svc, w, service, tail, time.Time{})
	if err != nil {
		_ = sendProblem(out, rc, err)
		return
	}
	if send(lines) != nil {
		return
	}
	last := time.Time{}
	if len(lines) > 0 {
		last = lines[len(lines)-1].Time
	}
	poll := time.NewTicker(2 * time.Second)
	defer poll.Stop()
	beat := time.NewTicker(20 * time.Second)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-beat.C:
			if _, err := io.WriteString(out, ": keep-alive\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		case <-poll.C:
			since := last
			if since.IsZero() {
				since = time.Now().Add(-time.Minute)
			}
			more, err := readLogs(ctx, svc, w, service, 1000, since)
			if err != nil {
				continue
			}
			if len(more) == 0 {
				continue
			}
			last = more[len(more)-1].Time
			if send(more) != nil {
				return
			}
		}
	}
}

// statsEvery is how often a stream of what containers use measures again.
const statsEvery = 5 * time.Second

// streamStats follows what a workload's containers use as Server-Sent
// Events: what they use now, then again every so often. A measurement
// that fails is told as a problem, and the next one tried all the same,
// as an engine that restarts answers again.
func streamStats(ctx context.Context, hc huma.Context, svc *modules.Services, w workload, every time.Duration) {
	_, rw := humago.Unwrap(hc)
	rc := http.NewResponseController(rw)
	hc.SetHeader("Content-Type", "text/event-stream")
	hc.SetHeader("Cache-Control", "no-store")
	hc.SetHeader("X-Accel-Buffering", "no")
	hc.SetStatus(http.StatusOK)
	out := hc.BodyWriter()
	if _, err := io.WriteString(out, ": connected\n\n"); err != nil || rc.Flush() != nil {
		return
	}
	measure := func() error {
		use, err := readStats(ctx, svc, w)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return sendProblem(out, rc, err)
		}
		raw, err := json.Marshal(map[string]any{"containers": use})
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "event: stats\ndata: %s\n\n", raw); err != nil {
			return err
		}
		return rc.Flush()
	}
	if measure() != nil {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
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

// sendProblem tells a stream's client what went wrong.
func sendProblem(out io.Writer, rc *http.ResponseController, err error) error {
	e := i18n.From(err)
	raw, _ := json.Marshal(map[string]any{"code": e.Code, "detail": e.Message})
	if _, werr := fmt.Fprintf(out, "event: problem\ndata: %s\n\n", raw); werr != nil {
		return werr
	}
	return rc.Flush()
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
	Warnings []string                `json:"warnings,omitempty" doc:"What the file asks for that the stack does without"`
}

// ComposeServiceSummary is one service of a compose file.
type ComposeServiceSummary struct {
	Name      string   `json:"name" doc:"The service"`
	Image     string   `json:"image" doc:"Its image"`
	Ports     []string `json:"ports,omitempty" doc:"The ports it publishes, as host:container/protocol"`
	Mounts    []string `json:"mounts,omitempty" doc:"What it mounts, as source:target"`
	DependsOn []string `json:"dependsOn,omitempty" doc:"The services it starts after"`
	// Exposes lists container ports a web interface might be on.
	WebPorts   []uint16 `json:"webPorts,omitempty" doc:"Ports of the container that a web interface may listen on"`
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
		for _, pt := range s.Ports {
			sum.Ports = append(sum.Ports, fmt.Sprintf("%d:%d/%s", pt.Host, pt.Container, pt.Protocol))
			sum.WebPorts = append(sum.WebPorts, pt.Container)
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
	system.ImageInfo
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
	Name    string            `json:"name" doc:"The engine for people"`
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

// PublishingView says what publishing web interfaces through the edge can
// do on this server, so the screens offer only what a change can have.
type PublishingView struct {
	// Available says the module that runs the edge is on.
	Available bool `json:"available" doc:"Whether web interfaces can be published through the edge now"`
	// Module and ModuleName name the module that publishes them while it is
	// off, for the screens to offer turning it on.
	Module     string `json:"module,omitempty" doc:"The ID of the module that publishes web interfaces, while it is off"`
	ModuleName string `json:"moduleName,omitempty" doc:"Its name, while it is off"`
	// PanelAccess says the edge can ask the panel about each request, which
	// putting the panel's sign-in in front of an interface needs.
	PanelAccess bool `json:"panelAccess" doc:"Whether the panel's sign-in can be put in front of a published interface"`
}

type publishingInput struct {
	Account store.ID `query:"account" doc:"The account whose apps would be published; the server's when left out"`
}

type publishingOutput struct {
	Body PublishingView
}

// publishing says what the edge offers apps and stacks now.
func publishing(svc *modules.Services) PublishingView {
	var view PublishingView
	if svc == nil {
		return view
	}
	edge, err := capabilities.Edge.Get(svc.Capabilities)
	if err != nil {
		params := i18n.From(err).Params
		view.Module, _ = params["moduleId"].(string)
		view.ModuleName, _ = params["module"].(string)
		return view
	}
	view.Available = true
	view.PanelAccess = edge.Supports(capabilities.EdgePanel)
	return view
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
			return &huma.StreamResponse{Body: func(hc huma.Context) {
				streamLines(hc.Context(), hc, svc, w, in.Service, in.Tail)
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
			return out, nil
		})

		op = huma.Operation{
			OperationID: "execContainers" + kind.id, Method: http.MethodGet, Path: base + "/exec",
			Summary: "Open a shell in " + kind.title,
			Description: "Opens a shell in a running container of " + kind.title + " over a WebSocket, as the panel's console does. " +
				"Text messages are {\"type\":\"input\",\"data\":...} and {\"type\":\"resize\",\"cols\":...,\"rows\":...}; the shell's output comes back as binary messages, " +
				"and the connection closes with the shell's exit code as its reason. Everything the shell does in the container is as the container's user, " +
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
			execer, ok := svc.Agent.(agent.ContainerExec)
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
				run, cancel := context.WithCancel(context.WithoutCancel(hc.Context()))
				defer cancel()
				stream, err := execer.ExecContainer(run, agent.ExecContainerInput{
					Engine: w.engine, Name: container, Command: []string{shell}, User: in.User, Tty: true, Cols: uint16(in.Cols), Rows: uint16(in.Rows),
				})
				if err != nil {
					writeProblem(rw, err)
					return
				}
				ws, err := upgrade(rw, r)
				if err != nil {
					stream.Close()
					writeProblem(rw, i18n.ErrBadRequest.New("reason", err.Error()))
					return
				}
				if svc.Audit != nil && actor != nil {
					_ = svc.Audit.Record(run, events.AuditRecord{
						Actor: *actor, Action: string(PermExec), Kind: w.meta.Kind, Subject: w.meta.ID, Scope: w.meta.Scope,
						Outcome: events.OutcomeSuccess, Summary: "Opened a shell in " + container,
					})
				}
				bridge(ws, stream)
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

	op = huma.Operation{
		OperationID: "getContainersPublishing", Method: http.MethodGet, Path: api.Prefix + "/containers/publishing",
		Summary: "Say what publishing web interfaces can do",
		Description: "Says whether apps' and stacks' web interfaces can be published through the edge now, which module to turn on when they can't, " +
			"and whether the panel's sign-in can be put in front of them.",
		Tags: apiTags, Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: AppKind.Name(), Operation: "publishing", Permission: string(auth.KindPermission(AppKind.Name(), "read")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *publishingInput) (*publishingOutput, error) {
		scope := store.ServerScope()
		if in.Account != "" {
			scope = store.AccountScope(in.Account)
		}
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(AppKind.Name(), "read"), auth.Target{Scope: scope}); err != nil {
			return nil, err
		}
		return &publishingOutput{Body: publishing(svc)}, nil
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
	note := func(what string) {
		app.Warnings = append(app.Warnings, "an account's apps can't "+what+", so the app doesn't")
	}
	if s.Privileged {
		s.Privileged = false
		note("run privileged")
	}
	if s.GPU {
		s.GPU = false
		note("use the server's GPU")
	}
	if len(s.Devices) > 0 {
		s.Devices = nil
		note("use devices of the server")
	}
	if s.Network.Mode == NetworkHost || s.Network.Mode == NetworkCustom {
		s.Network = AppNetwork{Mode: NetworkBridge}
		note("use the server's network or one of its own")
	}
	var volumes []AppVolume
	for _, v := range s.Volumes {
		if v.Type == VolumeHost {
			note("mount " + v.Source)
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
	set := serviceSet{store: svc.Store, agent: svc.Agent, secrets: svc.Secrets, bus: svc.Events}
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
		u := m.updates.state(app.ID, "", checkedImage(app.Spec.Image), app.Status.Image.Digest, app.Status.Update)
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
		u := m.updates.state(st.ID, s.Name, checkedImage(s.Image.Reference), s.Image.Digest, s.Update)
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
	res, err := ListImages.Call(ctx, svc.Agent, EngineInput{Engine: e}, agent.CallOptions{})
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
		v := ImageView{ImageInfo: img, UsedBy: slices.Compact(used[img.ID])}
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
		v := EngineView{Engine: e.String(), Name: describeEngine(e), Runtime: e.Runtime}
		if scope.Level == store.ScopeAccount {
			v.Account = scope.ID
		}
		res, err := EngineInfo.Call(ctx, svc.Agent, EngineInput{Engine: e}, agent.CallOptions{})
		if err == nil {
			v.Running, v.Info = res.Running, res.Info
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

package ai

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// facts caches the server's facts, which the recommendation of a local
// model goes by and which change only when hardware does.
var facts struct {
	sync.Mutex
	at    time.Time
	value system.MachineFacts
}

const factsLife = 10 * time.Minute

// machineFacts asks the agent for the server's facts, at most every few
// minutes.
func machineFacts(ctx context.Context, svc *modules.Services) (system.MachineFacts, error) {
	facts.Lock()
	defer facts.Unlock()
	if !facts.at.IsZero() && time.Since(facts.at) < factsLife {
		return facts.value, nil
	}
	if svc == nil || svc.Agent == nil {
		return system.MachineFacts{}, ErrLocalUnavailable.New()
	}
	f, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return system.MachineFacts{}, err
	}
	facts.value, facts.at = f, time.Now()
	return f, nil
}

// Progress is how far a model's download got.
type Progress struct {
	Bytes   int64   `json:"bytes" doc:"How much of the file is on the server, in bytes"`
	Size    int64   `json:"size" doc:"The file's size, in bytes"`
	Percent float64 `json:"percent" doc:"How much of it is there, from 0 to 100"`
	Done    bool    `json:"done" doc:"Whether the whole file is there and verified"`
}

type progressInput struct {
	ID store.ID `path:"id" doc:"The model's ID"`
}

type progressOutput struct{ Body Progress }

// progressEventName names the download stream's one event, and
// progressEvery is how often it looks at the file.
const (
	progressEventName = "progress"
	progressEvery     = 2 * time.Second
)

// progressOf is how far a model's download got.
func progressOf(ctx context.Context, svc *modules.Services, id store.ID) (Progress, error) {
	mod, err := Model.Get(ctx, svc.Store, id)
	if err != nil {
		return Progress{}, err
	}
	out := Progress{Size: mod.Spec.SizeBytes}
	if mod.Status.Verified {
		out.Bytes, out.Done = mod.Spec.SizeBytes, true
	} else if svc.Agent != nil {
		p, err := StatModel.Call(ctx, svc.Agent, ModelFile{Path: modelPath(mod.Spec.Name)}, agent.CallOptions{})
		if err == nil {
			out.Bytes, out.Done = p.Bytes, p.Done
		}
	}
	if out.Size > 0 {
		out.Percent = min(100, float64(out.Bytes)*100/float64(out.Size))
	}
	return out, nil
}

type diagnosisInput struct {
	Check  string `path:"check" enum:"site-down,site-slow,mail-delivery,dns,certificates,disk,migration" doc:"What to diagnose"`
	Target string `query:"target" maxLength:"300" doc:"The site, domain or mail domain, by ID or name, where the check needs one"`
}

type reportOutput struct{ Body Report }

// DocHit is a section of the documentation that matches a search.
type DocHit struct {
	Title   string `json:"title" doc:"The page's title and the section's heading"`
	Link    string `json:"link" doc:"The section's address on the documentation site"`
	Snippet string `json:"snippet" doc:"The words around what matched"`
}

type docsInput struct {
	Query string `query:"q" minLength:"1" maxLength:"300" doc:"What to look for"`
	Limit int    `query:"limit" minimum:"1" maximum:"20" default:"8" doc:"How many sections to answer with at most"`
}

type docsOutput struct {
	Body struct {
		Items []DocHit `json:"items" doc:"The sections that match, best first"`
	}
}

type toolsInput struct {
	Page  string `query:"page" maxLength:"500" doc:"The panel page whose tools to list first, such as /web/sites/site_01..."`
	Kind  string `query:"kind" maxLength:"100" doc:"The kind on screen, whose module's tools come first"`
	Query string `query:"q" maxLength:"200" doc:"Words the tools must match"`
}

type toolsOutput struct {
	Body struct {
		Items []Tool `json:"items" doc:"The tools, those of the page first"`
	}
}

func (m *Module) registerHelpers(a huma.API, svc *modules.Services, base string) {
	op := huma.Operation{OperationID: "getAiModelProgress", Method: http.MethodGet, Path: base + "/models/{id}/progress", Tags: []string{apiTag}, Security: api.Protected,
		Summary:     "See how far a model's download got",
		Description: "Answers with how much of a local model's file is on the server, while it downloads in the background, and whether it was verified."}
	api.Describe(&op, api.Info{Kind: Model.Name(), Operation: "progress", Permission: string(api.ReadPermission(Model.Name())), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *progressInput) (*progressOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, api.ReadPermission(Model.Name()), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		out, err := progressOf(ctx, svc, in.ID)
		if err != nil {
			return nil, err
		}
		return &progressOutput{Body: out}, nil
	})

	op = huma.Operation{OperationID: "streamAiModelProgress", Method: http.MethodGet, Path: base + "/models/{id}/progress/stream", Tags: []string{apiTag},
		Security: api.Protected, Summary: "Follow a model's download",
		Description: "Sends how much of a local model's file is on the server as Server-Sent Events, every two seconds while it downloads and once more " +
			"when it is verified, then ends.",
		Responses: map[string]*huma.Response{"200": streamResponse[Progress](a, progressEventName, "AiModelProgress",
			"A stream of Server-Sent Events, one for each step of the download", "How far the download got")}}
	api.Describe(&op, api.Info{Kind: Model.Name(), Operation: "follow-progress", Permission: string(api.ReadPermission(Model.Name())), Risk: store.RiskRead, Stream: true})
	huma.Register(a, op, func(ctx context.Context, in *progressInput) (*huma.StreamResponse, error) {
		if err := api.Authorize(ctx, svc.Authorizer, api.ReadPermission(Model.Name()), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		first, err := progressOf(ctx, svc, in.ID)
		if err != nil {
			return nil, err
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			w := startStream(hc)
			ctx, stop := api.Following(hc.Context())
			defer stop()
			ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
			defer cancel()
			tick := time.NewTicker(progressEvery)
			defer tick.Stop()
			last, p := Progress{Bytes: -1}, first
			for {
				if p != last {
					if w.send(progressEventName, "", p) != nil {
						return
					}
					last = p
				}
				if p.Done {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
				next, err := progressOf(ctx, svc, in.ID)
				if err != nil {
					return
				}
				p = next
			}
		}}, nil
	})

	op = huma.Operation{OperationID: "runAiDiagnosis", Method: http.MethodGet, Path: base + "/diagnostics/{check}", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "Diagnose a problem",
		Description: "Runs one of the assistant's diagnoses, a series of checks through the API with your permissions, and answers with a structured report: " +
			"why a site is down or slow, why mail doesn't arrive, DNS, certificates, disks, or a migration. It changes nothing and needs no model."}
	api.Describe(&op, api.Info{Operation: "diagnose", Permission: string(PermChat), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *diagnosisInput) (*reportOutput, error) {
		if _, _, err := m.authorize(ctx, svc, PermChat, ""); err != nil {
			return nil, err
		}
		rep, err := m.diagnose(ctx, svc, in.Check, strings.TrimSpace(in.Target))
		if err != nil {
			return nil, err
		}
		return &reportOutput{Body: *rep}, nil
	})

	op = huma.Operation{OperationID: "searchAiDocs", Method: http.MethodGet, Path: base + "/docs", Tags: []string{apiTag}, Security: api.Protected,
		Summary:     "Search the documentation",
		Description: "Searches Racksail's documentation, which the panel carries, with SQLite's full-text search, and answers with the sections that match and their addresses."}
	api.Describe(&op, api.Info{Operation: "search-docs", Permission: string(PermChat), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *docsInput) (*docsOutput, error) {
		if _, _, err := m.authorize(ctx, svc, PermChat, ""); err != nil {
			return nil, err
		}
		hits, err := m.docs.Search(ctx, in.Query, in.Limit)
		if err != nil {
			return nil, err
		}
		out := &docsOutput{}
		out.Body.Items = make([]DocHit, 0, len(hits))
		for _, h := range hits {
			out.Body.Items = append(out.Body.Items, DocHit(h))
		}
		return out, nil
	})

	op = huma.Operation{OperationID: "listAiTools", Method: http.MethodGet, Path: base + "/tools", Tags: []string{apiTag}, Security: api.Protected,
		Summary: "List the assistant's tools",
		Description: "Lists the API operations the assistant may call for you, each with its group and risk: those of the page you name first. " +
			"Operations that send email or requests of your choosing, open a terminal or run a command you name, stream, or need you in the panel " +
			"are never tools."}
	api.Describe(&op, api.Info{Operation: "list-tools", Permission: string(PermChat), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *toolsInput) (*toolsOutput, error) {
		actor, _, err := m.authorize(ctx, svc, PermChat, "")
		if err != nil {
			return nil, err
		}
		all := permittedTools(ctx, svc.Authorizer, actor, m.chat.cat.Tools(m.chat.apiDoc()))
		var list []Tool
		if strings.TrimSpace(in.Query) != "" {
			list = findTools(all, in.Query, ModeAsk, 50)
		} else {
			groups := pageGroups(&PageContext{Path: in.Page, Kind: in.Kind}, svc)
			list = scopedTools(all, groups, nil, ModeAsk)
			seen := map[string]bool{}
			for _, t := range list {
				seen[t.Name] = true
			}
			for _, t := range all {
				if !seen[t.Name] {
					list = append(list, t)
				}
			}
		}
		out := &toolsOutput{}
		out.Body.Items = list
		if out.Body.Items == nil {
			out.Body.Items = []Tool{}
		}
		return out, nil
	})
}

package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/api"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

var tags = []string{"Multi-server"}

// PermJoin lets someone add servers to the cluster and give them join
// tokens, which are shown once.
var PermJoin = auth.RegisterPermission("cluster.server.join",
	"Add servers to the cluster and make the one-time tokens they join with, which are shown once.", store.ScopeServer)

// AddServerBody is what adding a server takes.
type AddServerBody struct {
	Name        string            `json:"name" pattern:"^[a-z0-9][a-z0-9-]{0,62}$" doc:"What the cluster calls the server" example:"web2"`
	Address     string            `json:"address,omitempty" maxLength:"45" doc:"Where the cluster's other servers reach it, such as its address on a private network" example:"10.0.0.12"`
	Roles       []string          `json:"roles,omitempty" maxItems:"5" enum:"web,database,dns,storage,vms" doc:"What the server is for"`
	Labels      map[string]string `json:"labels,omitempty" doc:"Labels placement can ask for, such as region=eu"`
	MaxAccounts int               `json:"maxAccounts,omitempty" minimum:"0" maximum:"100000" doc:"The most accounts placement puts on the server"`
	Hours       int               `json:"hours,omitempty" minimum:"0" maximum:"168" doc:"How many hours the join token works for; 24 when left out"`
}

// JoinTicket answers adding a server or giving it a new token: the change
// set and, once it is applied, the token with the command that joins the
// server, shown this once.
type JoinTicket struct {
	ChangeSet *changeset.ChangeSet `json:"changeSet" doc:"The change set that adds the server or keeps its new token's hash"`
	Server    store.ID             `json:"server,omitempty" doc:"The server's ID"`
	// Token is kept nowhere, only its hash.
	Token       string     `json:"token,omitempty" doc:"The one-time join token, which isn't kept anywhere and isn't shown again; empty for a dry run"`
	Expires     *time.Time `json:"expires,omitempty" doc:"When the token stops working"`
	Hub         string     `json:"hub,omitempty" doc:"Where the server joins and then connects: the panel's hub, host and port"`
	Fingerprint string     `json:"fingerprint,omitempty" doc:"The SHA-256 fingerprint of the panel's CA, which the server checks before it hands over the token"`
	Command     string     `json:"command,omitempty" doc:"The command to run as root on the new server, which joins it"`
}

type addServerInput struct {
	DryRun bool `query:"dryRun" doc:"Plan the change and return its change set without applying it or making a token"`
	Body   AddServerBody
}

// TokenBody is what giving a server a new join token takes.
type TokenBody struct {
	Hours int `json:"hours,omitempty" minimum:"0" maximum:"168" doc:"How many hours the join token works for; 24 when left out"`
}

type tokenInput struct {
	DryRun bool     `query:"dryRun" doc:"Plan the change and return its change set without applying it or making a token"`
	ID     store.ID `path:"id" doc:"The server's ID"`
	Body   TokenBody
}

type ticketOutput struct {
	Status int
	Body   JoinTicket
}

// PlacementRanking is how placement sees the cluster now.
type PlacementRanking struct {
	Policy PlacementSpec `json:"policy" doc:"The placement settings in force, with their defaults filled in"`
	// Next is the server the next account goes to.
	Next *Ranked `json:"next,omitempty" doc:"The server the next account goes to; left out when none can take it"`
	// Full says no server can take a new account; the first of Servers
	// says why, unless the cluster has none.
	Full    bool     `json:"full,omitempty" doc:"Whether no server can take a new account; the first server listed says why, unless there is none"`
	Servers []Ranked `json:"servers" doc:"Every server, the eligible first and best first, with why the others can't take an account"`
	// PanelOnly is what runs on the panel's own server alone, of the
	// modules that are on, which a resource placed on another server goes
	// without.
	PanelOnly []string `json:"panelOnly,omitempty" enum:"scanning,adminer,builder,mail" doc:"What a resource placed on another server than the panel's own goes without, since it runs on the panel's server alone, of the modules that are on: scanning, ClamAV's malware scans, so an account's files there are scanned with the web-shell rules alone; adminer, which doesn't open the databases of a database server there; builder, its runtimes, so an account's sites there run on stock runtimes; mail, the local mail command, so an account's sites there send their mail over SMTP"`
}

type rankingInput struct {
	Role string `query:"role" enum:"web,database,dns,storage,vms" doc:"The role the new resource needs; web, for an account, when left out"`
}

type rankingOutput struct {
	Body PlacementRanking
}

// HubInfo is the cluster's hub as it runs now.
type HubInfo struct {
	Running     bool         `json:"running" doc:"Whether the hub listens"`
	Address     string       `json:"address,omitempty" doc:"Where it listens"`
	Join        string       `json:"join,omitempty" doc:"The host and port new servers join at"`
	Fingerprint string       `json:"fingerprint,omitempty" doc:"The SHA-256 fingerprint of the panel's CA"`
	Problem     *HubProblem  `json:"problem,omitempty" doc:"Why the hub isn't running, when it should"`
	Version     string       `json:"version" doc:"The panel's Racksail release, which the servers should run too"`
	Connected   []Connection `json:"connected" doc:"The servers whose agents are connected"`
}

// HubProblem is why the hub isn't running, as a code the screens word in
// the reader's language, with the same in English.
type HubProblem struct {
	Code    i18n.Code      `json:"code" doc:"The error code that translates the message"`
	Params  map[string]any `json:"params,omitempty" doc:"What fills in the message"`
	Message string         `json:"message" doc:"The message in English"`
}

// Connection is a server whose agent is connected to the hub.
type Connection struct {
	Server   store.ID  `json:"server" doc:"The server's ID"`
	Idle     int       `json:"idle" doc:"How many of its agent's connections wait for work"`
	LastSeen time.Time `json:"lastSeen" doc:"When its agent last connected"`
}

type hubOutput struct {
	Body HubInfo
}

// RegisterAPI implements modules.APIProvider.
func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	m.use(svc)

	op := huma.Operation{
		OperationID: "addClusterServer", Method: http.MethodPost, Path: api.Prefix + "/cluster/servers/add", Tags: tags, Security: api.Protected,
		Summary: "Add a server to the cluster with a join token",
		Description: "Adds a server to the cluster and makes its one-time join token, as a change you can preview and undo. " +
			"Once the change set is applied, the answer holds the token, the panel's CA fingerprint and the command that joins the server: " +
			"run it as root on the new server, where Racksail is installed, and its agent connects out to the panel over mutual TLS. " +
			"Only the token's hash is kept, so it is shown this once; give the server a new token if it is lost.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[JoinTicket](), "The change set without applying it or making a token, for a dry run",
			"The change set, applied, with the join token shown once"),
	}
	api.Describe(&op, api.Info{Kind: Server.Name(), Operation: "add", Permission: string(PermJoin), Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *addServerInput) (*ticketOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, PermJoin, auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		existing, err := listServers(ctx, svc.Store)
		if err != nil {
			return nil, err
		}
		for _, s := range existing {
			if s.Spec.Name == in.Body.Name && !s.Deleted() {
				return nil, ErrServerTaken.New("value", in.Body.Name)
			}
		}
		token, kept, expires, err := newToken(lifetime(in.Body.Hours), time.Now())
		if err != nil {
			return nil, err
		}
		spec := ServerSpec{Name: in.Body.Name, Address: in.Body.Address, Roles: in.Body.Roles, Labels: in.Body.Labels, MaxAccounts: in.Body.MaxAccounts}
		raw, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		id := store.NewID(Server.Info().Prefix)
		cs, err := api.Submit(grantTokens(ctx), svc.Pipeline, api.ChangeParams{DryRun: in.DryRun}, changeset.Request{
			Title: "Add " + in.Body.Name + " to the cluster",
			Changes: []changeset.Change{{
				Op: changeset.OpCreate, Kind: Server.Name(), ID: id, Scope: store.ServerScope(), Spec: raw,
				Secrets: map[string]string{"joinToken": kept},
			}},
		})
		if err != nil {
			return nil, err
		}
		return m.ticket(ctx, cs, id, spec, token, expires)
	})

	op = huma.Operation{
		OperationID: "newClusterServerToken", Method: http.MethodPost, Path: api.Prefix + "/cluster/servers/{id}/token", Tags: tags, Security: api.Protected,
		Summary: "Give a server a new join token",
		Description: "Makes a new one-time join token for a server that hasn't joined yet, as when the first one expired or was lost, as a change you can preview and undo. " +
			"The old token stops working once the change set is applied, and the answer holds the new one with the command that joins the server, shown this once.",
		Responses: api.ChangeResponses(a, reflect.TypeFor[JoinTicket](), "The change set without applying it or making a token, for a dry run",
			"The change set, applied, with the new join token shown once"),
	}
	api.Describe(&op, api.Info{Kind: Server.Name(), Operation: "token", Permission: string(PermJoin), Risk: store.RiskMedium, DryRun: true, Reversible: true})
	huma.Register(a, op, func(ctx context.Context, in *tokenInput) (*ticketOutput, error) {
		// Servers are always the server's own, so who may not join servers
		// learns nothing of which ones exist.
		if err := api.Authorize(ctx, svc.Authorizer, PermJoin, auth.Target{Scope: store.ServerScope(), Object: in.ID}); err != nil {
			return nil, err
		}
		s, err := Server.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		if s.Status.JoinedAt != nil {
			return nil, ErrAlreadyJoined.New("server", s.Spec.Name)
		}
		token, kept, expires, err := newToken(lifetime(in.Body.Hours), time.Now())
		if err != nil {
			return nil, err
		}
		spec := s.Spec
		spec.JoinToken = ""
		raw, err := json.Marshal(spec)
		if err != nil {
			return nil, err
		}
		cs, err := api.Submit(grantTokens(ctx), svc.Pipeline, api.ChangeParams{DryRun: in.DryRun}, changeset.Request{
			Title: "Give " + s.Spec.Name + " a new join token",
			Changes: []changeset.Change{{
				Op: changeset.OpUpdate, Kind: Server.Name(), ID: s.ID, Revision: s.Revision, Spec: raw, Labels: s.Labels,
				Secrets: map[string]string{"joinToken": kept},
			}},
		})
		if err != nil {
			return nil, err
		}
		return m.ticket(ctx, cs, s.ID, s.Spec, token, expires)
	})

	op = huma.Operation{
		OperationID: "rankClusterServers", Method: http.MethodGet, Path: api.Prefix + "/cluster/placement/ranking", Tags: tags, Security: api.Protected,
		Summary: "See where the next account goes",
		Description: "Ranks the cluster's servers for a new account, or another resource needing a role, by the placement settings: " +
			"the eligible first, best first, then the others with why they can't take it, such as too little free memory or disk, a drain, " +
			"an agent that doesn't answer or a release too far from the panel's.",
	}
	api.Describe(&op, api.Info{Kind: Placement.Name(), Operation: "ranking", Permission: string(auth.KindPermission(Server.Name(), "read")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *rankingInput) (*rankingOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Server.Name(), "read"), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		ranking, err := m.ranking(ctx, svc, in.Role)
		if err != nil {
			return nil, err
		}
		return &rankingOutput{Body: ranking}, nil
	})

	op = huma.Operation{
		OperationID: "getClusterHub", Method: http.MethodGet, Path: api.Prefix + "/cluster/hub", Tags: tags, Security: api.Protected,
		Summary: "See the cluster's hub",
		Description: "Says whether the hub the servers' agents join and connect to is listening, where, the panel's CA fingerprint they check, " +
			"and which servers are connected now.",
	}
	api.Describe(&op, api.Info{Kind: Server.Name(), Operation: "hub", Permission: string(auth.KindPermission(Server.Name(), "read")), Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*hubOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Server.Name(), "read"), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		return &hubOutput{Body: m.hubInfo(ctx)}, nil
	})

	op = huma.Operation{
		OperationID: "streamCluster", Method: http.MethodGet, Path: api.Prefix + "/cluster/stream", Tags: tags, Security: api.Protected,
		Summary: "Follow the cluster",
		Description: "Streams the cluster's hub and where the next account goes as Server-Sent Events: a hub event carries what getClusterHub answers and " +
			"a ranking event what rankClusterServers answers for accounts, each once at the start and again whenever it changes.",
		Responses: map[string]*huma.Response{"200": {
			Description: "A stream of Server-Sent Events: hub and ranking events, and a problem event saying why the ranking couldn't be read",
			Content:     map[string]*huma.MediaType{"text/event-stream": {Schema: &huma.Schema{Type: huma.TypeString, Description: "Server-Sent Events, one JSON document per event"}}},
		}},
	}
	api.Describe(&op, api.Info{Kind: Server.Name(), Operation: "stream", Permission: string(auth.KindPermission(Server.Name(), "read")), Risk: store.RiskRead, Stream: true})
	huma.Register(a, op, func(ctx context.Context, in *struct{}) (*huma.StreamResponse, error) {
		if err := api.Authorize(ctx, svc.Authorizer, auth.KindPermission(Server.Name(), "read"), auth.Target{Scope: store.ServerScope()}); err != nil {
			return nil, err
		}
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			m.follow(hc.Context(), hc, svc, streamEvery)
		}}, nil
	})
}

// ranking is how placement ranks the servers for a new resource needing a
// role, an account's when it is empty.
func (m *Module) ranking(ctx context.Context, svc *modules.Services, role string) (PlacementRanking, error) {
	if role == "" {
		role = RoleWeb
	}
	policy, err := placementPolicy(ctx, svc.Store)
	if err != nil {
		return PlacementRanking{}, err
	}
	out := PlacementRanking{Policy: policy, PanelOnly: goesWithout(role, func(module string) bool {
		return svc.Modules != nil && svc.Modules.State(module).IsOn()
	})}
	next, ranked, err := m.Suggest(ctx, svc.Store, role)
	out.Servers = ranked
	if out.Servers == nil {
		out.Servers = []Ranked{}
	}
	if ErrNoCapacity.Is(err) {
		out.Full = true
		return out, nil
	}
	if err != nil {
		return PlacementRanking{}, err
	}
	out.Next = &next
	return out, nil
}

// hubInfo is the hub as it runs now.
func (m *Module) hubInfo(ctx context.Context) HubInfo {
	out := HubInfo{Version: updates.Build().Version, Connected: []Connection{}}
	h, addr := m.running()
	if h != nil {
		out.Running, out.Address = true, addr
		out.Join = m.joinAddress(ctx, addr)
		m.hub.mu.Lock()
		if m.hub.ca != nil {
			out.Fingerprint = m.hub.ca.Fingerprint()
		}
		m.hub.mu.Unlock()
		for _, c := range h.Connected() {
			out.Connected = append(out.Connected, Connection{Server: store.ID(c.Server), Idle: c.Idle, LastSeen: c.LastSeen})
		}
	} else if err := m.hubError(); err != nil {
		coded := &i18n.Error{}
		if !errors.As(err, &coded) {
			coded = ErrHubUnavailable.New("reason", err.Error())
		}
		out.Problem = &HubProblem{Code: coded.Code, Params: coded.Params, Message: coded.Message}
	}
	return out
}

// streamEvery is how often the stream looks at the hub and the ranking.
const streamEvery = 5 * time.Second

// follow sends the hub and the ranking as Server-Sent Events, at the start
// and whenever they change.
func (m *Module) follow(ctx context.Context, hc huma.Context, svc *modules.Services, every time.Duration) {
	ctx, stop := api.Following(ctx)
	defer stop()
	_, rw := humago.Unwrap(hc)
	hc.SetHeader("Content-Type", "text/event-stream")
	hc.SetHeader("Cache-Control", "no-store")
	hc.SetHeader("X-Accel-Buffering", "no")
	hc.SetStatus(http.StatusOK)
	out, rc := hc.BodyWriter(), http.NewResponseController(rw)
	write := func(text string) error {
		if _, err := io.WriteString(out, text); err != nil {
			return err
		}
		return rc.Flush()
	}
	if write(": connected\n\n") != nil {
		return
	}
	last := map[string][]byte{}
	send := func(event string, data any) error {
		raw, err := json.Marshal(data)
		if err != nil || bytes.Equal(raw, last[event]) {
			return err
		}
		last[event] = raw
		return write("event: " + event + "\ndata: " + string(raw) + "\n\n")
	}
	look := func() error {
		if err := send("hub", m.hubInfo(ctx)); err != nil {
			return err
		}
		ranking, err := m.ranking(ctx, svc, RoleWeb)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			e := i18n.From(err)
			return send("problem", map[string]any{"code": e.Code, "status": e.Status, "detail": e.Message})
		}
		return send("ranking", ranking)
	}
	if look() != nil {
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
			if write(": keep-alive\n\n") != nil {
				return
			}
		case <-tick.C:
			if look() != nil {
				return
			}
		}
	}
}

// lifetime is how long a token asked for with hours works.
func lifetime(hours int) time.Duration {
	if hours <= 0 {
		return TokenLifetime
	}
	return time.Duration(hours) * time.Hour
}

// applyWait is how long adding a server or giving it a new token waits
// for its change set to be applied before answering without the token.
var applyWait = 30 * time.Second

// ticket answers a change that gave a server a join token: the token and
// how to join, once the change set was applied, since the token works only
// from then on. A change set that fails, or is still being applied after
// applyWait, answers without it; the server then needs a new token.
func (m *Module) ticket(ctx context.Context, cs *api.ChangeSetOutput, id store.ID, spec ServerSpec, token string, expires time.Time) (*ticketOutput, error) {
	out := &ticketOutput{Status: cs.Status, Body: JoinTicket{ChangeSet: cs.Body, Server: id}}
	if cs.Body == nil || cs.Body.DryRun {
		return out, nil
	}
	if cs.Body.State == changeset.StateApplying {
		if svc := m.services(); svc != nil && svc.Pipeline != nil {
			wait, cancel := context.WithTimeout(ctx, applyWait)
			defer cancel()
			for cs.Body.State == changeset.StateApplying {
				select {
				case <-wait.Done():
					return out, nil
				case <-time.After(100 * time.Millisecond):
				}
				fresh, err := svc.Pipeline.Get(wait, cs.Body.ID)
				if err != nil {
					return out, nil
				}
				cs.Body = fresh
				out.Body.ChangeSet = fresh
			}
		}
	}
	if cs.Body.State != changeset.StateApplied {
		return out, nil
	}
	_, ca, err := m.ensureHub(ctx)
	if err != nil {
		return nil, err
	}
	_, addr := m.running()
	out.Body.Token, out.Body.Expires = token, &expires
	out.Body.Hub, out.Body.Fingerprint = m.joinHost(ctx, spec, addr), ca.Fingerprint()
	out.Body.Command = "sudo racksail agent join " + out.Body.Hub + " " + token + " --fingerprint " + out.Body.Fingerprint
	return out, nil
}

// joinHost is where a server joins and then connects, which its agent
// keeps: the panel's own address on a private network when the server's
// address is on one too, so the agent connects from the address the
// panel's firewall lets in (openingsFor), and the panel's public name or
// address otherwise.
func (m *Module) joinHost(ctx context.Context, spec ServerSpec, listening string) string {
	if a, err := netip.ParseAddr(spec.Address); err == nil && a.IsPrivate() {
		if own := m.panelAddress(ctx); own.IsValid() && own.IsPrivate() {
			_, port, err := net.SplitHostPort(listening)
			if err != nil || port == strconv.Itoa(agent.DefaultHubPort) {
				return own.String()
			}
			return net.JoinHostPort(own.String(), port)
		}
	}
	return m.joinAddress(ctx, listening)
}

// joinAddress is the host and port new servers join at: the panel's name
// when it has one, else the address the hub listens on, or the panel's
// own address on the network the servers share.
func (m *Module) joinAddress(ctx context.Context, listening string) string {
	svc := m.services()
	_, port, err := net.SplitHostPort(listening)
	if err != nil {
		port = strconv.Itoa(agent.DefaultHubPort)
	}
	host, _, _ := net.SplitHostPort(listening)
	if svc != nil && svc.Config.Panel.Hostname != "" {
		host = svc.Config.Panel.Hostname
	} else if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = ""
		if a := m.panelAddress(ctx); a.IsValid() {
			host = a.String()
		}
		if host == "" {
			host = "localhost"
		}
	}
	if port == strconv.Itoa(agent.DefaultHubPort) && !strings.Contains(host, ":") {
		return host
	}
	return net.JoinHostPort(host, port)
}

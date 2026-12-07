package network

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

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

// The operations the network module adds beside its kinds' own.

// Inventory is the server's network as it is now.
type Inventory struct {
	Hostname   string               `json:"hostname" doc:"The server's host name"`
	FQDN       string               `json:"fqdn,omitempty" doc:"Its fully qualified name, as the network settings set it"`
	Interfaces []InventoryInterface `json:"interfaces" doc:"Its network interfaces, with their addresses"`
	Routes     []system.Route       `json:"routes" doc:"Its routes, of every routing table"`
	Pending    *PendingChange       `json:"pending,omitempty" doc:"A network change waiting to be kept"`
}

// InventoryInterface is one of the server's interfaces.
type InventoryInterface struct {
	Name      string `json:"name" doc:"The interface's name" example:"enp1s0"`
	Index     int    `json:"index" doc:"The kernel's number for it"`
	Type      string `json:"type" doc:"ether, loopback, bond, vlan, bridge, wireguard or other"`
	MAC       string `json:"mac,omitempty" doc:"Its MAC address"`
	MTU       int    `json:"mtu" doc:"The largest packet it sends"`
	Up        bool   `json:"up" doc:"Whether it is up"`
	Carrier   bool   `json:"carrier" doc:"Whether it has a link"`
	SpeedMbps int    `json:"speedMbps,omitempty" doc:"Its link speed in Mbit/s"`
	Driver    string `json:"driver,omitempty" doc:"The driver of its network card"`
	// Master is the bond or bridge it is a port of.
	Master string `json:"master,omitempty" doc:"The bond or bridge it is a port of"`
	// NetworkFile is the networkd file that configures it.
	NetworkFile string `json:"networkFile,omitempty" doc:"The systemd-networkd file that configures it"`
	SetupState  string `json:"setupState,omitempty" doc:"How far networkd got configuring it"`
	// Resource is the interface or bridge resource Racksail configures it
	// with; empty when something else does.
	Resource store.ID `json:"resource,omitempty" doc:"The interface or bridge resource Racksail configures it with; empty when something else does"`
	// Shadowed says a file that isn't Racksail's configures an interface
	// Racksail has settings for, which then don't apply.
	Shadowed  bool               `json:"shadowed,omitempty" doc:"Whether a networkd file that isn't Racksail's configures it, so Racksail's settings for it don't apply"`
	Addresses []InventoryAddress `json:"addresses,omitempty" doc:"Its addresses"`
}

// InventoryAddress is an address on an interface.
type InventoryAddress struct {
	CIDR    string `json:"cidr" doc:"The address with its prefix length" example:"203.0.113.10/24"`
	Scope   string `json:"scope,omitempty" doc:"global, link or host"`
	Dynamic bool   `json:"dynamic,omitempty" doc:"Whether DHCP or router advertisements gave it"`
	// Resource is the address's record, when there is one.
	Resource store.ID                 `json:"resource,omitempty" doc:"The address's record in Racksail"`
	Role     capabilities.AddressRole `json:"role,omitempty" doc:"The role its record gives it"`
}

// PendingChange is a network change waiting to be kept.
type PendingChange struct {
	// Token names the change to keep or undo.
	Token    string    `json:"token" doc:"What keeping or undoing the change names it by"`
	Deadline time.Time `json:"deadline" doc:"When the server goes back to the configuration before, unless the change is kept"`
}

type inventoryOutput struct{ Body Inventory }

// PendingAnswer says whether a network change waits to be kept.
type PendingAnswer struct {
	Pending *PendingChange `json:"pending,omitempty" doc:"The change waiting to be kept; none when nothing waits"`
}

type pendingOutput struct{ Body PendingAnswer }

// ChangeToken names the change to keep or undo.
type ChangeToken struct {
	Token string `json:"token" minLength:"32" maxLength:"32" doc:"The change's token, as the pending change says it"`
}

// pendingInput names the change to keep or undo. A repeat with the same
// Idempotency-Key answers as the first request did, rather than finding
// the change kept or undone already.
type pendingInput struct {
	api.KeyedParams
	Body ChangeToken
}

// ChangeOutcome says what keeping or undoing a change did.
type ChangeOutcome struct {
	// Done says the change was kept or undone now, rather than earlier by
	// a request like this one.
	Done bool `json:"done" doc:"Whether this request kept or undid the change, rather than an earlier one"`
}

// pendingResult answers 200 for a dry run and 202 once the change is kept or
// undone, as every change does.
type pendingResult struct {
	Status int
	Body   ChangeOutcome
}

// outcome answers whether the change was, or would be, kept or undone.
func outcome(dryRun, done bool) *pendingResult {
	out := &pendingResult{Status: http.StatusAccepted, Body: ChangeOutcome{Done: done}}
	if dryRun {
		out.Status = http.StatusOK
	}
	return out
}

// BanList is the addresses banned now.
type BanList struct {
	Bans []Ban `json:"bans" doc:"The addresses banned now, those whose ban ends last first"`
	// Total counts the bans on every page.
	Total int `json:"total" doc:"How many bans are in force, on every page"`
	// Next continues the list.
	Next string `json:"next,omitempty" doc:"Pass as cursor to get the page after this one; empty on the last page"`
}

type bansOutput struct{ Body BanList }

// bansInput pages through the bans.
type bansInput struct {
	Cursor string `query:"cursor" doc:"Continues the list where the page before it ended, as its next says"`
	Limit  int    `query:"limit" minimum:"0" maximum:"1000" doc:"How many to return; 100 when left out"`
}

// checkAddressInput names the address to check. A dry run answers with
// what the last check found, asking nothing; a repeat with the same
// Idempotency-Key answers as the first request did.
type checkAddressInput struct {
	api.KeyedParams
	ID store.ID `path:"id" doc:"The address's ID"`
}

// checkMailInput asks for the outbound mail check. A dry run answers with
// what the last check found, connecting nowhere.
type checkMailInput struct {
	api.KeyedParams
}

// checkAddressOutput answers 200 for a dry run, with what the last check
// found, and 202 for a check, as every change does.
type checkAddressOutput struct {
	Status int
	Body   AddressCheck
}

// mailCheckOutput answers as checkAddressOutput does.
type mailCheckOutput struct {
	Status int
	Body   MailCheck
}

// answerStatus is what a change outside the pipeline answers with: 200
// for a dry run, 202 once it is done.
func answerStatus(dryRun bool) int {
	if dryRun {
		return http.StatusOK
	}
	return http.StatusAccepted
}

var serverTarget = auth.Target{Scope: store.ServerScope()}

func (m *Module) registerAPI(a huma.API, svc *modules.Services) {
	tags := []string{"Network"}
	prefix := api.Prefix + "/network"

	op := huma.Operation{
		OperationID: "getNetworkInventory", Method: http.MethodGet, Path: prefix + "/inventory",
		Summary:     "Show the server's network as it is",
		Description: "Lists the server's network interfaces with their addresses, link and speed, which Racksail configures and with what, and the routes of every routing table, as the server reports them now, with a network change waiting to be kept, if one is.",
		Tags:        tags, Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: Interface.Name(), Operation: "inventory", Permission: "network.interface.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*inventoryOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "network.interface.read", serverTarget); err != nil {
			return nil, err
		}
		inv, err := m.inventory(ctx, svc)
		if err != nil {
			return nil, err
		}
		return &inventoryOutput{Body: inv}, nil
	})

	op = huma.Operation{
		OperationID: "getNetworkPendingChange", Method: http.MethodGet, Path: prefix + "/changes/pending",
		Summary:     "Show the network change waiting to be kept",
		Description: "A change to interfaces, addresses, routes or bridges is applied on probation: unless someone keeps it from the panel before its deadline, the server goes back to the configuration before it, so a change that cuts the panel off undoes itself. This says whether one waits, and until when.",
		Tags:        tags, Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: Settings.Name(), Operation: "pending", Permission: "network.settings.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, _ *struct{}) (*pendingOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "network.settings.read", serverTarget); err != nil {
			return nil, err
		}
		pending, err := pendingChange(ctx, svc)
		if err != nil {
			return nil, err
		}
		out := &pendingOutput{}
		out.Body.Pending = pending
		return out, nil
	})

	op = huma.Operation{
		OperationID: "confirmNetworkChange", Method: http.MethodPost, Path: prefix + "/changes/pending/confirm",
		Summary:     "Keep a network change",
		Description: "Keeps the network change waiting to be kept, so the server doesn't go back to the configuration before it. Send it from the browser that made the change: that it arrives shows the panel can still be reached. Keeping it again changes nothing; a change that was already rolled back, or one that isn't waiting, is a conflict.",
		Tags:        tags, Security: api.Protected,
		Responses: api.ChangeResponses(a, reflect.TypeFor[ChangeOutcome](),
			"Whether there is a change waiting that keeping it would keep, without keeping it, for a dry run",
			"Whether the change was kept; false when it was kept already"),
	}
	api.Describe(&op, api.Info{Kind: Settings.Name(), Operation: "confirm", Permission: "network.settings.update", Risk: store.RiskMedium, DryRun: true})
	huma.Register(a, op, func(ctx context.Context, in *pendingInput) (*pendingResult, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "network.settings.update", serverTarget); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "confirmNetworkChange", in.KeyedParams, func() (*pendingResult, error) {
			fp := pendingFingerprint(ctx, svc, in.Body.Token)
			res, err := agent.ConfirmNetworkConfig.Call(ctx, svc.Agent, agent.ConfirmNetworkInput{Token: in.Body.Token}, agent.CallOptions{Check: in.DryRun})
			if err != nil {
				return nil, changeError(err)
			}
			if !in.DryRun && res.Changed {
				m.recordOutcome(ctx, changeEnded{How: endKept, Fingerprint: fp, At: time.Now()})
				m.audit(ctx, "network.settings.confirm", "Keep the network change")
			}
			return outcome(in.DryRun, res.Changed), nil
		})
	})

	op = huma.Operation{
		OperationID: "undoNetworkChange", Method: http.MethodPost, Path: prefix + "/changes/pending/undo",
		Summary:     "Undo a network change now",
		Description: "Puts the network configuration from before the change waiting to be kept back now, rather than when its time runs out. Undo the change itself afterwards, or apply it again, as the change set it came from offers.",
		Tags:        tags, Security: api.Protected,
		Responses: api.ChangeResponses(a, reflect.TypeFor[ChangeOutcome](),
			"Whether there is a change waiting that undoing it would undo, without undoing it, for a dry run",
			"Whether the configuration from before the change was put back"),
	}
	api.Describe(&op, api.Info{Kind: Settings.Name(), Operation: "undo_change", Permission: "network.settings.update", Risk: store.RiskMedium, DryRun: true})
	huma.Register(a, op, func(ctx context.Context, in *pendingInput) (*pendingResult, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "network.settings.update", serverTarget); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "undoNetworkChange", in.KeyedParams, func() (*pendingResult, error) {
			fp := pendingFingerprint(ctx, svc, in.Body.Token)
			res, err := agent.RollBackNetworkConfig.Call(ctx, svc.Agent, agent.RollBackNetworkInput{Token: in.Body.Token}, agent.CallOptions{Check: in.DryRun})
			if err != nil {
				return nil, changeError(err)
			}
			if !in.DryRun && res.Changed {
				m.recordOutcome(ctx, changeEnded{How: endUndone, Fingerprint: fp, At: time.Now()})
				m.audit(ctx, "network.settings.undo_change", "Undo the network change")
			}
			return outcome(in.DryRun, res.Changed), nil
		})
	})

	op = huma.Operation{
		OperationID: "listNetworkBans", Method: http.MethodGet, Path: prefix + "/bans",
		Summary:     "List the banned addresses",
		Description: "Lists the addresses the firewall bans now, by what banned them: SSH, SFTP, the panel, mail, WordPress, SMB or WebDAV sign-ins that kept failing, or a ban made by hand, with how long each lasts and why, when the panel knows. The list comes in pages, by address, IPv4 first; pass a page's next as cursor for the one after it.",
		Tags:        tags, Security: api.Protected,
	}
	api.Describe(&op, api.Info{Kind: Firewall.Name(), Operation: "bans", Permission: "network.firewall.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *bansInput) (*bansOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "network.firewall.read", serverTarget); err != nil {
			return nil, err
		}
		list, err := m.bans.list(ctx)
		if err != nil {
			return nil, err
		}
		page, next, err := pageBans(list, in.Cursor, in.Limit)
		if err != nil {
			return nil, err
		}
		out := &bansOutput{}
		out.Body.Bans, out.Body.Total, out.Body.Next = page, len(list), next
		if out.Body.Bans == nil {
			out.Body.Bans = []Ban{}
		}
		return out, nil
	})

	op = huma.Operation{
		OperationID: "checkNetworkAddress", Method: http.MethodPost, Path: prefix + "/addresses/{id}/check",
		Summary:     "Check an address's reverse DNS and blocklists",
		Description: "Looks up the address's reverse DNS and asks the DNS blocklists the network settings name whether they list it, through the server's own resolver, as mail servers that receive its mail would. It checks the public address when NAT maps it, and records what it found, which the address's status and the attention inbox show. Racksail checks every address daily. A dry run answers with what the last check found, asking nothing.",
		Tags:        tags, Security: api.Protected,
		Responses: api.ChangeResponses(a, reflect.TypeFor[AddressCheck](),
			"What the last check of the address found, without asking anything, for a dry run",
			"What the check found, which the address's status now says too"),
	}
	api.Describe(&op, api.Info{Kind: Address.Name(), Operation: "check", Permission: "network.address.update", Risk: store.RiskLow, DryRun: true})
	huma.Register(a, op, func(ctx context.Context, in *checkAddressInput) (*checkAddressOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "network.address.update", auth.Target{Scope: store.ServerScope(), Object: in.ID}); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "checkNetworkAddress", in.KeyedParams, func() (*checkAddressOutput, error) {
			obj, err := Address.Get(ctx, svc.Store, in.ID)
			if err != nil {
				return nil, err
			}
			if in.DryRun {
				return &checkAddressOutput{Status: answerStatus(true), Body: lastAddressCheck(obj)}, nil
			}
			res, err := m.checkAddress(ctx, svc, obj, blocklistZones(ctx, svc.Store))
			if err != nil {
				return nil, err
			}
			return &checkAddressOutput{Status: answerStatus(false), Body: res}, nil
		})
	})

	op = huma.Operation{
		OperationID: "checkNetworkMail", Method: http.MethodPost, Path: prefix + "/mail-check",
		Summary:     "Check that mail can leave the server",
		Description: "Connects to the mail server the network settings name, on port 25, from the server's mail address when it has one, and reads its greeting, and records how it went, which the network settings' status and the attention inbox show. Many providers block port 25 until asked; a connection that times out is what that looks like. Racksail checks daily. A dry run answers with what the last check found, connecting nowhere.",
		Tags:        tags, Security: api.Protected,
		Responses: api.ChangeResponses(a, reflect.TypeFor[MailCheck](),
			"What the last check found, without connecting anywhere, for a dry run",
			"What the check found, which the network settings' status now says too"),
	}
	api.Describe(&op, api.Info{Kind: Settings.Name(), Operation: "mail_check", Permission: "network.settings.update", Risk: store.RiskLow, DryRun: true})
	huma.Register(a, op, func(ctx context.Context, in *checkMailInput) (*mailCheckOutput, error) {
		if err := api.Authorize(ctx, svc.Authorizer, "network.settings.update", serverTarget); err != nil {
			return nil, err
		}
		return api.Keyed(ctx, "checkNetworkMail", in.KeyedParams, func() (*mailCheckOutput, error) {
			if in.DryRun {
				out := &mailCheckOutput{Status: answerStatus(true)}
				if s, err := singleton(ctx, svc.Store, Settings); err == nil && s != nil && s.Status.Mail != nil {
					out.Body = *s.Status.Mail
				}
				return out, nil
			}
			res, err := m.checkMail(ctx, svc)
			if err != nil {
				return nil, err
			}
			return &mailCheckOutput{Status: answerStatus(false), Body: res}, nil
		})
	})
}

// lastAddressCheck is what the last check of an address found, as its
// status keeps it.
func lastAddressCheck(obj *store.Object[AddressSpec, AddressStatus]) AddressCheck {
	st := obj.Status
	out := AddressCheck{Address: networkAddress(obj).Reached().String(), ReverseNames: st.ReverseNames, Blocklists: st.Blocklists, Listed: st.Listed}
	if st.CheckedAt != nil {
		out.At = *st.CheckedAt
	}
	return out
}

// changeError turns the agent's answer about a change that isn't waiting
// into the module's own.
func changeError(err error) error {
	if agent.ErrConflict.Is(err) {
		reason := i18n.From(err).Params["reason"]
		text, _ := reason.(string)
		if strings.Contains(text, "no network change is waiting") {
			return ErrNoChangePending.New()
		}
		return ErrChangeGone.New("reason", text)
	}
	return err
}

// pendingChange asks the agent about a change waiting to be kept.
func pendingChange(ctx context.Context, svc *modules.Services) (*PendingChange, error) {
	st, err := agent.GetNetworkChange.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	if st.Pending == nil {
		return nil, nil
	}
	return &PendingChange{Token: st.Pending.Token, Deadline: st.Pending.Deadline}, nil
}

// pendingFingerprint is the fingerprint of the files the change with the
// token put on probation, or empty when that change isn't the one waiting.
// Only one change waits at a time, so it is still the one kept or undone
// next with the token.
func pendingFingerprint(ctx context.Context, svc *modules.Services, token string) string {
	st, err := agent.GetNetworkChange.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil || st.Pending == nil || st.Pending.Token != token {
		return ""
	}
	return st.Pending.Fingerprint
}

// audit records something done outside the change pipeline.
func (m *Module) audit(ctx context.Context, action, summary string) {
	svc := m.services()
	actor, err := api.Actor(ctx)
	if err != nil || svc == nil || svc.Audit == nil {
		return
	}
	if err := svc.Audit.Record(context.WithoutCancel(ctx), events.AuditRecord{
		Actor: *actor, Action: action, Kind: Settings.Name(), Scope: store.ServerScope(), Outcome: events.OutcomeSuccess, Summary: summary,
	}); err != nil {
		svc.Log.Warn("recording in the audit log", "action", action, "error", err)
	}
}

// inventory combines what the server reports with what Racksail
// configures.
func (m *Module) inventory(ctx context.Context, svc *modules.Services) (Inventory, error) {
	state, err := agent.GetNetworkState.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return Inventory{}, err
	}
	facts, err := agent.GetFacts.Call(ctx, svc.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return Inventory{}, err
	}
	cfg, err := loadConfig(ctx, svc.Store)
	if err != nil {
		return Inventory{}, err
	}
	inv := Inventory{Hostname: state.Hostname, Routes: state.Routes}
	if cfg.settings != nil {
		inv.FQDN = cfg.settings.Status.FQDN
	}
	if inv.Routes == nil {
		inv.Routes = []system.Route{}
	}
	drivers := map[string]string{}
	for _, nic := range facts.NICs {
		drivers[nic.Name] = nic.Driver
	}
	records := map[string]*store.Object[AddressSpec, AddressStatus]{}
	for _, a := range cfg.addresses {
		records[a.Spec.Address] = a
	}
	for _, ifc := range state.Interfaces {
		out := InventoryInterface{
			Name: ifc.Name, Index: ifc.Index, Type: ifc.Type, MAC: ifc.MAC, MTU: ifc.MTU, Up: ifc.Up, Carrier: ifc.Carrier,
			SpeedMbps: ifc.SpeedMbps, Driver: drivers[ifc.Name], Master: ifc.Master, NetworkFile: ifc.NetworkFile, SetupState: ifc.SetupState,
		}
		if i := cfg.iface(ifc.Name); i != nil {
			out.Resource = i.ID
		} else if b := cfg.bridge(ifc.Name); b != nil {
			out.Resource = b.ID
		}
		out.Shadowed = out.Resource != "" && ifc.NetworkFile != "" && !strings.HasPrefix(ifc.NetworkFile, system.NetworkdDir+"/50-racksail-")
		for _, a := range ifc.Addresses {
			ia := InventoryAddress{CIDR: a.CIDR, Scope: a.Scope, Dynamic: a.Dynamic}
			if ip, _, ok := strings.Cut(a.CIDR, "/"); ok {
				if rec := records[ip]; rec != nil {
					ia.Resource, ia.Role = rec.ID, rec.Spec.Role
				}
			}
			out.Addresses = append(out.Addresses, ia)
		}
		inv.Interfaces = append(inv.Interfaces, out)
	}
	slices.SortFunc(inv.Interfaces, func(a, b InventoryInterface) int { return a.Index - b.Index })
	if inv.Interfaces == nil {
		inv.Interfaces = []InventoryInterface{}
	}
	if pending, err := pendingChange(ctx, svc); err == nil {
		inv.Pending = pending
	}
	return inv, nil
}

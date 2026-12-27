package network

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/inbox"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Codes of the module's attention inbox items, network.inbox.<code> in the
// UI's catalog.
const (
	InboxChangePending = "change_pending"
	InboxRolledBack    = "rolled_back"
	InboxWentBack      = "went_back"
	InboxListed        = "listed"
	InboxMailBlocked   = "mail_blocked"
)

// inboxSources lists what needs someone's attention: a network change
// waiting to be kept, one that was rolled back, addresses on blocklists,
// and outgoing mail that can't leave. Each is an item of its own for as
// long as it lasts, so the alerts of the events that announced them would
// only repeat them, and outlast an address delisted or port 25 opened.
func (m *Module) inboxSources(svc *modules.Services) []inbox.Registration {
	return []inbox.Registration{{
		Name: "network", Owner: "network",
		Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
			return m.attention(ctx, svc, q.Now)
		}),
		Covers: []string{EventChangePending, EventAddressListed, EventMailBlocked},
	}}
}

func (m *Module) attention(ctx context.Context, svc *modules.Services, now time.Time) ([]inbox.Item, error) {
	var items []inbox.Item
	access := inbox.Access{Permission: auth.Permission("network.settings.update"), Scope: store.ServerScope()}
	settings, err := singleton(ctx, svc.Store, Settings)
	if err != nil {
		return nil, err
	}
	if pending, err := pendingChange(ctx, svc); err == nil && pending != nil {
		left := max(pending.Deadline.Sub(now).Round(time.Second), 0)
		items = append(items, inbox.Item{
			ID: "network:pending:" + pending.Token, Category: inbox.CategoryResource, Severity: events.SeverityWarning,
			Code: InboxChangePending, Params: map[string]string{"seconds": fmt.Sprint(int(left.Seconds()))},
			Title:   "A network change waits to be kept",
			Message: "Unless someone keeps it from the panel before its time runs out, the server goes back to the configuration before it.",
			Time:    now, Scope: store.ServerScope(), Version: pending.Token, Access: access,
		})
	}
	if settings != nil {
		st := settings.Status
		// Only while the resources still describe what went back: once the
		// change is undone, or another one made, there is nothing to do.
		if st.RolledBack != "" && st.RolledBackAt != nil {
			if hash, err := m.desiredFingerprint(ctx, svc.Store); err == nil && hash == st.RolledBack {
				code, title := InboxRolledBack, "A network change was rolled back"
				message := "Nobody kept it in time, so the server went back to the configuration before. Undo the change, or apply it again from the network settings."
				if st.Undone {
					code, title = InboxWentBack, "A network change was undone"
					message = "The server is back on the configuration before it. Undo the change too, or apply it again from the network settings."
				}
				items = append(items, inbox.Item{
					ID: "network:rolled_back:" + st.RolledBack, Category: inbox.CategoryResource, Severity: events.SeverityWarning,
					Code: code, Title: title, Message: message,
					Time: *st.RolledBackAt, Subject: settings.ID, Kind: Settings.Name(), Scope: store.ServerScope(), Version: st.RolledBack,
					Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the network settings", Target: string(settings.ID)}},
					Access:  access,
				})
			}
		}
		// Only the mail module has the server send mail to other servers by
		// itself, so without it a blocked port is nothing to see to. Someone
		// who dismissed the item sees it again once mail could leave and then
		// can't any more, not after every check.
		if st.Mail != nil && !st.Mail.Open && svc.Modules != nil && svc.Modules.Enabled("mail") {
			since := st.Mail.Since
			if since.IsZero() {
				since = st.Mail.At
			}
			items = append(items, inbox.Item{
				ID: "network:mail_blocked", Category: inbox.CategoryAlert, Severity: events.SeverityWarning,
				Code: InboxMailBlocked, Params: map[string]string{"target": st.Mail.Target},
				Title:   "Mail can't leave the server",
				Message: st.Mail.Target + " didn't answer on port 25. Many providers block it until you ask them to open it.",
				Time:    since, Subject: settings.ID, Kind: Settings.Name(), Scope: store.ServerScope(), Version: since.Format(time.RFC3339Nano),
				Actions: []inbox.Action{{Type: inbox.ActionDocs, Title: "Read about outgoing mail", Target: "modules/network"}},
				Access:  inbox.Access{Permission: auth.Permission("network.settings.read"), Scope: store.ServerScope()},
			})
		}
	}
	addresses, err := listAll(ctx, svc.Store, Address)
	if err != nil {
		return nil, err
	}
	for _, a := range addresses {
		if !a.Status.Listed {
			continue
		}
		var zones []string
		for _, b := range a.Status.Blocklists {
			if b.Listed {
				zones = append(zones, b.Zone)
			}
		}
		at := now
		if a.Status.CheckedAt != nil {
			at = *a.Status.CheckedAt
		}
		meta := a.Meta
		items = append(items, inbox.Item{
			ID: "network:listed:" + string(a.ID), Category: inbox.CategoryAlert, Severity: events.SeverityWarning,
			Code: InboxListed, Params: map[string]string{"address": a.Spec.Address, "blocklists": strings.Join(zones, ", ")},
			Title:   a.Spec.Address + " is on a blocklist",
			Message: "Mail from it may be refused. Each blocklist's site says why it lists an address and how to be removed.",
			Time:    at, Subject: a.ID, Kind: Address.Name(), Scope: store.ServerScope(), Version: strings.Join(zones, ","),
			Actions: []inbox.Action{{Type: inbox.ActionOpenResource, Title: "Open the address", Target: string(a.ID)}},
			Access:  inbox.Access{Resource: &meta},
		})
	}
	return items, nil
}

// HealthChecks implements modules.HealthProvider.
func (m *Module) HealthChecks() []modules.HealthCheck {
	return []modules.HealthCheck{
		{Name: "firewall", Check: func(ctx context.Context, svc *modules.Services) error {
			// The firewall's rules are loaded when its sets are there.
			_, err := agent.ListFirewallElements.Call(ctx, svc.Agent, agent.SetRefInput{Set: system.FirewallSet("deny", false)}, agent.CallOptions{})
			if agent.ErrNotFound.Is(err) {
				return errors.New("the firewall's rules aren't loaded")
			}
			return err
		}},
		{Name: "watchers", Check: func(ctx context.Context, svc *modules.Services) error {
			if !m.bans.running.Load() {
				return errors.New("the brute-force watchers aren't running")
			}
			return nil
		}},
		{Name: "probation", Check: func(ctx context.Context, svc *modules.Services) error {
			pending, err := pendingChange(ctx, svc)
			if err != nil {
				return err
			}
			if pending != nil && time.Now().After(pending.Deadline.Add(time.Minute)) {
				return errors.New("a network change that wasn't kept couldn't be rolled back yet")
			}
			return nil
		}},
	}
}

// Hints implements modules.HintProvider.
func (m *Module) Hints() []modules.Hint {
	return []modules.Hint{
		{Kind: Address.Name(), Description: "The server's IP addresses and their roles. Dedicate one to an account or a site by setting role to dedicated and owner to it; mark the public address NAT maps a private one to in public; set outbound to send an account's traffic from it.",
			Examples: []string{"Dedicate 203.0.113.20 to the account acme", "Which address does example.com use?", "Send everything acme sends from its own address"}},
		{Kind: Address.Name(), Action: ActionTakeOver, Description: "Moves a floating or failover address to this server through its provider.",
			Examples: []string{"Move the failover address here"}},
		{Kind: Interface.Name(), Description: "Network interfaces Racksail configures: cards, bonds and VLANs. Changes are applied on probation and rolled back unless kept from the panel within 60 seconds.",
			Examples: []string{"Bond enp1s0 and enp2s0 with LACP", "Add VLAN 100 on enp1s0"}},
		{Kind: Route.Name(), Description: "Gateways and routes. With source, traffic from those addresses leaves through this gateway (policy routing).",
			Examples: []string{"Route 198.51.100.64/28 through 198.51.100.65"}},
		{Kind: Bridge.Name(), Description: "Bridges VMs and containers attach to: lan, nat or isolated.",
			Examples: []string{"Make a NAT bridge for my VMs"}},
		{Kind: Firewall.Name(), Description: "The firewall drops incoming traffic unless something lets it in. Use allow and deny for addresses, countries to block countries, rules for your own rules, forwards to send a port to a VM, and the ban and unban actions for bans.",
			Examples: []string{"Block traffic from Russia and North Korea", "Open port 25565 for my game server", "Why is 203.0.113.66 banned?"}},
		{Kind: Firewall.Name(), Action: ActionBan, Description: "Bans an address or network for a while, a day unless said otherwise.",
			Examples: []string{"Ban 203.0.113.66 for a week"}},
		{Kind: Firewall.Name(), Action: ActionUnban, Description: "Lifts a ban.",
			Examples: []string{"Unban my office address"}},
		{Kind: Settings.Name(), Description: "The server's host name and fully qualified name, and the DNS blocklists its addresses are checked against.",
			Examples: []string{"Rename the server to mail.example.com"}},
		{Kind: FailoverProvider.Name(), Description: "A cloud account whose floating or failover addresses can be moved here: Hetzner Cloud or Robot, DigitalOcean, Vultr or Linode.",
			Examples: []string{"Connect my Hetzner Cloud project for its floating IPs"}},
	}
}

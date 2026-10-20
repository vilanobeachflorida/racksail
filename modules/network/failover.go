package network

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// FailoverIPs is what a provider of floating or failover addresses offers,
// the interface of provide.failover-ip, which hooks.FailoverIPs defines so
// other modules provide more providers than the ones built in here, and
// add-ons through hooks.RemoteFailoverIPs.
type FailoverIPs = hooks.FailoverIPs

// FailoverCredentials are the settings a failover provider is opened with,
// with the secret values filled in.
type FailoverCredentials struct {
	Token    string `json:"token,omitempty" doc:"The API token"`
	Username string `json:"username,omitempty" doc:"The API user, for providers that use one"`
	Password string `json:"password,omitempty" doc:"The API user's password"`
}

// failoverAPIs are the built-in providers' API addresses.
var failoverAPIs = map[string]string{
	ProviderHetznerCloud: "https://api.hetzner.cloud/v1",
	ProviderHetznerRobot: "https://robot-ws.your-server.de",
	ProviderDigitalOcean: "https://api.digitalocean.com/v2",
	ProviderVultr:        "https://api.vultr.com/v2",
	ProviderLinode:       "https://api.linode.com/v4",
}

// failoverProviders are the providers built into the module.
func failoverProviders(m *Module) []*hooks.Provider {
	type entry struct {
		name, title, description string
		open                     func(api *apiClient) FailoverIPs
	}
	entries := []entry{
		{ProviderHetznerCloud, "Hetzner Cloud", "Floating IPs of a Hetzner Cloud project, moved between its servers. Needs a project API token with read and write access.",
			func(c *apiClient) FailoverIPs { return &hetznerCloud{c} }},
		{ProviderHetznerRobot, "Hetzner Robot", "Failover IPs of Hetzner dedicated servers, routed to one of the account's servers. Needs a Robot web service user.",
			func(c *apiClient) FailoverIPs { return &hetznerRobot{c} }},
		{ProviderDigitalOcean, "DigitalOcean", "Reserved IPs of a DigitalOcean team, assigned to one of its droplets. Needs a personal access token with write access.",
			func(c *apiClient) FailoverIPs { return &digitalOcean{c} }},
		{ProviderVultr, "Vultr", "Reserved IPs of a Vultr account, attached to one of its instances. Needs an API key.",
			func(c *apiClient) FailoverIPs { return &vultr{c} }},
		{ProviderLinode, "Linode", "IP addresses of a Linode (Akamai) account, assigned to one of its Linodes in the same region. Needs a personal access token with IPs read and write.",
			func(c *apiClient) FailoverIPs { return &linode{c} }},
	}
	out := make([]*hooks.Provider, 0, len(entries))
	for _, e := range entries {
		e := e
		out = append(out, &hooks.Provider{
			Name: e.name, Title: e.title, Description: e.description, Settings: FailoverCredentials{},
			Open: func(ctx context.Context, settings json.RawMessage) (any, error) {
				var creds FailoverCredentials
				if err := json.Unmarshal(settings, &creds); err != nil {
					return nil, err
				}
				base := failoverAPIs[e.name]
				if over, ok := m.endpoint(e.name); ok {
					base = over
				}
				return e.open(&apiClient{provider: e.title, base: base, creds: creds, http: &http.Client{Timeout: providerTimeout}}), nil
			},
		})
	}
	return out
}

// endpoint returns another API address for a provider, which tests set.
func (m *Module) endpoint(provider string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	base, ok := m.endpoints[provider]
	return base, ok
}

// openFailover connects a failover provider account's provider, with its
// secrets resolved.
func (m *Module) openFailover(ctx context.Context, p *store.Object[FailoverProviderSpec, FailoverProviderStatus], sec secrets.Reader) (FailoverIPs, error) {
	svc := m.services()
	if svc == nil || svc.Hooks == nil {
		return nil, errNoServices
	}
	creds := FailoverCredentials{Username: p.Spec.Username}
	for _, field := range []struct {
		ref string
		out *string
	}{{p.Spec.Token, &creds.Token}, {p.Spec.Password, &creds.Password}} {
		if field.ref == "" {
			continue
		}
		if sec == nil {
			return nil, errors.New("network: there is nothing to read the provider's secrets with")
		}
		v, err := sec.Get(ctx, secrets.Ref(field.ref))
		if err != nil {
			return nil, err
		}
		*field.out = string(v)
	}
	settings, err := json.Marshal(creds)
	if err != nil {
		return nil, err
	}
	reg, ok := svc.Hooks.Registry.Provider(PointFailover, p.Spec.Provider)
	if !ok {
		return nil, ErrNoProvider.New("provider", p.Spec.Provider)
	}
	v, err := reg.Provider.Open(ctx, settings)
	if err != nil {
		return nil, err
	}
	switch impl := v.(type) {
	case FailoverIPs:
		return impl, nil
	case auth.Caller:
		// An add-on's provider, which answers the methods of the capability.
		return hooks.RemoteFailoverIPs(impl), nil
	}
	return nil, fmt.Errorf("network: failover provider %s, from %s, gave %T", p.Spec.Provider, reg.Owner, v)
}

// failoverAddresses asks a provider where its addresses are routed.
func (m *Module) failoverAddresses(ctx context.Context, p *store.Object[FailoverProviderSpec, FailoverProviderStatus], sec secrets.Reader) ([]FailoverAddress, error) {
	impl, err := m.openFailover(ctx, p, sec)
	if err != nil {
		return nil, err
	}
	list, err := impl.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]FailoverAddress, 0, len(list))
	for _, a := range list {
		out = append(out, FailoverAddress{Address: a.Address, Target: a.Target, ID: a.ID, Here: a.Target != "" && a.Target == p.Spec.Server})
	}
	return out, nil
}

// TakeOverResult is what moving a failover address did.
type TakeOverResult struct {
	Address  string `json:"address" doc:"The address moved"`
	Provider string `json:"provider" doc:"The provider that routes it"`
	Server   string `json:"server" doc:"This server's ID at the provider, which it is routed to now"`
}

// takeOver has an address's failover provider route it to this server.
func (m *Module) takeOver(ctx context.Context, rd store.Reader, sec secrets.Reader, obj *store.Object[AddressSpec, AddressStatus]) (TakeOverResult, error) {
	if obj.Spec.Failover == nil {
		return TakeOverResult{}, ErrNotFailover.New("address", obj.Spec.Address)
	}
	p, err := FailoverProvider.Get(ctx, rd, obj.Spec.Failover.Provider)
	if err != nil {
		return TakeOverResult{}, err
	}
	impl, err := m.openFailover(ctx, p, sec)
	if err != nil {
		return TakeOverResult{}, err
	}
	addr, err := netip.ParseAddr(obj.Spec.Address)
	if err != nil {
		return TakeOverResult{}, err
	}
	if err := impl.Route(ctx, addr.Unmap(), p.Spec.Server); err != nil {
		return TakeOverResult{}, err
	}
	here := true
	if err := m.keepStatus(ctx, obj.ID, "routed", func(raw json.RawMessage) (any, error) {
		var st AddressStatus
		_ = json.Unmarshal(raw, &st)
		st.RoutedHere = &here
		return st, nil
	}); err != nil {
		return TakeOverResult{}, err
	}
	m.publish(ctx, events.Event{
		Type: EventFailoverMoved, Severity: events.SeverityNotice, Subject: obj.ID, Kind: Address.Name(),
		Message: fmt.Sprintf("%s is routed to this server through %s.", obj.Spec.Address, p.Spec.Name),
		Data:    eventData(FailoverData{Address: obj.Spec.Address, Provider: p.Spec.Provider, Target: p.Spec.Server}),
	})
	if svc := m.services(); svc != nil && svc.Modules != nil {
		svc.Modules.Enqueue(p.ID, "a failover address moved")
	}
	return TakeOverResult{Address: obj.Spec.Address, Provider: p.Spec.Name, Server: p.Spec.Server}, nil
}

// apiClient calls a provider's JSON API.
type apiClient struct {
	provider string
	base     string
	creds    FailoverCredentials
	http     *http.Client
}

// maxAPIAnswer bounds what a provider's API answer is read up to.
const maxAPIAnswer = 8 << 20

// do sends a request and decodes the answer into out, unless it is nil.
// form sends an url-encoded body instead of JSON, as Hetzner's Robot takes.
func (c *apiClient) do(ctx context.Context, method, path string, body any, form url.Values, out any) error {
	var rdr io.Reader
	contentType := ""
	switch {
	case form != nil:
		rdr, contentType = strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"
	case body != nil:
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr, contentType = bytes.NewReader(raw), "application/json"
	}
	ctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Racksail")
	switch {
	case c.creds.Username != "":
		req.SetBasicAuth(c.creds.Username, c.creds.Password)
	case c.creds.Token != "":
		req.Header.Set("Authorization", "Bearer "+c.creds.Token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return ErrProvider.New("provider", c.provider, "reason", "it couldn't be reached")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIAnswer))
	if err != nil {
		return ErrProvider.New("provider", c.provider, "reason", "its answer broke off")
	}
	if resp.StatusCode >= 300 {
		return ErrProvider.New("provider", c.provider, "reason", apiError(resp.StatusCode, data))
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return ErrProvider.New("provider", c.provider, "reason", "its answer couldn't be read")
	}
	return nil
}

// apiError says what a provider's error answer means, from the message
// providers put in their JSON, never echoing anything that could be a
// credential.
func apiError(status int, data []byte) string {
	var doc struct {
		Error any    `json:"error"`
		Msg   string `json:"message"`
		Errs  []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	}
	msg := ""
	if json.Unmarshal(data, &doc) == nil {
		switch e := doc.Error.(type) {
		case string:
			msg = e
		case map[string]any:
			if s, ok := e["message"].(string); ok {
				msg = s
			}
		}
		if msg == "" {
			msg = doc.Msg
		}
		if msg == "" && len(doc.Errs) > 0 {
			msg = doc.Errs[0].Reason
		}
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "the credentials aren't accepted"
	case msg != "":
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Sprintf("%s (%d)", msg, status)
	}
	return fmt.Sprintf("HTTP %d", status)
}

// hetznerCloud moves floating IPs of a Hetzner Cloud project.
type hetznerCloud struct{ c *apiClient }

func (h *hetznerCloud) List(ctx context.Context) ([]hooks.FailoverAddress, error) {
	var out []hooks.FailoverAddress
	for page := 1; page > 0 && page < 100; {
		var doc struct {
			FloatingIPs []struct {
				ID     int64  `json:"id"`
				IP     string `json:"ip"`
				Server *int64 `json:"server"`
			} `json:"floating_ips"`
			Meta struct {
				Pagination struct {
					NextPage *int `json:"next_page"`
				} `json:"pagination"`
			} `json:"meta"`
		}
		if err := h.c.do(ctx, http.MethodGet, "/floating_ips?per_page=50&page="+strconv.Itoa(page), nil, nil, &doc); err != nil {
			return nil, err
		}
		for _, f := range doc.FloatingIPs {
			a := hooks.FailoverAddress{Address: f.IP, ID: strconv.FormatInt(f.ID, 10)}
			if f.Server != nil {
				a.Target = strconv.FormatInt(*f.Server, 10)
			}
			out = append(out, a)
		}
		page = 0
		if doc.Meta.Pagination.NextPage != nil {
			page = *doc.Meta.Pagination.NextPage
		}
	}
	return out, nil
}

func (h *hetznerCloud) Route(ctx context.Context, address netip.Addr, server string) error {
	id, err := strconv.ParseInt(server, 10, 64)
	if err != nil {
		return ErrProvider.New("provider", h.c.provider, "reason", "the server's ID isn't a number")
	}
	list, err := h.List(ctx)
	if err != nil {
		return err
	}
	for _, f := range list {
		if matchesAddress(f.Address, address) {
			return h.c.do(ctx, http.MethodPost, "/floating_ips/"+url.PathEscape(f.ID)+"/actions/assign", map[string]int64{"server": id}, nil, nil)
		}
	}
	return ErrNotAtProvider.New("provider", h.c.provider, "address", address.String())
}

// hetznerRobot routes failover IPs of Hetzner dedicated servers.
type hetznerRobot struct{ c *apiClient }

func (h *hetznerRobot) List(ctx context.Context) ([]hooks.FailoverAddress, error) {
	var doc []struct {
		Failover struct {
			IP             string `json:"ip"`
			ActiveServerIP string `json:"active_server_ip"`
		} `json:"failover"`
	}
	if err := h.c.do(ctx, http.MethodGet, "/failover", nil, nil, &doc); err != nil {
		return nil, err
	}
	out := make([]hooks.FailoverAddress, 0, len(doc))
	for _, f := range doc {
		out = append(out, hooks.FailoverAddress{Address: f.Failover.IP, Target: f.Failover.ActiveServerIP, ID: f.Failover.IP})
	}
	return out, nil
}

func (h *hetznerRobot) Route(ctx context.Context, address netip.Addr, server string) error {
	if _, err := netip.ParseAddr(server); err != nil {
		return ErrProvider.New("provider", h.c.provider, "reason", "the server is named by its main address at Hetzner's Robot")
	}
	return h.c.do(ctx, http.MethodPost, "/failover/"+url.PathEscape(address.String()), nil, url.Values{"active_server_ip": {server}}, nil)
}

// digitalOcean assigns reserved IPs to droplets.
type digitalOcean struct{ c *apiClient }

func (d *digitalOcean) List(ctx context.Context) ([]hooks.FailoverAddress, error) {
	var out []hooks.FailoverAddress
	for page := 1; page < 100; page++ {
		var doc struct {
			ReservedIPs []struct {
				IP      string `json:"ip"`
				Droplet *struct {
					ID int64 `json:"id"`
				} `json:"droplet"`
			} `json:"reserved_ips"`
			Links struct {
				Pages struct {
					Next string `json:"next"`
				} `json:"pages"`
			} `json:"links"`
		}
		if err := d.c.do(ctx, http.MethodGet, "/reserved_ips?per_page=200&page="+strconv.Itoa(page), nil, nil, &doc); err != nil {
			return nil, err
		}
		for _, r := range doc.ReservedIPs {
			a := hooks.FailoverAddress{Address: r.IP, ID: r.IP}
			if r.Droplet != nil {
				a.Target = strconv.FormatInt(r.Droplet.ID, 10)
			}
			out = append(out, a)
		}
		if doc.Links.Pages.Next == "" {
			break
		}
	}
	return out, nil
}

func (d *digitalOcean) Route(ctx context.Context, address netip.Addr, server string) error {
	id, err := strconv.ParseInt(server, 10, 64)
	if err != nil {
		return ErrProvider.New("provider", d.c.provider, "reason", "the droplet's ID isn't a number")
	}
	return d.c.do(ctx, http.MethodPost, "/reserved_ips/"+url.PathEscape(address.String())+"/actions",
		map[string]any{"type": "assign", "droplet_id": id}, nil, nil)
}

// vultr attaches reserved IPs to instances.
type vultr struct{ c *apiClient }

func (v *vultr) List(ctx context.Context) ([]hooks.FailoverAddress, error) {
	var out []hooks.FailoverAddress
	cursor := ""
	for range 100 {
		var doc struct {
			ReservedIPs []struct {
				ID         string `json:"id"`
				Subnet     string `json:"subnet"`
				SubnetSize int    `json:"subnet_size"`
				InstanceID string `json:"instance_id"`
			} `json:"reserved_ips"`
			Meta struct {
				Links struct {
					Next string `json:"next"`
				} `json:"links"`
			} `json:"meta"`
		}
		path := "/reserved-ips?per_page=100"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		if err := v.c.do(ctx, http.MethodGet, path, nil, nil, &doc); err != nil {
			return nil, err
		}
		for _, r := range doc.ReservedIPs {
			addr := r.Subnet
			if p, err := netip.ParseAddr(r.Subnet); err == nil && r.SubnetSize > 0 && r.SubnetSize < p.BitLen() {
				addr = netip.PrefixFrom(p, r.SubnetSize).String()
			}
			out = append(out, hooks.FailoverAddress{Address: addr, Target: r.InstanceID, ID: r.ID})
		}
		if cursor = doc.Meta.Links.Next; cursor == "" {
			break
		}
	}
	return out, nil
}

func (v *vultr) Route(ctx context.Context, address netip.Addr, server string) error {
	list, err := v.List(ctx)
	if err != nil {
		return err
	}
	for _, r := range list {
		if matchesAddress(r.Address, address) {
			return v.c.do(ctx, http.MethodPost, "/reserved-ips/"+url.PathEscape(r.ID)+"/attach", map[string]string{"instance_id": server}, nil, nil)
		}
	}
	return ErrNotAtProvider.New("provider", v.c.provider, "address", address.String())
}

// linode assigns IP addresses to Linodes in the same region.
type linode struct{ c *apiClient }

type linodeIP struct {
	Address  string `json:"address"`
	LinodeID *int64 `json:"linode_id"`
	Region   string `json:"region"`
	Public   bool   `json:"public"`
	Type     string `json:"type"`
}

func (l *linode) ips(ctx context.Context) ([]linodeIP, error) {
	var out []linodeIP
	for page := 1; page < 100; page++ {
		var doc struct {
			Data  []linodeIP `json:"data"`
			Page  int        `json:"page"`
			Pages int        `json:"pages"`
		}
		if err := l.c.do(ctx, http.MethodGet, "/networking/ips?page_size=500&page="+strconv.Itoa(page), nil, nil, &doc); err != nil {
			return nil, err
		}
		out = append(out, doc.Data...)
		if doc.Page >= doc.Pages {
			break
		}
	}
	return out, nil
}

func (l *linode) List(ctx context.Context) ([]hooks.FailoverAddress, error) {
	ips, err := l.ips(ctx)
	if err != nil {
		return nil, err
	}
	var out []hooks.FailoverAddress
	for _, ip := range ips {
		if !ip.Public || ip.Type != "ipv4" {
			continue
		}
		a := hooks.FailoverAddress{Address: ip.Address, ID: ip.Address}
		if ip.LinodeID != nil {
			a.Target = strconv.FormatInt(*ip.LinodeID, 10)
		}
		out = append(out, a)
	}
	return out, nil
}

func (l *linode) Route(ctx context.Context, address netip.Addr, server string) error {
	id, err := strconv.ParseInt(server, 10, 64)
	if err != nil {
		return ErrProvider.New("provider", l.c.provider, "reason", "the Linode's ID isn't a number")
	}
	ips, err := l.ips(ctx)
	if err != nil {
		return err
	}
	for _, ip := range ips {
		if matchesAddress(ip.Address, address) {
			return l.c.do(ctx, http.MethodPost, "/networking/ips/assign", map[string]any{
				"region":      ip.Region,
				"assignments": []map[string]any{{"address": address.String(), "linode_id": id}},
			}, nil, nil)
		}
	}
	return ErrNotAtProvider.New("provider", l.c.provider, "address", address.String())
}

// matchesAddress reports whether a provider's address, or the network a
// floating IPv6 address is, is the address.
func matchesAddress(provider string, address netip.Addr) bool {
	if a, err := netip.ParseAddr(provider); err == nil {
		return a.Unmap() == address.Unmap()
	}
	if p, err := netip.ParsePrefix(provider); err == nil {
		return p.Contains(address)
	}
	return false
}

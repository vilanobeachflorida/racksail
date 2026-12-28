package publishing

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// A server at home is often called no more than nas, so there is no domain
// to put temporary names under. What is published there without a host gets
// a port of the server in place of a name, and answers at it whatever name
// or address people reach the server by.

// The ports publications get in place of names. They follow those accounts'
// apps publish (modules/containers) and are the last Racksail gives out
// (system.LastGivenPort), so nothing else it gives a port, nor the kernel,
// takes one of them.
const (
	firstPort = 62000
	lastPort  = 62999
)

// ErrNoPort says every port for what is published without a name is taken.
var ErrNoPort = i18n.Define("edge.no_port", http.StatusConflict,
	"Every port from {first} to {last} is taken, so none is left for {what}. Give it a host name, or remove an app that has a port.")

// FullHostname reports whether names under a server's hostname can lead to
// it: those of a name with a domain, and of localhost, as in development.
// What a server at home is called, such as nas, has none under it, and nor
// has an address. What is published without a host gets a port in place of
// a temporary name on a server without one.
func FullHostname(h string) bool {
	h = strings.TrimSuffix(h, ".")
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	return strings.EqualFold(h, "localhost") || strings.Contains(h, ".")
}

// at is where a publication is served, for messages about it.
func (p PublicationSpec) at() string {
	if p.Port != 0 {
		return "port " + strconv.Itoa(p.Port)
	}
	return p.Host
}

// portPicker gives an owner's publications without a name their ports.
// Those at different paths share one, as they are parts of one site, whose
// pages find each other by their paths alone.
type portPicker struct {
	s     *Service
	rd    store.Reader
	owner capabilities.Owner
	// ours are the owner's ports, in the order given, and at the paths
	// published at each.
	ours []int
	at   map[int]map[string]bool
	// used are the ports of the range that something else may take, looked
	// up when a new port is needed.
	used map[int]bool
}

func (s *Service) newPortPicker(rd store.Reader, owner capabilities.Owner) *portPicker {
	return &portPicker{s: s, rd: rd, owner: owner, at: map[int]map[string]bool{}}
}

// take gives a port to the publication at a path, unless another of the
// owner's has the path there.
func (p *portPicker) take(port int, path string) bool {
	if p.at[port][path] {
		return false
	}
	if p.at[port] == nil {
		p.at[port] = map[string]bool{}
		p.ours = append(p.ours, port)
	}
	p.at[port][path] = true
	return true
}

// keep leaves a publication the port it has, unless another owner's got it
// since, as while an app an undo brings back was gone.
func (p *portPicker) keep(ctx context.Context, port int, path string) (bool, error) {
	taken, err := p.published(ctx, port, true)
	if err != nil || taken {
		return false, err
	}
	return p.take(port, path), nil
}

// share gives a publication one of the owner's ports, where nothing is at
// its path yet.
func (p *portPicker) share(path string) (int, bool) {
	for _, port := range p.ours {
		if p.take(port, path) {
			return port, true
		}
	}
	return 0, false
}

// find gives a publication a port nothing takes. The search starts at a
// place of the owner's own, so the change a preview showed finds the port
// the preview did, and the port of an app that was removed isn't the next
// app's: browsers keep what a page stores with its address and port, and
// may still have the removed one's.
func (p *portPicker) find(ctx context.Context, what, path string) (int, error) {
	if p.used == nil {
		used, err := p.s.usedPorts(ctx, p.rd, p.owner)
		if err != nil {
			return 0, err
		}
		p.used = used
	}
	const n = lastPort - firstPort + 1
	h := fnv.New32a()
	h.Write([]byte(p.owner.ID))
	start := int(h.Sum32() % n)
	for i := range n {
		port := firstPort + (start+i)%n
		if p.used[port] || p.at[port] != nil {
			continue
		}
		taken, err := p.published(ctx, port, false)
		if err != nil {
			return 0, err
		}
		if taken || p.s.opts.PortFree != nil && !p.s.opts.PortFree(port) {
			continue
		}
		p.take(port, path)
		return port, nil
	}
	return 0, ErrNoPort.New("first", strconv.Itoa(firstPort), "last", strconv.Itoa(lastPort), "what", what)
}

// published reports whether a publication has a port, of any owner or of
// another's than this one: as the state the change is planned against
// shows it, or among what the hooks of the change added since.
func (p *portPicker) published(ctx context.Context, port int, others bool) (bool, error) {
	counts := func(owner store.ID) bool { return !others || owner != p.owner.ID }
	list, err := AtPort(ctx, p.rd, port)
	if err != nil {
		return false, err
	}
	for _, pub := range list {
		if counts(pub.Spec.Owner) {
			return true, nil
		}
	}
	cs := changeset.DraftFrom(ctx)
	if cs == nil {
		return false, nil
	}
	for _, c := range cs.Changes {
		if c.Kind != PublicationKind.Name() || c.Op != changeset.OpCreate && c.Op != changeset.OpUpdate {
			continue
		}
		var spec PublicationSpec
		if err := json.Unmarshal(c.After, &spec); err != nil {
			return false, err
		}
		if spec.Port == port && counts(spec.Owner) {
			return true, nil
		}
	}
	return false, nil
}

// AtPort returns the publications the edge serves at a port of the server
// they have in place of a name.
func AtPort(ctx context.Context, rd store.Reader, port int) ([]*store.Object[PublicationSpec, PublicationStatus], error) {
	page, err := rd.List(ctx, store.Query{Kind: PublicationKind.Name(), Index: map[string]string{"port": strconv.Itoa(port)}, Limit: store.MaxLimit})
	if i18n.ErrUnknownName.Is(err) {
		// Nothing is published where the kind isn't known, as on the panels
		// modules' own tests run.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*publication
	for _, r := range page.Items {
		if r.Deleted() {
			continue
		}
		pub, err := PublicationKind.Decode(r)
		if err != nil {
			return nil, err
		}
		out = append(out, pub)
	}
	return out, nil
}

// usedPorts are the ports of the range that belong to something else,
// whether it runs now or not: those the firewall opens for resources or
// sends on to one, where the owner is reached, and those modules say their
// resources take.
func (s *Service) usedPorts(ctx context.Context, rd store.Reader, owner capabilities.Owner) (map[int]bool, error) {
	out := map[int]bool{}
	if fw, err := capabilities.Firewall.Get(s.opts.Capabilities); err == nil {
		if all, ok := fw.(capabilities.AllFirewallOpenings); ok {
			openings, err := all.AllOpenings(ctx, rd)
			if err != nil {
				return nil, err
			}
			elsewhere, err := s.unreachedBy(ctx, rd, owner)
			if err != nil {
				return nil, err
			}
			for _, list := range openings {
				for _, o := range list {
					if o.Protocol != "tcp" || elsewhere(o.To) {
						continue
					}
					first, last := int(o.Port), int(max(o.Port, o.ToPort))
					for port := max(first, firstPort); port <= min(last, lastPort); port++ {
						out[port] = true
					}
				}
			}
		}
	}
	if s.opts.UsedPorts != nil {
		ports, err := s.opts.UsedPorts(ctx, rd)
		if err != nil {
			return nil, err
		}
		for _, port := range ports {
			out[port] = true
		}
	}
	return out, nil
}

// unreachedBy tells whether an opening's addresses are all ones the owner
// isn't reached at, such as those dedicated to a VM that every port is sent
// on to. An opening that names none is on every address.
func (s *Service) unreachedBy(ctx context.Context, rd store.Reader, owner capabilities.Owner) (func(to []netip.Addr) bool, error) {
	theirs := map[netip.Addr]bool{}
	if addresses, err := capabilities.Addresses.Get(s.opts.Capabilities); err == nil {
		list, err := addresses.For(ctx, rd, owner)
		if err != nil {
			return nil, err
		}
		for _, a := range list {
			theirs[a.IP.Unmap()], theirs[a.Reached().Unmap()] = true, true
		}
	}
	return func(to []netip.Addr) bool {
		return len(to) > 0 && len(theirs) > 0 && !slices.ContainsFunc(to, func(a netip.Addr) bool { return theirs[a.Unmap()] })
	}, nil
}

// elsewhere reports whether an owner runs on another server of the
// cluster, whose edge serves what it publishes. That one hasn't the
// panel's certificate, nor is it reached where the panel is, so nothing
// there has a port in place of a name.
func elsewhere(ctx context.Context, rd store.Reader, owner store.ID) (bool, error) {
	r, err := rd.Get(ctx, owner)
	if store.ErrNotFound.Is(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return r.Server != "", nil
}

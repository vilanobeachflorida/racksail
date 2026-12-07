package capabilities

import (
	"context"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// DNSNames is dns.names: the domain names modules serve for accounts and
// the server, such as sites' domains and mail domains. A zone decides where
// the names in it point, so the DNS module makes one over names in use only
// for whoever uses them, or for someone who may make zones for them too.
// Web and mail provide it; the DNS module uses it.
var DNSNames = Define[DNSNameUsers](Info{
	Name: "dns.names", Title: "Names in use", Many: true,
	Description: "Lists the domain names a module serves for accounts and the server, so a zone over them goes only to whoever uses them.",
})

// DNSNameUsers is what one module serves names for.
type DNSNameUsers interface {
	// NamesUnder lists the names the module's resources serve that a zone
	// of domain would hold, as NameUnder tells, those of resources being
	// deleted left out.
	NamesUnder(ctx context.Context, rd store.Reader, domain string) ([]DNSNameUse, error)
}

// DNSNameUse is a name a resource serves. A name of the server's own, such
// as its hostname, has the server's scope and no resource.
type DNSNameUse struct {
	Name     string
	Resource store.ID
	Kind     string
	Scope    store.Scope
}

// NameUnder reports whether a zone of domain would hold a name a resource
// serves, ignoring case: the name is domain or below it. A wildcard name,
// such as *.example.com, serves the names one label below example.com, so
// a zone of example.com or above holds it, and so does a zone of one of
// the names it serves, such as shop.example.com.
func NameUnder(name, domain string) bool {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	if domain == "" {
		return false
	}
	if base, wildcard := strings.CutPrefix(name, "*."); wildcard {
		if _, parent, ok := strings.Cut(domain, "."); ok && parent == base {
			return true
		}
		name = base
	}
	return name == domain || strings.HasSuffix(name, "."+domain)
}

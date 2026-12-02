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
	// NamesUnder lists the names the module's resources serve that are
	// domain or below it, those of resources being deleted left out.
	NamesUnder(ctx context.Context, rd store.Reader, domain string) ([]DNSNameUse, error)
}

// DNSNameUse is a name a resource serves.
type DNSNameUse struct {
	Name     string
	Resource store.ID
	Kind     string
	Scope    store.Scope
}

// NameUnder reports whether a name a resource serves is domain or below
// it, ignoring case. A wildcard name, such as *.example.com, counts as the
// name it covers names below.
func NameUnder(name, domain string) bool {
	name = strings.TrimPrefix(strings.ToLower(strings.TrimSuffix(name, ".")), "*.")
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	return domain != "" && (name == domain || strings.HasSuffix(name, "."+domain))
}

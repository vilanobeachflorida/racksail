package auth

import (
	"context"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// PanelHost is a host name other than the panel's own that serves the
// panel for someone, such as a reseller's own name for it, which their
// customers sign in at.
type PanelHost struct {
	// Owner is whose panel it is there: a reseller, whose theme it wears.
	Owner store.Scope
	// Brand is the name the panel goes by there when the owner's theme
	// names none, rather than the server's, and the name passkeys made
	// there are for.
	Brand string
}

// PanelHosts says which host names serve the panel besides its own, and
// for whom. The module that keeps resellers knows theirs; without it, the
// panel has no other names.
type PanelHosts interface {
	// PanelHost finds a host name, lowercase and without a port; ok is
	// false for one that isn't another name of the panel.
	PanelHost(ctx context.Context, host string) (PanelHost, bool, error)
}

// HostName is the host name of a Host header or an origin's host, in
// lowercase and without its port or a trailing dot, as PanelHosts takes
// it.
func HostName(host string) string {
	return strings.TrimSuffix(strings.ToLower(HostOf(host)), ".")
}

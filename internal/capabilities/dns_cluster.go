package capabilities

import (
	"context"
	"net/netip"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// DNSSecondaries is what dns.records also does for the cluster module:
// keep a server of the cluster a secondary of every zone this server
// serves, which learns them from the catalog zone and copies them with
// zone transfers that only the server's addresses may make.
type DNSSecondaries interface {
	// Secondary returns the changes that make a server of the cluster a
	// secondary for an owner, or keep the one made for it up to date; none
	// when it is already as asked.
	Secondary(ctx context.Context, rd store.Reader, req DNSSecondaryRequest) ([]changeset.Change, error)
	// DropSecondary returns the changes that remove the secondary kept for
	// an owner; none when there is none.
	DropSecondary(ctx context.Context, rd store.Reader, owner store.ID) ([]changeset.Change, error)
}

// DNSSecondaryRequest is a server of the cluster to keep as a secondary.
type DNSSecondaryRequest struct {
	Owner Owner
	// Server is the cluster server the secondary runs on.
	Server store.ID
	// Title is what the secondary is called.
	Title string
	// Addresses are the server's own, which copy the zones.
	Addresses []netip.Addr
	// Primaries are the panel's addresses the server copies from; the
	// panel's name servers' addresses when left out.
	Primaries []netip.Addr
}

// DNSMoves is what dns.records also does for the cluster module's account
// moves: keep the TTLs of an account's records short while it moves, so
// resolvers soon learn the new server, and then point the records at it.
type DNSMoves interface {
	// LowerTTLs returns the changes that keep every record of the account's
	// zones at most ttl seconds, remembering on each what it had.
	LowerTTLs(ctx context.Context, rd store.Reader, account store.ID, ttl uint32) ([]changeset.Change, error)
	// Repoint returns the changes that point the records of the account's
	// zones holding one of from's addresses at to's first address of the
	// same family, public for a public one and private for a private one,
	// and give back the TTLs LowerTTLs lowered.
	Repoint(ctx context.Context, rd store.Reader, account store.ID, from, to []netip.Addr) ([]changeset.Change, error)
}

package edge

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// What the edge offers besides its routing table. The panel's Router is a
// Link to an edge in another process, or the edge in the same process in
// development; callers find these by asserting them on the Router and do
// without when it doesn't offer them, as a bare Table in tests doesn't.

// CachePurger drops answers from the page cache.
type CachePurger interface {
	PurgeCache(ctx context.Context, owner store.ID, paths []string) (int, error)
}

// AccessLogReader reads the edge's access logs.
type AccessLogReader interface {
	AccessLog(ctx context.Context, owner store.ID, q AccessQuery) ([]AccessEntry, error)
}

// CertificateExporter hands out certificates the edge obtained, for
// services that aren't websites.
type CertificateExporter interface {
	Certificates(ctx context.Context) ([]Certificate, error)
	ExportCertificate(ctx context.Context, subject string) (ExportedCertificate, error)
}

// ActivityReader says how much each route was used.
type ActivityReader interface {
	Activity(ctx context.Context) ([]RouteActivity, error)
}

// Listener says where the edge listens now, with an address whose port was
// left to the system, port 0, given with the port it got, as racksail
// dev's edge can be told to. An address is empty until the edge listens
// on it.
type Listener interface {
	Listening(ctx context.Context) (httpAddr, httpsAddr string, err error)
}

var (
	_ CachePurger         = (*Link)(nil)
	_ AccessLogReader     = (*Link)(nil)
	_ CertificateExporter = (*Link)(nil)
	_ ActivityReader      = (*Link)(nil)
)

package edge

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// The edge counts what it serves for each owner, the bytes of the answers'
// bodies and the requests, from the moment it started. The panel adds up
// what it reads between two readings for bandwidth: the hosting module
// accounts what each account's sites and apps served in a month. Counts
// start again from zero when the edge starts again, which a new Since says.

// OwnerTraffic is what the edge served for one owner since it started.
type OwnerTraffic struct {
	Owner    store.ID `json:"owner" doc:"Whose routes served it"`
	Bytes    int64    `json:"bytes" doc:"The bytes of the answers' bodies, as they were sent, compressed or not"`
	Requests int64    `json:"requests" doc:"How many requests the owner's routes answered"`
}

// Traffic is what the edge served for each owner since it started.
type Traffic struct {
	// Since is when the edge started counting. Counts only grow while it
	// stays the same.
	Since  time.Time      `json:"since" doc:"When the edge started counting; the counts start again from zero when it changes"`
	Owners []OwnerTraffic `json:"owners" doc:"What the edge served for each owner, by owner"`
}

// TrafficReader is implemented by routers that can say what the edge
// served for each owner. A router whose edge doesn't run answers with no
// owners rather than start it.
type TrafficReader interface {
	Traffic(ctx context.Context) (Traffic, error)
}

// traffic counts what the edge serves, by owner.
type traffic struct {
	since time.Time

	mu     sync.Mutex
	owners map[store.ID]*ownerCounts
}

type ownerCounts struct {
	bytes, requests atomic.Int64
}

func newTraffic(now time.Time) *traffic {
	return &traffic{since: now.UTC(), owners: map[store.ID]*ownerCounts{}}
}

// counts returns an owner's counts, which every request it answers adds
// to. Owners are kept until the edge stops, so what a route served before
// it went is still read once.
func (t *traffic) counts(owner store.ID) *ownerCounts {
	t.mu.Lock()
	defer t.mu.Unlock()
	c, ok := t.owners[owner]
	if !ok {
		c = &ownerCounts{}
		t.owners[owner] = c
	}
	return c
}

// count has an answer's body counted for owner, and the request with it.
func (t *traffic) count(w http.ResponseWriter, owner store.ID) http.ResponseWriter {
	c := t.counts(owner)
	c.requests.Add(1)
	return &trafficWriter{ResponseWriterWrapper: &caddyhttp.ResponseWriterWrapper{ResponseWriter: w}, counts: c}
}

// read returns the counts, by owner.
func (t *traffic) read() Traffic {
	t.mu.Lock()
	out := Traffic{Since: t.since, Owners: make([]OwnerTraffic, 0, len(t.owners))}
	for owner, c := range t.owners {
		out.Owners = append(out.Owners, OwnerTraffic{Owner: owner, Bytes: c.bytes.Load(), Requests: c.requests.Load()})
	}
	t.mu.Unlock()
	slices.SortFunc(out.Owners, func(a, b OwnerTraffic) int { return strings.Compare(string(a.Owner), string(b.Owner)) })
	return out
}

// trafficWriter counts the bytes of a body as they are written. Files are
// sent with ReadFrom, which bypasses Write, so it counts those too.
type trafficWriter struct {
	*caddyhttp.ResponseWriterWrapper
	counts *ownerCounts
}

func (w *trafficWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriterWrapper.Write(b)
	w.counts.bytes.Add(int64(n))
	return n, err
}

func (w *trafficWriter) ReadFrom(r io.Reader) (int64, error) {
	n, err := w.ResponseWriterWrapper.ReadFrom(r)
	w.counts.bytes.Add(n)
	return n, err
}

// Hijack hands the connection over, as WebSockets and other upgraded
// connections take it, with what is sent on it from then on counted too.
func (w *trafficWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriterWrapper).Hijack()
	if err != nil {
		return conn, rw, err
	}
	counted := &trafficConn{Conn: conn, counts: w.counts}
	// The server hands over a writer with nothing in it yet, so it can
	// write through the count instead.
	if rw != nil && rw.Writer.Buffered() == 0 {
		rw.Writer.Reset(counted)
	}
	return counted, rw, nil
}

// trafficConn counts what is written to a connection taken over from the
// edge's server.
type trafficConn struct {
	net.Conn
	counts *ownerCounts
}

func (c *trafficConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.counts.bytes.Add(int64(n))
	return n, err
}

// Traffic returns what the edge served for each owner since it started.
func (e *Edge) Traffic() Traffic {
	return e.traffic.read()
}

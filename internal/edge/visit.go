package edge

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
)

// Visit is how to visit the edge from the server it runs on, without asking
// DNS where a name leads.
type Visit struct {
	// HTTP and HTTPS are the addresses the edge listens on.
	HTTP  string `json:"http"`
	HTTPS string `json:"https"`
	// LocalRoot is what the certificates of private names lead to and
	// nothing else on the server trusts, in PEM: the root certificate of
	// the edge's local CA, once the edge has made it, and the server's own
	// certificate authority, once the panel named it.
	LocalRoot string `json:"localRoot,omitempty"`
}

// Visitor says how to visit a name the edge serves: one a route is for, by
// name or by a wildcard. The error matches fs.ErrNotExist for any other,
// those only a catch-all route answers among them, since nothing says that
// they are this server's.
type Visitor interface {
	Visit(ctx context.Context, host string) (Visit, error)
}

var (
	_ Visitor = (*Edge)(nil)
	_ Visitor = (*AdminClient)(nil)
	_ Visitor = (*Link)(nil)
)

// Visit implements Visitor.
func (e *Edge) Visit(_ context.Context, host string) (Visit, error) {
	if !e.table.names(host) {
		return Visit{}, fmt.Errorf("no route serves %s: %w", host, fs.ErrNotExist)
	}
	return e.VisitAny()
}

// VisitAny is how to visit the edge for any name, whether or not a route is
// for it.
func (e *Edge) VisitAny() (Visit, error) {
	if !e.servesNames() {
		return Visit{}, errors.New("the edge isn't serving names")
	}
	var v Visit
	v.HTTP, v.HTTPS = e.Addrs()
	root, err := e.LocalRoot()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Visit{}, fmt.Errorf("the edge's local CA: %w", err)
	}
	v.LocalRoot = string(root)
	if ca := e.authority(); ca != nil {
		v.LocalRoot += string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw}))
	}
	return v, nil
}

// Visit implements Visitor.
func (c *AdminClient) Visit(ctx context.Context, host string) (Visit, error) {
	var v Visit
	err := c.do(ctx, http.MethodGet, "/visits/"+url.PathEscape(host), nil, &v)
	return v, err
}

// Visit implements Visitor. A stopped edge serves no name and isn't started
// to say so.
func (l *Link) Visit(ctx context.Context, host string) (Visit, error) {
	if !l.serving(ctx) {
		return Visit{}, fmt.Errorf("the edge isn't running, so it doesn't serve %s: %w", host, fs.ErrNotExist)
	}
	return l.opts.Client.Visit(ctx, host)
}

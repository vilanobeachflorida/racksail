package linux

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// FastCGI implements system.Probe. The agent runs as root and the socket's
// directory belongs to an account, which could put a link to another
// service's socket in its place, so the socket is opened without following
// links and connected to through that open file, after checking it is a
// socket of the request's owner.
func (p *probe) FastCGI(ctx context.Context, req system.FastCGIRequest) (system.FastCGIResponse, error) {
	if err := req.Validate(); err != nil {
		return system.FastCGIResponse{}, err
	}
	if p.h == nil {
		return system.FastCGIResponse{}, fmt.Errorf("the probe has no machine to reach sockets on: %w", system.ErrInvalid)
	}
	db, err := p.h.accounts()
	if err != nil {
		return system.FastCGIResponse{}, err
	}
	owner, ok := db.user(req.Owner)
	if !ok {
		return system.FastCGIResponse{}, fmt.Errorf("user %s: %w", req.Owner, system.ErrNotFound)
	}
	ctx, cancel := context.WithTimeout(ctx, req.EffectiveTimeout())
	defer cancel()
	conn, err := dialOwnSocket(ctx, p.h.path(req.Socket), owner.UID)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return system.FastCGIResponse{}, fmt.Errorf("nothing listens on %s: %w", req.Socket, system.ErrNotFound)
		}
		return system.FastCGIResponse{}, fmt.Errorf("connecting to %s: %w", req.Socket, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write(system.EncodeFastCGIRequest(req.Params)); err != nil {
		return system.FastCGIResponse{}, fmt.Errorf("sending the request to %s: %w", req.Socket, err)
	}
	return system.ReadFastCGIResponse(conn, system.MaxFastCGIResponse)
}

// errNotOwnSocket refuses a socket that is a link, another kind of file or
// someone else's.
var errNotOwnSocket = fmt.Errorf("not a socket of its owner: %w", system.ErrInvalid)

// fastCGIDialTimeout bounds connecting, within the request's own timeout.
const fastCGIDialTimeout = 3 * time.Second

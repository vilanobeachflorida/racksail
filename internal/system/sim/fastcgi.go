package sim

import (
	"context"
	"fmt"
	"path"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// FastCGIResponder answers FastCGI requests to the sockets of a simulated
// service, such as a PHP-FPM pool's status page. It runs without the
// machine's lock held, so it may use the machine's adapters, and answers
// with system.ErrNotFound when the service doesn't run.
type FastCGIResponder func(ctx context.Context, m *Machine, req system.FastCGIRequest) (system.FastCGIResponse, error)

var (
	fastCGIMu         sync.RWMutex
	fastCGIResponders []fastCGIResponder
)

type fastCGIResponder struct {
	pattern string
	respond FastCGIResponder
}

// RegisterFastCGI simulates the FastCGI servers whose sockets match
// pattern, as path.Match matches it, on every machine. Modules call it from
// init functions in their simulation code; a request to a socket no
// responder takes finds nothing listening.
func RegisterFastCGI(pattern string, respond FastCGIResponder) {
	fastCGIMu.Lock()
	defer fastCGIMu.Unlock()
	fastCGIResponders = append(fastCGIResponders, fastCGIResponder{pattern: pattern, respond: respond})
}

func responderFor(socket string) (FastCGIResponder, bool) {
	fastCGIMu.RLock()
	defer fastCGIMu.RUnlock()
	for i := len(fastCGIResponders) - 1; i >= 0; i-- {
		if ok, err := path.Match(fastCGIResponders[i].pattern, socket); err == nil && ok {
			return fastCGIResponders[i].respond, true
		}
	}
	return nil, false
}

func (p simProbe) FastCGI(ctx context.Context, req system.FastCGIRequest) (system.FastCGIResponse, error) {
	if err := req.Validate(); err != nil {
		return system.FastCGIResponse{}, err
	}
	m := p.m
	if err := m.lock(ctx); err != nil {
		return system.FastCGIResponse{}, err
	}
	err := m.record("probe", "fastcgi", req.Socket)
	_, known := m.users[req.Owner]
	m.mu.Unlock()
	if err != nil {
		return system.FastCGIResponse{}, err
	}
	if !known {
		return system.FastCGIResponse{}, notFound("user " + req.Owner)
	}
	respond, ok := responderFor(req.Socket)
	if !ok {
		return system.FastCGIResponse{}, fmt.Errorf("nothing listens on %s: %w", req.Socket, system.ErrNotFound)
	}
	ctx, cancel := context.WithTimeout(ctx, req.EffectiveTimeout())
	defer cancel()
	return respond(ctx, m, req)
}

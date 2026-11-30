package linux

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// maxEdgeAnswer bounds an answer of the edge's admin API, as the edge
// bounds the requests it takes.
const maxEdgeAnswer = 8 << 20

// edgeAdmin reaches the edge's admin socket.
type edgeAdmin struct {
	h    *host
	http *http.Client
}

func newEdgeAdmin(h *host) *edgeAdmin {
	socket := h.path(system.EdgeSocket)
	return &edgeAdmin{h: h, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns:    2,
		IdleConnTimeout: 30 * time.Second,
	}}}
}

func (e *edgeAdmin) Request(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://edge"+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("reaching the edge: %w", err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxEdgeAnswer+1))
	if err != nil {
		return 0, nil, fmt.Errorf("reading the edge's answer: %w", err)
	}
	if len(answer) > maxEdgeAnswer {
		return 0, nil, fmt.Errorf("the edge's answer is over %d bytes: %w", maxEdgeAnswer, system.ErrTooLarge)
	}
	return resp.StatusCode, answer, nil
}

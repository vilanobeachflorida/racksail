package linux

import (
	"fmt"
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Do implements system.Requester with the host's HTTP client.
func (p *packages) Do(req *http.Request) (*http.Response, error) {
	if err := system.CheckRequest(req); err != nil {
		return nil, err
	}
	resp, err := p.h.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("requesting %s: %w", req.URL, err)
	}
	return resp, nil
}

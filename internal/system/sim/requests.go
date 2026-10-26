package sim

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Do answers a GET or HEAD request from the simulated downloads, as
// RegisterDownload and SetDownload give them, with 200 and the contents,
// and with 404 for any other URL, since a simulated server has no network.
// Headers are ignored, so a registry simulated this way needs no token.
func (p simPackages) Do(req *http.Request) (*http.Response, error) {
	if err := system.CheckRequest(req); err != nil {
		return nil, err
	}
	m := p.m
	url := req.URL.String()
	if err := m.lock(req.Context()); err != nil {
		return nil, err
	}
	err := m.record("packages", "request", url)
	data, ok := m.download(url)
	m.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("requesting %s: %w", url, err)
	}
	resp := &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Request: req,
	}
	if !ok {
		resp.Status, resp.StatusCode, data = "404 Not Found", http.StatusNotFound, nil
	}
	resp.ContentLength = int64(len(data))
	resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
	if req.Method == http.MethodHead {
		data = nil
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, nil
}

package sim

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Do answers a GET or HEAD request from the simulated downloads, as
// RegisterDownload and SetDownload give them, with 200 and the contents,
// and with 404 for any other URL, since a simulated server has no network.
// A Range of bytes from an offset to the end is answered with 206 and the
// rest, as servers resuming a download answer; other headers are ignored,
// so a registry simulated this way needs no token.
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
	if from, ranged := byteRange(req.Header.Get("Range")); ok && ranged && from < int64(len(data)) {
		resp.Status, resp.StatusCode = "206 Partial Content", http.StatusPartialContent
		resp.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(data)-1, len(data)))
		data = data[from:]
	}
	resp.ContentLength = int64(len(data))
	resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
	if req.Method == http.MethodHead {
		data = nil
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, nil
}

// byteRange reads a Range header of the form bytes=N-.
func byteRange(h string) (int64, bool) {
	rest, ok := strings.CutPrefix(h, "bytes=")
	if !ok {
		return 0, false
	}
	from, ok := strings.CutSuffix(rest, "-")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(from, 10, 64)
	return n, err == nil && n >= 0
}

package linux

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestRequestsCarryHeadersAndAnswerAnyStatus(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="https://example.com/token"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, "manifest")
	}))
	defer srv.Close()
	b := NewWith(Options{Root: testRoot(t), Runner: &fakeRunner{}, Systemd: &fakeSystemd{}, HTTP: srv.Client()})
	requester, ok := b.Packages.(system.Requester)
	if !ok {
		t.Fatal("the linux packages adapter makes no requests")
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/v2/x/manifests/latest", nil)
	resp, err := requester.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("without the token: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	req, _ = http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/v2/x/manifests/latest", nil)
	req.Header.Set("Authorization", "Bearer token")
	resp, err = requester.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "manifest" {
		t.Errorf("with the token: %d %q", resp.StatusCode, body)
	}
	post, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/v2/x/blobs/uploads/", nil)
	if _, err := requester.Do(post); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a POST was sent: %v", err)
	}
	plain, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.com/", nil)
	if _, err := requester.Do(plain); !errors.Is(err, system.ErrInvalid) {
		t.Errorf("a plain http request to another host was sent: %v", err)
	}
}

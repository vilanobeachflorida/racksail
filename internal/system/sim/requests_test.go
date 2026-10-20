package sim

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

func TestRequestsAnswerFromDownloads(t *testing.T) {
	m := New(Options{})
	m.SetDownload("https://registry.example.com/v2/x/manifests/1", []byte(`{"schemaVersion":2}`))
	requester, ok := m.Backend().Packages.(system.Requester)
	if !ok {
		t.Fatal("the simulated packages adapter makes no requests")
	}
	ctx := context.Background()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://registry.example.com/v2/x/manifests/1", nil)
	req.Header.Set("Authorization", "Bearer anything")
	resp, err := requester.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != `{"schemaVersion":2}` || resp.ContentLength != int64(len(body)) {
		t.Errorf("GET = %d %q (%d)", resp.StatusCode, body, resp.ContentLength)
	}
	head, _ := http.NewRequestWithContext(ctx, http.MethodHead, "https://registry.example.com/v2/x/manifests/1", nil)
	resp, err = requester.Do(head)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(body) != 0 || resp.ContentLength != 19 {
		t.Errorf("HEAD = %d %q (%d)", resp.StatusCode, body, resp.ContentLength)
	}
	missing, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://registry.example.com/v2/x/manifests/2", nil)
	resp, err = requester.Do(missing)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown URL answered %d", resp.StatusCode)
	}
	found := false
	for _, c := range m.Calls() {
		found = found || (c.Area == "packages" && c.Op == "request")
	}
	if !found {
		t.Error("requests aren't recorded")
	}
}

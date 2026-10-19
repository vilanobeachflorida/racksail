package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// push signs a push the way GitHub does and hands it to the webhook.
func (e *testEnv) push(t *testing.T, site store.ID, secret string, body map[string]any) WebhookResult {
	t.Helper()
	res, err := e.deliver(t, site, secret, body)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// deliver hands a signed push to the webhook and waits for what it set
// off.
func (e *testEnv) deliver(t *testing.T, site store.ID, secret string, body map[string]any) (WebhookResult, error) {
	t.Helper()
	raw, _ := json.Marshal(body)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	out, err := e.mod.receiveWebhook(context.Background(), e.Services, &webhookInput{
		Site: site, Signature: "sha256=" + hex.EncodeToString(mac.Sum(nil)), Event: "push", RawBody: raw,
	})
	if err != nil {
		return WebhookResult{}, err
	}
	e.Settle(t)
	return out.Body, nil
}

// previewOf finds the preview of a branch.
func (e *testEnv) previewOf(t *testing.T, site store.ID, branch string) *store.Object[PreviewSpec, PreviewStatus] {
	t.Helper()
	list, _, err := Preview.List(context.Background(), e.Store, store.Query{Kind: Preview.Name(), Index: map[string]string{"site": string(site), "branch": branch}, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if !p.Deleted() {
			return p
		}
	}
	return nil
}

// Pushes deploy production through the webhook, a branch gets a preview at
// an address of its own, and deleting the branch removes it.
func TestWebhookDeploysAndPreviews(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/app.git"
	files := map[string]string{"index.html": "<h1>App</h1>"}
	heads := SimulateRepository(url, map[string]SimCommit{
		"main":      {Author: "Ann", Message: "Launch", Files: files},
		"feature/x": {Author: "Bo", Message: "Try X", Files: map[string]string{"index.html": "<h1>X</h1>"}},
	})
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackStatic,
		Source:   SiteSource{Type: SourceGit, Git: GitSource{URL: url, AutoDeploy: true}},
		Previews: PreviewSettings{Enabled: true}}, map[string]string{"source.git.webhookSecret": "s3cret"})

	if _, err := e.deliver(t, s.ID, "wrong", map[string]any{"ref": "refs/heads/main", "after": heads["main"]}); !ErrBadWebhook.Is(err) {
		t.Fatalf("a push with a bad signature: %v", err)
	}
	if res := e.push(t, s.ID, "s3cret", map[string]any{"ref": "refs/heads/main", "after": heads["main"], "head_commit": map[string]any{"message": "Launch"}}); res.Result != "deployed" {
		t.Fatalf("the push to main did %q: %s", res.Result, res.Reason)
	}
	s = e.site(t, s.ID)
	if s.Status.Release == "" || s.Status.Releases[0].Commit != heads["main"] {
		t.Fatalf("production didn't deploy the push: %+v", s.Status.Releases)
	}

	if res := e.push(t, s.ID, "s3cret", map[string]any{"ref": "refs/heads/feature/x", "after": heads["feature/x"]}); res.Result != "previewed" {
		t.Fatalf("the push to feature/x did %q: %s", res.Result, res.Reason)
	}
	p := e.previewOf(t, s.ID, "feature/x")
	if p == nil || p.Status.Phase != store.PhaseReady || p.Status.Commit != heads["feature/x"] || p.Status.URL == "" {
		t.Fatalf("the preview: %+v", p)
	}
	if len(e.edge.routesOf(p.ID)) == 0 {
		t.Error("the preview has no route")
	}

	if res := e.push(t, s.ID, "s3cret", map[string]any{"ref": "refs/heads/feature/x", "after": "0000000000000000000000000000000000000000", "deleted": true}); res.Result != "removed" {
		t.Fatalf("deleting feature/x did %q: %s", res.Result, res.Reason)
	}
	if p := e.previewOf(t, s.ID, "feature/x"); p != nil {
		t.Fatalf("the preview is still there: %+v", p.Status)
	}
	if len(e.edge.routesOf(p.ID)) != 0 {
		t.Error("the removed preview still has its route")
	}
}

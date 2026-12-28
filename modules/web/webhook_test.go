package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	neturl "net/url"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules/modulestest"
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

// A push starts what it deployed again whatever the site and the branch are
// called, words that units of theirs have in their names too included.
func TestPushesRestartWhateverTheNames(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/jobs.git"
	const branch = "fix-job-proxy-crash"
	commit := func(text string) map[string]string {
		return SimulateRepository(url, map[string]SimCommit{
			"main": {Author: "Ann", Message: text, Files: map[string]string{"server.js": text}},
			branch: {Author: "Bo", Message: text, Files: map[string]string{"server.js": text}},
		})
	}
	heads := commit("one")
	s := e.create(t, SiteSpec{Name: "job-board", Stack: StackNode, Runtime: RuntimeRef{Version: "24"},
		Source:    SiteSource{Type: SourceGit, Git: GitSource{URL: url, AutoDeploy: true}},
		Processes: []Process{{Name: "web", Command: "node server.js"}, {Name: "queue", Command: "node queue.js"}},
		Schedules: []Schedule{{Name: "cleanup", When: "@daily", Command: "node cleanup.js"}},
		Previews:  PreviewSettings{Enabled: true}}, map[string]string{"source.git.webhookSecret": "s3cret"})
	push := func(ref string) {
		t.Helper()
		if res := e.push(t, s.ID, "s3cret", map[string]any{"ref": "refs/heads/" + ref, "after": heads[ref]}); res.Result != "deployed" && res.Result != "previewed" {
			t.Fatalf("the push to %s did %q: %s", ref, res.Result, res.Reason)
		}
	}
	push("main")
	push(branch)
	base := unitBase(e.slug, "job-board")
	preview := previewUnitBase(base, previewSlug(branch))
	// Visitors have woken both.
	e.started(t, base+".service")
	e.started(t, preview+".service")
	heads = commit("two")
	for ref, want := range map[string][]string{"main": {base + "-worker-queue.service", base + ".service"}, branch: {preview + ".service"}} {
		e.Machine.ResetCalls()
		push(ref)
		var got []string
		for _, c := range e.Machine.Calls() {
			if c.Area == "units" && c.Op == "restart" {
				got = append(got, c.Target)
			}
		}
		if slices.Sort(got); !slices.Equal(slices.Compact(got), want) {
			t.Errorf("a push to %s restarted %q, want %q", ref, got, want)
		}
	}
	u, err := e.mod.siteUsage(t.Context(), e.Services, e.site(t, s.ID))
	if err != nil || u.Units != 2 || u.Running != 2 {
		t.Errorf("the site's usage = %+v, %v", u, err)
	}
}

// Previews are of sites that deploy them: one made by hand for a site that
// doesn't is refused, saying so, rather than left for the branch's next
// push to take away.
func TestPreviewsOnlyOfSitesThatDeployThem(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/app.git"
	SimulateRepository(url, map[string]SimCommit{"main": {Author: "Ann", Message: "Launch", Files: map[string]string{"index.html": "<h1>App</h1>"}}})
	s := e.create(t, SiteSpec{Name: "app", Stack: StackStatic, Source: SiteSource{Type: SourceGit, Git: GitSource{URL: url}}}, nil)
	preview := changeset.Request{Title: "Preview feature/x", DryRun: true, Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: Preview.Name(), Scope: e.scope, Spec: modulestest.JSON(t, PreviewSpec{Site: s.ID, Branch: "feature/x"}),
	}}}
	_, err := e.Submit(t, preview)
	if err == nil {
		t.Fatal("a preview of a site without previews was taken")
	}
	if fields := i18n.From(err).Fields; len(fields) != 1 || fields[0].Path != "spec.site" || fields[0].Code != ErrPreviewsOff.Code || fields[0].Message != "app doesn't deploy previews of branches." {
		t.Fatalf("a preview of a site without previews: %v %+v", err, fields)
	}
	spec := s.Spec
	spec.Previews = PreviewSettings{Enabled: true}
	e.MustApply(t, changeset.Request{Title: "Turn on previews", Changes: []changeset.Change{{Op: changeset.OpUpdate, Kind: Site.Name(), ID: s.ID, Spec: modulestest.JSON(t, spec)}}})
	if _, err := e.Submit(t, preview); err != nil {
		t.Errorf("a preview of a site with previews: %v %+v", err, i18n.From(err).Fields)
	}
}

// Git hosts reach the webhook over HTTP with headers and encodings of
// their own, and the API takes the push as they send it: JSON, which the
// host's schema and not the API's describes, or a form whose payload field
// holds the JSON, as GitHub sends it unless told otherwise. Gitea and
// Forgejo name the event in GitHub's header as well as their own.
func TestWebhookOverHTTP(t *testing.T) {
	e := newTestEnv(t)
	url := "https://git.example.com/acme/app.git"
	heads := SimulateRepository(url, map[string]SimCommit{
		"main":      {Author: "Ann", Message: "Launch", Files: map[string]string{"index.html": "<h1>App</h1>"}},
		"feature/x": {Author: "Bo", Message: "Try X", Files: map[string]string{"index.html": "<h1>X</h1>"}},
		"feature/y": {Author: "Cy", Message: "Try Y", Files: map[string]string{"index.html": "<h1>Y</h1>"}},
		"feature/z": {Author: "Di", Message: "Try Z", Files: map[string]string{"index.html": "<h1>Z</h1>"}},
	})
	s := e.create(t, SiteSpec{Name: "app", Domains: []SiteDomain{{Name: "app.example.com"}}, Stack: StackStatic,
		Source:   SiteSource{Type: SourceGit, Git: GitSource{URL: url, AutoDeploy: true}},
		Previews: PreviewSettings{Enabled: true}}, map[string]string{"source.git.webhookSecret": "s3cret"})
	_, a := humatest.New(t)
	e.mod.RegisterAPI(a, e.Services)
	path := "/api/v1/web/webhooks/" + string(s.ID)
	sign := func(secret, body string) string {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		return hex.EncodeToString(mac.Sum(nil))
	}
	push := func(branch string) string {
		raw, _ := json.Marshal(map[string]any{"ref": "refs/heads/" + branch, "after": heads[branch], "head_commit": map[string]any{"message": "Push"}})
		return string(raw)
	}
	form := func(json string) string { return neturl.Values{"payload": {json}}.Encode() }

	for _, c := range []struct {
		name    string
		body    string
		headers func(body string) []any
		code    int
		result  string
	}{
		{"a GitHub push", push("main"), func(b string) []any {
			return []any{"Content-Type: application/json", "X-GitHub-Event: push", "X-Hub-Signature-256: sha256=" + sign("s3cret", b)}
		}, http.StatusAccepted, "deployed"},
		{"a GitHub push as a form", form(push("feature/x")), func(b string) []any {
			return []any{"Content-Type: application/x-www-form-urlencoded", "X-GitHub-Event: push", "X-Hub-Signature-256: sha256=" + sign("s3cret", b)}
		}, http.StatusAccepted, "previewed"},
		{"a Gitea push", push("feature/y"), func(b string) []any {
			return []any{"Content-Type: application/json", "X-GitHub-Event: push", "X-Gitea-Event: push", "X-Gogs-Event: push",
				"X-Gitea-Signature: " + sign("s3cret", b), "X-Hub-Signature-256: sha256=" + sign("s3cret", b)}
		}, http.StatusAccepted, "previewed"},
		{"a Forgejo push", push("feature/z"), func(b string) []any {
			return []any{"Content-Type: application/json; charset=utf-8", "X-GitHub-Event: push", "X-Gitea-Event: push", "X-Forgejo-Event: push",
				"X-Forgejo-Signature: " + sign("s3cret", b)}
		}, http.StatusAccepted, "previewed"},
		{"a GitLab push", push("main"), func(string) []any {
			return []any{"Content-Type: application/json", "X-Gitlab-Event: Push Hook", "X-Gitlab-Token: s3cret"}
		}, http.StatusAccepted, "deployed"},
		{"GitHub's ping", `{"zen":"Keep it logically awesome.","hook_id":1}`, func(b string) []any {
			return []any{"Content-Type: application/json", "X-GitHub-Event: ping", "X-Hub-Signature-256: sha256=" + sign("s3cret", b)}
		}, http.StatusOK, "ignored"},
		{"a Gitea issue", `{"action":"opened"}`, func(b string) []any {
			return []any{"Content-Type: application/json", "X-GitHub-Event: issues", "X-Gitea-Event: issues", "X-Gitea-Signature: " + sign("s3cret", b)}
		}, http.StatusOK, "ignored"},
		{"a push with a bad signature", push("main"), func(b string) []any {
			return []any{"Content-Type: application/json", "X-GitHub-Event: push", "X-Hub-Signature-256: sha256=" + sign("wrong", b)}
		}, http.StatusUnauthorized, ""},
		{"a form without the push", "zen=hi", func(b string) []any {
			return []any{"Content-Type: application/x-www-form-urlencoded", "X-GitHub-Event: push", "X-Hub-Signature-256: sha256=" + sign("s3cret", b)}
		}, http.StatusUnprocessableEntity, ""},
		{"a body that isn't JSON", "not json", func(b string) []any {
			return []any{"Content-Type: application/json", "X-GitHub-Event: push", "X-Hub-Signature-256: sha256=" + sign("s3cret", b)}
		}, http.StatusUnprocessableEntity, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp := a.Post(path, append(c.headers(c.body), strings.NewReader(c.body))...)
			if resp.Code != c.code {
				t.Fatalf("%d %s", resp.Code, resp.Body)
			}
			if c.code == http.StatusUnprocessableEntity && !strings.Contains(resp.Body.String(), "can't be read") {
				t.Errorf("an unreadable push is answered with %s", resp.Body)
			}
			if c.result == "" {
				return
			}
			var res WebhookResult
			if err := json.Unmarshal(resp.Body.Bytes(), &res); err != nil || res.Result != c.result {
				t.Errorf("the push did %q (%s): %s", res.Result, res.Reason, resp.Body)
			}
			e.Settle(t)
		})
	}
	for _, branch := range []string{"feature/x", "feature/y", "feature/z"} {
		if p := e.previewOf(t, s.ID, branch); p == nil || p.Status.Commit != heads[branch] {
			t.Errorf("%s has no preview of its push: %+v", branch, p)
		}
	}
	if s := e.site(t, s.ID); len(s.Status.Releases) == 0 || s.Status.Releases[0].Commit != heads["main"] {
		t.Errorf("production didn't deploy the pushes: %+v", s.Status.Releases)
	}
}

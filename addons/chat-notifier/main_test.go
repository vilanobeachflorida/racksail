package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/vilanobeachflorida/racksail/addons/internal/catalogtest"
	addon "github.com/vilanobeachflorida/racksail/sdk/go"
	"github.com/vilanobeachflorida/racksail/sdk/go/addontest"
)

// webhooks stands in for Slack and Discord, keeping what is posted.
type webhooks struct {
	mu    sync.Mutex
	posts []post
}

type post struct {
	URL  string
	Body map[string]any
}

func (w *webhooks) RoundTrip(r *http.Request) (*http.Response, error) {
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	w.mu.Lock()
	w.posts = append(w.posts, post{URL: r.URL.String(), Body: body})
	w.mu.Unlock()
	return &http.Response{StatusCode: http.StatusNoContent, Status: "204 No Content", Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
}

func (w *webhooks) take() []post {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.posts
	w.posts = nil
	return out
}

const (
	slackRoom   = "https://hooks.slack.com/services/T000/B000/XXXX"
	discordRoom = "https://discord.com/api/webhooks/123/abc"
)

func newPanel(t *testing.T) (*addontest.Panel, *webhooks) {
	hooks := &webhooks{}
	p := addontest.New(t, chatNotifier(&http.Client{Transport: hooks}))
	p.Put(RoomKind, addon.Resource{ID: "room_01", Spec: json.RawMessage(`{"url":"` + slackRoom + `","events":["deploys"]}`)})
	p.Put(RoomKind, addon.Resource{ID: "room_02", Spec: json.RawMessage(`{"url":"` + discordRoom + `","events":["backups","deploys"]}`)})
	return p, hooks
}

func TestDeploys(t *testing.T) {
	p, hooks := newPanel(t)
	change := addon.ResourceChange{
		Op: addon.OpAction, Action: "deploy", Kind: "web.site", ID: "site_01",
		After: json.RawMessage(`{"domains":[{"name":"example.com"},{"name":"www.example.com"}],"repository":"git@example.com:shop.git"}`),
	}
	if err := p.Observe("web.site.deploy.applied", change); err != nil {
		t.Fatal(err)
	}
	posts := hooks.take()
	if len(posts) != 2 {
		t.Fatalf("posted %d times, not to each room: %+v", len(posts), posts)
	}
	want := "example.com was deployed by " + addontest.Actor.Name + "."
	for _, p := range posts {
		switch p.URL {
		case slackRoom:
			if p.Body["text"] != want {
				t.Errorf("Slack got %v", p.Body)
			}
		case discordRoom:
			if p.Body["content"] != want || p.Body["allowed_mentions"] == nil {
				t.Errorf("Discord got %v", p.Body)
			}
		default:
			t.Errorf("posted to %s", p.URL)
		}
	}
}

func TestBackups(t *testing.T) {
	p, hooks := newPanel(t)
	ran := map[string]any{"name": "nightly", "record": map[string]any{"outcome": "succeeded"}}
	if err := p.Notify("backups.run.after", ran); err != nil {
		t.Fatal(err)
	}
	if posts := hooks.take(); len(posts) != 0 {
		t.Errorf("posted about a backup that succeeded: %+v", posts)
	}
	failed := map[string]any{"name": "nightly", "record": map[string]any{"outcome": "failed", "message": "The destination is full."}}
	if err := p.Notify("backups.run.after", failed); err != nil {
		t.Fatal(err)
	}
	posts := hooks.take()
	if len(posts) != 1 || posts[0].URL != discordRoom || posts[0].Body["content"] != "The backup nightly failed. The destination is full." {
		t.Errorf("posted %+v, rather than to the room that asked for backups", posts)
	}
}

func TestRooms(t *testing.T) {
	p, _ := newPanel(t)
	room := addon.KindResource{Kind: RoomKind, ID: "room_03", Spec: json.RawMessage(`{"url":"` + slackRoom + `","events":["deploys"]}`)}
	if _, _, err := p.Apply(room, nil); err != nil {
		t.Errorf("a Slack room: %v", err)
	}
	room.Spec = json.RawMessage(`{"url":"https://example.com/hook","events":["deploys"]}`)
	if _, err := p.Plan(room, nil); err == nil {
		t.Error("a room that isn't Slack's or Discord's was planned")
	}
	room.Deleted = true
	if _, _, err := p.Apply(room, nil); err != nil {
		t.Errorf("deleting a room: %v", err)
	}
}

func TestCatalogManifest(t *testing.T) {
	catalogtest.Manifest(t, chatNotifier(http.DefaultClient))
}

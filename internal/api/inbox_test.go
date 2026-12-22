package api

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type inboxAnswer struct {
	Items       []InboxItem    `json:"items"`
	Dismissed   int            `json:"dismissed"`
	Unavailable []InboxProblem `json:"unavailable"`
	Checking    []string       `json:"checking"`
}

func (s *stack) inboxOf(actor, query string) inboxAnswer {
	s.t.Helper()
	var out inboxAnswer
	if resp := s.call(actor, "GET", "/api/v1/inbox"+query, nil, &out); resp.StatusCode != http.StatusOK {
		s.t.Fatalf("inbox of %s = %d %s", actor, resp.StatusCode, bodyOf(resp))
	}
	return out
}

func itemIDs(items []InboxItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID)
	}
	slices.Sort(out)
	return out
}

func TestInbox(t *testing.T) {
	s := newStack(t, RateLimit{})
	s.machine.OfferUpgrade("sudo", "1.9.17-1")
	// A site whose page can't be written fails, and its change set with it.
	site := store.NewID("tsite")
	s.machine.FailNext("files.write", sitePath(site), errors.New("disk full"))
	var cs changeset.ChangeSet
	resp := s.call("owner", "POST", "/api/v1/test/sites", map[string]any{
		"id": site, "scope": map[string]any{"level": "account", "id": s.account},
		"spec": map[string]any{"domains": []string{"broken.test"}, "content": "x"},
	}, &cs)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("create = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if final := s.finish("owner", &cs); final.State != changeset.StateFailed {
		t.Fatalf("change set = %+v", final)
	}
	jobItem, siteItem := "job:"+string(cs.Job), "resource:"+string(site)

	owner := s.inboxOf("owner", "")
	if got, want := itemIDs(owner.Items), []string{jobItem, siteItem}; !slices.Equal(got, want) {
		t.Fatalf("the owner's inbox = %v, want %v", got, want)
	}
	for _, it := range owner.Items {
		switch it.ID {
		case jobItem:
			var types []string
			for _, a := range it.Actions {
				types = append(types, a.Type)
			}
			if it.Category != "job" || it.Code != "job_failed" || it.ChangeSet != cs.ID || !slices.Equal(types, []string{"retry_job", "undo_changeset", "open_job"}) {
				t.Errorf("job item = %+v", it)
			}
		case siteItem:
			if it.Category != "resource" || it.Severity != "error" || it.Subject != site || it.Kind != "test.site" || !strings.Contains(it.Title, "broken.test") {
				t.Errorf("site item = %+v", it)
			}
			// Its status's code comes along, to say the message in the
			// person's language.
			if it.Message == "" || it.MessageCode == "" {
				t.Errorf("the site item's message has no code: %+v", it)
			}
		}
	}
	// The admin also sees the server's updates; others see nothing of it.
	if got := itemIDs(s.inboxOf("admin", "").Items); !slices.Equal(got, []string{jobItem, siteItem, "updates:packages"}) {
		t.Errorf("the admin's inbox = %v", got)
	}
	for _, who := range []string{"stranger", "nobody"} {
		if got := s.inboxOf(who, ""); len(got.Items) != 0 {
			t.Errorf("%s's inbox = %v", who, itemIDs(got.Items))
		}
	}

	// A dry run checks the item without dismissing it.
	if resp := s.call("owner", "POST", "/api/v1/inbox/"+siteItem+"/dismiss?dryRun=true", nil, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("dry run = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if got := s.inboxOf("owner", ""); got.Dismissed != 0 {
		t.Errorf("a dry run dismissed %d", got.Dismissed)
	}
	if resp := s.call("stranger", "POST", "/api/v1/inbox/"+siteItem+"/dismiss?dryRun=true", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a dry run of someone else's item = %d", resp.StatusCode)
	}
	// Dismissing only changes what the owner sees, and a repeat with its key
	// leaves it so.
	for range 2 {
		if resp := s.call("owner", "POST", "/api/v1/inbox/"+siteItem+"/dismiss", nil, nil, "Idempotency-Key", "dismiss-1"); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("dismiss = %d %s", resp.StatusCode, bodyOf(resp))
		}
	}
	if got := s.inboxOf("owner", ""); !slices.Equal(itemIDs(got.Items), []string{jobItem}) || got.Dismissed != 1 {
		t.Errorf("after dismissing = %v, %d", itemIDs(got.Items), got.Dismissed)
	}
	if got := itemIDs(s.inboxOf("admin", "").Items); !slices.Contains(got, siteItem) {
		t.Errorf("the admin lost the item: %v", got)
	}
	withDismissed := s.inboxOf("owner", "?dismissed=true")
	for _, it := range withDismissed.Items {
		if (it.ID == siteItem) != (it.Dismissal != nil) {
			t.Errorf("dismissal of %s = %+v", it.ID, it.Dismissal)
		}
	}
	type restored struct {
		Restored bool `json:"restored"`
	}
	var dry, first, again restored
	if resp := s.call("owner", "DELETE", "/api/v1/inbox/"+siteItem+"/dismiss?dryRun=true", nil, &dry); resp.StatusCode != http.StatusOK || !dry.Restored {
		t.Errorf("restore as a dry run = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if got := s.inboxOf("owner", ""); got.Dismissed != 1 {
		t.Errorf("a dry run brought the item back: %d dismissed", got.Dismissed)
	}
	if resp := s.call("owner", "DELETE", "/api/v1/inbox/"+siteItem+"/dismiss", nil, &first, "Idempotency-Key", "restore-1"); resp.StatusCode != http.StatusOK || !first.Restored {
		t.Errorf("restore = %d %s", resp.StatusCode, bodyOf(resp))
	}
	// A repeat with the key answers as the first request did; bringing it
	// back again without one finds nothing to take back, and changes
	// nothing.
	if resp := s.call("owner", "DELETE", "/api/v1/inbox/"+siteItem+"/dismiss", nil, &again, "Idempotency-Key", "restore-1"); resp.StatusCode != http.StatusOK || !again.Restored {
		t.Errorf("a repeat with the first request's key = %d %s", resp.StatusCode, bodyOf(resp))
	}
	again = restored{}
	if resp := s.call("owner", "DELETE", "/api/v1/inbox/"+siteItem+"/dismiss", nil, &again); resp.StatusCode != http.StatusOK || again.Restored {
		t.Errorf("restoring again = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if got := s.inboxOf("owner", ""); len(got.Items) != 2 || got.Dismissed != 0 {
		t.Errorf("after restoring = %v", itemIDs(got.Items))
	}
	// Items someone doesn't have can't be dismissed, and snoozes end within
	// a year.
	for actor, path := range map[string]string{"owner": "updates:packages", "stranger": siteItem} {
		resp := s.call(actor, "POST", "/api/v1/inbox/"+path+"/dismiss", nil, nil)
		if resp.StatusCode != http.StatusNotFound || s.problem(resp) != i18n.ErrNotFound.Code {
			t.Errorf("%s dismissing %s = %d %s", actor, path, resp.StatusCode, bodyOf(resp))
		}
	}
	for _, until := range []time.Time{time.Now().Add(-time.Minute), time.Now().Add(400 * 24 * time.Hour)} {
		for _, query := range []string{"", "?dryRun=true"} {
			resp := s.call("owner", "POST", "/api/v1/inbox/"+jobItem+"/dismiss"+query, map[string]any{"until": until}, nil)
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Errorf("snoozing until %s%s = %d %s", until, query, resp.StatusCode, bodyOf(resp))
			}
		}
	}
	if resp := s.call("owner", "POST", "/api/v1/inbox/"+jobItem+"/dismiss", map[string]any{"until": time.Now().Add(time.Hour)}, nil); resp.StatusCode != http.StatusNoContent {
		t.Errorf("snooze = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if got := s.inboxOf("owner", ""); !slices.Equal(itemIDs(got.Items), []string{siteItem}) {
		t.Errorf("after snoozing = %v", itemIDs(got.Items))
	}
	if resp := s.call("owner", "POST", "/api/v1/inbox/"+siteItem+"/dismiss", nil, nil, "Idempotency-Key", "dismiss-2"); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("dismissing the site's item = %d %s", resp.StatusCode, bodyOf(resp))
	}

	// Running the work again clears both.
	var retried struct {
		ID store.ID `json:"id"`
	}
	if resp := s.call("owner", "POST", "/api/v1/jobs/"+string(cs.Job)+"/retry", nil, &retried); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("retry = %d %s", resp.StatusCode, bodyOf(resp))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := s.jobs.Wait(ctx, retried.ID); err != nil {
		t.Fatal(err)
	}
	if got := s.inboxOf("admin", ""); !slices.Equal(itemIDs(got.Items), []string{"updates:packages"}) {
		t.Errorf("after the retry = %v", itemIDs(got.Items))
	}
	// The item is gone, but a repeat of its dismissal with the first
	// request's key still answers as that did, without looking for it.
	if resp := s.call("owner", "POST", "/api/v1/inbox/"+siteItem+"/dismiss", nil, nil, "Idempotency-Key", "dismiss-2"); resp.StatusCode != http.StatusNoContent {
		t.Errorf("a repeat of the dismissal once the item is gone = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if resp := s.call("owner", "POST", "/api/v1/inbox/"+siteItem+"/dismiss", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("dismissing the item that is gone = %d %s", resp.StatusCode, bodyOf(resp))
	}
}

func TestInboxStream(t *testing.T) {
	s := newStack(t, RateLimit{})
	site := store.NewID("tsite")
	s.machine.FailNext("files.write", sitePath(site), errors.New("disk full"))
	req, err := http.NewRequestWithContext(t.Context(), "GET", s.http.URL+"/api/v1/inbox/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Test-Actor", "owner")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	go func() {
		var cs changeset.ChangeSet
		s.call("owner", "POST", "/api/v1/test/sites", map[string]any{
			"id": site, "scope": map[string]any{"level": "account", "id": s.account},
			"spec": map[string]any{"domains": []string{"stream.test"}, "content": "x"},
		}, &cs)
	}()
	var reasons []string
	readEvents(t, resp, func(event, id, data string) bool {
		if event == "changed" {
			reasons = append(reasons, data)
		}
		return len(reasons) > 0
	})
	if len(reasons) == 0 || !strings.Contains(reasons[0], `"reason"`) {
		t.Errorf("changes = %v", reasons)
	}
}

// eventsModule is a module that declares event types of its own.
type eventsModule struct {
	*opsModule
	types []events.Type
}

func (m *eventsModule) Events() []events.Type { return m.types }

// An event that ends alerts, such as a service that works again, is no
// warning, yet it takes an item away, so the inbox's streams hear of it.
func TestInboxStreamHearsWhatEndsAnAlert(t *testing.T) {
	mods := modules.NewRegistry()
	m := &eventsModule{opsModule: newOpsModule(t, "ends", func(huma.API, *modules.Services) {}), types: []events.Type{
		{Name: "ends.thing.broke", Description: "A thing broke.", Severity: events.SeverityError},
		{Name: "ends.thing.mended", Description: "A thing that broke works again.", Severity: events.SeverityInfo, Ends: []string{"ends.thing.broke"}},
	}}
	if err := mods.Add(m, nil); err != nil {
		t.Fatal(err)
	}
	s := newStackWith(t, RateLimit{}, mods)
	changes := inboxChanges(t, s, "admin")
	if err := s.log.Publish(t.Context(), events.Event{Type: "ends.thing.mended", Severity: events.SeverityInfo, Scope: store.ServerScope(), Message: "The thing works again."}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case data := <-changes:
			if strings.Contains(data, `"event"`) {
				return
			}
		case <-deadline:
			t.Fatal("the stream didn't tell of the event that ended an alert")
		}
	}
}

// inboxChanges follows an actor's inbox stream until the test ends, as the
// data of the changed events it sends.
func inboxChanges(t *testing.T, s *stack, actor string) <-chan string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "GET", s.http.URL+"/api/v1/inbox/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Test-Actor", actor)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s's stream = %d", actor, resp.StatusCode)
	}
	out := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		event := ""
		for sc.Scan() {
			switch line := sc.Text(); {
			case strings.HasPrefix(line, "event: "):
				event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: ") && event == "changed":
				select {
				case out <- strings.TrimPrefix(line, "data: "):
				default:
				}
			}
		}
	}()
	return out
}

// Dismissing or bringing back an item changes one person's inbox, so only
// their streams hear of it.
func TestInboxStreamTellsWhoDismissed(t *testing.T) {
	s := newStack(t, RateLimit{})
	site := store.NewID("tsite")
	s.machine.FailNext("files.write", sitePath(site), errors.New("disk full"))
	var cs changeset.ChangeSet
	resp := s.call("owner", "POST", "/api/v1/test/sites", map[string]any{
		"id": site, "scope": map[string]any{"level": "account", "id": s.account},
		"spec": map[string]any{"domains": []string{"dismissed.test"}, "content": "x"},
	}, &cs)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("create = %d %s", resp.StatusCode, bodyOf(resp))
	}
	s.finish("owner", &cs)
	// The failure may still be settling as the streams start; each kind of
	// change is told on its own, so the dismissal is told either way.
	owner, admin := inboxChanges(t, s, "owner"), inboxChanges(t, s, "admin")
	item := "resource:" + string(site)
	if resp := s.call("owner", "POST", "/api/v1/inbox/"+item+"/dismiss", nil, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("dismiss = %d %s", resp.StatusCode, bodyOf(resp))
	}
	deadline := time.After(5 * time.Second)
	for told := false; !told; {
		select {
		case data := <-owner:
			told = strings.Contains(data, `"reason":"dismissal"`)
		case <-deadline:
			t.Fatal("the owner's stream didn't say they dismissed an item")
		}
	}
	// Other things may happen meanwhile, but not that dismissal.
	quiet := time.After(3 * inboxSettle)
	for done := false; !done; {
		select {
		case data := <-admin:
			if strings.Contains(data, `"reason":"dismissal"`) {
				t.Errorf("the admin's stream heard of the owner's dismissal: %s", data)
			}
		case <-quiet:
			done = true
		}
	}
}

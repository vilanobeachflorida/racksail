package web

import (
	"bufio"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"

	"github.com/vilanobeachflorida/racksail/internal/auth"
)

// Following a site's usage sends a measurement at once and one every few
// seconds after, with when it was taken, so the overview never polls.
func TestUsageStream(t *testing.T) {
	e := newTestEnv(t)
	s := e.create(t, SiteSpec{Name: "api", Domains: []SiteDomain{{Name: "api.example.com"}}, Stack: StackNode, AlwaysOn: true,
		Processes: []Process{{Name: "web", Command: "node server.js"}}}, nil)
	_, a := humatest.New(t)
	e.mod.RegisterAPI(a, e.Services)
	ctx, cancel := context.WithTimeout(auth.WithActor(context.Background(), e.Admin), 300*time.Millisecond)
	defer cancel()
	resp := a.GetCtx(ctx, "/api/v1/web/sites/"+string(s.ID)+"/usage/stream")
	if resp.Code != 200 || !strings.HasPrefix(resp.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("the stream answered %d %s: %s", resp.Code, resp.Header().Get("Content-Type"), resp.Body)
	}
	var samples []SiteUsage
	event := ""
	scanner := bufio.NewScanner(strings.NewReader(resp.Body.String()))
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: ") && event == usageEvent:
			var u SiteUsage
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &u); err != nil {
				t.Fatal(err)
			}
			samples = append(samples, u)
		}
	}
	if len(samples) != 1 {
		t.Fatalf("%d measurements in the first moments:\n%s", len(samples), resp.Body)
	}
	u := samples[0]
	if u.At.IsZero() || u.Units == 0 || u.Running == 0 {
		t.Errorf("the measurement: %+v", u)
	}

	// Someone who may not read the site can't follow it either.
	stranger := &auth.Actor{Type: auth.ActorUser, ID: "user_01k70000000000000000000099", Name: "stranger", Source: auth.SourceUI}
	other := a.GetCtx(auth.WithActor(context.Background(), stranger), "/api/v1/web/sites/"+string(s.ID)+"/usage/stream")
	if other.Code != 404 && other.Code != 403 {
		t.Errorf("a stranger following the site got %d", other.Code)
	}
}

// A site that sleeps when idle has its web process asleep until a request
// wakes it, not down, while its workers run all the time; the proxies that
// wake it and its scheduled jobs aren't among the processes it runs. An
// always-on site's web process runs and never sleeps.
func TestUsageOfASleepingSite(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	spec := SiteSpec{Name: "api", Domains: []SiteDomain{{Name: "api.example.com"}}, Stack: StackNode,
		Processes: []Process{{Name: "web", Command: "node server.js"}, {Name: "queue", Command: "node queue.js"}},
		Schedules: []Schedule{{Name: "cleanup", When: "@daily", Command: "node cleanup.js"}}}
	s := e.create(t, spec, nil)
	if !slices.ContainsFunc(s.Status.Units, func(u string) bool { return strings.HasSuffix(u, "-proxy.service") }) ||
		!slices.ContainsFunc(s.Status.Units, func(u string) bool { return strings.Contains(u, "-job-") }) {
		t.Fatalf("the site's units: %q", s.Status.Units)
	}
	u, err := e.mod.siteUsage(ctx, e.Services, s)
	if err != nil || u.Units != 2 || u.Running != 1 || u.Sleeping != 1 {
		t.Errorf("the sleeping site's usage = %+v, %v", u, err)
	}
	spec.Name, spec.Domains, spec.AlwaysOn = "app", []SiteDomain{{Name: "app.example.com"}}, true
	always := e.create(t, spec, nil)
	u, err = e.mod.siteUsage(ctx, e.Services, always)
	if err != nil || u.Units != 2 || u.Running != 2 || u.Sleeping != 0 {
		t.Errorf("the always-on site's usage = %+v, %v", u, err)
	}
}

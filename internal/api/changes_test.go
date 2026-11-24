package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// SubmitFunc answers a retry with the first change set before it builds the
// request again, since by then the first request changed what building it
// reads. Only the same actor's retries are answered that way, and a dry run,
// which takes no key, is built and planned every time.
func TestSubmitFuncAnswersRetriesBeforeBuilding(t *testing.T) {
	s := newStack(t, RateLimit{})
	p := s.server.pipeline()
	errBuiltAgain := errors.New("built again")
	builds := 0
	build := func() (changeset.Request, error) {
		builds++
		if builds > 1 {
			// What the first request did makes building it again fail, as a
			// module that is on refuses to be turned on.
			return changeset.Request{}, errBuiltAgain
		}
		spec, _ := json.Marshal(siteSpec{Domains: []string{"once.test"}, Content: "x"})
		return changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: "test.site", Scope: store.AccountScope(s.account), Spec: spec}}}, nil
	}
	owner := auth.WithActor(context.Background(), s.actors["owner"])
	params := ChangeParams{IdempotencyKey: "site-1"}
	first, err := SubmitFunc(owner, p, params, build)
	if err != nil || first.Status != http.StatusAccepted || first.Body.DryRun {
		t.Fatalf("first = %+v, %v", first, err)
	}
	s.finish("owner", first.Body)
	again, err := SubmitFunc(owner, p, params, build)
	if err != nil || again.Status != http.StatusAccepted || again.Body.ID != first.Body.ID || builds != 1 {
		t.Errorf("the retry = %+v, %v after %d builds, want %s without building again", again, err, builds, first.Body.ID)
	}
	if earlier, err := Replayed(owner, p, params); err != nil || earlier == nil || earlier.Body.ID != first.Body.ID {
		t.Errorf("replayed = %+v, %v", earlier, err)
	}
	for name, try := range map[string]func() (*ChangeSetOutput, error){
		"another actor's request with the key": func() (*ChangeSetOutput, error) {
			return SubmitFunc(auth.WithActor(context.Background(), s.actors["admin"]), p, params, build)
		},
		"a dry run with the key": func() (*ChangeSetOutput, error) {
			return SubmitFunc(owner, p, ChangeParams{DryRun: true, IdempotencyKey: "site-1"}, build)
		},
		"a request with another key": func() (*ChangeSetOutput, error) {
			return SubmitFunc(owner, p, ChangeParams{IdempotencyKey: "site-2"}, build)
		},
	} {
		builds = 1
		if out, err := try(); !errors.Is(err, errBuiltAgain) || builds != 2 {
			t.Errorf("%s = %+v, %v: it is built as ever", name, out, err)
		}
	}
	if earlier, err := Replayed(owner, p, ChangeParams{DryRun: true, IdempotencyKey: "site-1"}); err != nil || earlier != nil {
		t.Errorf("a dry run is never a replay: %+v, %v", earlier, err)
	}
	if _, err := SubmitFunc(owner, nil, params, build); err == nil {
		t.Error("without a pipeline nothing is submitted")
	}
}

// A check the caller adds with WithPlanCheck judges every change set an
// operation submits once planned: one it refuses writes nothing and the
// operation answers with its error, a preview isn't asked about, and a
// check already in the context is asked first.
func TestPlanChecksJudgeWhatIsWritten(t *testing.T) {
	s := newStack(t, RateLimit{})
	p := s.server.pipeline()
	owner := auth.WithActor(context.Background(), s.actors["owner"])
	errRefused := errors.New("refused")
	var asked []string
	check := func(name string, refuse bool) changeset.Confirm {
		return func(ctx context.Context, cs *changeset.ChangeSet) error {
			asked = append(asked, name)
			if len(cs.Changes) == 0 || cs.Changes[0].Kind != "test.site" {
				t.Errorf("%s was asked about %+v", name, cs.Changes)
			}
			if refuse {
				return errRefused
			}
			return nil
		}
	}
	site := func(domain string) changeset.Request {
		spec, _ := json.Marshal(siteSpec{Domains: []string{domain}, Content: "x"})
		return changeset.Request{Changes: []changeset.Change{{Op: changeset.OpCreate, Kind: "test.site", Scope: store.AccountScope(s.account), Spec: spec}}}
	}
	sites := func() int {
		list, err := s.store.List(context.Background(), store.Query{Kind: "test.site"})
		if err != nil {
			t.Fatal(err)
		}
		return len(list.Items)
	}

	refusing := WithPlanCheck(WithPlanCheck(owner, check("first", false)), check("second", true))
	if out, err := Submit(refusing, p, ChangeParams{}, site("refused.test")); !errors.Is(err, errRefused) {
		t.Fatalf("a refused change set = %+v, %v", out, err)
	}
	if n := sites(); n != 0 || len(asked) != 2 || asked[0] != "first" || asked[1] != "second" {
		t.Fatalf("after a refusal: %d sites, checks asked %v", n, asked)
	}

	asked = nil
	if out, err := Submit(refusing, p, ChangeParams{DryRun: true}, site("preview.test")); err != nil || !out.Body.DryRun || len(asked) != 0 {
		t.Fatalf("a preview = %+v, %v, checks asked %v", out, err, asked)
	}

	out, err := Submit(WithPlanCheck(owner, check("allowing", false)), p, ChangeParams{}, site("allowed.test"))
	if err != nil || out.Body.DryRun || len(asked) != 1 {
		t.Fatalf("an allowed change set = %+v, %v, checks asked %v", out, err, asked)
	}
	s.finish("owner", out.Body)
	if n := sites(); n != 1 {
		t.Errorf("%d sites after the allowed change set", n)
	}
}

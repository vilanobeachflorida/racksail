package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/modules/backups"
)

// The backup of an account as it is right after it was opened, with a site
// that has no domain yet and the checks Racksail made for it, has everything:
// each module says what an archive keeps of its things in a way archives can
// hold.
func TestBackingUpANewAccountLeavesNothingOut(t *testing.T) {
	s := newServerOn(t, devMachine{})
	for _, m := range []string{"web", "hosting", "backups"} {
		s.turnOn(m)
	}
	var opened struct {
		ChangeSet changeset.ChangeSet `json:"changeSet"`
	}
	s.post("/core/accounts/open", map[string]string{"slug": "acme", "name": "Acme"}, &opened)
	s.done(opened.ChangeSet.Job)
	var acct store.ID
	for _, c := range opened.ChangeSet.Changes {
		if c.Kind == "core.account" {
			acct = c.ID
		}
	}
	made := func(path string, body any) store.ID {
		t.Helper()
		var cs changeset.ChangeSet
		s.post(path, body, &cs)
		s.done(cs.Job)
		return cs.Changes[0].ID
	}
	scope := map[string]any{"level": "account", "id": acct}
	plan := made("/hosting/plans", map[string]any{
		"scope": map[string]any{"level": "server"},
		"spec":  map[string]any{"name": "Trial", "code": "trial", "limits": map[string]int64{"hosting.disk": 32 << 20}},
	})
	made("/hosting/customers", map[string]any{"scope": scope, "spec": map[string]any{"plan": plan}})
	made("/web/sites", map[string]any{"scope": scope, "spec": map[string]any{"name": "welcome", "stack": "static"}})

	var shown backups.Ceremony
	s.post("/backups/key/ceremony", struct{}{}, &shown)
	var kept changeset.ChangeSet
	s.post("/backups/key/ceremony/"+shown.Ceremony+"/confirm", map[string]string{"key": shown.Key}, &kept)
	s.done(kept.Job)
	dest := s.create(backups.Destination.Name(), backups.Destination.Info().Prefix, backups.DestinationSpec{Name: "disk", Type: backups.TypeLocal}, nil)
	policy := s.create(backups.Policy.Name(), backups.Policy.Info().Prefix, backups.PolicySpec{
		Name: "acme", Target: backups.Target{Accounts: []store.ID{acct}}, Frequency: backups.FrequencyWeekly, Paused: true, Destinations: []store.ID{dest},
	}, nil)
	s.must(changeset.Change{Op: changeset.OpAction, Kind: backups.Policy.Name(), ID: policy, Action: "run"})
	s.wait("the backup to start", func() bool { return len(s.jobsOf("backups.run")) == 1 })
	job := s.done(s.jobsOf("backups.run")[0].ID)
	var run backups.RunRecord
	if err := json.Unmarshal(job.Result, &run); err != nil {
		t.Fatal(err)
	}
	var problems []string
	for _, d := range run.Destinations {
		problems = append(problems, d.Problems...)
	}
	if run.Outcome != backups.OutcomeSucceeded || len(problems) > 0 {
		t.Errorf("the backup ended %s: %s\n%s", run.Outcome, run.Message, strings.Join(problems, "\n"))
	}
}

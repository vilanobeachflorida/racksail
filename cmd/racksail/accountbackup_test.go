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
	acct := s.account("acme", "Acme")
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

	run := s.backUpAccount(s.accountPolicy(acct))
	var problems []string
	for _, d := range run.Destinations {
		problems = append(problems, d.Problems...)
	}
	if run.Outcome != backups.OutcomeSucceeded || len(problems) > 0 {
		t.Errorf("the backup ended %s: %s\n%s", run.Outcome, run.Message, strings.Join(problems, "\n"))
	}
}

// account opens an account.
func (s *stickServer) account(slug, name string) store.ID {
	s.t.Helper()
	var opened struct {
		ChangeSet changeset.ChangeSet `json:"changeSet"`
	}
	s.post("/core/accounts/open", map[string]string{"slug": slug, "name": name}, &opened)
	s.done(opened.ChangeSet.Job)
	for _, c := range opened.ChangeSet.Changes {
		if c.Kind == "core.account" {
			return c.ID
		}
	}
	s.t.Fatalf("no account was opened: %+v", opened.ChangeSet.Changes)
	return ""
}

// backupKey makes the key that backups are encrypted with.
func (s *stickServer) backupKey() string {
	s.t.Helper()
	var shown backups.Ceremony
	s.post("/backups/key/ceremony", struct{}{}, &shown)
	var kept changeset.ChangeSet
	s.post("/backups/key/ceremony/"+shown.Ceremony+"/confirm", map[string]string{"key": shown.Key}, &kept)
	s.done(kept.Job)
	return shown.Key
}

// accountPolicy makes a backup key, and a policy that backs up an account when
// it is run.
func (s *stickServer) accountPolicy(acct store.ID) store.ID {
	s.t.Helper()
	s.backupKey()
	dest := s.create(backups.Destination.Name(), backups.Destination.Info().Prefix, backups.DestinationSpec{Name: "disk", Type: backups.TypeLocal}, nil)
	return s.create(backups.Policy.Name(), backups.Policy.Info().Prefix, backups.PolicySpec{
		Name: "accounts", Target: backups.Target{Accounts: []store.ID{acct}}, Frequency: backups.FrequencyWeekly, Paused: true, Destinations: []store.ID{dest},
	}, nil)
}

// backUpAccount runs a policy and returns what came of it.
func (s *stickServer) backUpAccount(policy store.ID) backups.RunRecord {
	s.t.Helper()
	before := len(s.jobsOf("backups.run"))
	s.must(changeset.Change{Op: changeset.OpAction, Kind: backups.Policy.Name(), ID: policy, Action: "run"})
	s.wait("the backup to start", func() bool { return len(s.jobsOf("backups.run")) == before+1 })
	var run backups.RunRecord
	if err := json.Unmarshal(s.done(s.jobsOf("backups.run")[0].ID).Result, &run); err != nil {
		s.t.Fatal(err)
	}
	return run
}

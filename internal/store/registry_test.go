package store

import (
	"errors"
	"testing"
)

// Unregistering a kind frees everything it had, so the same kind can come
// back, as when an add-on is removed and installed again, and Replace moves
// a kind's path and operation IDs to its new definition, checked against
// the other kinds.
func TestRegistryFreesAndMovesWhatAKindHas(t *testing.T) {
	kind := func(name, prefix, plural string, actions ...Action) Kind {
		return Define[testSiteSpec, Status](KindInfo{Name: name, Prefix: prefix, Scope: ScopeServer, Title: "Rule", Plural: plural, Description: "A rule.", Actions: actions})
	}
	check := Action{Name: "check", Summary: "Check it.", Risk: RiskLow}
	// getFullGuardRule is also full.guard_rule's get.
	getFull := Action{Name: "get_full", Summary: "Get all of it.", Risk: RiskLow}
	reg := NewKindRegistry()
	if err := reg.Register(kind("guard.rule", "grule", "rules", check)); err != nil {
		t.Fatal(err)
	}
	reg.Unregister("guard.rule")
	for i := range 2 {
		if err := reg.Register(kind("guard.rule", "grule", "rules", check)); err != nil {
			t.Fatalf("registering guard.rule again (%d): %v", i, err)
		}
		reg.Unregister("guard.rule")
	}
	// What it had is free for any kind, not just itself.
	if err := reg.Register(kind("guard.policy", "gpolicy", "rules")); err != nil {
		t.Errorf("guard.rule's path should be free: %v", err)
	}
	reg.Unregister("guard.policy")
	if err := reg.Register(kind("guard.rule_history", "grhist", "rule-histories")); err != nil {
		t.Errorf("guard.rule's history operation ID should be free: %v", err)
	}

	// Replace: a new plural and a new action move with the kind.
	reg = NewKindRegistry()
	if err := reg.Register(kind("guard.rule", "grule", "rules")); err != nil {
		t.Fatal(err)
	}
	if err := reg.Replace(kind("guard.rule", "grule", "checks", check, getFull)); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(kind("guard.policy", "gpolicy", "rules")); err != nil {
		t.Errorf("the plural guard.rule left should be free: %v", err)
	}
	var conflict *KindConflict
	err := reg.Register(kind("guard.check", "gcheck", "checks"))
	if !errors.As(err, &conflict) || conflict.What != ConflictPath || conflict.Owner != "guard.rule" {
		t.Errorf("guard.rule's new plural should be its own: %v", err)
	}
	err = reg.Register(kind("full.guard_rule", "fgrule", "guard-rules"))
	if !errors.As(err, &conflict) || conflict.What != ConflictOperation || conflict.Value != "getFullGuardRule" || conflict.Owner != "guard.rule" {
		t.Errorf("guard.rule's new action should be its own: %v", err)
	}
	// A new definition can't take another kind's path or operations, and
	// the old one stays when it can't.
	if err := reg.Replace(kind("guard.rule", "grule", "rules")); !errors.As(err, &conflict) || conflict.Owner != "guard.policy" {
		t.Errorf("guard.rule took guard.policy's path: %v", err)
	}
	if k, _ := reg.Get("guard.rule"); k.Info().Plural != "checks" {
		t.Errorf("the refused definition replaced the kind: %s", k.Info().Plural)
	}
	if err := reg.Register(kind("guard.audit", "gaudit", "audits")); err != nil {
		t.Fatal(err)
	}
	if err := reg.Replace(kind("guard.audit", "gaudit", "audits", Action{Name: "export", Summary: "Export.", Risk: RiskLow})); err != nil {
		t.Errorf("a new action whose operation ID is free: %v", err)
	}
	// getFullGuardAudit is full.guard_audit's get.
	if err := reg.Register(kind("full.guard_audit", "fgaudit", "guard-audits")); err != nil {
		t.Fatal(err)
	}
	if err := reg.Replace(kind("guard.audit", "gaudit", "audits", getFull)); !errors.As(err, &conflict) || conflict.Value != "getFullGuardAudit" {
		t.Errorf("a new action whose operation ID is another kind's: %v", err)
	}

	// A prefix reserved for IDs that aren't resources says so.
	reg = NewKindRegistry()
	if err := reg.Reserve("job", "jobs"); err != nil {
		t.Fatal(err)
	}
	err = reg.Register(kind("guard.job", "job", "jobs"))
	if !errors.As(err, &conflict) || conflict.What != ConflictPrefix || !conflict.Reserved || conflict.Owner != "jobs" {
		t.Errorf("a reserved prefix: %#v", err)
	}
	if err := reg.Register(kind("guard.rule", "grule", "rules")); err != nil {
		t.Fatal(err)
	}
	err = reg.Register(kind("guard.other", "grule", "others"))
	if !errors.As(err, &conflict) || conflict.Reserved || conflict.Owner != "guard.rule" {
		t.Errorf("a kind's prefix: %#v", err)
	}
}

// A clone takes changes without the registry it came from seeing them.
func TestRegistryClone(t *testing.T) {
	reg := NewKindRegistry()
	if err := reg.Reserve("chg", "change sets"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(testSiteKind()); err != nil {
		t.Fatal(err)
	}
	clone := reg.Clone()
	clone.Unregister("test.site")
	if err := clone.Register(Define[testSiteSpec, Status](KindInfo{Name: "test.place", Prefix: "tplace", Scope: ScopeServer, Title: "Place", Plural: "sites", Description: "A place."})); err != nil {
		t.Errorf("the clone should have test.site's path free: %v", err)
	}
	if _, ok := reg.Get("test.site"); !ok {
		t.Error("unregistering from the clone removed the kind")
	}
	if _, ok := reg.Get("test.place"); ok {
		t.Error("registering in the clone added the kind")
	}
	if err := clone.Reserve("chg", "again"); err == nil {
		t.Error("the clone lost the reserved prefix")
	}
}

// Kinds registered while the panel runs, as add-ons add them, are replaced
// when what adds them is upgraded, keeping their prefix, and removed once
// nothing of them is left, which frees the prefix for another kind.
func TestRegistryReplaceAndUnregister(t *testing.T) {
	reg := NewKindRegistry()
	first := testSiteKind()
	if err := reg.Replace(first); err == nil {
		t.Error("replacing a kind that isn't registered should fail")
	}
	if err := reg.Register(first); err != nil {
		t.Fatal(err)
	}
	second := testSiteKind()
	if err := reg.Replace(second); err != nil {
		t.Fatal(err)
	}
	if got, ok := reg.Get("test.site"); !ok || got != Kind(second) {
		t.Errorf("Get after Replace = %v, %v", got, ok)
	}
	if got, ok := reg.ForID(NewID("tsite")); !ok || got != Kind(second) {
		t.Errorf("ForID after Replace = %v, %v", got, ok)
	}
	moved := Define[testSiteSpec, testSiteStatus](KindInfo{Name: "test.site", Prefix: "tother", Scope: ScopeAccount, Title: "Site", Plural: "sites", Description: "A test site."})
	if err := reg.Replace(moved); err == nil {
		t.Error("a kind's prefix should never change, since its resources' IDs carry it")
	}
	broken := Define[testSiteSpec, testSiteStatus](KindInfo{Name: "test.site", Prefix: "tsite"})
	if err := reg.Replace(broken); err == nil {
		t.Error("a definition with problems should not replace a working one")
	}

	reg.Unregister("test.site")
	if _, ok := reg.Get("test.site"); ok {
		t.Error("an unregistered kind is still found by name")
	}
	if _, ok := reg.ForID(NewID("tsite")); ok {
		t.Error("an unregistered kind is still found by its IDs")
	}
	reg.Unregister("test.site")
	if err := reg.Register(Define[testSiteSpec, Status](KindInfo{Name: "test.note", Prefix: "tsite", Scope: ScopeServer, Title: "Note", Plural: "notes", Description: "A note."})); err != nil {
		t.Errorf("the prefix should be free again: %v", err)
	}
	if err := reg.Reserve("chg", "change sets"); err != nil {
		t.Fatal(err)
	}
	reg.Unregister("test.unknown")
	if err := reg.Reserve("chg", "again"); err == nil {
		t.Error("unregistering an unknown kind freed a reserved prefix")
	}
}

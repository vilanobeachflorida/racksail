package capabilities

import (
	"strings"
	"testing"
)

func TestPlanIsolationOrder(t *testing.T) {
	for _, tt := range []struct {
		level, other PlanIsolation
		want         bool
	}{
		{IsolationSandbox, IsolationSandbox, true},
		{IsolationContainer, IsolationSandbox, true},
		{IsolationVM, IsolationContainer, true},
		{IsolationSandbox, IsolationContainer, false},
		{IsolationContainer, IsolationVM, false},
		// A level a plan leaves out, or one it doesn't know, is the lightest.
		{"", IsolationSandbox, true},
		{"", IsolationContainer, false},
		{"jail", IsolationContainer, false},
	} {
		if got := tt.level.AtLeast(tt.other); got != tt.want {
			t.Errorf("%q.AtLeast(%q) = %v", tt.level, tt.other, got)
		}
	}
}

func TestNotInPlanNamesTheFeature(t *testing.T) {
	p := AccountPlan{Name: "Starter", Features: []string{FeatureCron}}
	if !p.Has(FeatureCron) || p.Has(FeatureAlwaysOn) {
		t.Errorf("features = %v", p.Features)
	}
	err := p.NotInPlan(FeatureAlwaysOn)
	if !ErrNotInPlan.Is(err) || err.Params["feature"] != "always_on" {
		t.Fatalf("error = %+v", err)
	}
	if want := "The account's plan, Starter, doesn't include sites that stay on when nobody visits. Choose a plan that does, or leave it off."; err.Message != want {
		t.Errorf("message = %q", err.Message)
	}
	// A feature the message has no words for is named as it is.
	if got := p.NotInPlan("acme.extra").Message; got != "The account's plan, Starter, doesn't include acme.extra. Choose a plan that does, or leave it off." {
		t.Errorf("message = %q", got)
	}
	// Every feature modules read has words of its own.
	for _, f := range PlanFeatures {
		if msg := p.NotInPlan(f).Message; strings.Contains(msg, "include "+FeatureKey(f)+".") {
			t.Errorf("%s has no words: %q", f, msg)
		}
	}
}

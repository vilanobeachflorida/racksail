package store

import (
	"context"
	"slices"
	"testing"
)

func TestReservedLabels(t *testing.T) {
	if !ReservedLabel("racksail.com/owner") || ReservedLabel("hosting.racksail.com/imported") || ReservedLabel("team") {
		t.Error("only labels under racksail.com/ are reserved")
	}
	before := map[string]string{"racksail.com/owner": "site_1", "racksail.com/recipe": "wordpress", "team": "a"}
	for name, tc := range map[string]struct {
		after map[string]string
		want  []string
	}{
		"kept as they are":           {map[string]string{"racksail.com/owner": "site_1", "racksail.com/recipe": "wordpress", "team": "b"}, nil},
		"one changed":                {map[string]string{"racksail.com/owner": "site_2", "racksail.com/recipe": "wordpress"}, []string{"racksail.com/owner"}},
		"one removed":                {map[string]string{"racksail.com/owner": "site_1"}, []string{"racksail.com/recipe"}},
		"one added, the others gone": {map[string]string{"racksail.com/installation": "inst_1"}, []string{"racksail.com/installation", "racksail.com/owner", "racksail.com/recipe"}},
	} {
		if got := ReservedLabelsChanged(before, tc.after); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if got := ReservedLabelsChanged(nil, map[string]string{"racksail.com/owner": "x", "team": "a"}); !slices.Equal(got, []string{"racksail.com/owner"}) {
		t.Errorf("a new resource's = %v", got)
	}
	got := UnreservedLabels(before)
	if len(got) != 1 || got["team"] != "a" || len(before) != 3 {
		t.Errorf("unreserved = %v of %v", got, before)
	}

	ctx := context.Background()
	if OutsideChanges(ctx) || !OutsideChanges(WithOutsideChanges(ctx)) {
		t.Error("the mark of a request from outside the panel")
	}
}

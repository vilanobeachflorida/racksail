package lazyregexp

import (
	"regexp"
	"slices"
	"sync"
	"testing"
)

func TestCompilesOnFirstUse(t *testing.T) {
	r := newRegexp(`^(\w+)@(\w+)$`, false)
	if r.String() != `^(\w+)@(\w+)$` || r.re != nil {
		t.Fatalf("compiled before it was used: %q, %v", r.String(), r.re)
	}
	if !r.MatchString("admin@racksail") || r.re == nil {
		t.Fatal("didn't match once used")
	}
}

func TestPanicsOnABadPatternInTests(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a pattern that doesn't compile was accepted")
		}
	}()
	New(`(`)
}

// The first uses may come at once, from every request a service answers.
func TestFirstUseFromManyGoroutines(t *testing.T) {
	r := newRegexp(`^[a-z]+$`, false)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if !r.MatchString("racksail") {
				t.Error("didn't match")
			}
		})
	}
	wg.Wait()
}

func TestDoesWhatRegexpDoes(t *testing.T) {
	const expr = `(\w+)=(\d+)`
	lazy, re := newRegexp(expr, false), regexp.MustCompile(expr)
	s := "a=1, b=22; c=333"
	if got, want := lazy.FindAllStringSubmatch(s, -1), re.FindAllStringSubmatch(s, -1); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("FindAllStringSubmatch = %q, want %q", got, want)
	}
	if got, want := lazy.FindAllStringSubmatchIndex(s, -1), re.FindAllStringSubmatchIndex(s, -1); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("FindAllStringSubmatchIndex = %v, want %v", got, want)
	}
	if got, want := lazy.ReplaceAllString(s, "$2=$1"), re.ReplaceAllString(s, "$2=$1"); got != want {
		t.Errorf("ReplaceAllString = %q, want %q", got, want)
	}
	if got, want := lazy.Split(s, -1), re.Split(s, -1); !slices.Equal(got, want) {
		t.Errorf("Split = %q, want %q", got, want)
	}
	if got, want := lazy.FindSubmatch([]byte(s)), re.FindSubmatch([]byte(s)); len(got) != len(want) || string(got[2]) != string(want[2]) {
		t.Errorf("FindSubmatch = %q, want %q", got, want)
	}
}

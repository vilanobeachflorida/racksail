package security

import (
	"fmt"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode/utf8"
)

// The web-shell rules run over every PHP file a deploy puts live, within
// the seconds a deploy may wait, and most of what they read is ordinary
// code that holds nothing like a shell. So each rule's pattern is worked
// out, once, into the strings any match of it must hold, and one pass of
// an Aho-Corasick automaton finds which of all the rules' strings a file
// holds. A rule's expression only runs over a file that holds what it
// needs, which spares nearly every file nearly every expression.

// The rules read text whose ASCII letters were lowered, as PHP folds
// nothing else in names, so the strings a pattern needs are lowercase.

// maxStrings bounds the strings a part of a pattern is followed through
// as a set; past it, what the part holds is kept less precisely.
const maxStrings = 64

// minNeed is the shortest string worth looking for: shorter ones are in
// nearly every file, so they rule nothing out.
const minNeed = 3

// condOp is what a condition on the strings a text holds asks.
type condOp uint8

const (
	// condTrue holds for every text.
	condTrue condOp = iota
	// condStr holds when the text holds the string.
	condStr
	// condAnd holds when all of its parts do, condOr when any does.
	condAnd
	condOr
)

// cond is a condition on which strings a text holds.
type cond struct {
	op   condOp
	str  string
	idx  int
	subs []*cond
}

var alwaysTrue = &cond{op: condTrue}

// join makes the and or the or of conditions, dropping what decides
// nothing and flattening parts of the same kind.
func join(op condOp, parts ...*cond) *cond {
	var subs []*cond
	seen := map[string]bool{}
	add := func(c *cond) {
		if d := c.describe(); !seen[d] {
			seen[d] = true
			subs = append(subs, c)
		}
	}
	for _, p := range parts {
		switch {
		case p.op == condTrue && op == condAnd:
			continue
		case p.op == condTrue:
			return alwaysTrue
		case p.op == op:
			for _, sub := range p.subs {
				add(sub)
			}
		default:
			add(p)
		}
	}
	switch len(subs) {
	case 0:
		return alwaysTrue
	case 1:
		return subs[0]
	}
	return &cond{op: op, subs: subs}
}

// anyOf holds when the text holds one of the strings; it holds always when
// one of them is too short to be worth looking for.
func anyOf(strs []string) *cond {
	if len(strs) == 0 {
		return alwaysTrue
	}
	parts := make([]*cond, 0, len(strs))
	for _, s := range strs {
		if len(s) < minNeed {
			return alwaysTrue
		}
		parts = append(parts, &cond{op: condStr, str: s})
	}
	return join(condOr, parts...)
}

// holds evaluates the condition against the strings a text was found to
// hold, by their index.
func (c *cond) holds(found []bool) bool {
	switch c.op {
	case condStr:
		return found[c.idx]
	case condAnd:
		for _, s := range c.subs {
			if !s.holds(found) {
				return false
			}
		}
		return true
	case condOr:
		for _, s := range c.subs {
			if s.holds(found) {
				return true
			}
		}
		return false
	}
	return true
}

// strings lists the strings the condition looks for.
func (c *cond) strings(out []string) []string {
	if c.op == condStr {
		return append(out, c.str)
	}
	for _, s := range c.subs {
		out = s.strings(out)
	}
	return out
}

// index numbers the strings the condition looks for as the automaton
// does.
func (c *cond) index(of map[string]int) {
	if c.op == condStr {
		c.idx = of[c.str]
	}
	for _, s := range c.subs {
		s.index(of)
	}
}

// need is what the matches of a part of a pattern hold: the strings they
// are, when there are few, or else the strings they start and end with,
// "" when those are unknown, and a condition on what else they hold.
type need struct {
	exact  []string
	prefix []string
	suffix []string
	match  *cond
}

var unknown = []string{""}

// cond is all a need says of the text a match is in.
func (n need) cond() *cond {
	if n.exact != nil {
		return join(condAnd, n.match, anyOf(n.exact))
	}
	return join(condAnd, n.match, anyOf(n.prefix), anyOf(n.suffix))
}

// starts and ends are the strings every match starts or ends with.
func (n need) starts() []string {
	if n.exact != nil {
		return n.exact
	}
	return n.prefix
}

func (n need) ends() []string {
	if n.exact != nil {
		return n.exact
	}
	return n.suffix
}

// cross is every string of a followed by one of b, or nil past maxStrings.
func cross(a, b []string) []string {
	if len(a)*len(b) > maxStrings {
		return nil
	}
	out := make([]string, 0, len(a)*len(b))
	for _, x := range a {
		for _, y := range b {
			out = append(out, x+y)
		}
	}
	return unique(out)
}

// union is the strings of both, or nil past maxStrings.
func union(a, b []string) []string {
	out := unique(append(slices.Clone(a), b...))
	if len(out) > maxStrings {
		return nil
	}
	return out
}

func unique(strs []string) []string {
	slices.Sort(strs)
	return slices.Compact(strs)
}

// lowerASCII lowers ASCII letters alone, as PHP folds names, leaving every
// other byte where it was.
func lowerASCII(dst, src []byte) []byte {
	dst = append(dst[:0], src...)
	for i, c := range dst {
		if 'A' <= c && c <= 'Z' {
			dst[i] = c + 'a' - 'A'
		}
	}
	return dst
}

func lowerString(s string) string { return string(lowerASCII(nil, []byte(s))) }

// lowerPattern rewrites a parsed pattern to read lowered text: its
// literals lowered and case-sensitive. A rule matches names as PHP does,
// folding ASCII letters alone, so a literal of other letters is refused.
func lowerPattern(re *syntax.Regexp) error {
	if re.Op == syntax.OpLiteral {
		for i, r := range re.Rune {
			if r >= utf8.RuneSelf {
				return fmt.Errorf("the literal %q isn't ASCII", string(re.Rune))
			}
			if 'A' <= r && r <= 'Z' {
				re.Rune[i] = r + 'a' - 'A'
			}
		}
		re.Flags &^= syntax.FoldCase
	}
	for _, sub := range re.Sub {
		if err := lowerPattern(sub); err != nil {
			return err
		}
	}
	return nil
}

// needOf works out what the matches of a lowered pattern hold.
func needOf(re *syntax.Regexp) need {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return need{exact: unknown, match: alwaysTrue}
	case syntax.OpLiteral:
		return need{exact: []string{string(re.Rune)}, match: alwaysTrue}
	case syntax.OpCharClass:
		if strs := classStrings(re.Rune); strs != nil {
			return need{exact: strs, match: alwaysTrue}
		}
	case syntax.OpCapture:
		return needOf(re.Sub[0])
	case syntax.OpPlus:
		return repeated(needOf(re.Sub[0]))
	case syntax.OpRepeat:
		if re.Min > 0 {
			return repeated(needOf(re.Sub[0]))
		}
	case syntax.OpConcat:
		out := need{exact: unknown, match: alwaysTrue}
		for _, sub := range re.Sub {
			out = concat(out, needOf(sub))
		}
		return out
	case syntax.OpAlternate:
		out := needOf(re.Sub[0])
		for _, sub := range re.Sub[1:] {
			out = alternate(out, needOf(sub))
		}
		return out
	}
	// Any character, or a part that may match nothing.
	return need{prefix: unknown, suffix: unknown, match: alwaysTrue}
}

// classStrings are the characters of a small class, lowered, or nil for a
// larger one.
func classStrings(ranges []rune) []string {
	var out []string
	for i := 0; i+1 < len(ranges); i += 2 {
		if ranges[i+1]-ranges[i] >= 4 {
			return nil
		}
		for r := ranges[i]; r <= ranges[i+1]; r++ {
			out = append(out, lowerString(string(r)))
			if len(out) > 4 {
				return nil
			}
		}
	}
	return unique(out)
}

// repeated is what one or more matches of a part in a row hold.
func repeated(x need) need {
	return need{prefix: x.starts(), suffix: x.ends(), match: x.cond()}
}

func concat(x, y need) need {
	match := join(condAnd, x.match, y.match)
	if x.exact != nil && y.exact != nil {
		if both := cross(x.exact, y.exact); both != nil {
			return need{exact: both, match: match}
		}
		return need{prefix: x.exact, suffix: y.exact, match: match}
	}
	out := need{prefix: x.prefix, suffix: y.suffix, match: match}
	if x.exact != nil {
		if out.prefix = cross(x.exact, y.prefix); out.prefix == nil {
			out.prefix, out.match = x.exact, join(condAnd, match, anyOf(y.prefix))
		}
	}
	if y.exact != nil {
		if out.suffix = cross(x.suffix, y.exact); out.suffix == nil {
			out.suffix, out.match = y.exact, join(condAnd, out.match, anyOf(x.suffix))
		}
	}
	if x.exact == nil && y.exact == nil {
		// Where the two meet, a match holds x's end and y's start together.
		if mid := cross(x.suffix, y.prefix); mid != nil {
			out.match = join(condAnd, out.match, anyOf(mid))
		} else {
			out.match = join(condAnd, out.match, anyOf(x.suffix), anyOf(y.prefix))
		}
	}
	return out
}

func alternate(x, y need) need {
	if x.exact != nil && y.exact != nil {
		if either := union(x.exact, y.exact); either != nil {
			return need{exact: either, match: join(condOr, x.match, y.match)}
		}
	}
	out := need{prefix: union(x.starts(), y.starts()), suffix: union(x.ends(), y.ends()), match: join(condOr, x.cond(), y.cond())}
	if out.prefix == nil {
		out.prefix = unknown
	}
	if out.suffix == nil {
		out.suffix = unknown
	}
	return out
}

// automaton finds which of a set of strings a text holds in one pass, its
// transitions laid out as a table of each state's next state by the
// class of the byte read. A state where a string ends is stored negated.
type automaton struct {
	classes [256]uint8
	width   int
	// count is how many strings it finds.
	count int
	next  []int32
	// ends are the strings that end at each state, by their index.
	ends [][]int
}

// newAutomaton builds the automaton of lowercase strings, which finds them
// in text of any case.
func newAutomaton(strs []string) *automaton {
	a := &automaton{}
	for _, s := range strs {
		for i := 0; i < len(s); i++ {
			if a.classes[s[i]] == 0 {
				a.width++
				a.classes[s[i]] = uint8(a.width)
			}
		}
	}
	a.width++
	for c := 'A'; c <= 'Z'; c++ {
		a.classes[c] = a.classes[c+'a'-'A']
	}
	// The trie of the strings, then the transitions of each state by
	// following its failure links breadth first.
	trie := [][]int32{make([]int32, a.width)}
	ends := [][]int{nil}
	for i, s := range strs {
		state := 0
		for j := 0; j < len(s); j++ {
			c := a.classes[s[j]]
			if trie[state][c] == 0 {
				trie = append(trie, make([]int32, a.width))
				ends = append(ends, nil)
				trie[state][c] = int32(len(trie) - 1)
			}
			state = int(trie[state][c])
		}
		ends[state] = append(ends[state], i)
	}
	fail := make([]int, len(trie))
	delta := make([][]int32, len(trie))
	for s := range delta {
		delta[s] = make([]int32, a.width)
	}
	queue := []int{}
	for c, t := range trie[0] {
		delta[0][c] = t
		if t != 0 {
			queue = append(queue, int(t))
		}
	}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		ends[s] = append(ends[s], ends[fail[s]]...)
		for c, t := range trie[s] {
			if t == 0 {
				delta[s][c] = delta[fail[s]][c]
				continue
			}
			fail[t] = int(delta[fail[s]][c])
			delta[s][c] = t
			queue = append(queue, int(t))
		}
	}
	a.next = make([]int32, len(trie)*a.width)
	for s, row := range delta {
		for c, t := range row {
			v := t * int32(a.width)
			if len(ends[t]) > 0 {
				v = ^v
			}
			a.next[s*a.width+c] = v
		}
	}
	a.ends, a.count = ends, len(strs)
	return a
}

// find marks which of the strings the text holds.
func (a *automaton) find(text []byte, found []bool) {
	next, classes, width := a.next, &a.classes, int32(a.width)
	var at int32
	for _, b := range text {
		at = next[at+int32(classes[b])]
		if at < 0 {
			at = ^at
			for _, i := range a.ends[at/width] {
				found[i] = true
			}
		}
	}
}

// describe writes a condition out, for tests and for the rules' own
// checks.
func (c *cond) describe() string {
	switch c.op {
	case condStr:
		return fmt.Sprintf("%q", c.str)
	case condAnd, condOr:
		parts := make([]string, len(c.subs))
		for i, s := range c.subs {
			parts[i] = s.describe()
		}
		sep := " & "
		if c.op == condOr {
			sep = " | "
		}
		return "(" + strings.Join(parts, sep) + ")"
	}
	return "true"
}

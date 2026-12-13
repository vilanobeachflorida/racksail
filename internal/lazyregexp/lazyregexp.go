// Package lazyregexp compiles a regular expression the first time it is
// used rather than when the binary starts.
//
// Go initializes every package a binary links before main runs, so a
// package-level regexp.MustCompile is compiled, and its program kept, in
// every process the binary starts, whether that process ever uses it or
// not. Racksail's agent, panel and console are the same binary, and its
// packages declare hundreds of such patterns, most of them for one module
// or one command: compiled eagerly, they held more than 10 MiB in each of
// those processes, a large part of their idle memory target (decision R5
// in docs/architecture/decisions.md). Declared with New, a pattern costs
// nothing until something matches with it.
//
// Test binaries compile each pattern as soon as it is declared, so one that
// doesn't compile fails the tests of the package that declares it, and of
// every package that imports it, as regexp.MustCompile would.
package lazyregexp

import (
	"regexp"
	"sync"
	"testing"
)

// Regexp is a regular expression compiled on first use. It has the
// methods of regexp.Regexp that Racksail calls, which do what theirs do.
type Regexp struct {
	expr string
	once sync.Once
	re   *regexp.Regexp
}

// New returns expr, compiled the first time it is used. Like
// regexp.MustCompile it panics, then, if expr doesn't compile.
func New(expr string) *Regexp { return newRegexp(expr, testing.Testing()) }

func newRegexp(expr string, compile bool) *Regexp {
	r := &Regexp{expr: expr}
	if compile {
		r.get()
	}
	return r
}

// get returns the compiled expression.
func (r *Regexp) get() *regexp.Regexp {
	r.once.Do(func() { r.re = regexp.MustCompile(r.expr) })
	return r.re
}

// String returns the source text of the expression, without compiling it.
func (r *Regexp) String() string { return r.expr }

func (r *Regexp) Find(b []byte) []byte { return r.get().Find(b) }

func (r *Regexp) FindAllIndex(b []byte, n int) [][]int { return r.get().FindAllIndex(b, n) }

func (r *Regexp) FindAllString(s string, n int) []string { return r.get().FindAllString(s, n) }

func (r *Regexp) FindAllStringSubmatch(s string, n int) [][]string {
	return r.get().FindAllStringSubmatch(s, n)
}

func (r *Regexp) FindAllStringSubmatchIndex(s string, n int) [][]int {
	return r.get().FindAllStringSubmatchIndex(s, n)
}

func (r *Regexp) FindAllSubmatch(b []byte, n int) [][][]byte {
	return r.get().FindAllSubmatch(b, n)
}

func (r *Regexp) FindIndex(b []byte) []int { return r.get().FindIndex(b) }

func (r *Regexp) FindString(s string) string { return r.get().FindString(s) }

func (r *Regexp) FindStringIndex(s string) []int { return r.get().FindStringIndex(s) }

func (r *Regexp) FindStringSubmatch(s string) []string { return r.get().FindStringSubmatch(s) }

func (r *Regexp) FindStringSubmatchIndex(s string) []int {
	return r.get().FindStringSubmatchIndex(s)
}

func (r *Regexp) FindSubmatch(b []byte) [][]byte { return r.get().FindSubmatch(b) }

func (r *Regexp) Match(b []byte) bool { return r.get().Match(b) }

func (r *Regexp) MatchString(s string) bool { return r.get().MatchString(s) }

func (r *Regexp) ReplaceAll(src, repl []byte) []byte { return r.get().ReplaceAll(src, repl) }

func (r *Regexp) ReplaceAllString(src, repl string) string {
	return r.get().ReplaceAllString(src, repl)
}

func (r *Regexp) ReplaceAllStringFunc(src string, repl func(string) string) string {
	return r.get().ReplaceAllStringFunc(src, repl)
}

func (r *Regexp) Split(s string, n int) []string { return r.get().Split(s, n) }

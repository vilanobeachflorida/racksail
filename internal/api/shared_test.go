package api

import (
	"testing"
	"time"
)

// waiting waits until n ask for what s is building besides whoever asked
// first, and reports whether they did within ten seconds.
func waiting[T any](s *shared[T], n int) bool {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		s.mu.Lock()
		got := s.waiting
		s.mu.Unlock()
		if got == n {
			return true
		}
	}
	return false
}

// A build that panics panics for whoever waited for it too, rather than
// leaving them waiting or giving them nothing, and the next to ask builds
// again.
func TestSharedBuildThatPanics(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	builds := 0
	s := &shared[int]{build: func() int {
		builds++
		if builds == 1 {
			close(started)
			<-release
			panic("broken")
		}
		return builds
	}}
	first, then := make(chan any, 1), make(chan any, 1)
	ask := func(got chan<- any) {
		defer func() { got <- recover() }()
		s.get()
	}
	go ask(first)
	<-started
	go ask(then)
	waited := waiting(s, 1)
	close(release)
	if p := <-first; p != "broken" {
		t.Errorf("whoever asked first got %v, want the build's panic", p)
	}
	if p := <-then; !waited || p == nil {
		t.Errorf("whoever asked while it was being built got %v, waited %t; want a panic after waiting", p, waited)
	}
	if got := s.get(); got != 2 {
		t.Errorf("the next to ask got %d, want what a build of its own made, 2", got)
	}
}

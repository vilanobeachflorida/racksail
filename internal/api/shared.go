package api

import "sync"

// shared builds a value when something asks for it, and gives whatever asks
// while it is being built that same value rather than building another. It
// keeps nothing once they have it: the next to ask builds it again.
type shared[T any] struct {
	build func() T
	mu    sync.Mutex
	// building is the build under way, if any, and waiting how many wait
	// for it besides whoever asked first.
	building *building[T]
	waiting  int
}

// building is a value being built, which is ready once done is closed.
// built says whether it was: what builds it panicked otherwise.
type building[T any] struct {
	done  chan struct{}
	value T
	built bool
}

// get returns the value being built, once it is, or builds one.
func (s *shared[T]) get() T {
	s.mu.Lock()
	if b := s.building; b != nil {
		s.waiting++
		s.mu.Unlock()
		<-b.done
		if !b.built {
			// Whoever asked first panicked with the reason, which the
			// request it served logs with where it came from.
			panic("api: building what this request waited for panicked")
		}
		return b.value
	}
	b := &building[T]{done: make(chan struct{})}
	s.building, s.waiting = b, 0
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.building = nil
		s.mu.Unlock()
		close(b.done)
	}()
	b.value = s.build()
	b.built = true
	return b.value
}

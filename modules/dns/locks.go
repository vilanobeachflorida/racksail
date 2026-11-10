package dns

import "sync"

// zoneLocks keeps what the agent does to one zone in Knot DNS from
// overlapping: Knot DNS holds one open transaction per zone, which a second
// challenge record, or the challenge records put back once the zone's file
// loads again, would collide with, and the agent reads and writes the
// challenges it keeps for a zone again with each of them. Zones are
// changed side by side.
var zoneLocks = &keyedLocks{}

// keyedLocks are mutexes by name, made when first held and dropped once
// nothing holds or waits for them.
type keyedLocks struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	sync.Mutex
	// users hold the lock or wait for it.
	users int
}

// lock holds name's mutex until the function it returns is called.
func (k *keyedLocks) lock(name string) (unlock func()) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*keyedLock{}
	}
	l := k.locks[name]
	if l == nil {
		l = &keyedLock{}
		k.locks[name] = l
	}
	l.users++
	k.mu.Unlock()
	l.Lock()
	return func() {
		l.Unlock()
		k.mu.Lock()
		if l.users--; l.users == 0 {
			delete(k.locks, name)
		}
		k.mu.Unlock()
	}
}

// held reports how many names have a mutex, for tests.
func (k *keyedLocks) held() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.locks)
}

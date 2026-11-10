//go:build linux

package linux

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// screen collects what a terminal shows.
type screen struct {
	mu  sync.Mutex
	out strings.Builder
}

func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.Write(p)
}

func (s *screen) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.String()
}

// waitFor waits until the screen shows want.
func (s *screen) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(s.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("waited for %q; the terminal shows %q", want, s.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A program on a pseudo-terminal of its own has it as its controlling
// terminal, sized as asked and as resized, and exits with its own code.
func TestStartPTY(t *testing.T) {
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Skip("no pseudo-terminals here")
	}
	p, err := StartPTY(PTYCommand{Path: "/bin/sh", Env: []string{"PATH=/usr/bin:/bin", "TERM=dumb", "PS1=$ "}, Dir: "/", Cols: 100, Rows: 40})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var s screen
	read := make(chan struct{})
	go func() {
		defer close(read)
		buf := make([]byte, 4096)
		for {
			n, err := p.Read(buf)
			s.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	type step struct{ typed, shows string }
	for _, st := range []step{{"stty size\n", "40 100"}, {"tty\n", "/dev/pts/"}} {
		if _, err := p.Write([]byte(st.typed)); err != nil {
			t.Fatal(err)
		}
		s.waitFor(t, st.shows)
	}
	if err := p.Resize(120, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write([]byte("stty size\n")); err != nil {
		t.Fatal(err)
	}
	s.waitFor(t, "50 120")
	if _, err := p.Write([]byte("exit 3\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the shell didn't exit")
	}
	if code := p.ExitCode(); code != 3 {
		t.Errorf("exit code = %d", code)
	}
	select {
	case <-read:
	case <-time.After(10 * time.Second):
		t.Fatal("reading didn't end once the shell exited")
	}
}

// Closing the terminal hangs it up, which ends its session's programs.
func TestPTYHangsUp(t *testing.T) {
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Skip("no pseudo-terminals here")
	}
	p, err := StartPTY(PTYCommand{Path: "/bin/sh", Args: []string{"-c", "sleep 60; echo never"}, Env: []string{"PATH=/usr/bin:/bin"}, Dir: "/", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the program outlived its terminal")
	}
	if code := p.ExitCode(); code == 0 {
		t.Error("a hung up program exited as if it finished")
	}
}

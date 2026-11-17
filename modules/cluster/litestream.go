package cluster

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The panel runs Litestream itself, as a process beside it with the
// panel's user and sandbox: only that user may open the panel's database,
// and no service the panel installs may run as that user. Litestream stops
// with the panel, and starts again with it once the module starts and
// reconciles the standby panel. It is one of the exceptions to running
// programs only through agent operations that decision L5 holds for the
// maintainers' approval.

// litestreamProc is the Litestream process the module runs.
type litestreamProc struct {
	// run has it started and stopped one caller at a time.
	run sync.Mutex
	// mu guards the rest, and is never held while waiting for the process.
	mu sync.Mutex
	// config is what the process was started with.
	config string
	cancel context.CancelFunc
	done   chan struct{}
	// failed is why the process last stopped, until it runs again, and
	// failedSince when it stopped without having run for a while since.
	failed      string
	failedSince time.Time
}

// litestreamRunner runs a program until it exits or ctx is done, calling
// started once it runs.
type litestreamRunner func(ctx context.Context, name string, args []string, started func()) error

// execLitestream runs Litestream as a child of the panel, with its output
// in the panel's log, and asks it to stop with SIGTERM, so it finishes
// writing what it was writing.
func execLitestream(log *slog.Logger) litestreamRunner {
	return func(ctx context.Context, name string, args []string, started func()) error {
		cmd := exec.CommandContext(ctx, name, args...)
		w := &logLines{log: log}
		cmd.Stdout, cmd.Stderr = w, w
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 10 * time.Second
		if err := cmd.Start(); err != nil {
			return err
		}
		started()
		return cmd.Wait()
	}
}

// startLitestream has Litestream run with the configuration at path,
// which holds config, and starts it again when config changed since.
func (m *Module) startLitestream(path, config string) {
	p := &m.litestream
	p.run.Lock()
	defer p.run.Unlock()
	p.mu.Lock()
	same := p.cancel != nil && p.config == config
	p.mu.Unlock()
	if same {
		return
	}
	// Never two of them on one database.
	p.stop()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.mu.Lock()
	p.config, p.cancel, p.done, p.failed, p.failedSince = config, cancel, done, "", time.Time{}
	p.mu.Unlock()
	go m.superviseLitestream(ctx, path, done)
}

// stopLitestream stops Litestream and waits for it.
func (m *Module) stopLitestream() {
	p := &m.litestream
	p.run.Lock()
	defer p.run.Unlock()
	p.stop()
}

func (p *litestreamProc) stop() {
	p.mu.Lock()
	cancel, done := p.cancel, p.done
	p.config, p.cancel, p.done, p.failed, p.failedSince = "", nil, nil, "", time.Time{}
	p.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// litestreamFailed says why Litestream isn't running when it should, or
// "" while it runs or isn't asked to.
func (m *Module) litestreamFailed() string {
	why, _ := m.litestreamFailure()
	return why
}

// litestreamFailure is litestreamFailed with since when Litestream hasn't
// run, counting the runs too short to count as running again, as those of
// a Litestream that stops each time it starts.
func (m *Module) litestreamFailure() (string, time.Time) {
	p := &m.litestream
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel == nil {
		return "", time.Time{}
	}
	return p.failed, p.failedSince
}

// superviseLitestream runs Litestream until ctx is done, starting it again
// when it stops: soon after a crash, later when it can't be found.
func (m *Module) superviseLitestream(ctx context.Context, path string, done chan struct{}) {
	defer close(done)
	svc := m.services()
	var log *slog.Logger
	if svc != nil {
		log = svc.Log
	}
	run := m.runLitestream
	if run == nil {
		run = execLitestream(log)
	}
	for {
		began := time.Now()
		err := run(ctx, LitestreamBinary(), []string{"replicate", "-config", path}, func() {
			m.litestream.mu.Lock()
			m.litestream.failed = ""
			m.litestream.mu.Unlock()
		})
		if ctx.Err() != nil {
			return
		}
		why := "it stopped"
		if err != nil {
			why = err.Error()
		}
		m.litestream.mu.Lock()
		m.litestream.failed = why
		if m.litestream.failedSince.IsZero() || time.Since(began) >= litestreamGrace {
			m.litestream.failedSince = time.Now().UTC()
		}
		m.litestream.mu.Unlock()
		if log != nil {
			log.Warn("Litestream stopped", "error", why)
		}
		wait := 5 * time.Second
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, exec.ErrNotFound) {
			wait = time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// logLines writes what a program prints to the panel's log, a line at a
// time.
type logLines struct {
	log  *slog.Logger
	mu   sync.Mutex
	rest string
}

var _ io.Writer = (*logLines)(nil)

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rest += string(p)
	for {
		i := strings.IndexByte(l.rest, '\n')
		if i < 0 {
			break
		}
		if line := strings.TrimSpace(l.rest[:i]); line != "" && l.log != nil {
			l.log.Info(line, "program", "litestream")
		}
		l.rest = l.rest[i+1:]
	}
	// A line that never ends isn't kept without bound.
	if len(l.rest) > 4096 {
		l.rest = l.rest[len(l.rest)-4096:]
	}
	return len(p), nil
}

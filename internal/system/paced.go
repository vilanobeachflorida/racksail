package system

import (
	"context"
	"io"
	"time"
)

// Paced writes to w at no more than rate bytes a second on average. A
// program whose output it receives through a pipe is held back once the
// pipe fills, and so is a remote program streaming through ssh once the
// connection's window does, which is how a copy spares the server it
// reads from. It stops waiting when ctx ends.
func Paced(ctx context.Context, w io.Writer, rate int64) io.Writer {
	if rate <= 0 {
		return w
	}
	return &paced{ctx: ctx, w: w, rate: rate}
}

type paced struct {
	ctx   context.Context
	w     io.Writer
	rate  int64
	start time.Time
	n     int64
}

func (p *paced) Write(b []byte) (int, error) {
	if p.start.IsZero() {
		p.start = time.Now()
	}
	n, err := p.w.Write(b)
	p.n += int64(n)
	if err != nil {
		return n, err
	}
	due := p.start.Add(time.Duration(float64(p.n) / float64(p.rate) * float64(time.Second)))
	if wait := time.Until(due); wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-t.C:
		case <-p.ctx.Done():
			return n, p.ctx.Err()
		}
	}
	return n, nil
}

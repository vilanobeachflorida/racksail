package system

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// SnapraidProgressNote is in SnapraidNotesDir while a run of the pool's
// goes through its data, and says how far it is, as a SnapraidProgress. The
// run takes it away as it ends.
const SnapraidProgressNote = "progress.json"

// SnapraidProgress is how far a run of a parity pool's is, as SnapRAID last
// said.
type SnapraidProgress struct {
	// Run is what SnapRAID does, its command: sync, scrub, fix or check.
	Run string `json:"run" enum:"sync,scrub,fix,check" doc:"What runs: a sync, a scrub, a fix from parity, or the check of damaged blocks"`
	// Percent is how much of its work is done, and MinutesLeft what the rest
	// takes at the pace it has now: 0 while SnapRAID hasn't measured that.
	Percent     int `json:"percent" minimum:"0" maximum:"100" doc:"How much of it is done, in percent"`
	MinutesLeft int `json:"minutesLeft,omitempty" doc:"How many minutes the rest takes at the pace it has now, once that is known"`
}

// Left says how long the rest takes, such as "about 26 hours left", to the
// hour once that is two or more: nothing while it isn't known.
func (p SnapraidProgress) Left() string {
	n, unit := p.MinutesLeft, "minute"
	switch {
	case n <= 0:
		return ""
	case n >= 120:
		n, unit = (n+30)/60, "hour"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("about %d %s left", n, unit)
}

var (
	snapraidPercent = lazyregexp.New(`^\s*([0-9]{1,3})%, [0-9]+ MB`)
	snapraidLeft    = lazyregexp.New(`([0-9]{1,6}):([0-5][0-9]) ETA`)
)

// ParseSnapraidProgress reads what SnapRAID says of its progress, such as
//
//	12%, 2520000 MB, 280 MB/s, 1100 stripe/s, CPU 3%, 24:31 ETA
//
// where the speed and the time left come once it has measured them.
func ParseSnapraidProgress(line string) (SnapraidProgress, bool) {
	m := snapraidPercent.FindStringSubmatch(line)
	if m == nil {
		return SnapraidProgress{}, false
	}
	var p SnapraidProgress
	p.Percent, _ = strconv.Atoi(m[1])
	p.Percent = min(p.Percent, 100)
	if m := snapraidLeft.FindStringSubmatch(line); m != nil {
		hours, _ := strconv.Atoi(m[1])
		minutes, _ := strconv.Atoi(m[2])
		p.MinutesLeft = hours*60 + minutes
	}
	return p, true
}

// snapraidLongest is how much SnapRAID may print without ending a line
// before it is passed on as it is.
const snapraidLongest = 1 << 16

// SnapraidOutput takes what SnapRAID prints and passes its lines on, but
// for its progress. That it prints once a second on one line, which a
// terminal shows over the one before, while the journal would keep all of
// them, in pieces too long to show.
type SnapraidOutput struct {
	// To gets the lines, and Progress how far SnapRAID says it is.
	To       io.Writer
	Progress func(SnapraidProgress)

	line []byte
	// over says that the line goes over a progress it printed before.
	over bool
}

// Write implements io.Writer. It never fails, since SnapRAID wouldn't get
// over that: a line that is lost is no reason to end a run that takes a day.
func (o *SnapraidOutput) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 {
		i := bytes.IndexAny(b, "\r\n")
		if i < 0 {
			o.line = append(o.line, b...)
			if len(o.line) > snapraidLongest {
				o.Flush()
			}
			break
		}
		o.line = append(o.line, b[:i]...)
		end := b[i]
		b = b[i+1:]
		if end == '\r' {
			if p, ok := ParseSnapraidProgress(string(o.line)); ok {
				if o.Progress != nil {
					o.Progress(p)
				}
				o.line, o.over = o.line[:0], true
				continue
			}
		}
		o.pass()
	}
	return n, nil
}

// pass passes the line on. SnapRAID ends the line of its progress with an
// empty one when it is told to stop, which says nothing by itself.
func (o *SnapraidOutput) pass() {
	line := string(o.line)
	over := o.over
	o.line, o.over = o.line[:0], false
	if over && strings.TrimSpace(line) == "" {
		return
	}
	_, _ = io.WriteString(o.To, line+"\n")
}

// Flush passes on what SnapRAID printed last without ending the line.
func (o *SnapraidOutput) Flush() {
	if len(o.line) == 0 {
		return
	}
	if _, ok := ParseSnapraidProgress(string(o.line)); ok {
		o.line = o.line[:0]
		return
	}
	o.pass()
}

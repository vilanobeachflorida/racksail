package backups

import (
	"bytes"
	"encoding/json"
)

// What is read of a line that restic prints, and kept of what it prints
// besides the summary.
const (
	maxOutputLine = 1 << 20
	maxOutputKept = 4 << 20
)

// runOutput reads what a run of restic that may take days prints as it goes,
// and keeps all of it but how far the run is. That alone would fill what is
// kept of a program's output within hours, and the run's summary is the last
// line of it.
type runOutput struct {
	kept bytes.Buffer
	// line is what was read of the line being read, unless it is too long.
	line []byte
	long bool
}

// Write implements io.Writer.
func (o *runOutput) Write(p []byte) (int, error) {
	n := len(p)
	for {
		part, rest, ended := bytes.Cut(p, []byte("\n"))
		if o.long = o.long || len(o.line)+len(part) > maxOutputLine; !o.long {
			o.line = append(o.line, part...)
		}
		if !ended {
			return n, nil
		}
		o.endLine()
		p = rest
	}
}

// endLine takes the line that was read.
func (o *runOutput) endLine() {
	var m message
	_ = json.Unmarshal(o.line, &m)
	if !o.long && m.MessageType != "status" && (m.MessageType == "summary" || o.kept.Len() < maxOutputKept) {
		o.kept.Write(o.line)
		o.kept.WriteByte('\n')
	}
	o.line, o.long = o.line[:0], false
}

// Bytes are the lines kept.
func (o *runOutput) Bytes() []byte {
	if len(o.line) > 0 {
		o.endLine()
	}
	return o.kept.Bytes()
}

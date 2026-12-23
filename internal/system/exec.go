package system

import (
	"context"
	"fmt"
	"io"
	"path"
	"strings"
	"syscall"
	"time"
)

// Exec runs external programs with an argument vector. It is never reachable
// from outside the agent: typed operations use it with fixed program paths
// and validated arguments, and there is no operation that runs an arbitrary
// command.
type Exec interface {
	// Run starts the program and waits for it. A non-zero exit status is
	// returned as an *ExitError together with the output. Without the
	// program on the server, the error is ErrNotInstalled. The unit that
	// systemd-run --wait waits for ends with the program (RunWaiting).
	Run(ctx context.Context, cmd Command) (Output, error)
}

// Command is a program to run.
type Command struct {
	// Path is the absolute path of the program, such as /usr/sbin/useradd.
	Path string
	// Args are passed to the program as they are; no shell is involved.
	Args  []string
	Stdin []byte
	// StdinFile, in place of Stdin, is a file the agent opens and the
	// program reads on its standard input, never following a link: large
	// inputs stay out of memory, and a program running as another user
	// needs no access to the file.
	StdinFile string
	// Stdout, when set, receives what the program writes on its standard
	// output as it writes it, and Output then holds none of it: large
	// outputs, such as a database's dump, stay out of memory, and where
	// they go is the caller's to open, such as a file of a view that
	// follows no link, so the program needs no access to it. A write that
	// fails ends the program's output there.
	Stdout io.Writer
	// StdoutRate, with Stdout, writes the output at no more than this many
	// bytes a second, holding the program back (see Paced); no limit when
	// zero.
	StdoutRate int64
	// Env adds KEY=value entries to a minimal environment.
	Env []string
	Dir string
	// User runs the program as this user instead of the agent's user.
	User string
	// Timeout stops the program; zero means DefaultTimeout.
	Timeout time.Duration
	// OutputWait is how long something else, such as what the program
	// started, may keep the program's output open once the program has
	// ended; no limit when zero.
	OutputWait time.Duration
	// MaxOutput caps the bytes kept from stdout and from stderr; zero means
	// DefaultMaxOutput.
	MaxOutput int
}

// Defaults for Command.
const (
	DefaultTimeout   = 5 * time.Minute
	DefaultMaxOutput = 4 << 20
)

// Output is what a program printed and how it exited.
type Output struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// ExitError reports a program that exited with a non-zero status, or that
// a signal ended.
type ExitError struct {
	Program  string
	ExitCode int
	Stderr   string
	// Signal is the signal that ended the program, if one did, which
	// leaves ExitCode -1.
	Signal syscall.Signal
}

// What a program said first tells what it was doing, and what it said last
// why it ended. Error keeps this much of either, in bytes.
const (
	errorStart = 128
	errorEnd   = 640
)

func (e *ExitError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if end := len(msg) - errorEnd; end > errorStart {
		msg = strings.ToValidUTF8(msg[:errorStart], "") + " ... " + strings.ToValidUTF8(msg[end:], "")
	}
	how := fmt.Sprintf("exited with status %d", e.ExitCode)
	if e.Signal != 0 {
		how = fmt.Sprintf("was ended by signal %d (%v)", int(e.Signal), e.Signal)
	}
	if msg == "" {
		return e.Program + " " + how
	}
	return e.Program + " " + how + ": " + msg
}

// Validate checks that the command names an absolute program and that no
// argument could be misread.
func (c Command) Validate() error {
	if !path.IsAbs(c.Path) || path.Clean(c.Path) != c.Path {
		return fmt.Errorf("program path %q must be absolute: %w", c.Path, ErrInvalid)
	}
	for _, a := range c.Args {
		if strings.ContainsRune(a, 0) {
			return fmt.Errorf("argument of %s contains a NUL byte: %w", c.Path, ErrInvalid)
		}
	}
	for _, e := range c.Env {
		if k, _, ok := strings.Cut(e, "="); !ok || k == "" || strings.ContainsRune(e, 0) {
			return fmt.Errorf("environment entry %q: %w", e, ErrInvalid)
		}
	}
	if c.Timeout < 0 || c.OutputWait < 0 || c.MaxOutput < 0 {
		return fmt.Errorf("negative timeout or output limit: %w", ErrInvalid)
	}
	if unit, waits := c.waits(); waits && unit == "" {
		return fmt.Errorf("%s waits for a unit without --unit=, which couldn't be stopped: %w", c.Path, ErrInvalid)
	}
	if c.StdinFile != "" && (!path.IsAbs(c.StdinFile) || path.Clean(c.StdinFile) != c.StdinFile || len(c.Stdin) > 0) {
		return fmt.Errorf("standard input file %q must be absolute and come alone: %w", c.StdinFile, ErrInvalid)
	}
	if c.StdoutRate < 0 || (c.StdoutRate > 0 && c.Stdout == nil) {
		return fmt.Errorf("an output rate of %d bytes a second is for output to a writer: %w", c.StdoutRate, ErrInvalid)
	}
	return nil
}

// EffectiveTimeout returns the timeout to apply.
func (c Command) EffectiveTimeout() time.Duration {
	if c.Timeout == 0 {
		return DefaultTimeout
	}
	return c.Timeout
}

// EffectiveMaxOutput returns the output cap to apply.
func (c Command) EffectiveMaxOutput() int {
	if c.MaxOutput == 0 {
		return DefaultMaxOutput
	}
	return c.MaxOutput
}

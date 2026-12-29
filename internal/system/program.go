package system

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// A program host runs one program for one person of the panel, as an
// account's shell host runs its shells: a service in a sandbox of the
// person's own, which systemd starts from its socket and the agent joins
// the panel's terminal to. It speaks the shell protocol, with what a
// session is for in the hello's command. One session shows the program;
// another, opened beside it, carries what the program asks of the panel's
// tools and the panel's answers, so the program holds no key to the panel:
// what it may ask, it may ask only while its terminal is open.

// What a session with a program host is for.
const (
	// ProgramNew starts the program afresh, and ProgramContinue where it
	// was left.
	ProgramNew      = "new"
	ProgramContinue = "continue"
	// ProgramTools carries the program's messages to the panel's tools
	// and back, a ProgramMessage on each line.
	ProgramTools = "tools"
)

// MaxProgramMessage bounds one message between a program and the panel's
// tools, whose list of tools alone takes a few megabytes.
const MaxProgramMessage = 32 << 20

// programUserPrefix starts the names of the system users programs run as.
const programUserPrefix = "racksail-term-"

const (
	// ProgramSocketDir holds the sockets of the program hosts.
	ProgramSocketDir = "/run/racksail-term"
	// ProgramHomesDir holds the home directories of the users programs run
	// as: what the programs keep for their people, sign-ins with the
	// programs' vendors included. It is root's, and apart from the panel's
	// state, whose owner could put something else in its place.
	ProgramHomesDir = "/var/lib/racksail-term"
)

var (
	programUserPattern    = lazyregexp.New(`^` + programUserPrefix + `[0-9a-f]{12}$`)
	programSessionPattern = lazyregexp.New(`^[A-Za-z0-9_-]{8,64}$`)
)

// ProgramUser is the system user of the person's program that id, twelve
// hexadecimal digits, stands for.
func ProgramUser(id string) string { return programUserPrefix + id }

// ValidProgramUser reports whether name is a program's system user.
func ValidProgramUser(name string) bool { return programUserPattern.MatchString(name) }

// ProgramHome is the home directory of a program's system user.
func ProgramHome(user string) string { return path.Join(ProgramHomesDir, user) }

// ProgramSocket is the socket of the program host that runs as user.
func ProgramSocket(user string) string { return path.Join(ProgramSocketDir, user+".sock") }

// ProgramSocketUnit and ProgramServiceUnit are the program host's units:
// the socket systemd holds, and the service it starts from it.
func ProgramSocketUnit(user string) string  { return user + ".socket" }
func ProgramServiceUnit(user string) string { return user + ".service" }

// ProgramStart is what a session with a program host is for, and which
// terminal it belongs to: a terminal and the session with its tools name
// the same one.
type ProgramStart struct {
	Mode    string `json:"mode"`
	Session string `json:"session"`
}

// Validate checks what a session is for.
func (s ProgramStart) Validate() error {
	switch s.Mode {
	case ProgramNew, ProgramContinue, ProgramTools:
	default:
		return fmt.Errorf("a program's session %q: %w", s.Mode, ErrInvalid)
	}
	if !programSessionPattern.MatchString(s.Session) {
		return fmt.Errorf("a program's terminal %q: %w", s.Session, ErrInvalid)
	}
	return nil
}

// Command is how a hello's command says it.
func (s ProgramStart) Command() string { return s.Mode + " " + s.Session }

// ParseProgramStart reads a hello's command.
func ParseProgramStart(command string) (ProgramStart, error) {
	mode, session, _ := strings.Cut(command, " ")
	s := ProgramStart{Mode: mode, Session: session}
	return s, s.Validate()
}

// ProgramMessage is a message between a program and the panel's tools,
// with the one of the program's connections it came from, which its answer
// goes back to.
type ProgramMessage struct {
	Client  uint64          `json:"client"`
	Message json.RawMessage `json:"message"`
}

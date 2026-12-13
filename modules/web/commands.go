package web

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Commands people write for builds, hooks, processes and scheduled jobs
// are a program and its arguments, quoted as in a shell. They never reach
// a shell: Racksail splits them into an argument vector itself, so
// nothing in them is expanded and operators such as && mean nothing.

// errShellOperator is what splitting says about a shell operator.
var errShellOperator = errors.New("commands run without a shell, so && | ; > and < don't work; put each command on its own line")

// shellOperators are the words a shell would treat specially.
var shellOperators = []string{"&&", "||", "|", ";", "&", ">", ">>", "<", "<<", "2>&1", "1>&2", "2>"}

// splitCommand splits a command into its words. Single quotes keep
// everything as it is; double quotes and backslashes work as in a shell,
// without expanding anything.
func splitCommand(s string) ([]string, error) {
	var (
		words  []string
		cur    strings.Builder
		inWord bool

		quote   rune
		escaped bool
	)
	for _, r := range s {
		if r < 0x20 && r != '\t' || r == 0x7f {
			return nil, fmt.Errorf("the command has a control character")
		}
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			switch r {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				cur.WriteRune(r)
			}
		case r == '\\':
			escaped, inWord = true, true
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 || escaped {
		return nil, fmt.Errorf("the command has an unclosed quote or a trailing backslash")
	}
	if inWord {
		words = append(words, cur.String())
	}
	if len(words) == 0 {
		return nil, fmt.Errorf("the command is empty")
	}
	if len(words) > 256 {
		return nil, fmt.Errorf("the command has more than 256 words")
	}
	return words, nil
}

// checkCommand splits a command and refuses what only means something to
// a shell: operators, substitutions and variables, since commands run
// without one.
func checkCommand(s string) ([]string, error) {
	words, err := splitCommand(s)
	if err != nil {
		return nil, err
	}
	for _, w := range words {
		if slices.Contains(shellOperators, w) {
			return nil, errShellOperator
		}
	}
	if shellSyntax(s) {
		return nil, errShellOperator
	}
	return words, nil
}

// shellSyntax reports whether a command uses a shell's operators,
// substitutions or variables outside single quotes, where a shell would
// act on them.
func shellSyntax(s string) bool {
	var quote rune
	escaped := false
	runes := []rune(s)
	for i, r := range runes {
		switch {
		case escaped:
			escaped = false
		case quote == '\'':
			if r == '\'' {
				quote = 0
			}
		case r == '\\':
			escaped = true
		case r == '`':
			return true
		case r == '$' && i+1 < len(runes) && (runes[i+1] == '(' || runes[i+1] == '{' || runes[i+1] == '_' || unicode.IsLetter(runes[i+1])):
			return true
		case quote == '"':
			if r == '"' {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
		case strings.ContainsRune(";|&<>", r):
			return true
		}
	}
	return false
}

// discard is a redirection a command ends with that throws output away or
// sends one stream along with the other, such as >/dev/null or 2>&1. A
// stream's number is a word of its own, so a command written up against
// it, as in cmd2>&1, keeps it.
var discard = lazyregexp.New(`(?:\s+[12]>>?\s*/dev/null|\s+[12]>&[12]|\s*(?:>>?|&>>?|>&)\s*/dev/null)$`)

// withoutDiscards is a command without the redirections it ends with that
// throw its output away or send one stream along with the other, which
// only a shell acts on. Other redirections, such as to a log file, stay.
func withoutDiscards(s string) string {
	s = strings.TrimSpace(s)
	for {
		loc := discard.FindStringIndex(s)
		if loc == nil || loc[0] == 0 {
			return s
		}
		s = strings.TrimSpace(s[:loc[0]])
	}
}

// expand replaces the placeholders a preset's command uses.
func expand(words []string, values map[string]string) []string {
	out := make([]string, len(words))
	for i, w := range words {
		for k, v := range values {
			w = strings.ReplaceAll(w, "{"+k+"}", v)
		}
		out[i] = w
	}
	return out
}

// Schedules are written as crontab lines, @ shortcuts or systemd calendar
// events, and become timers.

var cronMacros = map[string][]string{
	"@yearly": {"*-01-01 00:00:00"}, "@annually": {"*-01-01 00:00:00"}, "@monthly": {"*-*-01 00:00:00"},
	"@weekly": {"Mon *-*-* 00:00:00"}, "@daily": {"*-*-* 00:00:00"}, "@midnight": {"*-*-* 00:00:00"},
	"@hourly": {"*-*-* *:00:00"},
}

var (
	monthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	dayNames   = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
	systemdDay = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
)

// calendarEvents turns a schedule into systemd calendar events.
func calendarEvents(when string) ([]string, error) {
	when = strings.TrimSpace(when)
	if ev, ok := cronMacros[strings.ToLower(when)]; ok {
		return ev, nil
	}
	if fields := strings.Fields(when); len(fields) == 5 && cronLike(fields) {
		return cronToCalendar(fields)
	}
	if !calendarLike(when) {
		return nil, fmt.Errorf("%q isn't five crontab fields, a shortcut such as @daily, or a systemd calendar event", when)
	}
	return []string{when}, nil
}

// cronLike reports whether five fields are a crontab line, which may use
// ranges with -.
func cronLike(fields []string) bool {
	for _, f := range fields {
		if strings.Contains(f, ":") {
			return false
		}
	}
	return true
}

// calendarShortcuts are the words systemd's OnCalendar takes alone.
var calendarShortcuts = []string{"minutely", "hourly", "daily", "weekly", "monthly", "quarterly", "semiannually", "yearly", "annually"}

var (
	weekdaysPattern = lazyregexp.New(`^(?i)(mon|tue|wed|thu|fri|sat|sun)[a-z]*((\.\.|,)(mon|tue|wed|thu|fri|sat|sun)[a-z]*)*$`)
	datePattern     = lazyregexp.New(`^[0-9*][0-9*,./~-]*$`)
	clockPattern    = lazyregexp.New(`^[0-9*][0-9*,./]*(:[0-9*][0-9*,./]*){1,2}$`)
)

// calendarLike accepts the forms of systemd's OnCalendar: a shortcut, or
// weekdays, a date and a time, each optional; systemd checks the values
// when the timer loads.
func calendarLike(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	if slices.Contains(calendarShortcuts, strings.ToLower(s)) {
		return true
	}
	parts := strings.Fields(s)
	if len(parts) > 0 && weekdaysPattern.MatchString(parts[0]) {
		parts = parts[1:]
	}
	switch len(parts) {
	case 0:
		return true
	case 1:
		return clockPattern.MatchString(parts[0]) || datePattern.MatchString(parts[0]) && strings.Contains(parts[0], "-")
	case 2:
		return datePattern.MatchString(parts[0]) && clockPattern.MatchString(parts[1])
	}
	return false
}

// cronToCalendar converts the five fields of a crontab line. When both the
// day of the month and the day of the week are restricted, cron runs on
// either, which takes two calendar events.
func cronToCalendar(f []string) ([]string, error) {
	minute, err := cronField(f[0], 0, 59, nil)
	if err != nil {
		return nil, fmt.Errorf("minute: %w", err)
	}
	hour, err := cronField(f[1], 0, 23, nil)
	if err != nil {
		return nil, fmt.Errorf("hour: %w", err)
	}
	dom, err := cronField(f[2], 1, 31, nil)
	if err != nil {
		return nil, fmt.Errorf("day of the month: %w", err)
	}
	month, err := cronField(f[3], 1, 12, monthNames)
	if err != nil {
		return nil, fmt.Errorf("month: %w", err)
	}
	dowList, err := cronDays(f[4])
	if err != nil {
		return nil, fmt.Errorf("day of the week: %w", err)
	}
	clock := hour + ":" + minute + ":00"
	date := "*-" + month + "-" + dom
	switch {
	case dowList == "":
		return []string{date + " " + clock}, nil
	case dom == "*":
		return []string{dowList + " *-" + month + "-* " + clock}, nil
	default:
		return []string{date + " " + clock, dowList + " *-" + month + "-* " + clock}, nil
	}
}

// cronField converts one numeric field: *, lists, ranges and steps.
func cronField(s string, lo, hi int, names []string) (string, error) {
	if s == "*" {
		return "*", nil
	}
	var parts []string
	for _, item := range strings.Split(s, ",") {
		rng, step, hasStep := strings.Cut(item, "/")
		stepN := 0
		if hasStep {
			n, err := strconv.Atoi(step)
			if err != nil || n <= 0 || n > hi {
				return "", fmt.Errorf("step %q", step)
			}
			stepN = n
		}
		var from, to int
		switch {
		case rng == "*":
			from, to = lo, hi
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			var err error
			if from, err = cronValue(a, lo, hi, names); err != nil {
				return "", err
			}
			if to, err = cronValue(b, lo, hi, names); err != nil {
				return "", err
			}
			if to < from {
				return "", fmt.Errorf("range %q runs backwards", rng)
			}
		default:
			n, err := cronValue(rng, lo, hi, names)
			if err != nil {
				return "", err
			}
			from, to = n, n
			if hasStep {
				to = hi
			}
		}
		switch {
		case stepN > 0 && rng == "*":
			parts = append(parts, fmt.Sprintf("%02d/%d", from, stepN))
		case stepN > 0:
			for v := from; v <= to; v += stepN {
				parts = append(parts, fmt.Sprintf("%02d", v))
			}
		case from == to:
			parts = append(parts, fmt.Sprintf("%02d", from))
		default:
			parts = append(parts, fmt.Sprintf("%02d..%02d", from, to))
		}
	}
	return strings.Join(parts, ","), nil
}

func cronValue(s string, lo, hi int, names []string) (int, error) {
	if i := slices.Index(names, strings.ToLower(s)); i >= 0 {
		return i + lo, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%q isn't between %d and %d", s, lo, hi)
	}
	return n, nil
}

// cronDays converts the day of the week, where 0 and 7 are Sunday, into
// systemd's day names; empty means any day.
func cronDays(s string) (string, error) {
	if s == "*" || s == "?" {
		return "", nil
	}
	seen := map[int]bool{}
	for _, item := range strings.Split(s, ",") {
		rng, step, hasStep := strings.Cut(item, "/")
		stepN := 1
		if hasStep {
			n, err := strconv.Atoi(step)
			if err != nil || n <= 0 || n > 7 {
				return "", fmt.Errorf("step %q", step)
			}
			stepN = n
		}
		from, to := 0, 6
		if rng != "*" {
			a, b, isRange := strings.Cut(rng, "-")
			var err error
			if from, err = dayValue(a); err != nil {
				return "", err
			}
			to = from
			if isRange {
				if to, err = dayValue(b); err != nil {
					return "", err
				}
				if b == "7" {
					to = 7
				}
			} else if hasStep {
				to = 6
			}
			if to < from {
				return "", fmt.Errorf("range %q runs backwards", rng)
			}
		}
		for d := from; d <= to; d += stepN {
			seen[d%7] = true
		}
	}
	var out []string
	for d := 0; d < 7; d++ {
		if seen[d] {
			out = append(out, systemdDay[d])
		}
	}
	return strings.Join(out, ","), nil
}

func dayValue(s string) (int, error) {
	if i := slices.Index(dayNames, strings.ToLower(s)); i >= 0 {
		return i, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 7 {
		return 0, fmt.Errorf("%q isn't a day of the week", s)
	}
	return n % 7, nil
}

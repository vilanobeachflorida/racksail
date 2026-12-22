package monitoring

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/help"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The kernel says in its log when it hits something it can't handle: an
// oops, where part of it crashed, a processor that stopped responding, or
// an error the processor or the memory reported themselves. Failing
// memory is a common cause of all three, and a server that logs them
// often freezes next, so monitoring warns of them. They are read from
// every boot the journal kept, since a server that froze is restarted
// before anyone looks, and the warning holds until no new error came for
// the days the settings give, or until someone dismisses it.

// Kinds of kernel errors.
const (
	kernelOops     = "oops"
	kernelLockup   = "lockup"
	kernelHardware = "hardware"
)

// memoryTestDocs is where the documentation says how to test a server's
// memory.
const memoryTestDocs = help.Base + "modules/monitoring/#test-the-memory"

// kernelPattern is how the kernel words one kind of error. Every pattern
// is anchored at the start of the line, where the kernel's own text
// begins, so a line that only mentions such words, as when a program's
// name is quoted, doesn't count.
type kernelPattern struct {
	kind string
	re   *lazyregexp.Regexp
}

// kernelPatterns are tried in order, the more particular first: a soft
// lockup is a BUG: line too.
var kernelPatterns = []kernelPattern{
	// watchdog: BUG: soft lockup - CPU#3 stuck for 23s! [kworker/3:1:212]
	// watchdog: Watchdog detected hard LOCKUP on cpu 5
	// BUG: workqueue lockup - pool cpus=1 node=0 flags=0x0 nice=0 stuck for 31s!
	// rcu: INFO: rcu_preempt self-detected stall on CPU
	{kernelLockup, lazyregexp.New(`^(?:watchdog: )?BUG: soft lockup - CPU#\d+ stuck for \d+s!`)},
	{kernelLockup, lazyregexp.New(`^(?:NMI )?watchdog: Watchdog detected hard LOCKUP on cpu \d+`)},
	{kernelLockup, lazyregexp.New(`^BUG: workqueue lockup - `)},
	{kernelLockup, lazyregexp.New(`^(?:rcu: )?INFO: rcu_\w+ (?:self-)?detected (?:expedited )?stalls? on CPU`)},
	{kernelLockup, lazyregexp.New(`^Kernel panic - not syncing: (?:Hard LOCKUP|softlockup)`)},
	// mce: [Hardware Error]: CPU 2: Machine Check: 0 Bank 8: cc00008000010090
	// [Hardware Error]: Corrected error, no action required.
	// {1}[Hardware Error]: Hardware error from APEI Generic Hardware Error Source: 0
	// EDAC MC0: 1 CE memory read error on CPU_SrcID#0_Ha#0_Chan#1_DIMM#0 (...)
	// Memory failure: 0x2b8e41: recovery action for dirty LRU page: Recovered
	{kernelHardware, lazyregexp.New(`^(?:\{\d+\})?(?:mce: )?\[Hardware Error\]: `)},
	{kernelHardware, lazyregexp.New(`^EDAC MC\d+: \d+ [CU]E `)},
	{kernelHardware, lazyregexp.New(`^mce: (?:Uncorrected hardware memory error|Memory error not recovered)`)},
	{kernelHardware, lazyregexp.New(`^Memory failure: 0x[0-9a-f]+: `)},
	{kernelHardware, lazyregexp.New(`^SError Interrupt on CPU\d+`)},
	{kernelHardware, lazyregexp.New(`^Kernel panic - not syncing: (?:Fatal )?[Mm]achine check`)},
	// BUG: unable to handle page fault for address: ffff9e3b4c2d1000
	// Oops: general protection fault, probably for non-canonical address 0xdead4ead00000000: 0000 [#1] PREEMPT SMP NOPTI
	// Oops: 0002 [#2] PREEMPT SMP PTI
	// kernel BUG at mm/slub.c:432!
	// Internal error: Oops: 0000000096000004 [#1] PREEMPT SMP
	// Unable to handle kernel NULL pointer dereference at virtual address 0000000000000010
	{kernelOops, lazyregexp.New(`^BUG: `)},
	{kernelOops, lazyregexp.New(`^kernel BUG at \S+:\d+!`)},
	{kernelOops, lazyregexp.New(`^(?:Oops|Internal error|general protection fault|invalid opcode|stack segment|double fault|divide error)\b.*?: [0-9a-f]{4,16} \[#\d+\]`)},
	{kernelOops, lazyregexp.New(`^Unable to handle kernel .* at virtual address `)},
	{kernelOops, lazyregexp.New(`^Kernel panic - not syncing: `)},
}

var (
	// kernelCorrected is what the hardware says of an error it corrected.
	kernelCorrected = lazyregexp.New(`^EDAC MC\d+: \d+ CE |\[Hardware Error\]: (?:Corrected error|event severity: corrected|Machine check events logged)`)
	// kernelUncorrected is what it says of one it couldn't.
	kernelUncorrected = lazyregexp.New(`(?i)uncorrect|fatal|recoverable|machine check exception|^EDAC MC\d+: \d+ UE `)
)

// kernelLine is a line of the kernel's log that reports an error.
type kernelLine struct {
	At      time.Time
	Kind    string
	Message string
}

// kernelKind says which kind of error a line of the kernel's log reports,
// if any.
func kernelKind(message string) (string, bool) {
	for _, p := range kernelPatterns {
		if p.re.MatchString(message) {
			return p.kind, true
		}
	}
	return "", false
}

// kernelBurst is how long after the first line of an error its other
// lines may come: an oops or a machine check prints all of its own at
// once, so they count as one error.
const kernelBurst = 10 * time.Second

// kernelError is one error, with the lines the kernel reported it in.
type kernelError struct {
	At   time.Time
	Kind string
	// Corrected says the hardware corrected it.
	Corrected bool
	// Line is the first line the kernel reported it in.
	Line string
}

// groupKernelLines makes errors of lines in time order: what came within
// kernelBurst of an error's first line is part of it. An error that
// reports hardware is a hardware error, as what the hardware reports is
// the likelier cause, then one with an oops is an oops.
func groupKernelLines(lines []kernelLine) []kernelError {
	var out []kernelError
	var kinds map[string]bool
	var corrected, uncorrected bool
	flush := func() {
		if len(out) == 0 {
			return
		}
		e := &out[len(out)-1]
		switch {
		case kinds[kernelHardware]:
			e.Kind = kernelHardware
			e.Corrected = corrected && !uncorrected && !kinds[kernelOops] && !kinds[kernelLockup]
		case kinds[kernelOops]:
			e.Kind = kernelOops
		default:
			e.Kind = kernelLockup
		}
	}
	for _, l := range lines {
		if len(out) == 0 || l.At.Sub(out[len(out)-1].At) > kernelBurst {
			flush()
			out = append(out, kernelError{At: l.At, Line: l.Message})
			kinds, corrected, uncorrected = map[string]bool{}, false, false
		}
		kinds[l.Kind] = true
		if l.Kind == kernelHardware {
			corrected = corrected || kernelCorrected.MatchString(l.Message)
			uncorrected = uncorrected || kernelUncorrected.MatchString(l.Message)
		}
	}
	flush()
	return out
}

// readKernelLines reads the lines of the kernel's log since a time that
// report errors, oldest first. The kernel reports errors as warnings or
// worse, except that it notes machine checks it logged as information, so
// those are looked for by their words. Each read takes the newest lines
// up to the journal's limit, which is enough to tell; what is older than
// that is left out of the count.
func (w *warner) readKernelLines(ctx context.Context, since time.Time) ([]kernelLine, error) {
	svc := w.m.services()
	warning := system.PriorityWarning
	queries := []system.JournalQuery{
		{Kernel: true, Since: since, Priority: &warning, Limit: system.MaxJournalLimit, Newest: true},
		{Kernel: true, Since: since, Grep: "[Hardware Error]", Limit: system.MaxJournalLimit, Newest: true},
	}
	seen := map[string]bool{}
	var out []kernelLine
	for _, q := range queries {
		page, err := agent.ReadJournal.Call(ctx, svc.Agent, agent.ReadJournalInput{Query: q}, agent.CallOptions{})
		if err != nil {
			return nil, err
		}
		for _, e := range slices.Backward(page.Entries) {
			// Only the kernel's own lines count, whatever else an answer
			// holds.
			if e.Identifier != "kernel" || seen[e.Cursor] {
				continue
			}
			seen[e.Cursor] = true
			if kind, ok := kernelKind(e.Message); ok {
				out = append(out, kernelLine{At: e.Time, Kind: kind, Message: e.Message})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b kernelLine) int { return a.At.Compare(b.At) })
	return out, nil
}

// kernelErrors warns of the errors the kernel reported over the days the
// settings give, and since the warning was last dismissed.
func (w *warner) kernelErrors(ctx context.Context, ds *dataStore, s settingsOf, now time.Time) ([]Warning, error) {
	since := now.Add(-time.Duration(s.kernelDays()) * 24 * time.Hour)
	prev, _, err := warningOf(ctx, ds.db, WarnKernelError)
	if err != nil {
		return nil, kindError{WarnKernelError, err}
	}
	dismissed := prev.Dismissed
	if dismissed != nil && !dismissed.After(since) {
		// What came before the days counted is left out anyway.
		dismissed = nil
	}
	if dismissed != nil {
		since = *dismissed
	}
	lines, err := w.readKernelLines(ctx, since)
	if err != nil {
		return nil, kindError{WarnKernelError, err}
	}
	if dismissed != nil {
		lines = slices.DeleteFunc(lines, func(l kernelLine) bool { return !l.At.After(*dismissed) })
	}
	errs := groupKernelLines(lines)
	if len(errs) == 0 {
		return nil, nil
	}
	x := kernelWarning(errs)
	x.Dismissed = dismissed
	return []Warning{x}, nil
}

// kernelWarning is the warning of the errors the kernel reported, oldest
// first.
func kernelWarning(errs []kernelError) Warning {
	counts := map[string]int{}
	corrected := 0
	for _, e := range errs {
		counts[e.Kind]++
		if e.Corrected {
			corrected++
		}
	}
	first, latest := errs[0], errs[len(errs)-1]
	n := len(errs)
	severity := events.SeverityError
	if corrected == n {
		// Errors the hardware corrected don't stop anything yet.
		severity = events.SeverityWarning
	}
	var what []string
	if c := counts[kernelOops]; c > 0 {
		what = append(what, "part of the kernel crashed "+times(c))
	}
	if c := counts[kernelLockup]; c > 0 {
		what = append(what, "a processor stopped responding "+times(c))
	}
	switch c := counts[kernelHardware]; {
	case c == 0:
	case corrected == c:
		what = append(what, "the processor or the memory corrected "+plural(c, "error"))
	default:
		what = append(what, "the processor or the memory reported "+plural(c, "hardware error"))
	}
	summary := strings.Join(what, ", and ")
	summary = strings.ToUpper(summary[:1]) + summary[1:] + "."
	line := clipLine(latest.Line)
	when := fmt.Sprintf("It happened on %s, and the kernel logged “%s”.", kernelTime(latest.At), line)
	title := "The kernel reported an error that can mean failing hardware"
	if n > 1 {
		when = fmt.Sprintf("The first was on %s and the latest on %s, when the kernel logged “%s”.", kernelTime(first.At), kernelTime(latest.At), line)
		title = fmt.Sprintf("The kernel reported %d errors that can mean failing hardware", n)
	}
	return Warning{
		ID: WarnKernelError, Kind: WarnKernelError, Scope: store.ServerScope(), Severity: severity,
		Title: title,
		Message: summary + " " + when + " Failing memory is a common cause, and a server with such errors often freezes next. " +
			"Test the memory to find out: " + memoryTestDocs,
		Values: map[string]float64{
			"errors": float64(n), "oopses": float64(counts[kernelOops]), "lockups": float64(counts[kernelLockup]),
			"hardware": float64(counts[kernelHardware]), "corrected": float64(corrected),
		},
		Kernel: &KernelErrors{First: first.At, Latest: latest.At, Line: line},
	}
}

// times says how often something happened.
func times(n int) string {
	switch n {
	case 1:
		return "once"
	case 2:
		return "twice"
	}
	return fmt.Sprintf("%d times", n)
}

// kernelTime says when the kernel reported an error.
func kernelTime(t time.Time) string { return t.UTC().Format("2 January at 15:04 UTC") }

// maxKernelLine is the most of a kernel line a warning quotes.
const maxKernelLine = 200

// clipLine shortens a line of the kernel's log for a warning.
func clipLine(s string) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, "�"))
	if r := []rune(s); len(r) > maxKernelLine {
		return string(r[:maxKernelLine-1]) + "…"
	}
	return s
}

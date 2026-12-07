package automations

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// A schedule is five cron fields (minute, hour, day of the month, month,
// day of the week), a shortcut such as @daily, or @every and a duration of
// at least a minute. Like cron, when both days are restricted either one
// matching is enough.

// schedule says when a trigger fires.
type schedule struct {
	every time.Duration
	// The cron fields, as sets of allowed values.
	minute, hour, dom, month, dow [64]bool
	domAny, dowAny                bool
	// wild is a minute or an hour field that starts with *, as */15 or the
	// hour of @hourly: such a schedule fires through an hour the clock goes
	// back over as through any other, and one at fixed times doesn't fire
	// again in it, as cron has it.
	wild bool
}

var shortcuts = map[string]string{
	"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *", "@weekly": "0 0 * * 0",
	"@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *",
}

var monthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
var dayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// parseSchedule reads a schedule.
func parseSchedule(s string) (*schedule, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return nil, errors.New("give five cron fields, such as 0 3 * * *, a shortcut such as @daily, or @every 15m")
	}
	if rest, ok := strings.CutPrefix(s, "@every "); ok {
		d, err := parseDuration(strings.TrimSpace(rest))
		if err != nil {
			return nil, err
		}
		if d < time.Minute {
			return nil, errors.New("@every runs at most once a minute")
		}
		return &schedule{every: d}, nil
	}
	if full, ok := shortcuts[s]; ok {
		s = full
	}
	f := strings.Fields(s)
	if len(f) != 5 {
		return nil, fmt.Errorf("%q isn't five cron fields, a shortcut such as @daily, or @every 15m", s)
	}
	// ? stands for * in any field, as parseField reads it.
	starred := func(field string) bool { return strings.HasPrefix(field, "*") || strings.HasPrefix(field, "?") }
	sc := &schedule{
		domAny: f[2] == "*" || f[2] == "?", dowAny: f[4] == "*" || f[4] == "?",
		wild: starred(f[0]) || starred(f[1]),
	}
	for i, spec := range []struct {
		field  *[64]bool
		lo, hi int
		names  []string
		what   string
	}{
		{&sc.minute, 0, 59, nil, "minute"}, {&sc.hour, 0, 23, nil, "hour"}, {&sc.dom, 1, 31, nil, "day of the month"},
		{&sc.month, 1, 12, monthNames, "month"}, {&sc.dow, 0, 7, dayNames, "day of the week"},
	} {
		if err := parseField(f[i], spec.lo, spec.hi, spec.names, spec.field); err != nil {
			return nil, fmt.Errorf("the %s field %q: %s", spec.what, f[i], err)
		}
	}
	// Sunday is 0 or 7.
	if sc.dow[7] {
		sc.dow[0] = true
	}
	return sc, nil
}

// parseField reads one cron field: *, values, ranges, lists and steps.
func parseField(s string, lo, hi int, names []string, out *[64]bool) error {
	for part := range strings.SplitSeq(s, ",") {
		step := 1
		if base, st, ok := strings.Cut(part, "/"); ok {
			n, err := strconv.Atoi(st)
			if err != nil || n < 1 {
				return errors.New("a step is a whole number from 1")
			}
			// A step past the field's range picks only its first value,
			// and capping it keeps the loop below from overflowing.
			step, part = min(n, hi-lo+1), base
		}
		from, to := lo, hi
		switch {
		case part == "*" || part == "?":
		case strings.Contains(part, "-"):
			a, b, _ := strings.Cut(part, "-")
			var err error
			if from, err = fieldValue(a, lo, hi, names); err != nil {
				return err
			}
			if to, err = fieldValue(b, lo, hi, names); err != nil {
				return err
			}
			if to < from {
				return errors.New("a range goes from the lower value to the higher")
			}
		default:
			v, err := fieldValue(part, lo, hi, names)
			if err != nil {
				return err
			}
			from = v
			if step == 1 {
				to = v
			}
		}
		for v := from; v <= to; v += step {
			out[v] = true
		}
	}
	return nil
}

func fieldValue(s string, lo, hi int, names []string) (int, error) {
	for i, n := range names {
		if s == n {
			return i + lo, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < lo || v > hi {
		return 0, fmt.Errorf("use values from %d to %d", lo, hi)
	}
	return v, nil
}

// next is the first time after from the schedule fires, in loc.
func (s *schedule) next(from time.Time, loc *time.Location) time.Time {
	if s.every > 0 {
		return from.Add(s.every).Truncate(time.Minute)
	}
	if loc == nil {
		loc = time.UTC
	}
	t := from.In(loc).Truncate(time.Minute).Add(time.Minute)
	// Five years of minutes is more than any valid schedule needs; a
	// schedule such as 30 February never fires.
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		if !s.month[int(t.Month())] {
			t = forward(t, time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc))
			continue
		}
		if !s.dayMatches(t) {
			t = forward(t, time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc))
			continue
		}
		if !s.hour[t.Hour()] {
			t = forward(t, time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc))
			continue
		}
		if !s.minute[t.Minute()] {
			t = t.Add(time.Minute)
			continue
		}
		// On the night the clock goes back, the times it goes back over
		// come twice; a fixed time fires the first time round only.
		if !s.wild && repeated(t) {
			t = t.Add(time.Minute)
			continue
		}
		return t.UTC()
	}
	return time.Time{}
}

// repeated reports whether the clock showed t's time already, before it
// went back over it: t falls within as long after a change of offset as
// the clock went back by.
func repeated(t time.Time) bool {
	start, _ := t.ZoneBounds()
	if start.IsZero() {
		return false
	}
	_, now := t.Zone()
	_, before := start.Add(-time.Second).Zone()
	return before > now && t.Sub(start) < time.Duration(before-now)*time.Second
}

// forward moves the search on to want, or to the next whole hour when a
// clock change puts want at or before t: the hour a clock skips doesn't
// exist, and time.Date answers for it with the hour before.
func forward(t, want time.Time) time.Time {
	if want.After(t) {
		return want
	}
	return t.Add(time.Duration(60-t.Minute()) * time.Minute)
}

func (s *schedule) dayMatches(t time.Time) bool {
	dom, dow := s.dom[t.Day()], s.dow[int(t.Weekday())]
	switch {
	case s.domAny && s.dowAny:
		return true
	case s.domAny:
		return dow
	case s.dowAny:
		return dom
	}
	return dom || dow
}

// parseDuration reads a duration such as 90s, 15m, 2h or 1d.
func parseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 || n > 365 {
			return 0, fmt.Errorf("%q isn't a duration such as 30s, 15m, 2h or 1d", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%q isn't a duration such as 30s, 15m, 2h or 1d", s)
	}
	if d > 365*24*time.Hour {
		return 0, errors.New("a wait is a year at most")
	}
	return d, nil
}

// scheduleNext is when a schedule trigger next fires after from.
func scheduleNext(t Trigger, from time.Time) (time.Time, error) {
	sc, err := parseSchedule(t.Schedule)
	if err != nil {
		return time.Time{}, err
	}
	loc := time.UTC
	if t.Timezone != "" {
		if l, err := time.LoadLocation(t.Timezone); err == nil {
			loc = l
		}
	}
	return sc.next(from, loc), nil
}

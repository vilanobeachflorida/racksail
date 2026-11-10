package monitoring

import (
	"math"
	"time"
)

// trend is a straight line fitted to values over time by least squares.
type trend struct {
	// Slope is how much the value grows a second.
	Slope float64
	// Intercept is the value at Origin.
	Intercept float64
	Origin    time.Time
	// R2 is how well the line fits, from 0 (not at all) to 1.
	R2 float64
	N  int
}

// fitTrend fits a line to values; ok is false with fewer than three of
// them or when they all fall at one time.
func fitTrend(values []TimedValue) (trend, bool) {
	n := len(values)
	if n < 3 {
		return trend{}, false
	}
	origin := values[0].T
	var sx, sy, sxx, sxy float64
	for _, v := range values {
		x := v.T.Sub(origin).Seconds()
		sx += x
		sy += v.V
		sxx += x * x
		sxy += x * v.V
	}
	fn := float64(n)
	den := fn*sxx - sx*sx
	if den == 0 {
		return trend{}, false
	}
	slope := (fn*sxy - sx*sy) / den
	intercept := (sy - slope*sx) / fn
	mean := sy / fn
	var ssTot, ssRes float64
	for _, v := range values {
		x := v.T.Sub(origin).Seconds()
		fit := intercept + slope*x
		ssTot += (v.V - mean) * (v.V - mean)
		ssRes += (v.V - fit) * (v.V - fit)
	}
	r2 := 1.0
	if ssTot > 0 {
		r2 = math.Max(0, 1-ssRes/ssTot)
	}
	return trend{Slope: slope, Intercept: intercept, Origin: origin, R2: r2, N: n}, true
}

// at is the line's value at a time.
func (t trend) at(when time.Time) float64 {
	return t.Intercept + t.Slope*when.Sub(t.Origin).Seconds()
}

// reaches says when the line reaches a value, if it is rising towards it.
func (t trend) reaches(value float64, now time.Time) (time.Time, bool) {
	if t.Slope <= 0 {
		return time.Time{}, false
	}
	cur := t.at(now)
	if cur >= value {
		return now, true
	}
	secs := (value - cur) / t.Slope
	if secs > 10*365*24*3600 {
		return time.Time{}, false
	}
	return now.Add(time.Duration(secs * float64(time.Second))), true
}

// forecastFull forecasts when a filesystem fills up from how its use
// grew: the line has to rise and fit well, over at least six hours.
func forecastFull(history []TimedValue, capacity float64, now time.Time) (*Forecast, bool) {
	if len(history) < 6 || capacity <= 0 || history[len(history)-1].T.Sub(history[0].T) < 6*time.Hour {
		return nil, false
	}
	t, ok := fitTrend(history)
	if !ok || t.Slope <= 0 || t.R2 < 0.6 {
		return nil, false
	}
	at, ok := t.reaches(capacity, now)
	if !ok {
		return nil, false
	}
	return &Forecast{
		FullAt: at.UTC().Truncate(time.Minute), Days: math.Round(at.Sub(now).Hours()/24*10) / 10,
		PerDay: t.Slope * 86400, Confidence: math.Round(t.R2*100) / 100,
	}, true
}

// creeping reports whether memory kept growing over a day: a rise that
// fits a line well and adds at least a quarter, and 64 MB.
func creeping(history []TimedValue) (from, to float64, ok bool) {
	if len(history) < 12 || history[len(history)-1].T.Sub(history[0].T) < 12*time.Hour {
		return 0, 0, false
	}
	t, fit := fitTrend(history)
	if !fit || t.Slope <= 0 || t.R2 < 0.85 {
		return 0, 0, false
	}
	from, to = t.at(history[0].T), t.at(history[len(history)-1].T)
	grew := to - from
	return from, to, grew >= 64<<20 && grew >= from/4
}

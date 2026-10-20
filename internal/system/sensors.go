package system

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

// SensorType says what a hardware sensor measures.
type SensorType string

// The sensor types lm-sensors reports.
const (
	SensorTemperature SensorType = "temperature"
	SensorFan         SensorType = "fan"
	SensorVoltage     SensorType = "voltage"
	SensorPower       SensorType = "power"
	SensorCurrent     SensorType = "current"
	SensorEnergy      SensorType = "energy"
	SensorHumidity    SensorType = "humidity"
)

// SensorReading is one reading of a hardware sensor. Units are degrees
// Celsius, RPM, volts, watts, amperes, joules and percent.
type SensorReading struct {
	// Chip is the chip the sensor belongs to, such as coretemp-isa-0000.
	Chip string `json:"chip"`
	// Adapter is the bus the chip sits on, such as ISA adapter.
	Adapter string `json:"adapter,omitempty"`
	// Label is the sensor's name on its chip, such as Package id 0.
	Label string     `json:"label"`
	Type  SensorType `json:"type"`
	Value float64    `json:"value"`
	// Min, Max and Critical are the limits the chip reports, when it does.
	Min      *float64 `json:"min,omitempty"`
	Max      *float64 `json:"max,omitempty"`
	Critical *float64 `json:"critical,omitempty"`
	// Alarm says the chip itself flags the reading.
	Alarm bool `json:"alarm,omitempty"`
}

// sensorPrefixes map lm-sensors' subfeature prefixes to types. Longer
// prefixes come first so "in" doesn't match "intrusion".
var sensorPrefixes = []struct {
	prefix string
	typ    SensorType
}{
	{"humidity", SensorHumidity},
	{"energy", SensorEnergy},
	{"power", SensorPower},
	{"temp", SensorTemperature},
	{"curr", SensorCurrent},
	{"fan", SensorFan},
	{"in", SensorVoltage},
}

// ParseSensorsJSON reads the output of sensors -j. Features without a
// current value, and intrusion and beep switches, are left out. Readings
// are sorted by chip and label.
func ParseSensorsJSON(data []byte) ([]SensorReading, error) {
	var chips map[string]map[string]json.RawMessage
	if err := json.Unmarshal(data, &chips); err != nil {
		return nil, fmt.Errorf("read sensors output: %w", err)
	}
	var out []SensorReading
	for chip, features := range chips {
		if chip == "" {
			continue
		}
		var adapter string
		if raw, ok := features["Adapter"]; ok {
			_ = json.Unmarshal(raw, &adapter)
		}
		for label, raw := range features {
			if label == "Adapter" || label == "" {
				continue
			}
			var subs map[string]json.RawMessage
			if json.Unmarshal(raw, &subs) != nil {
				continue
			}
			if r, ok := sensorReading(subs); ok {
				r.Chip, r.Adapter, r.Label = chip, adapter, label
				out = append(out, r)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Chip != out[j].Chip {
			return out[i].Chip < out[j].Chip
		}
		return out[i].Label < out[j].Label
	})
	return out, nil
}

func sensorReading(subs map[string]json.RawMessage) (SensorReading, bool) {
	var r SensorReading
	var have bool
	var average *float64
	for name, raw := range subs {
		var v float64
		if json.Unmarshal(raw, &v) != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		typ, field, ok := splitSubfeature(name)
		if !ok {
			continue
		}
		if r.Type == "" {
			r.Type = typ
		} else if r.Type != typ {
			continue
		}
		val := v
		switch field {
		case "input":
			r.Value, have = v, true
		case "average":
			average = &val
		case "min":
			r.Min = &val
		case "max":
			r.Max = &val
		case "crit":
			r.Critical = &val
		case "alarm", "crit_alarm", "max_alarm", "min_alarm", "fault":
			if v != 0 {
				r.Alarm = true
			}
		}
	}
	if !have && average != nil {
		r.Value, have = *average, true
	}
	return r, have && r.Type != ""
}

// splitSubfeature splits a name such as temp1_crit_alarm into its type and
// the field after the number, crit_alarm.
func splitSubfeature(name string) (SensorType, string, bool) {
	for _, p := range sensorPrefixes {
		rest, ok := strings.CutPrefix(name, p.prefix)
		if !ok {
			continue
		}
		digits := len(rest) - len(strings.TrimLeft(rest, "0123456789"))
		if digits == 0 || len(rest) <= digits+1 || rest[digits] != '_' {
			return "", "", false
		}
		return p.typ, rest[digits+1:], true
	}
	return "", "", false
}

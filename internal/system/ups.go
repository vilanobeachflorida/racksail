package system

import (
	"bufio"
	"bytes"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// UPSStatus is what NUT's upsc reports about a UPS.
type UPSStatus struct {
	// Flags are the words of ups.status, such as OL, OB, LB and CHRG.
	Flags        []string `json:"flags,omitempty"`
	Manufacturer string   `json:"manufacturer,omitempty"`
	Model        string   `json:"model,omitempty"`
	Serial       string   `json:"serial,omitempty"`
	// BatteryCharge is in percent.
	BatteryCharge *float64 `json:"batteryCharge,omitempty"`
	// BatteryRuntime is the estimated runtime on battery, in seconds.
	BatteryRuntime *int `json:"batteryRuntime,omitempty"`
	// Load is in percent of the UPS's capacity.
	Load          *float64 `json:"load,omitempty"`
	InputVoltage  *float64 `json:"inputVoltage,omitempty"`
	OutputVoltage *float64 `json:"outputVoltage,omitempty"`
	// NominalPower is the UPS's rated real power, in watts.
	NominalPower *float64 `json:"nominalPower,omitempty"`
	// Variables holds every variable upsc printed, by name.
	Variables map[string]string `json:"variables,omitempty"`
}

// Has reports whether ups.status carries a flag.
func (s UPSStatus) Has(flag string) bool { return slices.Contains(s.Flags, flag) }

// OnBattery reports whether the UPS runs on its battery.
func (s UPSStatus) OnBattery() bool { return s.Has("OB") }

// LowBattery reports whether the battery is low, the point at which NUT
// shuts the server down.
func (s UPSStatus) LowBattery() bool { return s.Has("LB") }

var upsVariable = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

// ParseUPSC reads the output of upsc for one UPS: one "name: value" line
// per variable.
func ParseUPSC(data []byte) (UPSStatus, error) {
	st := UPSStatus{Variables: map[string]string{}}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ": ")
		if !ok {
			name, ok = strings.CutSuffix(line, ":")
		}
		if !ok || !upsVariable.MatchString(name) {
			return UPSStatus{}, fmt.Errorf("upsc line %d is not a variable: %q", n, line)
		}
		st.Variables[name] = value
	}
	if err := sc.Err(); err != nil {
		return UPSStatus{}, fmt.Errorf("read upsc output: %w", err)
	}
	if len(st.Variables) == 0 {
		return UPSStatus{}, fmt.Errorf("upsc printed no variables")
	}
	st.Flags = strings.Fields(st.Variables["ups.status"])
	st.Manufacturer = firstOf(st.Variables, "device.mfr", "ups.mfr")
	st.Model = firstOf(st.Variables, "device.model", "ups.model")
	st.Serial = firstOf(st.Variables, "device.serial", "ups.serial")
	st.BatteryCharge = upsNumber(st.Variables["battery.charge"])
	if rt := upsNumber(st.Variables["battery.runtime"]); rt != nil && *rt >= 0 && *rt < math.MaxInt32 {
		v := int(*rt)
		st.BatteryRuntime = &v
	}
	st.Load = upsNumber(st.Variables["ups.load"])
	st.InputVoltage = upsNumber(st.Variables["input.voltage"])
	st.OutputVoltage = upsNumber(st.Variables["output.voltage"])
	st.NominalPower = upsNumber(st.Variables["ups.realpower.nominal"])
	return st, nil
}

func firstOf(vars map[string]string, names ...string) string {
	for _, n := range names {
		if v := vars[n]; v != "" {
			return v
		}
	}
	return ""
}

func upsNumber(s string) *float64 {
	if s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

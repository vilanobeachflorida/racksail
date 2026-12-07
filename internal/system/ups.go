package system

import (
	"bufio"
	"bytes"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// UPSStatus is what NUT's upsc reports about a UPS.
type UPSStatus struct {
	Flags          []string          `json:"flags,omitempty" doc:"The words of ups.status, such as OL on line power, OB on battery, LB low battery and CHRG charging" example:"[\"OL\"]"`
	Manufacturer   string            `json:"manufacturer,omitempty" doc:"Who made the UPS" example:"American Power Conversion"`
	Model          string            `json:"model,omitempty" doc:"The UPS's model" example:"Back-UPS RS 1500G"`
	Serial         string            `json:"serial,omitempty" doc:"The UPS's serial number"`
	BatteryCharge  *float64          `json:"batteryCharge,omitempty" doc:"The battery's charge, in percent" example:"100"`
	BatteryRuntime *int              `json:"batteryRuntime,omitempty" doc:"How long the battery would last at the present load, in seconds" example:"2460"`
	Load           *float64          `json:"load,omitempty" doc:"The load, in percent of what the UPS can power" example:"18"`
	InputVoltage   *float64          `json:"inputVoltage,omitempty" doc:"The voltage coming in from the wall, in volts" example:"230"`
	OutputVoltage  *float64          `json:"outputVoltage,omitempty" doc:"The voltage the UPS gives the machines it powers, in volts" example:"230"`
	NominalPower   *float64          `json:"nominalPower,omitempty" doc:"The real power the UPS is rated for, in watts" example:"865"`
	Variables      map[string]string `json:"variables,omitempty" doc:"Every variable upsc printed, by name, such as battery.voltage"`
}

// Has reports whether ups.status carries a flag.
func (s UPSStatus) Has(flag string) bool { return slices.Contains(s.Flags, flag) }

// OnBattery reports whether the UPS runs on its battery.
func (s UPSStatus) OnBattery() bool { return s.Has("OB") }

// LowBattery reports whether the battery is low, the point at which NUT
// shuts the server down.
func (s UPSStatus) LowBattery() bool { return s.Has("LB") }

var upsVariable = lazyregexp.New(`^[a-z0-9][a-z0-9._-]{0,127}$`)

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

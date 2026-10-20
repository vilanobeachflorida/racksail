package system

import (
	"testing"
)

const upscSample = `battery.charge: 87
battery.charge.low: 10
battery.runtime: 2850
battery.type: PbAc
device.mfr: American Power Conversion
device.model: Back-UPS ES 700G
device.serial: 5B1234X56789
input.voltage: 230.0
ups.load: 12
ups.realpower.nominal: 405
ups.status: OB DISCHRG LB
ups.beeper.status:
`

func TestParseUPSC(t *testing.T) {
	st, err := ParseUPSC([]byte(upscSample))
	if err != nil {
		t.Fatal(err)
	}
	if !st.OnBattery() || !st.LowBattery() || st.Has("OL") {
		t.Errorf("flags = %v", st.Flags)
	}
	if st.Manufacturer != "American Power Conversion" || st.Model != "Back-UPS ES 700G" || st.Serial != "5B1234X56789" {
		t.Errorf("device = %q %q %q", st.Manufacturer, st.Model, st.Serial)
	}
	if st.BatteryCharge == nil || *st.BatteryCharge != 87 {
		t.Errorf("charge = %v", st.BatteryCharge)
	}
	if st.BatteryRuntime == nil || *st.BatteryRuntime != 2850 {
		t.Errorf("runtime = %v", st.BatteryRuntime)
	}
	if st.Load == nil || *st.Load != 12 || st.InputVoltage == nil || *st.InputVoltage != 230 {
		t.Errorf("load %v, input voltage %v", st.Load, st.InputVoltage)
	}
	if st.OutputVoltage != nil {
		t.Errorf("output voltage = %v, want none", *st.OutputVoltage)
	}
	if st.NominalPower == nil || *st.NominalPower != 405 {
		t.Errorf("nominal power = %v", st.NominalPower)
	}
	if v, ok := st.Variables["ups.beeper.status"]; !ok || v != "" {
		t.Errorf("empty variable = %q, %v", v, ok)
	}
}

func TestParseUPSCRejects(t *testing.T) {
	for _, bad := range []string{"", "\n\n", "Init SSL without certificate database\nbattery.charge: 100", "Error: Data stale"} {
		if st, err := ParseUPSC([]byte(bad)); err == nil {
			t.Errorf("ParseUPSC(%q) = %+v", bad, st)
		}
	}
	st, err := ParseUPSC([]byte("battery.charge: lots\nbattery.runtime: -5\n"))
	if err != nil {
		t.Fatal(err)
	}
	if st.BatteryCharge != nil || st.BatteryRuntime != nil {
		t.Errorf("unreadable numbers gave %v, %v", st.BatteryCharge, st.BatteryRuntime)
	}
}

func FuzzParseUPSC(f *testing.F) {
	f.Add([]byte(upscSample))
	f.Add([]byte("ups.status: OL\r\nbattery.charge: NaN\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		st, err := ParseUPSC(data)
		if err != nil {
			return
		}
		if len(st.Variables) == 0 {
			t.Fatal("parsed without variables")
		}
		if st.BatteryRuntime != nil && *st.BatteryRuntime < 0 {
			t.Fatalf("negative runtime %d", *st.BatteryRuntime)
		}
	})
}

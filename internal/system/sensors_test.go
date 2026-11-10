package system

import (
	"testing"
)

const sensorsSample = `{
   "coretemp-isa-0000":{
      "Adapter": "ISA adapter",
      "Package id 0":{
         "temp1_input": 45.000,
         "temp1_max": 80.000,
         "temp1_crit": 100.000,
         "temp1_crit_alarm": 0.000
      },
      "Core 0":{
         "temp2_input": 43.500,
         "temp2_max": 80.000,
         "temp2_crit": 100.000,
         "temp2_crit_alarm": 1.000
      }
   },
   "nct6798-isa-0290":{
      "Adapter": "ISA adapter",
      "in0":{ "in0_input": 1.024, "in0_min": 0.000, "in0_max": 1.744, "in0_alarm": 0.000 },
      "fan2":{ "fan2_input": 1185.000, "fan2_min": 0.000, "fan2_alarm": 0.000 },
      "intrusion0":{ "intrusion0_alarm": 1.000 },
      "beep_enable":{ "beep_enable": 0.000 }
   },
   "power_meter-acpi-0":{
      "Adapter": "ACPI interface",
      "power1":{ "power1_average": 112.000, "power1_average_interval": 1.000 }
   }
}`

func TestParseSensorsJSON(t *testing.T) {
	got, err := ParseSensorsJSON([]byte(sensorsSample))
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		chip, label string
		typ         SensorType
		value       float64
		alarm       bool
	}{
		{"coretemp-isa-0000", "Core 0", SensorTemperature, 43.5, true},
		{"coretemp-isa-0000", "Package id 0", SensorTemperature, 45, false},
		{"nct6798-isa-0290", "fan2", SensorFan, 1185, false},
		{"nct6798-isa-0290", "in0", SensorVoltage, 1.024, false},
		{"power_meter-acpi-0", "power1", SensorPower, 112, false},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d readings, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Chip != w.chip || g.Label != w.label || g.Type != w.typ || g.Value != w.value || g.Alarm != w.alarm {
			t.Errorf("reading %d = %+v, want %+v", i, g, w)
		}
	}
	if got[1].Adapter != "ISA adapter" || got[1].Max == nil || *got[1].Max != 80 || got[1].Critical == nil || *got[1].Critical != 100 {
		t.Errorf("limits of the package sensor = %+v", got[1])
	}
	if got[2].Min == nil || *got[2].Min != 0 || got[2].Max != nil {
		t.Errorf("limits of the fan = %+v", got[2])
	}
}

func TestParseSensorsJSONRejects(t *testing.T) {
	for _, bad := range []string{"", "[]", `{"chip": 3}`, "not json"} {
		if _, err := ParseSensorsJSON([]byte(bad)); err == nil {
			t.Errorf("ParseSensorsJSON(%q) succeeded", bad)
		}
	}
	got, err := ParseSensorsJSON([]byte(`{"x":{"Adapter":"a","temp1":{"temp1_max":3}}}`))
	if err != nil || len(got) != 0 {
		t.Errorf("a sensor without a value gave %+v, %v", got, err)
	}
}

func TestSplitSubfeature(t *testing.T) {
	for name, want := range map[string]struct {
		typ   SensorType
		field string
		ok    bool
	}{
		"temp1_input":       {SensorTemperature, "input", true},
		"temp12_crit_alarm": {SensorTemperature, "crit_alarm", true},
		"in0_input":         {SensorVoltage, "input", true},
		"intrusion0_alarm":  {"", "", false},
		"fan_input":         {"", "", false},
		"power1_":           {"", "", false},
		"beep_enable":       {"", "", false},
	} {
		typ, field, ok := splitSubfeature(name)
		if typ != want.typ || field != want.field || ok != want.ok {
			t.Errorf("splitSubfeature(%q) = %q, %q, %v", name, typ, field, ok)
		}
	}
}

func FuzzParseSensorsJSON(f *testing.F) {
	f.Add([]byte(sensorsSample))
	f.Add([]byte(`{"a":{"Adapter":"b","c":{"temp1_input":1e309}}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		readings, err := ParseSensorsJSON(data)
		if err != nil {
			return
		}
		for _, r := range readings {
			if r.Type == "" || r.Chip == "" {
				t.Fatalf("incomplete reading %+v", r)
			}
		}
	})
}

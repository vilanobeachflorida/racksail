package storage

import (
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Only an attribute past its threshold now makes a disk failing. One that
// was past it only in the past is a warning if it is a pre-failure
// attribute, and no problem by itself if it is an old-age one, such as the
// airflow temperature of a disk that reached its threshold once, at 55 °C,
// with nothing else ever wrong with it. The attributes are as the Linux
// backend reads them from smartctl's JSON.
func TestDiskHealthFromAttributesPastTheirThresholds(t *testing.T) {
	report := func(temperature int, attrs ...system.SMARTAttribute) system.SMARTReport {
		return system.SMARTReport{
			Supported: true, Healthy: true, Protocol: "ATA", Model: "ST4000DM000-1F2168", TemperatureC: temperature, PowerOnHours: 32780,
			Attributes: append([]system.SMARTAttribute{
				{ID: 1, Name: "Raw_Read_Error_Rate", Value: 117, Worst: 99, Threshold: 6, Raw: 158523520, PreFailure: true},
				{ID: 5, Name: "Reallocated_Sector_Ct", Value: 100, Worst: 100, Threshold: 10, PreFailure: true},
				{ID: 197, Name: "Current_Pending_Sector", Value: 100, Worst: 100},
			}, attrs...),
		}
	}
	airflowOnceTooHot := system.SMARTAttribute{ID: 190, Name: "Airflow_Temperature_Cel", Value: 76, Worst: 45, Threshold: 45, Raw: 924123160, FailedInPast: true}
	airflowTooHot := system.SMARTAttribute{ID: 190, Name: "Airflow_Temperature_Cel", Value: 44, Worst: 44, Threshold: 45, Raw: 940900408, Failing: true}
	spinUpOnceTooSlow := system.SMARTAttribute{ID: 3, Name: "Spin_Up_Time", Value: 178, Worst: 20, Threshold: 21, Raw: 6075, FailedInPast: true, PreFailure: true}
	spinUpTooSlow := system.SMARTAttribute{ID: 3, Name: "Spin_Up_Time", Value: 20, Worst: 20, Threshold: 21, Raw: 9480, Failing: true, PreFailure: true}
	for _, tc := range []struct {
		name     string
		report   system.SMARTReport
		health   string
		problems []string
	}{
		{"an old-age attribute past its threshold in the past", report(24, airflowOnceTooHot), HealthHealthy, nil},
		{"a pre-failure attribute past its threshold in the past", report(24, spinUpOnceTooSlow), HealthWarning, []string{"attribute_failed_in_past"}},
		{"an old-age attribute past its threshold now", report(56, airflowTooHot), HealthFailing, []string{"attribute_failing", "temperature"}},
		{"a pre-failure attribute past its threshold now", report(24, spinUpTooSlow), HealthFailing, []string{"attribute_failing"}},
		// The first problem is the one the inbox and the events tell of.
		{"what is wrong now before what was in the past", report(52, airflowOnceTooHot, spinUpOnceTooSlow), HealthWarning, []string{"temperature", "attribute_failed_in_past"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			health, problems := diskHealth(tc.report, DiskSpec{}, defaultSettingsSpec)
			if health != tc.health || !slices.Equal(problems, tc.problems) {
				t.Errorf("health %s, problems %v; want %s, %v", health, problems, tc.health, tc.problems)
			}
			for _, p := range problems {
				if problemMessages[p] == "" {
					t.Errorf("%s has no message for the inbox and the events", p)
				}
			}
		})
	}
}

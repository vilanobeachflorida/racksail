package monitoring

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/notify"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Metrics can also go to an OpenTelemetry collector, over OTLP/HTTP with
// JSON bodies, on the interval the settings give: the same metrics as the
// Prometheus endpoint, gauges as gauges and counters as cumulative sums.
// The collector's address is the admin's to choose, so it is reached like
// webhooks are: public addresses, and the networks racksail.toml allows.

// exporter sends metrics to an OpenTelemetry collector.
type exporter struct {
	m *Module

	mu      sync.Mutex
	last    time.Time
	failing bool
	written time.Time
}

func newExporter(m *Module) *exporter { return &exporter{m: m} }

// run exports on the settings' interval until ctx ends.
func (x *exporter) run(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		x.tick(ctx, x.m.now())
	}
}

// tick exports when the interval came round.
func (x *exporter) tick(ctx context.Context, now time.Time) {
	s := x.m.settings(ctx)
	o := s.otel()
	if o == nil {
		return
	}
	x.mu.Lock()
	due := now.Sub(x.last) >= o.interval()
	if due {
		x.last = now
	}
	x.mu.Unlock()
	if !due {
		return
	}
	points, err := x.export(ctx, s, o, now)
	x.note(ctx, s, o, now, points, err)
}

// otlpValue is an attribute's value.
type otlpValue struct {
	StringValue string `json:"stringValue"`
}

type otlpAttr struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}

type otlpPoint struct {
	Attributes   []otlpAttr `json:"attributes,omitempty"`
	TimeUnixNano string     `json:"timeUnixNano"`
	AsDouble     float64    `json:"asDouble"`
}

type otlpMetric struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Unit        string `json:"unit,omitempty"`
	Gauge       *struct {
		DataPoints []otlpPoint `json:"dataPoints"`
	} `json:"gauge,omitempty"`
	Sum *struct {
		DataPoints             []otlpPoint `json:"dataPoints"`
		AggregationTemporality int         `json:"aggregationTemporality"`
		IsMonotonic            bool        `json:"isMonotonic"`
	} `json:"sum,omitempty"`
}

// otlpBody builds an ExportMetricsServiceRequest of the metrics.
func otlpBody(families []promFamily, host string, now time.Time) ([]byte, int) {
	ts := strconv.FormatInt(now.UnixNano(), 10)
	var metrics []otlpMetric
	points := 0
	for _, f := range families {
		var dps []otlpPoint
		for _, s := range f.Samples {
			p := otlpPoint{TimeUnixNano: ts, AsDouble: s.Value}
			for _, k := range slices.Sorted(func(yield func(string) bool) {
				for k := range s.Labels {
					if !yield(k) {
						return
					}
				}
			}) {
				p.Attributes = append(p.Attributes, otlpAttr{Key: k, Value: otlpValue{StringValue: s.Labels[k]}})
			}
			dps = append(dps, p)
		}
		points += len(dps)
		m := otlpMetric{Name: strings.ReplaceAll(f.Name, "_", "."), Description: f.Help}
		if f.Type == "counter" {
			m.Sum = &struct {
				DataPoints             []otlpPoint `json:"dataPoints"`
				AggregationTemporality int         `json:"aggregationTemporality"`
				IsMonotonic            bool        `json:"isMonotonic"`
			}{DataPoints: dps, AggregationTemporality: 2, IsMonotonic: true}
		} else {
			m.Gauge = &struct {
				DataPoints []otlpPoint `json:"dataPoints"`
			}{DataPoints: dps}
		}
		metrics = append(metrics, m)
	}
	body := map[string]any{"resourceMetrics": []any{map[string]any{
		"resource": map[string]any{"attributes": []otlpAttr{
			{Key: "service.name", Value: otlpValue{StringValue: "racksail"}},
			{Key: "host.name", Value: otlpValue{StringValue: host}},
		}},
		"scopeMetrics": []any{map[string]any{
			"scope":   map[string]any{"name": "racksail.monitoring"},
			"metrics": metrics,
		}},
	}}}
	raw, _ := json.Marshal(body)
	return raw, points
}

// export sends the metrics once, and says how many values went.
func (x *exporter) export(ctx context.Context, s settingsOf, o *OTelExport, now time.Time) (int, error) {
	svc := x.m.services()
	if svc == nil {
		return 0, errNoServices
	}
	host := svc.Config.Panel.Hostname
	if host == "" {
		host = "racksail"
	}
	body, points := otlpBody(x.m.families(ctx), host, now)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(o.Endpoint, "/")+"/v1/metrics", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", checkUserAgent)
	if o.Headers != "" && svc.Secrets != nil {
		raw, err := svc.Secrets.Get(ctx, secrets.Ref(o.Headers))
		if err != nil {
			return 0, fmt.Errorf("reading the collector's headers: %w", err)
		}
		if err := addHeaders(req.Header, string(raw)); err != nil {
			return 0, err
		}
	}
	client := x.m.client
	if client == nil {
		allow, _ := svc.Config.Webhooks.AllowedNetworks()
		client = notify.Guard{Allow: allow}.Client()
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("the collector answered %s", resp.Status)
	}
	return points, nil
}

// addHeaders adds the headers written one "Name: value" a line.
func addHeaders(h http.Header, text string) error {
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || name == "" || strings.ContainsAny(name, " \t") {
			return errors.New("the collector's headers must be written one Name: value a line")
		}
		h.Add(name, value)
	}
	return sc.Err()
}

// note records how an export went in the settings' status, and says when
// exports start or stop failing.
func (x *exporter) note(ctx context.Context, s settingsOf, o *OTelExport, now time.Time, points int, err error) {
	x.mu.Lock()
	was := x.failing
	x.failing = err != nil
	write := was != x.failing || now.Sub(x.written) >= 10*time.Minute
	if write {
		x.written = now
	}
	x.mu.Unlock()
	switch {
	case err != nil && !was:
		x.m.publish(ctx, events.Event{
			Type: EventExportFailed, Severity: events.SeverityWarning, Subject: s.ID, Kind: Settings.Name(), Scope: store.ServerScope(),
			Message: "Metrics can't be sent to the OpenTelemetry collector: " + err.Error() + ".",
			Data:    eventData(ExportData{Endpoint: o.Endpoint, Error: err.Error()}),
		})
	case err == nil && was:
		x.m.publish(ctx, events.Event{
			Type: EventExportRecovered, Severity: events.SeverityInfo, Subject: s.ID, Kind: Settings.Name(), Scope: store.ServerScope(),
			Message: "Metrics reach the OpenTelemetry collector again.", Data: eventData(ExportData{Endpoint: o.Endpoint}),
		})
	}
	svc := x.m.services()
	if !write || s.ID == "" || svc == nil {
		return
	}
	cur, gerr := Settings.Get(ctx, svc.Store, s.ID)
	if gerr != nil {
		return
	}
	st := cur.Status
	ex := st.Export
	if ex == nil {
		ex = &ExportStatus{}
	}
	if err != nil {
		ex.LastError = err.Error()
		if ex.FailingAt == nil {
			ex.FailingAt = &now
		}
	} else {
		ex.LastAt, ex.LastError, ex.FailingAt, ex.Points = &now, "", nil, points
	}
	st.Export = ex
	_ = store.SetStatus(ctx, svc.Store, s.ID, st)
}

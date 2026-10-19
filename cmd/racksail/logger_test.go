package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/api/httpapi"
	"github.com/vilanobeachflorida/racksail/internal/config"
	"github.com/vilanobeachflorida/racksail/internal/events"
)

// A role's logger is the default one, so what the API's error mapping and
// libraries log follows [log] in racksail.toml, and a line logged with an
// API request's context says which request it is about.
func TestTheRolesLoggerIsTheDefault(t *testing.T) {
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	var out bytes.Buffer
	useLogger(&out, config.Log{Format: "json", Level: "warn"})
	ctx := events.WithRequestID(context.Background(), "req_01jq0000000000000000000001")
	httpapi.FromErrorContext(ctx, context.DeadlineExceeded)
	slog.InfoContext(ctx, "below the level")
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("logged %q, want the one error", out.String())
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &line); err != nil {
		t.Fatalf("the line isn't JSON, as [log] asks: %s", lines[0])
	}
	if line["level"] != "ERROR" || line["msg"] != "request failed" || line["request"] != "req_01jq0000000000000000000001" {
		t.Errorf("the line = %v", line)
	}
}

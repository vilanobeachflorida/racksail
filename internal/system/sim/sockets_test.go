package sim

import (
	"context"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Sockets start as systemd starts them: for a user and group that exist,
// before the service that names them, and not while it runs.
func TestSocketsStartAsSystemdStartsThem(t *testing.T) {
	ctx := context.Background()
	b := New(Options{}).Backend()
	units := b.Units
	write := func(name, content string) {
		t.Helper()
		if err := units.WriteUnit(ctx, name, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	state := func(name string) string {
		t.Helper()
		st, err := units.Status(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return st.ActiveState
	}
	write("racksail-door.service", "[Service]\nExecStart=/usr/bin/true\nSockets=racksail-door-front.socket\nSockets=racksail-door-back.socket\n")
	write("racksail-door-front.socket", "[Socket]\nListenStream=/run/front.sock\nSocketUser=root\nService=racksail-door.service\n")
	write("racksail-door-back.socket", "[Socket]\nListenStream=/run/back.sock\nSocketUser=doorman\nService=racksail-door.service\n")

	// The service starts without the socket whose user doesn't exist.
	if err := units.Start(ctx, "racksail-door.service"); err != nil {
		t.Fatal(err)
	}
	if front, back := state("racksail-door-front.socket"), state("racksail-door-back.socket"); front != "active" || back != "failed" {
		t.Errorf("the sockets are %s and %s", front, back)
	}
	page, err := b.Journal.Read(ctx, system.JournalQuery{Units: []string{"racksail-door-back.socket"}})
	if err != nil {
		t.Fatal(err)
	}
	var logged []string
	for _, e := range page.Entries {
		logged = append(logged, e.Message)
	}
	if text := strings.Join(logged, "\n"); !strings.Contains(text, "Failed to resolve user doorman: No such process") || !strings.Contains(text, "status=217/USER") {
		t.Errorf("the journal says\n%s", text)
	}

	// Once the user exists the socket still waits for the service to stop.
	if err := b.Users.CreateUser(ctx, system.User{Name: "doorman", System: true}); err != nil {
		t.Fatal(err)
	}
	if err := units.Start(ctx, "racksail-door-back.socket"); err == nil {
		t.Error("a socket opened while its service ran")
	}
	if err := units.Restart(ctx, "racksail-door.service"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"racksail-door-front.socket", "racksail-door-back.socket", "racksail-door.service"} {
		if got := state(name); got != "active" {
			t.Errorf("after a restart %s is %s", name, got)
		}
	}

	// A socket's group must exist too, and one with no Service= goes with
	// the service of its name.
	write("racksail-gate.socket", "[Socket]\nListenStream=/run/gate.sock\nSocketGroup=keepers\n")
	if err := units.Start(ctx, "racksail-gate.socket"); err == nil || state("racksail-gate.socket") != "failed" {
		t.Errorf("a socket for a group that doesn't exist: %v", err)
	}
	write("racksail-hatch.service", "[Service]\nExecStart=/usr/bin/true\n")
	write("racksail-hatch.socket", "[Socket]\nListenStream=/run/hatch.sock\n")
	if err := units.Start(ctx, "racksail-hatch.service"); err != nil {
		t.Fatal(err)
	}
	if err := units.Start(ctx, "racksail-hatch.socket"); err == nil || state("racksail-hatch.socket") != "inactive" {
		t.Errorf("a socket opened while the service of its name ran: %v", err)
	}
}

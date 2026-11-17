package home

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// UPSEventSpool is where racksail ups-event leaves events.
const UPSEventSpool = nutSpoolDir

// RunUPSEvent is what racksail ups-event does when upssched hands it an
// event, as the NUT user: it leaves the event in spool, which the panel
// collects through the agent and turns into an alert. When a UPS has been
// on battery as long as its settings allow, it also raises the shutdown at
// once with upsmon -c fsd, run by run, so the server never waits for the
// panel to shut down: the panel may be down, and its own check runs only
// every few seconds.
func RunUPSEvent(ctx context.Context, arg, spool string, run system.Exec, now time.Time) error {
	ev, ok := eventFromArg(arg)
	if !ok {
		return fmt.Errorf("%q isn't the event of a UPS, such as rack.onbatt", arg)
	}
	ev.Time = now.UTC()
	var errs []error
	if ev.Event == shutdownTimer {
		_, err := run.Run(ctx, system.Command{Path: progUpsmon, Args: []string{"-c", "fsd"}, Timeout: 30 * time.Second})
		if err != nil {
			errs = append(errs, fmt.Errorf("raising the shutdown: %w", err))
		}
	}
	if err := spoolEvent(spool, ev); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// spoolEvent writes an event into the spool, whole or not at all: it is
// written under a name the agent skips, then renamed.
func spoolEvent(spool string, ev UPSEvent) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	name := strconv.FormatInt(ev.Time.UnixNano(), 10) + "-" + strconv.Itoa(os.Getpid()) + ".json"
	tmp, err := os.CreateTemp(spool, ".event-*")
	if err != nil {
		return fmt.Errorf("leaving the event for the panel: %w", err)
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o640); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(spool, name))
}

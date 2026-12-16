package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// jobTimer is the timer of a site's scheduled job, among the units the panel
// says run the site.
var jobTimer = regexp.MustCompile(`-job-([a-z][a-z0-9-]*)\.timer$`)

// runJobs runs the scheduled jobs of the sites an item brought, one after the
// other, as their timers would. Most run once an hour or less often, so the
// trial would be over before the first of them did, and nobody opening the
// site sees that one fails.
func (a *appServer) runJobs(ctx context.Context) error {
	var sites struct {
		Items []struct {
			ID     string
			Spec   struct{ Name string }
			Status struct{ Units []string }
		}
	}
	if err := a.call(ctx, http.MethodGet, "/web/sites", nil, &sites); err != nil {
		return fmt.Errorf("listing the sites: %w", err)
	}
	for _, s := range sites.Items {
		for _, unit := range s.Status.Units {
			m := jobTimer.FindStringSubmatch(unit)
			if m == nil {
				continue
			}
			if err := a.change(ctx, "/web/sites/"+s.ID+"/actions/run_schedule", map[string]string{"name": m[1]}, a.every); err != nil {
				return fmt.Errorf("the scheduled job %s of the site %s fails: %w%s", m[1], s.Spec.Name, err, a.printed(ctx, strings.TrimSuffix(unit, ".timer")+".service"))
			}
		}
	}
	return nil
}

// printed is the end of what a service of the trial's account printed, for
// errors.
func (a *appServer) printed(ctx context.Context, service string) string {
	// The service may have used the trial's time up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	out, err := a.ssh.Run(ctx, "sudo -n journalctl --namespace="+trialAccount+" --unit="+service+" --lines=10 --output=cat --no-pager")
	if err != nil {
		return ""
	}
	var lines []string
	for line := range bytes.Lines(out) {
		if text := strings.TrimSpace(string(line)); text != "" {
			lines = append(lines, text)
		}
	}
	return quote(lines)
}

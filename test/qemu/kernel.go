package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"
)

// kernelError is the error the kernel error check has the kernel log: a page
// fault the kernel can't handle, as x86 kernels word one, at an address made
// up for the check.
const kernelError = "BUG: unable to handle page fault for address: ffff8e2e2e2e2000"

// kmsgLine is what the check writes to /dev/kmsg, the kernel's log, at the
// level the kernel logs such errors at. The kernel marks what is written
// there as a program's, and journald then takes the line's first word for
// the program's name when it ends in a colon. The kernel's own lines are
// named kernel, and Racksail counts no others, so the line names it.
const kmsgLine = "<1>kernel: " + kernelError

// kernelSettle is how long a dismissed warning of kernel errors must stay
// gone: past the panel's next look for early warnings, which it takes every
// five minutes.
const kernelSettle = 6 * time.Minute

// kernelWarning is a warning of kernel errors as the panel lists it.
type kernelWarning struct {
	ID, Severity, Message string
	Kernel                *struct{ Line string }
	Cleared, Dismissed    *time.Time
}

// kernelState is what the panel shows of kernel errors: its warning of them,
// nil when it has none, and whether the inbox shows it.
type kernelState struct {
	warning *kernelWarning
	inbox   bool
}

// raised says what keeps the panel's warning from being the one of the line
// the check wrote, holding and in the inbox; nil when nothing does.
func (st kernelState) raised() error {
	switch w := st.warning; {
	case w == nil || w.Cleared != nil:
		return errors.New("the panel doesn't warn of the kernel's error")
	case w.Kernel == nil || w.Kernel.Line != kernelError:
		var line string
		if w.Kernel != nil {
			line = w.Kernel.Line
		}
		return fmt.Errorf("the panel's warning of kernel errors names %q, not the line the check wrote", line)
	case w.Severity != "error":
		return fmt.Errorf("the panel's warning of kernel errors is of the severity %q, not error", w.Severity)
	case !st.inbox:
		return errors.New("the inbox doesn't show the warning of kernel errors")
	}
	return nil
}

// gone says what is left of a dismissed warning: nil when nothing is.
func (st kernelState) gone() error {
	switch {
	case st.warning != nil && st.warning.Cleared == nil:
		return errors.New("the warning of kernel errors holds")
	case st.inbox:
		return errors.New("the inbox shows the warning of kernel errors")
	}
	return nil
}

// kernelErrors reads what the panel shows of kernel errors.
func (p *session) kernelErrors(ctx context.Context) (kernelState, error) {
	var st kernelState
	var warnings struct{ Warnings []kernelWarning }
	if err := p.call(ctx, http.MethodGet, "/monitoring/warnings", nil, &warnings); err != nil {
		return st, err
	}
	for i, w := range warnings.Warnings {
		if w.ID == "kernel_error" {
			st.warning = &warnings.Warnings[i]
		}
	}
	// An alert is an event, whose data is whatever its type has.
	var inbox struct {
		Items []struct {
			Category string
			Event    *struct {
				Type string
				Data json.RawMessage
			}
		}
	}
	if err := p.call(ctx, http.MethodGet, "/inbox", nil, &inbox); err != nil {
		return st, err
	}
	for _, it := range inbox.Items {
		if it.Category != "alert" || it.Event == nil || it.Event.Type != "monitoring.warning.raised" {
			continue
		}
		var about struct{ ID string }
		if json.Unmarshal(it.Event.Data, &about) == nil && about.ID == "kernel_error" {
			st.inbox = true
		}
	}
	return st, nil
}

// awaitKernelErrors asks the panel until what it shows of kernel errors is
// as want has it, which says what isn't.
func (p *session) awaitKernelErrors(ctx context.Context, every time.Duration, want func(kernelState) error) error {
	// why is what kept it from being so, as the panel last answered: a
	// question the time ran out in the middle of says nothing of it.
	var why error
	for {
		st, err := p.kernelErrors(ctx)
		switch {
		case err == nil:
			if why = want(st); why == nil {
				return nil
			}
		case ctx.Err() == nil:
			why = err
		}
		select {
		case <-ctx.Done():
			if why == nil {
				return err
			}
			return fmt.Errorf("%w: %w", why, context.Cause(ctx))
		case <-time.After(every):
		}
	}
}

// checkKernelErrors has the server's kernel log an error of the kind failing
// memory brings, and checks that the panel warns of it: the warning holds,
// names the line, and shows in the inbox. Then it dismisses the warning as
// the panel's first admin, checks that the warning and its inbox item are
// gone, and that they stay gone after settle, once the panel has looked for
// warnings again. The admin's password goes in passwordFile, for whoever
// keeps the machine. The panel is asked every so often, and all of it must
// finish within timeout.
func checkKernelErrors(ctx context.Context, s SSH, panel, passwordFile string, timeout, every, settle time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	password := rand.Text()
	if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	p, err := signIn(ctx, s, panel, password)
	if err != nil {
		return err
	}
	if err := p.turnOn(ctx, "monitoring", every); err != nil {
		return err
	}
	// A kernel that went wrong before has the panel warn already. The
	// warning then has to come to name the check's line, which the panel
	// is asked about until it does, so this is only said.
	if before, err := p.kernelErrors(ctx); err == nil && before.warning != nil && before.warning.Cleared == nil {
		log.Printf("the panel warns of kernel errors before the check: %s", before.warning.Message)
	}
	log.Printf("having the kernel log %q", kernelError)
	if out, err := s.Run(ctx, "echo '"+kmsgLine+"' | sudo -n tee /dev/kmsg >/dev/null"); err != nil {
		return fmt.Errorf("writing to the kernel's log: %w: %s", err, bytes.TrimSpace(out))
	}
	if err := p.awaitKernelErrors(ctx, every, kernelState.raised); err != nil {
		return err
	}
	log.Print("the panel warns of the kernel's error, in the inbox too")
	var dismissed kernelWarning
	if err := p.call(ctx, http.MethodPost, "/monitoring/warnings/kernel_error/dismiss", nil, &dismissed); err != nil {
		return fmt.Errorf("dismissing the warning of kernel errors: %w", err)
	}
	if dismissed.Cleared == nil || dismissed.Dismissed == nil {
		return errors.New("the panel answered the dismissal with the warning of kernel errors still holding")
	}
	// The panel clears the warning and its inbox item as it answers.
	st, err := p.kernelErrors(ctx)
	if err == nil {
		err = st.gone()
	}
	if err != nil {
		return fmt.Errorf("once dismissed: %w", err)
	}
	log.Printf("the warning of kernel errors is dismissed; checking that it stays so for %s", settle)
	select {
	case <-ctx.Done():
		return fmt.Errorf("waiting for the panel to look for warnings again: %w", context.Cause(ctx))
	case <-time.After(settle):
	}
	st, err = p.kernelErrors(ctx)
	if err == nil {
		err = st.gone()
	}
	if err != nil {
		return fmt.Errorf("%s after the dismissal: %w", settle, err)
	}
	log.Print("the warning of kernel errors stays dismissed")
	return nil
}

package monitoring

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The kernel lines below follow the formats the kernel prints them in,
// with made-up addresses, processes and devices.

// What the kernel reports of its errors counts by its own wording at the
// start of the line, and lines that only mention such words don't.
func TestKernelKinds(t *testing.T) {
	cases := []struct {
		line string
		kind string
	}{
		// Oopses, and BUG: lines.
		{"BUG: unable to handle page fault for address: ffff9e3b4c2d1000", kernelOops},
		{"BUG: kernel NULL pointer dereference, address: 0000000000000040", kernelOops},
		{"BUG: Bad page state in process kswapd0  pfn:1c2f3a", kernelOops},
		{"BUG: Bad rss-counter state mm:00000000c0ffee00 type:MM_ANONPAGES val:-3", kernelOops},
		{"Oops: 0002 [#1] PREEMPT SMP PTI", kernelOops},
		{"Oops: Oops: 0000 [#2] PREEMPT SMP NOPTI", kernelOops},
		{"Oops: general protection fault, probably for non-canonical address 0xdead4ead00000000: 0000 [#1] PREEMPT SMP NOPTI", kernelOops},
		{"general protection fault, probably for non-canonical address 0x7b6b6b6b6b6b6b6b: 0000 [#3] SMP PTI", kernelOops},
		{"general protection fault: 0000 [#1] SMP", kernelOops},
		{"Oops: invalid opcode: 0000 [#1] PREEMPT SMP NOPTI", kernelOops},
		{"kernel BUG at mm/slub.c:432!", kernelOops},
		{"Internal error: Oops: 0000000096000004 [#1] PREEMPT SMP", kernelOops},
		{"Unable to handle kernel NULL pointer dereference at virtual address 0000000000000010", kernelOops},
		{"Kernel panic - not syncing: Fatal exception in interrupt", kernelOops},
		// Lockups.
		{"watchdog: BUG: soft lockup - CPU#3 stuck for 23s! [kworker/3:1:212]", kernelLockup},
		{"BUG: soft lockup - CPU#0 stuck for 22s! [php-fpm8.4:4711]", kernelLockup},
		{"watchdog: Watchdog detected hard LOCKUP on cpu 5", kernelLockup},
		{"NMI watchdog: Watchdog detected hard LOCKUP on cpu 1", kernelLockup},
		{"BUG: workqueue lockup - pool cpus=1 node=0 flags=0x0 nice=0 stuck for 31s!", kernelLockup},
		{"rcu: INFO: rcu_preempt self-detected stall on CPU", kernelLockup},
		{"rcu: INFO: rcu_sched detected stalls on CPUs/tasks:", kernelLockup},
		{"Kernel panic - not syncing: Hard LOCKUP", kernelLockup},
		// What the processor and the memory report.
		{"mce: [Hardware Error]: CPU 2: Machine Check: 0 Bank 8: cc00008000010090", kernelHardware},
		{"mce: [Hardware Error]: Machine check events logged", kernelHardware},
		{"[Hardware Error]: Corrected error, no action required.", kernelHardware},
		{"{1}[Hardware Error]: Hardware error from APEI Generic Hardware Error Source: 0", kernelHardware},
		{"{1}[Hardware Error]: event severity: corrected", kernelHardware},
		{"EDAC MC0: 1 CE memory read error on CPU_SrcID#0_Ha#0_Chan#1_DIMM#0 (channel:1 slot:0 page:0x5a3c1 offset:0x40 grain:32 syndrome:0x0)", kernelHardware},
		{"EDAC MC1: 2 UE memory read error on mc#1csrow#0channel#0 (csrow:0 channel:0 page:0x0 offset:0x0 grain:8)", kernelHardware},
		{"mce: Uncorrected hardware memory error in user-access at 2b8e41000", kernelHardware},
		{"Memory failure: 0x2b8e41: recovery action for dirty LRU page: Recovered", kernelHardware},
		{"SError Interrupt on CPU1, code 0x00000000bf000002 -- SError", kernelHardware},
		{"Kernel panic - not syncing: Fatal machine check", kernelHardware},
		// Lines that only contain such words.
		{"ACPI BIOS Error (bug): Could not resolve symbol [\\_SB.PC00.XHCI.RHUB.HS09], AE_NOT_FOUND (20240827/dswload2-162)", ""},
		{"[Firmware Bug]: TSC_DEADLINE disabled due to Errata; please update microcode to version: 0x22 (or later)", ""},
		{"mce: CPU0: Thermal monitoring enabled (TM1)", ""},
		{"mce: CPU3: Core temperature above threshold, cpu clock throttled (total events = 12)", ""},
		{"mce: [Firmware Bug]: Ignoring request to disable invalid MCA bank 4.", ""},
		{"EDAC MC: Ver: 3.0.0", ""},
		{"EDAC MC0: Giving out device to module ie31200_edac controller IE31200: DEV 0000:00:00.0 (POLLED)", ""},
		{"RAS: Correctable Errors collector initialized.", ""},
		{"NMI watchdog: Enabled. Permanently consumes one hw-PMU counter.", ""},
		{"watchdog: Disabling watchdog on nohz_full cores by default", ""},
		{"rcu: Hierarchical RCU implementation.", ""},
		{"traps: php-fpm8.4[4711] general protection fault ip:7f3a1c2b3d4e sp:7ffd5e6f7a8b error:0 in libc.so.6[7f3a1c200000+16d000]", ""},
		{"php-fpm8.4[4712]: segfault at 0 ip 000055d5c0ffee00 sp 00007ffd5e6f7a80 error 4 in php-fpm8.4[55d5c0e00000+3e5000] likely on CPU 3 (core 3, socket 0)", ""},
		{"WARNING: CPU: 2 PID: 0 at drivers/net/ethernet/example/main.c:812 example_poll+0x1c4/0x210 [example]", ""},
		{"Hardware name: Example Systems Inc. EX-100/EX-100, BIOS 1.23 04/05/2025", ""},
		{"Out of memory: Killed process 4713 (BUG: unable to handle page fault) total-vm:812000kB", ""},
		{"ata1.00: exception Emask 0x0 SAct 0x0 SErr 0x0 action 0x0", ""},
		{"Spectre V2 : WARNING: Unprivileged eBPF is enabled with eIBRS on, data leaks possible via Spectre v2 BHB attacks!", ""},
		{"usb 1-4: device descriptor read/64, error -71", ""},
		{"racksail drop: IN=eth0 OUT= SRC=203.0.113.7 DST=198.51.100.2 PROTO=TCP SPT=40022 DPT=23", ""},
	}
	for _, c := range cases {
		kind, ok := kernelKind(c.line)
		if kind != c.kind || ok != (c.kind != "") {
			t.Errorf("%q: %q, %v; want %q", c.line, kind, ok, c.kind)
		}
	}
}

// The lines of one error count once, by what the hardware said if it
// said anything; errors the hardware corrected are told apart.
func TestGroupKernelLines(t *testing.T) {
	at := start
	line := func(d time.Duration, message string) kernelLine {
		kind, ok := kernelKind(message)
		if !ok {
			t.Fatalf("%q isn't an error", message)
		}
		return kernelLine{At: at.Add(d), Kind: kind, Message: message}
	}
	got := groupKernelLines([]kernelLine{
		// An oops: its BUG: line and its header, a few milliseconds apart.
		line(0, "BUG: unable to handle page fault for address: ffff9e3b4c2d1000"),
		line(3*time.Millisecond, "Oops: Oops: 0000 [#1] PREEMPT SMP NOPTI"),
		// A machine check the processor couldn't correct, then the panic.
		line(time.Hour, "mce: [Hardware Error]: CPU 2: Machine Check Exception: 5 Bank 4: be00000000800400"),
		line(time.Hour+time.Millisecond, "mce: [Hardware Error]: Run the above through 'mcelog --ascii'"),
		line(time.Hour+2*time.Millisecond, "Kernel panic - not syncing: Fatal machine check"),
		// Memory errors ECC corrected, one burst.
		line(2*time.Hour, "EDAC MC0: 1 CE memory read error on CPU_SrcID#0_Ha#0_Chan#1_DIMM#0 (channel:1 slot:0 page:0x5a3c1 offset:0x40 grain:32 syndrome:0x0)"),
		line(2*time.Hour+time.Second, "EDAC MC0: 1 CE memory read error on CPU_SrcID#0_Ha#0_Chan#1_DIMM#0 (channel:1 slot:0 page:0x5a3c1 offset:0x80 grain:32 syndrome:0x0)"),
		// A processor stuck for a minute, reported every 26 seconds.
		line(3*time.Hour, "watchdog: BUG: soft lockup - CPU#3 stuck for 23s! [kworker/3:1:212]"),
		line(3*time.Hour+26*time.Second, "watchdog: BUG: soft lockup - CPU#3 stuck for 49s! [kworker/3:1:212]"),
	})
	want := []kernelError{
		{At: at, Kind: kernelOops, Line: "BUG: unable to handle page fault for address: ffff9e3b4c2d1000"},
		{At: at.Add(time.Hour), Kind: kernelHardware, Line: "mce: [Hardware Error]: CPU 2: Machine Check Exception: 5 Bank 4: be00000000800400"},
		{At: at.Add(2 * time.Hour), Kind: kernelHardware, Corrected: true, Line: "EDAC MC0: 1 CE memory read error on CPU_SrcID#0_Ha#0_Chan#1_DIMM#0 (channel:1 slot:0 page:0x5a3c1 offset:0x40 grain:32 syndrome:0x0)"},
		{At: at.Add(3 * time.Hour), Kind: kernelLockup, Line: "watchdog: BUG: soft lockup - CPU#3 stuck for 23s! [kworker/3:1:212]"},
		{At: at.Add(3*time.Hour + 26*time.Second), Kind: kernelLockup, Line: "watchdog: BUG: soft lockup - CPU#3 stuck for 49s! [kworker/3:1:212]"},
	}
	if len(got) != len(want) {
		t.Fatalf("errors = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("error %d = %+v\nwant %+v", i, got[i], want[i])
		}
	}

	// Errors the hardware corrected alone make a lesser warning.
	w := kernelWarning(want[2:3])
	if w.Severity != events.SeverityWarning || w.Values["corrected"] != 1 || !strings.HasPrefix(w.Message, "The processor or the memory corrected 1 error.") {
		t.Errorf("corrected = %+v", w)
	}
	w = kernelWarning(want)
	if w.Severity != events.SeverityError || w.Values["errors"] != 5 || w.Values["oopses"] != 1 || w.Values["lockups"] != 2 ||
		w.Values["hardware"] != 2 || w.Values["corrected"] != 1 {
		t.Errorf("mixed = %+v", w)
	}
	if want := "Part of the kernel crashed once, and a processor stopped responding twice, and the processor or the memory reported 2 hardware errors."; !strings.HasPrefix(w.Message, want) {
		t.Errorf("message = %s\nwant %s", w.Message, want)
	}
	if long := clipLine(strings.Repeat("x", 300)); len([]rune(long)) != maxKernelLine || !strings.HasSuffix(long, "…") {
		t.Errorf("a long line = %q", long)
	}
}

// Kernel errors are warned of from every boot the journal kept, until no
// new one came for the days the settings give, or someone dismisses the
// warning; a new error then raises it again.
func TestKernelErrorWarning(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	e.minutes(t, 1)
	ds, err := e.m.store(ctx)
	if err != nil {
		t.Fatal(err)
	}
	oops := func(address string, n int) {
		e.Machine.LogKernel(system.PriorityAlert, "BUG: unable to handle page fault for address: "+address)
		e.Machine.LogKernel(system.PriorityAlert, "#PF: supervisor read access in kernel mode")
		e.Machine.LogKernel(system.PriorityWarning, fmt.Sprintf("Oops: Oops: 0000 [#%d] PREEMPT SMP NOPTI", n))
		e.Machine.LogKernel(system.PriorityWarning, "RIP: 0010:example_lookup+0x2a/0x90")
		e.Machine.LogKernel(system.PriorityWarning, "Call Trace:")
	}
	// kernelEvents are the events of a type about kernel errors.
	kernelEvents := func(typ string) []events.Event {
		t.Helper()
		var out []events.Event
		for _, ev := range e.eventsOf(t, typ) {
			if strings.Contains(string(ev.Data), `"kind":"kernel_error"`) {
				out = append(out, ev)
			}
		}
		return out
	}
	kernelWarnings := func() []Warning {
		t.Helper()
		if err := e.m.warnings.round(ctx, e.clock()); err != nil {
			t.Fatal(err)
		}
		list, err := activeWarnings(ctx, ds.db)
		if err != nil {
			t.Fatal(err)
		}
		var out []Warning
		for _, w := range list {
			if w.Kind == WarnKernelError {
				out = append(out, w)
			}
		}
		return out
	}

	// What healthy servers log, and a program that calls itself kernel,
	// raise nothing.
	e.Machine.LogKernel(system.PriorityError, "ACPI BIOS Error (bug): Could not resolve symbol [\\_SB.PC00.XHCI.RHUB.HS09], AE_NOT_FOUND (20240827/dswload2-162)")
	e.Machine.LogKernel(system.PriorityWarning, "traps: php-fpm8.4[4711] general protection fault ip:7f3a1c2b3d4e sp:7ffd5e6f7a8b error:0 in libc.so.6[7f3a1c200000+16d000]")
	e.Machine.Log("kernel", system.PriorityAlert, "BUG: unable to handle page fault for address: 0000000000000000")
	if got := kernelWarnings(); len(got) != 0 {
		t.Fatalf("a healthy server = %+v", got)
	}

	// Two oopses in a night, a third nine hours later, then the server
	// froze and was restarted by hand.
	first := e.advance(time.Hour)
	oops("ffff9e3b4c2d1000", 1)
	e.advance(40 * time.Minute)
	oops("ffff9e3b4c2d3000", 2)
	latest := e.advance(9 * time.Hour)
	oops("ffff9e2b4c2d1000", 3)
	e.advance(2 * time.Hour)
	e.Machine.Reboot()
	e.advance(5 * time.Minute)
	got := kernelWarnings()
	if len(got) != 1 {
		t.Fatalf("after the restart = %+v", got)
	}
	w := got[0]
	if w.ID != WarnKernelError || w.Severity != events.SeverityError || w.Scope != store.ServerScope() || w.Values["errors"] != 3 ||
		w.Values["oopses"] != 3 || w.Kernel == nil || !w.Kernel.First.Equal(first) || !w.Kernel.Latest.Equal(latest) ||
		w.Kernel.Line != "BUG: unable to handle page fault for address: ffff9e2b4c2d1000" {
		t.Errorf("the warning = %+v %+v", w, w.Kernel)
	}
	for _, want := range []string{"Part of the kernel crashed 3 times.", "19 October at 10:01 UTC", "19 October at 19:41 UTC",
		"Failing memory is a common cause", "Test the memory to find out: " + memoryTestDocs} {
		if !strings.Contains(w.Message, want) {
			t.Errorf("the message lacks %q: %s", want, w.Message)
		}
	}
	if w.Title != "The kernel reported 3 errors that can mean failing hardware" {
		t.Errorf("title = %q", w.Title)
	}
	if raised := kernelEvents(EventWarningRaised); len(raised) != 1 || raised[0].Severity != events.SeverityError {
		t.Errorf("raised = %+v", raised)
	}

	// It holds while nothing new comes, raised once.
	e.advance(5 * time.Minute)
	if got := kernelWarnings(); len(got) != 1 || !got[0].Since.Equal(w.Since) {
		t.Errorf("five minutes on = %+v", got)
	}

	// Only who may change monitoring's settings dismisses it, and only a
	// warning of what happened can be.
	owner, admin := e.api(t, e.owner()), e.api(t, e.Admin)
	if resp := owner.Post("/api/v1/monitoring/warnings/kernel_error/dismiss"); resp.Code != http.StatusForbidden {
		t.Errorf("the account's owner dismissed it: %d %s", resp.Code, resp.Body)
	}
	if resp := admin.Post("/api/v1/monitoring/warnings/nothing/dismiss"); resp.Code != http.StatusNotFound {
		t.Errorf("a warning there isn't: %d %s", resp.Code, resp.Body)
	}
	if err := saveWarning(ctx, ds.db, Warning{ID: WarnLoginAttack, Kind: WarnLoginAttack, Scope: store.ServerScope(), Severity: events.SeverityWarning,
		Title: "Someone keeps trying to sign in", Since: e.clock(), Updated: e.clock()}); err != nil {
		t.Fatal(err)
	}
	if resp := admin.Post("/api/v1/monitoring/warnings/login_attack/dismiss"); resp.Code != http.StatusConflict {
		t.Errorf("a sign-in attack was dismissed: %d %s", resp.Code, resp.Body)
	}
	if resp := admin.Post("/api/v1/monitoring/warnings/kernel_error/dismiss?dryRun=true"); resp.Code != http.StatusOK ||
		decode[Warning](t, resp.Body.Bytes()).Cleared != nil {
		t.Errorf("a dry run: %d %s", resp.Code, resp.Body)
	}
	dismissed := e.advance(time.Minute)
	resp := admin.Post("/api/v1/monitoring/warnings/kernel_error/dismiss")
	if d := decode[Warning](t, resp.Body.Bytes()); resp.Code != http.StatusAccepted || d.Cleared == nil || d.Dismissed == nil || !d.Dismissed.Equal(dismissed) {
		t.Fatalf("dismissing: %d %s", resp.Code, resp.Body)
	}
	if cleared := kernelEvents(EventWarningCleared); len(cleared) != 1 || !strings.HasPrefix(cleared[0].Message, "Dismissed: ") {
		t.Errorf("cleared = %+v", cleared)
	}
	records, _, err := e.Services.Audit.QueryAudit(ctx, events.Query{Types: []string{"monitoring.warning.dismiss"}, Limit: 10})
	if err != nil || len(records) != 1 || records[0].Actor.Name != "admin" {
		t.Errorf("the audit log = %+v, %v", records, err)
	}
	if resp := admin.Post("/api/v1/monitoring/warnings/kernel_error/dismiss"); resp.Code != http.StatusAccepted {
		t.Errorf("dismissing again: %d %s", resp.Code, resp.Body)
	}
	if cleared := kernelEvents(EventWarningCleared); len(cleared) != 1 {
		t.Errorf("dismissing again cleared it again: %+v", cleared)
	}

	// What came before the dismissal stays dismissed.
	e.advance(5 * time.Minute)
	if got := kernelWarnings(); len(got) != 0 {
		t.Errorf("after the dismissal = %+v", got)
	}

	// A new error raises it again, with only what came since.
	again := e.advance(time.Hour)
	e.Machine.LogKernel(system.PriorityEmergency, "mce: [Hardware Error]: CPU 0: Machine Check Exception: 5 Bank 0: b200000000070f0f")
	e.Machine.LogKernel(system.PriorityEmergency, "mce: [Hardware Error]: TSC 0 ADDR 2b8e41000 MISC 86")
	e.Machine.LogKernel(system.PriorityInfo, "mce: [Hardware Error]: Machine check events logged")
	e.advance(5 * time.Minute)
	got = kernelWarnings()
	if len(got) != 1 || got[0].Values["errors"] != 1 || got[0].Values["hardware"] != 1 || got[0].Severity != events.SeverityError ||
		!got[0].Kernel.First.Equal(again) || got[0].Dismissed == nil || !got[0].Dismissed.Equal(dismissed) {
		t.Fatalf("a new error = %+v", got)
	}
	if !strings.HasPrefix(got[0].Message, "The processor or the memory reported 1 hardware error. It happened on 19 October at 22:57 UTC") {
		t.Errorf("message = %s", got[0].Message)
	}

	// The days the settings give without a new error clear it.
	e.advance(7*24*time.Hour - 10*time.Minute)
	if got := kernelWarnings(); len(got) != 1 {
		t.Errorf("not a week on = %+v", got)
	}
	e.advance(10 * time.Minute)
	if got := kernelWarnings(); len(got) != 0 {
		t.Errorf("a week on = %+v", got)
	}
}

// A warning of kernel errors holds for as many days as the settings say.
func TestKernelDaysSetting(t *testing.T) {
	s := settingsOf{}
	if s.kernelDays() != 7 {
		t.Errorf("default = %d", s.kernelDays())
	}
	s.Warnings.KernelDays = 2
	if s.kernelDays() != 2 {
		t.Errorf("two days = %d", s.kernelDays())
	}
}

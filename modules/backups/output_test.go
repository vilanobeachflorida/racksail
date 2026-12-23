package backups

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
)

// What restic says as a run goes is left out of what is kept of its output,
// however it arrives, and nothing else is.
func TestRunOutput(t *testing.T) {
	const (
		status  = `{"message_type":"status","percent_done":0.5,"total_files":2}` + "\n"
		problem = `{"message_type":"error","error":{"message":"denied"},"item":"/srv/a"}` + "\n"
		summary = `{"message_type":"summary","total_files":2,"files_restored":2}`
	)
	all := status + problem + "not JSON\n" + strings.Repeat(status, 3) + `{"message_type":"status","current_files":["` + strings.Repeat("a", 2<<20) + `"]}` + "\n" + status + summary
	want := problem + "not JSON\n" + summary + "\n"
	for _, size := range []int{7, 4096, len(all)} {
		var o runOutput
		for part := range slices.Chunk([]byte(all), size) {
			if n, err := o.Write(part); n != len(part) || err != nil {
				t.Fatalf("writing %d bytes: %d, %v", len(part), n, err)
			}
		}
		if got := string(o.Bytes()); got != want {
			t.Errorf("in pieces of %d bytes = %.400q", size, got)
		}
	}
	// The summary is kept whatever came before it.
	var o runOutput
	line := []byte(`{"message_type":"verbose_status","item":"` + strings.Repeat("a", 1000) + `"}` + "\n")
	for range 2 * maxOutputKept / len(line) {
		o.Write(line)
	}
	o.Write([]byte(summary + "\n"))
	if got := o.Bytes(); !bytes.HasSuffix(got, []byte("\n"+summary+"\n")) || len(got) > maxOutputKept+2000 {
		t.Errorf("after too much else: %d bytes, ending in %q", len(got), got[max(0, len(got)-100):])
	}
}

// A restore says how far it is until its summary, the last line it prints.
// All that it says in between used to push the summary out of what is kept
// of its output after ten hours, and the restore had failed then.
func TestRestoresOfManyHours(t *testing.T) {
	m := newMachine()
	files := m.Backend().Files
	for _, dir := range []string{system.RuntimesDir + "/restic", resticDir()} {
		if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
			t.Fatal(err)
		}
	}
	line := []byte(`{"message_type":"status","seconds_elapsed":36000,"percent_done":0.99,"total_files":100000,"files_restored":99000,"total_bytes":450000000000,"bytes_restored":445000000000}` + "\n")
	var env string
	m.SetProgram("/usr/bin/systemd-run", func(ctx context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		for _, arg := range cmd.Args {
			if file, ok := strings.CutPrefix(arg, "--property=EnvironmentFile="); ok {
				held, err := files.ReadFile(ctx, file, 0)
				if err != nil {
					return system.Output{}, err
				}
				env = string(held)
			}
		}
		out := bytes.Repeat(line, 1+cmd.EffectiveMaxOutput()/len(line))
		return system.Output{Stdout: append(out, `{"message_type":"summary","total_files":100000,"files_restored":100000}`+"\n"...)}, nil
	})
	in := RestoreInput{
		Repo:     Repo{Name: "usb", Location: "/mnt/racksail/usb1/backups", Password: strings.Repeat("k", 20)},
		Snapshot: "9f2c4e1a", Include: []string{"/srv/racksail/media"}, Target: StagingDir + "/restore-01",
	}
	res, err := RestoreFiles.Call(ctx, agent.NewLocal(m.Backend(), quiet), in, agent.CallOptions{})
	if err != nil || res.Summary.FilesRestored != 100000 {
		t.Errorf("a restore of many hours = %+v, %v", res.Summary, err)
	}
	if !strings.Contains(env, "\nRESTIC_PROGRESS_FPS=0.1\n") {
		t.Error("restic says how far it is ten times a second")
	}
}

// An agent that was killed leaves its runs of restic going. The next one
// ends them, with the credentials they were given.
func TestRunsLeftBehindEnd(t *testing.T) {
	const left, other = unitPrefix + "restore-usb-1a2b3c4d", "racksail-own"
	m := newMachine()
	b := m.Backend()
	if err := b.Files.Mkdir(ctx, RunDir, 0o700, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{left, other} {
		if err := b.Files.Mkdir(ctx, RunDir+"/"+name, 0o700, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		if err := b.Files.WriteFile(ctx, RunDir+"/"+name+"/env", []byte("RESTIC_PASSWORD='k'\n"), 0o600, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		if err := b.Files.WriteFile(ctx, "/etc/systemd/system/"+name+".service", []byte("[Service]\nExecStart=/usr/bin/sleep infinity\n"), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		if err := b.Units.DaemonReload(ctx); err != nil {
			t.Fatal(err)
		}
		if err := b.Units.Start(ctx, name+".service"); err != nil {
			t.Fatal(err)
		}
	}
	start, cancel := context.WithCancel(ctx)
	if err := agent.NewRuntime(b, agent.RuntimeOptions{Log: slog.New(slog.DiscardHandler)}).Start(start); err != nil {
		t.Fatal(err)
	}
	cancel()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := b.Files.Stat(ctx, RunDir+"/"+left); errors.Is(err, system.ErrNotFound) {
			break
		} else if time.Now().After(end) {
			t.Fatalf("what the run was given is still there: %v", err)
		}
	}
	if st, err := b.Units.Status(ctx, left+".service"); err != nil || st.Active() {
		t.Errorf("the run that was left = %+v, %v", st, err)
	}
	if st, err := b.Units.Status(ctx, other+".service"); err != nil || !st.Active() {
		t.Errorf("a unit that is no run of restic = %+v, %v", st, err)
	}
}

package motd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestScript(t *testing.T) {
	if !strings.HasPrefix(string(Script), "#!/bin/sh\n") || !strings.Contains(string(Script), "exec racksail motd") {
		t.Fatalf("script = %s", Script)
	}
	if out, err := exec.Command("/bin/sh", "-n", "50-racksail").CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v\n%s", err, out)
	}
	// Without racksail on the PATH the script says nothing and succeeds,
	// so it never spoils a login.
	cmd := exec.Command("/bin/sh", "50-racksail")
	cmd.Env = []string{"PATH=" + t.TempDir()}
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Errorf("without racksail: %q, %v", out, err)
	}
	// With it, the script hands over to racksail motd.
	bin := t.TempDir()
	fake := "#!/bin/sh\necho \"status $*\"\n"
	if err := os.WriteFile(filepath.Join(bin, "racksail"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("/bin/sh", "50-racksail")
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "status motd\n" {
		t.Errorf("with racksail: %q, %v", out, err)
	}
}

func TestConsoleDropIn(t *testing.T) {
	got := string(ConsoleDropIn("/usr/local/bin/racksail"))
	if !strings.Contains(got, "ExecStart=\nExecStart=-/usr/local/bin/racksail console\n") || !strings.Contains(got, "Slice=racksail.slice\n") {
		t.Errorf("drop-in = %s", got)
	}
}

// The binary a drop-in runs is read back from it, and nothing else passes
// for one.
func TestConsoleBinary(t *testing.T) {
	if bin, ok := ConsoleBinary(ConsoleDropIn("/usr/local/bin/racksail")); !ok || bin != "/usr/local/bin/racksail" {
		t.Errorf("ConsoleBinary = %q, %v", bin, ok)
	}
	for _, dropIn := range []string{
		"",
		"[Service]\nExecStart=\nExecStart=-/sbin/agetty -o '-p -- \\u' --noclear - $TERM\n",
		"[Service]\nExecStart=-racksail console\n",
		"[Service]\nExecStart=-/usr/local/bin/racksail console --sim\n",
		"[Service]\nExecStart=-/usr/local/bin/../bin/racksail console\n",
	} {
		if bin, ok := ConsoleBinary([]byte(dropIn)); ok {
			t.Errorf("ConsoleBinary(%q) = %q", dropIn, bin)
		}
	}
	if !strings.HasPrefix(ConsoleDropInPath, "/usr/local/lib/systemd/system/getty@tty1.service.d/") {
		t.Errorf("the drop-in is at %s", ConsoleDropInPath)
	}
}

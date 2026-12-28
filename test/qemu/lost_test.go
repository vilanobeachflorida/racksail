package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestLoseServerFlags(t *testing.T) {
	image := []string{"-cloud-image", "debian-13-genericcloud-amd64.qcow2", "-lose-server"}
	c, err := parseFlags(append(image, "-binary", "bin/racksail-linux-amd64"))
	if err != nil || !c.LoseServer || c.Disks != 2 {
		t.Errorf("-lose-server = %v with %d disks, %v", c.LoseServer, c.Disks, err)
	}
	for _, args := range [][]string{
		append(image, "-deb", "dist/racksail_1.2.3_amd64.deb"),
		{"-iso", "racksail-1.2.3-amd64.iso", "-lose-server"},
		append(image, "-binary", "bin/racksail-linux-amd64", "-pool", "-disks", "2"),
		append(image, "-binary", "bin/racksail-linux-amd64", "-backups"),
		append(image, "-binary", "bin/racksail-linux-amd64", "-app", "catalog/apps/ntfy"),
	} {
		if _, err := parseFlags(args); err == nil || !strings.Contains(err.Error(), "-lose-server") {
			t.Errorf("%v = %v", args, err)
		}
	}
}

// The other machine lets in who has the key, shows the host key the panel is
// told, and takes files.
func TestBackupHost(t *testing.T) {
	for _, program := range []string{"/usr/sbin/sshd", "ssh-keygen", "ssh-keyscan", "sftp"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skip(program + " isn't installed")
		}
	}
	// Its directories are named from where the harness runs, as they are for
	// the nightly runs.
	t.Chdir(t.TempDir())
	b, err := startBackupHost(t.Context(), "backups", "sshd.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer b.stop()
	dir, port := b.dir, strconv.Itoa(b.port)
	keys, err := exec.CommandContext(t.Context(), "ssh-keyscan", "-T", "10", "-p", port, "-t", "ed25519", "127.0.0.1").Output()
	if err != nil || !strings.Contains(string(keys), " "+b.hostKey+"\n") {
		t.Errorf("it shows the host key %q (%v), not %q", keys, err, b.hostKey)
	}
	known := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(known, []byte("[127.0.0.1]:"+port+" "+b.hostKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	put := func(key string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "sftp", "-b", "-", "-i", key, "-P", port, "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none",
			"-o", "UserKnownHostsFile="+known, "-o", "BatchMode=yes", b.user+"@127.0.0.1")
		cmd.Stdin = strings.NewReader("mkdir " + b.dir + "/repository\nput " + known + " " + b.dir + "/repository/config\n")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := put(filepath.Join(dir, "host_key")); err == nil {
		t.Errorf("it lets in someone with another key: %s", out)
	}
	if out, err := put(filepath.Join(dir, "id")); err != nil {
		t.Fatalf("it takes no files: %v: %s", err, out)
	}
	if held, err := os.ReadFile(filepath.Join(dir, "repository", "config")); err != nil || !strings.Contains(string(held), b.hostKey) {
		t.Errorf("it has %q, %v", held, err)
	}
	spec := b.spec()["sftp"].(map[string]any)
	if spec["path"] != b.dir+"/repository" || spec["host"] != "10.0.2.2" || !strings.HasPrefix(b.secrets()["sftp.privateKey"], "-----BEGIN OPENSSH PRIVATE KEY-----\n") {
		t.Errorf("the panel is told %+v", spec)
	}
}

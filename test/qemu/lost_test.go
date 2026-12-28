package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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

// A backup has to have what is in the folders, not only the folders.
func TestLostServerLooksIntoItsBackup(t *testing.T) {
	const site = "/srv/racksail/accounts/acme/sites/shop/files"
	folders := map[string]string{"/mnt/racksail/e2e/shares/share_1/data": "Filme\nanna.txt", lostFolder: "Filme\njournal", site: "index.html"}
	bin := t.TempDir()
	script := "#!/bin/sh\nfor last; do :; done\ncase \"$last\" in\n"
	for folder, names := range folders {
		script += "*\" " + folder + "\") echo '" + names + "' ;;\n"
	}
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script+"*) exit 9 ;;\nesac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	points := `{"points":[
		{"id":"backup:account","resources":[{"paths":["/srv/racksail/accounts/acme"]}]},
		{"id":"backup:server","paths":["/etc/racksail"],"resources":[{"paths":["/mnt/racksail/e2e/shares/share_1/data"]},{"paths":["/srv/racksail/apps/notes/data"]}]},
		{"id":"backup:earlier","resources":[{"paths":["/srv/racksail/apps"]}]}]}`
	for name, tc := range map[string]struct {
		points, lacks, want string
	}{
		"all of it":       {points: points},
		"an empty folder": {points, "/mnt/racksail/e2e/shares/share_1/data", `the share has ["Filme" "anna.txt"], and the backup [] of it`},
		"an empty site":   {points, site, `the site has ["index.html"], and the backup [] of it`},
		"no backup":       {`{"points":[]}`, "", "no backup has the share"},
	} {
		t.Run(name, func(t *testing.T) {
			panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				dir := r.URL.Query().Get("dir")
				switch point, isFiles := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/backups/points"), "/files"); {
				case !isFiles:
					fmt.Fprint(w, tc.points)
				case point != "/backup:server" && dir != site || point != "/backup:account" && dir == site:
					http.Error(w, "{}", http.StatusNotFound)
				default:
					entries := []string{}
					for name := range strings.SplitSeq(folders[dir], "\n") {
						if dir != tc.lacks {
							entries = append(entries, fmt.Sprintf(`{"name":%q}`, name))
						}
					}
					fmt.Fprintf(w, `{"entries":[%s]}`, strings.Join(entries, ","))
				}
			}))
			defer panel.Close()
			l := &lostServer{share: "/mnt/racksail/e2e/shares/share_1/data", site: site}
			err := l.inBackup(t.Context(), l.app(&host{}, &session{panel: panel.URL, client: panel.Client()}))
			if got := fmt.Sprint(err); err == nil && tc.want != "" || err != nil && got != tc.want {
				t.Errorf("looking into it = %v, not %q", err, tc.want)
			}
		})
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

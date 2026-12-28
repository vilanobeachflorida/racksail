package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// What people move a NAS for: the films on its disks are shared where they
// are, a computer beside the server opens the share, and a media server
// reads it. The harness is the computer, with smbclient.

const (
	portSMB = 445
	// mediaServerItem is the catalog's item that plays the films. Its
	// install test names the share it reads.
	mediaServerItem = "catalog/apps/jellyfin"
	// shareUser signs in to the share.
	shareUser = "viewer"
)

// films lists the films below the folder that is its working folder, with
// what each holds.
const films = `find Films -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum`

// share is the folder with the media, shared.
type share struct {
	// id is its ID in the panel, and password shareUser's.
	id, password string
	// films is what the server says it holds.
	films string
	// server and prober are the containers of the media server and of the
	// app that got a whole pool.
	server, prober string
	// port is the server's that the media server opens at.
	port int
}

// shareMedia shares the folder that both data disks have, where it is, reads
// a film from another computer and writes something there.
func (u *USBRun) shareMedia(ctx context.Context) error {
	it, err := readItem(filepath.Join(u.c.Repo, mediaServerItem))
	if err != nil {
		return err
	}
	ids := it.asks()["shares.share"]
	if len(ids) != 1 {
		return fmt.Errorf("the install test of %s names %d shares", it, len(ids))
	}
	u.media = share{id: ids[0], password: rand.Text()}
	pool, err := u.admin.poolID(ctx, parityPool)
	if err != nil {
		return err
	}
	a := u.app()
	viewer, err := a.create(ctx, "/shares/users", map[string]any{"spec": map[string]string{"name": shareUser}, "secrets": map[string]string{"password": u.media.password}})
	if err != nil {
		return fmt.Errorf("adding someone who may open the share: %w", err)
	}
	if _, err := a.create(ctx, "/shares/shares", map[string]any{"id": u.media.id, "spec": map[string]any{
		"name": "Media", "pool": pool, "existing": mediaFolder, "openFiles": true, "protocols": map[string]bool{"smb": true},
		"access": []map[string]string{{"user": viewer, "access": "write"}},
	}}); err != nil {
		return fmt.Errorf("sharing %s: %w", mediaFolder, err)
	}
	if err := u.untouched(ctx); err != nil {
		return fmt.Errorf("with the folder shared: %w", err)
	}
	if u.media.films, err = u.says(ctx, "cd "+mediaFolder+" && "+films); err != nil {
		return err
	}
	if n := len(lines(u.media.films)); n != 2 {
		return fmt.Errorf("the pool shows %d films, not the one on each of its two disks: %s", n, u.media.films)
	}
	if err := u.opensShare(ctx); err != nil {
		return err
	}
	// What is written there belongs to the group users, as on the system
	// the disks came from, and stays open to every app.
	note := filepath.Join(u.c.Work, "note.txt")
	if err := os.WriteFile(note, []byte("Seen.\n"), 0o644); err != nil {
		return err
	}
	if err := u.smb(ctx, "Shows", "put "+note+" Seen.txt"); err != nil {
		return err
	}
	if made, err := u.says(ctx, "stat -c '%g %a %s' "+mediaFolder+"/Shows/Seen.txt"); err != nil || made != "100 666 6" {
		return errors.Join(err, fmt.Errorf("what was written to the share has the group, the mode and the size %q", made))
	}
	if u.theirs, err = a.script(ctx, theirsScript, theirDisks...); err != nil {
		return err
	}
	return nil
}

// opensShare reads every film from another computer.
func (u *USBRun) opensShare(ctx context.Context) error {
	for _, line := range lines(u.media.films) {
		sum, film, _ := strings.Cut(line, "  ")
		here := filepath.Join(u.c.Work, "film.mkv")
		os.Remove(here)
		if err := u.smb(ctx, filepath.Dir(film), fmt.Sprintf("get %q %q", filepath.Base(film), here)); err != nil {
			return err
		}
		out, err := exec.CommandContext(ctx, "sha256sum", here).Output()
		if err != nil {
			return err
		}
		if got, err := sha256Of(out); err != nil || got != sum {
			return errors.Join(err, fmt.Errorf("%s has the SHA-256 %s on another computer, and %s on the server", film, got, sum))
		}
	}
	return nil
}

// smb has smbclient do something in a folder of the share. Samba takes a
// moment to load the settings of a new share.
func (u *USBRun) smb(ctx context.Context, folder, command string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return until(ctx, "the share doesn't open", func() (bool, error) {
		cmd := exec.CommandContext(ctx, "smbclient", "//127.0.0.1/Media", "--port="+strconv.Itoa(u.m.Forwards[portSMB]),
			"--user="+shareUser+"%"+u.media.password, "--directory="+folder, "--command="+command)
		out, err := cmd.CombinedOutput()
		// It ends well after some commands that didn't.
		if err == nil && bytes.Contains(out, []byte("NT_STATUS_")) {
			err = errors.New("it said no")
		}
		if err != nil {
			err = fmt.Errorf("%s in %s: %w: %s", command, folder, err, bytes.TrimSpace(out))
		}
		return err == nil, err
	})
}

// mediaServer installs a media server from a catalog, which reads the share,
// and reads the films as it does. It gets no domain, as at home, where the
// server has no full name to give it one under.
func (u *USBRun) mediaServer(ctx context.Context) error {
	it, err := readItem(filepath.Join(u.c.Repo, mediaServerItem))
	if err != nil {
		return err
	}
	delete(it.recipe.Tests.Inputs, "domain")
	catalog, err := newTrialCatalog(ctx, u.c.Repo, u.c.Work)
	if err != nil {
		return err
	}
	defer catalog.stop()
	a := u.app()
	a.catalog = catalog
	if err := a.addCatalog(ctx, it); err != nil {
		return err
	}
	if _, err := a.install(ctx, it); err != nil {
		return fmt.Errorf("installing %s: %w", it, err)
	}
	if u.media.server, err = a.containerOf(ctx, it.recipe.ID); err != nil {
		return err
	}
	return u.mediaPlays(ctx)
}

// containerOf is the name of an app's container.
func (a *appServer) containerOf(ctx context.Context, app string) (string, error) {
	all, err := a.containers(ctx)
	if err != nil {
		return "", err
	}
	var names []string
	for _, c := range all {
		names = append(names, c.name())
	}
	i := slices.IndexFunc(names, func(n string) bool { return strings.Contains(n, app) })
	if i < 0 {
		return "", fmt.Errorf("%s has no container among %q", app, names)
	}
	return names[i], nil
}

// mediaOpens opens the media server from another computer, at the port of
// the server it has for want of a host name, and which it keeps.
func (u *USBRun) mediaOpens(ctx context.Context) error {
	port, err := u.app().webPort(ctx, u.media.server)
	if err != nil {
		return err
	}
	if u.media.port != 0 && port != u.media.port {
		return fmt.Errorf("the media server moved from the port %d to %d", u.media.port, port)
	}
	u.media.port = port
	from, err := u.qmp.Forward(ctx, port)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := until(ctx, fmt.Sprintf("the media server doesn't open at the port %d", port), func() (bool, error) {
		return opensLikePanel(ctx, u.panel, fmt.Sprintf("https://127.0.0.1:%d/health", from), "Healthy")
	}); err != nil {
		return err
	}
	log.Printf("  the media server opens at the port %d", port)
	return nil
}

// webPort is the port of the server that an app's web interface opens at,
// found by its container.
func (a *appServer) webPort(ctx context.Context, container string) (int, error) {
	var apps struct {
		Items []struct {
			Status struct {
				Container struct{ Name string }
				Web       struct {
					URL, Note string
					Port      int
				}
			}
		}
	}
	if err := a.call(ctx, http.MethodGet, "/containers/apps", nil, &apps); err != nil {
		return 0, err
	}
	for _, app := range apps.Items {
		if strings.TrimPrefix(app.Status.Container.Name, "/") != container {
			continue
		}
		if app.Status.Web.Port == 0 {
			return 0, fmt.Errorf("the app in %s has no port in place of a host name: %+v", container, app.Status.Web)
		}
		return app.Status.Web.Port, nil
	}
	return 0, fmt.Errorf("no app runs in %s: %+v", container, apps.Items)
}

// opensLikePanel reports whether an address answers with want, and with the
// certificate the panel has.
func opensLikePanel(ctx context.Context, panel, url, want string) (bool, error) {
	get := func(url string) (*http.Response, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, nil, err
		}
		resp, err := panelClient.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return resp, body, err
	}
	there, _, err := get(panel)
	if err != nil {
		return false, err
	}
	resp, body, err := get(url)
	switch {
	case err != nil:
		return false, err
	case resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != want:
		return false, fmt.Errorf("it answers %s: %.300s", resp.Status, body)
	case !resp.TLS.PeerCertificates[0].Equal(there.TLS.PeerCertificates[0]):
		return false, fmt.Errorf("it has a certificate for %q, not the panel's", resp.TLS.PeerCertificates[0].Subject)
	}
	return true, nil
}

// mediaPlays checks that the media server is well, opens, and finds in its
// share what the pool holds, that other computers do, too, and that the app
// with the whole pool still sees nothing of the server's own data.
func (u *USBRun) mediaPlays(ctx context.Context) error {
	a := u.app()
	if err := a.settles(ctx); err != nil {
		return err
	}
	if err := u.mediaOpens(ctx); err != nil {
		return err
	}
	said, err := a.inside(ctx, u.media.server, "cd /media && "+films)
	if err != nil {
		return err
	}
	if want := lines(u.media.films); !slices.Equal(lines(said), want) {
		return fmt.Errorf("the media server finds other films: %s", differ(strings.Join(want, "\n"), strings.Join(lines(said), "\n")))
	}
	if err := u.opensShare(ctx); err != nil {
		return err
	}
	if u.media.prober == "" {
		return nil
	}
	return u.poolApart(ctx)
}

// execScript runs a shell line in a container, as its app would, and prints
// what it says.
const execScript = `# Runs a line in a container.
exec python3 -I - "$1" "$2" <<'END'
` + askEngine + `
status, said = ask("POST", "/containers/%%s/exec" %% sys.argv[2], {
    "AttachStdout": True, "AttachStderr": True, "Tty": True, "Cmd": ["sh", "-c", %s]})
if status != 201:
    sys.exit("the engine answered with %%d: %%s" %% (status, said))
run = json.loads(said)["Id"]
status, said = ask("POST", "/exec/%%s/start" %% run, {"Detach": False, "Tty": True})
sys.stdout.write(said)
status, how = ask("GET", "/exec/%%s/json" %% run)
code = json.loads(how)["ExitCode"]
if code:
    sys.exit("it ended with %%s" %% code)
END
`

// inside runs a shell line in a container.
func (a *appServer) inside(ctx context.Context, container, line string) (string, error) {
	// A string in JSON is one in Python.
	quoted, err := json.Marshal(line)
	if err != nil {
		return "", err
	}
	said, err := a.script(ctx, fmt.Sprintf(execScript, quoted), a.engine, container)
	if err != nil {
		return "", fmt.Errorf("%s in the container %s: %w", line, container, err)
	}
	return said, nil
}

// poolApp gives an app the whole pool that the server's own data is on, and
// the folder with every pool in it.
func (u *USBRun) poolApp(ctx context.Context) error {
	it, err := readItem(filepath.Join(u.c.Repo, mediaServerItem))
	if err != nil {
		return err
	}
	a := u.app()
	from := it.recipe.Resources[0].Spec
	if _, err := a.create(ctx, "/containers/apps", map[string]any{"scope": a.scope, "spec": map[string]any{
		"name": "prober", "image": from["image"], "digest": from["digest"], "entrypoint": []string{"sleep"}, "command": []string{"infinity"},
		"healthCheck": map[string]bool{"disabled": true}, "network": map[string]string{"mode": "none"},
		"volumes": []map[string]any{{"type": "host", "source": "/mnt/racksail/" + adoptedPool, "path": "/pool", "readOnly": true}},
	}}); err != nil {
		return err
	}
	if u.media.prober, err = a.containerOf(ctx, "prober"); err != nil {
		return err
	}
	return u.mediaPlays(ctx)
}

// poolApart checks that this app finds what the pool holds, and nothing of
// the server's own data.
func (u *USBRun) poolApart(ctx context.Context) error {
	said, err := u.app().inside(ctx, u.media.prober, "cat /pool/note && { ls -A /pool/"+usb.DataFolder+" 2>/dev/null || true; }")
	if err != nil {
		return err
	}
	if found := lines(said); !slices.Equal(found, []string{"kept"}) {
		return fmt.Errorf("an app with the whole pool finds %q of the server's own data", found)
	}
	return nil
}

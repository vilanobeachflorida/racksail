package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
)

// host is one of the servers of a trial.
type host struct {
	ssh SSH
	// url is where its panel answers.
	url string
	// newer is where the server downloads the Racksail it is updated to
	// from, empty once it runs that one, and when a trial updates none.
	newer string
}

// trialServers are what a trial has: the server it tries an item on, and for
// what takes two of them another one, which finds the first one's hub at hub.
type trialServers struct {
	*host
	other *host
	hub   string
}

// updateScript puts another racksail in place of the one a server has and
// restarts Racksail's services onto it, as its own updates do.
const updateScript = `# Updates Racksail.
set -e
curl --fail --silent --show-error --retry 5 --output /usr/local/bin/racksail.new "$1"
chmod 0755 /usr/local/bin/racksail.new
mv /usr/local/bin/racksail.new /usr/local/bin/racksail
shift
systemctl try-restart "$@"
`

// update has the server run the newer Racksail, unless it does.
func (h *host) update(ctx context.Context, patience time.Duration) error {
	if h.newer == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	if _, err := h.script(ctx, updateScript, append([]string{h.newer}, updates.Services...)...); err != nil {
		return fmt.Errorf("updating Racksail: %w", err)
	}
	if err := WaitForSetUp(ctx, h.url, time.Second); err != nil {
		return fmt.Errorf("after updating Racksail: %w", err)
	}
	h.newer = ""
	return nil
}

// cloudServer is a server that starts from a cloud image and sets itself up,
// called what in errors.
type cloudServer struct {
	host
	what         string
	vm           *vm
	serial, logs string
	// up is set once it lets the harness in.
	up bool
}

// bootSecond makes the other server of a trial, a machine like the first which
// is set up the same way, and boots it. What it sets itself up with is served
// at files.
func bootSecond(ctx context.Context, c Config, files, key, sshKey string) (*cloudServer, error) {
	p, err := newPlace(c, "second")
	if err != nil {
		return nil, err
	}
	m, err := newMachine(c, p.work)
	if err != nil {
		return nil, err
	}
	if err := cloudDisks(ctx, c, m); err != nil {
		return nil, err
	}
	return p.boot(ctx, c, m, "the second server", files, key, sshKey)
}

// newPlace is the place of a server beside a run's own, with directories of
// its own for its files and logs.
func newPlace(c Config, name string) (place, error) {
	p := place{name: "racksail-" + name, work: filepath.Join(c.Work, name), logs: filepath.Join(c.Work, "logs", name)}
	return p, errors.Join(os.MkdirAll(p.work, 0o755), os.MkdirAll(p.logs, 0o755))
}

// boot boots a machine whose first disk is a cloud image nothing has started
// from yet.
func (p place) boot(ctx context.Context, c Config, m Machine, what, files, key, sshKey string) (*cloudServer, error) {
	seed, err := cloudSeed(ctx, c, p, files, sshKey)
	if err != nil {
		return nil, err
	}
	m.SerialLog = filepath.Join(p.logs, "boot-serial.log")
	log.Printf("booting %s", what)
	vm, err := start(ctx, &m, Media{Seed: seed}, filepath.Join(p.logs, "qemu-boot.txt"))
	if err != nil {
		return nil, err
	}
	h := host{ssh: SSH{Key: key, Port: m.SSHPort, User: cloudUser}, url: m.panel()}
	return &cloudServer{host: h, what: what, vm: vm, serial: m.SerialLog, logs: p.logs}, nil
}

// ready waits until the server has set itself up.
func (s *cloudServer) ready(ctx context.Context) error {
	err := s.ssh.Wait(ctx, 5*time.Second)
	if err == nil {
		s.up = true
		err = WaitForSetUp(ctx, s.url, 5*time.Second)
	}
	if err != nil {
		return fmt.Errorf("%s: %w\nlast console lines:\n%s", s.what, err, tail(s.serial, 30))
	}
	log.Printf("%s has set itself up", s.what)
	return nil
}

// stop saves the server's logs and turns it off.
func (s *cloudServer) stop(ctx context.Context) {
	if s.up {
		if err := s.ssh.CollectLogs(context.WithoutCancel(ctx), s.logs); err != nil {
			log.Printf("collecting the logs of %s: %v", s.what, err)
		}
	}
	s.vm.stop()
}

// clusterScript has a server join the cluster of another one's panel.
const clusterScript = `# Joins a cluster.
set -e
/usr/local/bin/racksail agent join "$1" "$2" --fingerprint "$3"
systemctl restart racksail-agent.service
`

// joinOther adds the other server to the cluster of the first one's panel,
// with the ID that an item's install test names.
func (a *appServer) joinOther(ctx context.Context, id, name string) error {
	if a.other == nil {
		return errors.New("the trial has no other server")
	}
	// No address: the panel can't know the one that QEMU shows it.
	if err := a.change(ctx, "/cluster/servers", map[string]any{"id": id, "spec": map[string]any{"name": name}}, a.every); err != nil {
		return err
	}
	at := "/cluster/servers/" + id
	var ticket struct {
		Token, Fingerprint string
		ChangeSet          changeSet
	}
	if err := a.call(ctx, http.MethodPost, at+"/token", struct{}{}, &ticket); err != nil {
		return err
	}
	if ticket.Token == "" {
		return fmt.Errorf("the panel gave it no token to join with: %+v", ticket.ChangeSet)
	}
	if _, err := a.other.script(ctx, clusterScript, a.hub, ticket.Token, ticket.Fingerprint); err != nil {
		return fmt.Errorf("joining the cluster: %w", err)
	}
	return a.until(ctx, func(ctx context.Context) error {
		var server struct{ Status struct{ Online bool } }
		err := a.call(ctx, http.MethodGet, at, nil, &server)
		if err == nil && !server.Status.Online {
			err = errors.New("the panel says that the server isn't online")
		}
		return err
	})
}

// replicaScript restores the panel's database from what a standby has of it,
// as promoting the standby does, and looks for a text in it.
const replicaScript = `# Looks into the standby's copy of the panel's database.
set -e
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
` + system.RuntimesDir + `/litestream/$1/litestream restore -o "$dir/state.db" file:///srv/racksail/cluster/panel/replica
python3 -I - "$dir/state.db" "$2" <<'END'
import sqlite3, sys

database = sqlite3.connect(sys.argv[1])
state = database.execute("PRAGMA integrity_check").fetchone()[0]
if state != "ok":
    sys.exit("the database that comes back is damaged: " + state)
if not database.execute("SELECT count(*) FROM resources WHERE instr(spec, ?)", sys.argv[2:]).fetchone()[0]:
    sys.exit("the database that comes back is from before the change")
END
`

// standbyTrial has Litestream bring the panel's database to the other server.
type standbyTrial struct {
	*appServer
	// had is the release it was used at last.
	had string
}

// use has what changes in the panel arrive at the standby.
func (s *standbyTrial) use(ctx context.Context, release string) error {
	if err := s.runs(ctx, "racksail-litestream.service", "litestream", release); err != nil {
		return err
	}
	// People update the panel's server first. Until the standby is updated,
	// too, it has the release from before, which has to restore what the new
	// one writes: the panel's server may be lost in between.
	if s.newer == "" && s.other.newer != "" {
		if err := s.arrives(ctx, s.had); err != nil {
			return fmt.Errorf("while the standby still has Litestream %s: %w", s.had, err)
		}
		if err := s.other.update(ctx, s.patience); err != nil {
			return fmt.Errorf("the standby: %w", err)
		}
	}
	s.had = release
	return s.arrives(ctx, release)
}

// arrives changes something in the panel and waits until the standby restores
// a database with that in it, with this release of Litestream.
func (s *standbyTrial) arrives(ctx context.Context, release string) error {
	standby, err := only[struct{ ID string }](ctx, s.appServer, "/cluster/standby-panel")
	if err != nil {
		return err
	}
	text := rand.Text()
	if err := s.apply(ctx, http.MethodPut, "/core/catalogs/"+s.id, map[string]any{"spec": s.catalog.spec("Trial " + text)}, s.every); err != nil {
		return fmt.Errorf("changing something in the panel: %w", err)
	}
	// Litestream may not have written it yet when it's sent the first time.
	if err := s.until(ctx, func(ctx context.Context) error {
		if err := s.change(ctx, "/cluster/standby-panel/"+standby.ID+"/actions/ship", struct{}{}, s.every); err != nil {
			return err
		}
		_, err := s.other.script(ctx, replicaScript, release, text)
		return err
	}); err != nil {
		return fmt.Errorf("having the panel's database at the standby: %w", err)
	}
	return nil
}

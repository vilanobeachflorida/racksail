package remote_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/cwp"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote/remotetest"
	fixtures "github.com/vilanobeachflorida/racksail/test/fixtures/migration"
)

// mbsync connects to the address the panel checked and takes only the
// certificate the server showed for its name, which the system's
// authorities vouched for.
func TestPullMail(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.150", fixtures.Generic(), nil)
	files := env.Machine.Backend().Files
	for _, dir := range []string{"/srv", "/srv/racksail", remote.StagingRoot} {
		if _, err := files.Stat(ctx, dir); err != nil {
			if err := files.Mkdir(ctx, dir, 0o755, system.Owner{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	box := src.Info.Mail["jo@example.org"]
	in := remote.PullMailInput{Addr: src.Addr, Name: "mail.example.org", Username: "jo@example.org", Password: box.Password,
		Dest: remote.StagingDir(store.ID("mig_01h455vb4pex5vsknk084sn02q")) + "/jo/mail"}
	out, err := remote.PullMail.Call(ctx, env.Agent, in, agent.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Messages != 3 {
		t.Errorf("%d messages came over", out.Messages)
	}
	if _, err := files.Stat(ctx, in.Dest+"/.Archive/cur"); err != nil {
		t.Errorf("the folder didn't come over beside the inbox: %v", err)
	}
	if entries, _ := files.ReadDir(ctx, "/run/racksail/migration"); len(entries) != 0 {
		t.Errorf("the calls left %+v", entries)
	}

	in.Name = "other.example.org"
	if _, err := remote.PullMail.Call(ctx, env.Agent, in, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "hostname mismatch") {
		t.Errorf("a certificate for another name was taken: %v", err)
	}
	// Without the name, the system's authorities check the certificate
	// against the address, which it doesn't name.
	in.Name = ""
	if _, err := remote.PullMail.Call(ctx, env.Agent, in, agent.CallOptions{}); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("a certificate that doesn't name the address was taken: %v", err)
	}
}

// A zone is written beside the old file and renamed over it, so the name
// server never reads half of one, and what failed leaves nothing behind.
func TestUpdateZone(t *testing.T) {
	ctx := context.Background()
	env := remotetest.New(t)
	src := remotetest.Serve(t, "192.0.2.151", fixtures.CWP(), cwp.Queries)
	s := env.Dial(t, src, store.ID("mig_01h455vb4pex5vsknk084sn02q"))
	const file = "/var/named/example.com.db"
	zone := "$TTL 300\nexample.com. 300 IN A 203.0.113.9\n"
	if err := s.UpdateZone(ctx, "example.com", file, []byte(zone)); err != nil {
		t.Fatal(err)
	}
	if got, _ := src.Sim.Written(file); string(got) != zone {
		t.Errorf("the zone is\n%s", got)
	}
	if _, ok := src.Sim.Written(file + ".racksail-new"); ok {
		t.Error("the new file was left beside the zone")
	}
	var progs []string
	for _, argv := range src.Sim.Ran() {
		progs = append(progs, argv[0])
	}
	want := []string{"/usr/bin/cp", "/usr/bin/tee", "/usr/bin/mv", "/usr/sbin/rndc"}
	if !slices.Equal(progs[len(progs)-4:], want) {
		t.Errorf("the source ran %q", progs)
	}
	if err := s.UpdateZone(ctx, "example.org", "/var/named/example.org.db", []byte(zone)); err == nil {
		t.Error("a zone without a file was written")
	}
	if _, ok := src.Sim.Written("/var/named/example.org.db.racksail-new"); ok {
		t.Error("a failed write left its file")
	}
}

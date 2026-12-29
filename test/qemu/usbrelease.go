package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// Servers find a new release by themselves, at night, and install it without
// anyone looking. A run with a release's signed files has the server of an
// earlier one do that before the release is published: it finds the release
// on a mirror, installs it while it goes on running, is sent back, gets it
// once more, and then the release's own image for its stick.

// release is what a server is updated to that finds it by itself.
type release struct {
	tag, version string
	channel      updates.Channel
	// image is the version of its image for sticks. One whose image
	// couldn't be built has none.
	image string
}

// readRelease reads which release a folder has the files of.
func readRelease(dir, arch string) (release, error) {
	var r release
	data, err := os.ReadFile(filepath.Join(dir, updates.ManifestFile))
	if err != nil {
		return r, err
	}
	var manifest updates.Release
	if err := json.Unmarshal(data, &manifest); err != nil {
		return r, fmt.Errorf("reading %s: %w", updates.ManifestFile, err)
	}
	version, ok := strings.CutPrefix(manifest.Tag, "v")
	if !ok {
		return r, fmt.Errorf("%s names the release %q", updates.ManifestFile, manifest.Tag)
	}
	r = release{tag: manifest.Tag, version: version, channel: manifest.Channel}
	data, err = os.ReadFile(filepath.Join(dir, usb.ReleaseImage(arch, false)))
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	image, err := usb.ParseImage(data)
	r.image = image.Version
	return r, err
}

// mirrorHost is this computer as the machines see it. What listens on its
// 127.0.0.1 is there for them.
const mirrorHost = "10.0.2.2"

// mirror serves a release the way Racksail's mirrors do.
type mirror struct {
	url string
	// certificate is what a server has to trust to use it, as PEM.
	certificate string
	srv         *http.Server
}

// startMirror serves the files of a release that are in a folder.
func startMirror(dir string, r release) (*mirror, error) {
	releases, err := json.Marshal([]map[string]any{{"tag_name": r.tag, "draft": false}})
	if err != nil {
		return nil, err
	}
	cert, certificate, err := certificateFor(net.ParseIP(mirrorHost))
	if err != nil {
		return nil, err
	}
	files := http.NewServeMux()
	files.HandleFunc("/"+updates.ReleasesFile, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(releases)
	})
	files.Handle("/"+r.tag+"/", http.StripPrefix("/"+r.tag, http.FileServer(http.Dir(dir))))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	m := &mirror{
		url: fmt.Sprintf("https://%s:%d", mirrorHost, l.Addr().(*net.TCPAddr).Port), certificate: certificate,
		srv: &http.Server{Handler: files, ReadHeaderTimeout: 10 * time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}}},
	}
	go m.srv.ServeTLS(l, "", "")
	return m, nil
}

func (m *mirror) stop() { m.srv.Close() }

// certificateFor makes a certificate for an address, which vouches for
// itself.
func certificateFor(ip net.IP) (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Racksail end-to-end mirror"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IPAddresses: []net.IP{ip},
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), nil
}

// trustScript has the server trust the mirror. Racksail's programs read what
// the server trusts once, when they start.
const trustScript = `# Trusts the mirror.
set -e
mkdir -p /usr/local/share/ca-certificates
cat >/usr/local/share/ca-certificates/racksail-e2e.crt <<'PEM'
%sPEM
update-ca-certificates
systemctl try-restart racksail-agent.service racksail-panel.service
`

// releaseSteps are what happens to a server that finds a release by itself.
func (u *USBRun) releaseSteps() []step {
	steps := []step{
		{"it finds the release " + u.release.tag + " and installs it by itself", u.installsItself},
		{"its disks and their parity are fine", u.disksFine},
		{"it is sent back to the release it had", u.rollBack},
		{"its disks and their parity are fine there, too", u.disksFine},
		{"it installs the release again", u.installAgain},
	}
	if u.release.image != "" {
		steps = append(steps, step{"it gets the release's own image by itself", u.getsImage})
	}
	return append(steps,
		step{"it starts from the image that waits on its stick", u.startNext},
		step{"its disks and their parity are fine at the end", u.disksFine},
		step{"its parity is built from scratch", u.parityAnew})
}

// trustMirror has the server find the release on the mirror. It forgets that
// when it restarts, since a stick keeps only what Racksail knows of.
func (u *USBRun) trustMirror(ctx context.Context) error {
	if _, err := u.app().script(ctx, fmt.Sprintf(trustScript, u.mirror.certificate)); err != nil {
		return fmt.Errorf("having the server trust the mirror: %w", err)
	}
	return u.answers(ctx)
}

// installsItself has the server look for releases, find the one on the
// mirror, and install it without a restart or anyone asking for it. The
// stick gets it, too, for the next start.
func (u *USBRun) installsItself(ctx context.Context) error {
	st, err := u.state(ctx)
	if err != nil {
		return err
	}
	u.first, u.before = st.Image, u.hostname
	if u.next.Version = u.release.image; u.next.Version == "" {
		u.next.Version = u.withOldDebian()
	}
	if u.older, err = PanelVersion(ctx, u.panel); err != nil {
		return err
	}
	before, err := u.ssh.bootID(ctx)
	if err != nil {
		return err
	}
	if err := u.setUpdates(ctx, func(spec map[string]any) {
		spec["channel"], spec["mirrors"], spec["automatic"] = u.release.channel, []string{u.mirror.url}, true
		// Any hour is one for updates then.
		delete(spec, "window")
	}); err != nil {
		return err
	}
	if err := u.trustMirror(ctx); err != nil {
		return err
	}
	if err := u.installed(ctx); err != nil {
		return err
	}
	if after, err := u.ssh.bootID(ctx); err != nil || after != before {
		return errors.Join(err, errors.New("the server restarted for the release"))
	}
	if err := u.rename(ctx, "nas-updated"); err != nil {
		return err
	}
	return u.kept(ctx)
}

// installed waits until the server runs the release and found that it works,
// and its stick has it.
func (u *USBRun) installed(ctx context.Context) error {
	if err := WaitForVersion(ctx, u.panel, u.release.version, time.Second); err != nil {
		return err
	}
	if err := u.answers(ctx); err != nil {
		return err
	}
	if err := until(ctx, "the server doesn't say that the release works", func() (bool, error) {
		s, err := u.updates(ctx)
		if err != nil {
			return false, err
		}
		if last := s.Status.Last; last == nil || last.State != updates.StateConfirmed || last.To != u.release.version {
			return false, fmt.Errorf("its last update is %+v", last)
		}
		return true, nil
	}); err != nil {
		return err
	}
	if err := u.keepsApart(ctx); err != nil {
		return err
	}
	return u.stickHas(ctx, u.withOldDebian())
}

// withOldDebian is the image that a stick gets for a release its server
// installed: that Racksail, with the Debian system there is.
func (u *USBRun) withOldDebian() string {
	return u.release.version + "+" + usb.DebianDate(u.first)
}

// stickHas waits until the stick has an image for the next start, or none.
func (u *USBRun) stickHas(ctx context.Context, next string) error {
	return until(ctx, "the stick doesn't get what the next start needs", func() (bool, error) {
		stick, err := u.panelStick(ctx)
		if err == nil && stick.Status.Next != next {
			err = fmt.Errorf("its next image is %q, not %q", stick.Status.Next, next)
		}
		return err == nil, err
	})
}

// rollBack sends the server back to the release it had, as someone does who
// doesn't like the new one. The older one must leave it be, and be what the
// next start gets, too.
func (u *USBRun) rollBack(ctx context.Context) error {
	s, err := u.updates(ctx)
	if err != nil {
		return err
	}
	if !s.Status.CanRollBack {
		return errors.New("the panel offers no way back")
	}
	// The panel stops for this, and the older one doesn't know that it was
	// asked.
	if err := u.admin.call(ctx, http.MethodPost, "/core/update-settings/"+s.ID+"/actions/rollback", map[string]string{"reason": "The way back is tried."}, nil); err != nil {
		return err
	}
	if err := WaitForVersion(ctx, u.panel, u.older, time.Second); err != nil {
		return err
	}
	if err := u.answers(ctx); err != nil {
		return err
	}
	if err := until(ctx, "the panel doesn't say that it went back", func() (bool, error) {
		s, err := u.updates(ctx)
		if err != nil {
			return false, err
		}
		last, found := s.Status.Last, s.Status.Available
		if last == nil || last.State != updates.StateRolledBack || found == nil || found.Version != u.release.version {
			return false, fmt.Errorf("its last update is %+v, and it found %+v", last, found)
		}
		return true, nil
	}); err != nil {
		return err
	}
	if err := u.namedAgain(ctx, u.before); err != nil {
		return err
	}
	if err := u.stickHas(ctx, ""); err != nil {
		return err
	}
	if err := u.runsOlder(ctx); err != nil {
		return fmt.Errorf("a while after it went back: %w", err)
	}
	// Without the mirror, which it forgets with a restart, it would find
	// what is on GitHub.
	if err := u.setUpdates(ctx, func(spec map[string]any) { spec["automatic"] = false }); err != nil {
		return err
	}
	if err := u.kept(ctx); err != nil {
		return err
	}
	if err := u.reboot(ctx); err != nil {
		return err
	}
	if _, err := u.runs(ctx, u.first, ""); err != nil {
		return err
	}
	return u.runsOlder(ctx)
}

// runsOlder checks that the server is on the release it had.
func (u *USBRun) runsOlder(ctx context.Context) error {
	version, err := PanelVersion(ctx, u.panel)
	if err == nil && version != u.older {
		err = fmt.Errorf("the server runs %s again, not %s", version, u.older)
	}
	return err
}

// installAgain has the older release install the one it went back from, which
// takes someone who asks for it.
func (u *USBRun) installAgain(ctx context.Context) error {
	if err := u.trustMirror(ctx); err != nil {
		return err
	}
	s, err := u.updates(ctx)
	if err != nil {
		return err
	}
	actions := "/core/update-settings/" + s.ID + "/actions/"
	var found struct{ Available *struct{ Version string } }
	if err := u.admin.act(ctx, actions+"check", struct{}{}, &found, time.Second); err != nil {
		return err
	}
	if found.Available == nil || found.Available.Version != u.release.version {
		return fmt.Errorf("the server found %+v", found.Available)
	}
	if err := u.admin.call(ctx, http.MethodPost, actions+"install", map[string]string{"version": u.release.version}, nil); err != nil {
		return err
	}
	return u.installed(ctx)
}

// getsImage has the server look for a newer image, which it puts on its stick
// by itself, as Debian's updates come.
func (u *USBRun) getsImage(ctx context.Context) error {
	if err := u.setUpdates(ctx, func(spec map[string]any) { spec["packages"] = map[string]any{"security": true} }); err != nil {
		return err
	}
	stick, err := u.panelStick(ctx)
	if err != nil {
		return err
	}
	if err := u.admin.change(ctx, "/core/usb-stick/"+stick.ID+"/actions/check_image", struct{}{}, time.Second); err != nil {
		return err
	}
	if err := u.stickHas(ctx, u.next.Version); err != nil {
		return err
	}
	return u.kept(ctx)
}

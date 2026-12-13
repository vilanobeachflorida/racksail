package installer

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// ReleaseFile marks the installer image. Installs and restores erase disks,
// so they run only where it exists.
const ReleaseFile = "/etc/racksail/installer-release"

// Where unattended installs find their answers: AnswersFile at the root of a
// volume labelled AnswersLabel, or the https URL the kernel parameter
// AnswersParam gives.
const (
	AnswersLabel = "RACKSAIL"
	AnswersFile  = "answers.yaml"
	AnswersParam = "racksail.answers"
)

// answersMount is where the answers volume is mounted while it is read: a
// directory of this installer's own. The image runs one on every console,
// they look for the answers at the same moment, and the kernel refuses to
// mount a volume where it is already mounted.
var answersMount = path.Join("/run/racksail/answers", strconv.Itoa(os.Getpid()))

// maxAnswersBytes bounds an answers file; real ones are a few hundred bytes.
const maxAnswersBytes = 1 << 20

// What the installer image says on its consoles before it waits for someone
// there, each on a line of its own, so that the log of a serial console, as
// the end-to-end harness reads one, holds it as it is.
const (
	// NoAnswersNotice comes before the terminal installer asks its
	// questions, when the image found no answers file. The image says it
	// in its terminal's language, as installer.image.asking, and its
	// consoles speak English.
	NoAnswersNotice = "No answers file was found, so the installer asks its questions on this console."
	// AnswersAgainPrompt follows answers the image found that didn't pass
	// the checks, or an install from them that failed before it began, in
	// the terminal's language as installer.image.fix_answers.
	AnswersAgainPrompt = "Fix the answers or what they need, then press Enter to look for them again."
	// RetryPrompt follows a step of the install that failed. The install
	// says it in its answers' language, as installer.unattended.press_enter,
	// and this is its English, which the harness's answers keep.
	RetryPrompt = "Press Enter to try again."
	// RestartPrompt follows an install whose answers leave restarting the
	// server to someone at the console, in their language as
	// installer.unattended.press_enter_restart.
	RestartPrompt = "Press Enter to restart the server."
)

// ConsoleWaits are the lines after which the installer image waits for
// someone at the console.
var ConsoleWaits = []string{NoAnswersNotice, AnswersAgainPrompt, RetryPrompt, RestartPrompt}

// OnImage reports whether this system is the installer image.
func OnImage(ctx context.Context, f system.Files) bool {
	_, err := f.Stat(ctx, ReleaseFile)
	return err == nil
}

// ImageVariant returns the installer image's variant from ReleaseFile:
// standard, or firmware for the image with Debian's non-free firmware.
func ImageVariant(ctx context.Context, f system.Files) string {
	data, err := f.ReadFile(ctx, ReleaseFile, 64<<10)
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "VARIANT_ID="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

// AnswersURL returns the answers URL a kernel command line gives, or "" when
// it gives none. Answers can hold password hashes, so they are fetched over
// HTTPS only.
func AnswersURL(cmdline string) (string, error) {
	for _, field := range strings.Fields(cmdline) {
		v, ok := strings.CutPrefix(field, AnswersParam+"=")
		if !ok {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return "", fmt.Errorf("%s=%s: the answers must be at an https URL, such as https://deploy.example.com/web1.yaml", AnswersParam, v)
		}
		return v, nil
	}
	return "", nil
}

// FindAnswers looks for the answers of an unattended install: at the URL the
// kernel command line gives, then on a volume labelled RACKSAIL. It returns
// where it found them, and no data and no error when there are none.
func FindAnswers(ctx context.Context, b *system.Backend, cmdline string) (data []byte, source string, err error) {
	u, err := AnswersURL(cmdline)
	if err != nil {
		return nil, "", err
	}
	if u != "" {
		rc, err := b.Packages.Fetch(ctx, u)
		if err != nil {
			return nil, u, fmt.Errorf("fetching the answers from %s: %w", u, err)
		}
		defer rc.Close()
		data, err := io.ReadAll(io.LimitReader(rc, maxAnswersBytes+1))
		if err != nil {
			return nil, u, fmt.Errorf("fetching the answers from %s: %w", u, err)
		}
		if len(data) > maxAnswersBytes {
			return nil, u, fmt.Errorf("the answers at %s are larger than 1 MiB", u)
		}
		return data, u, nil
	}
	disks, err := b.Disks.List(ctx)
	if err != nil {
		return nil, "", err
	}
	// The volume may be a disc too, such as the CD image a virtual machine
	// is given.
	discs, err := b.Disks.Optical(ctx)
	if err != nil {
		return nil, "", err
	}
	dev, fstype := answersVolume(append(disks, discs...))
	if dev == "" {
		return nil, "", nil
	}
	data, err = readAnswersVolume(ctx, b, dev, fstype)
	if errors.Is(err, system.ErrNotFound) {
		return nil, dev, fmt.Errorf("%s is labelled %s but has no %s at its root", dev, AnswersLabel, AnswersFile)
	}
	return data, dev, err
}

// AnswersSettle is how long after the machine starts the installer image
// keeps looking for an answers volume it hasn't found yet. The image starts
// the installer on its consoles while USB sticks may still be showing up,
// and an installer that looked once would show its questions to nobody.
const AnswersSettle = 20 * time.Second

// AnswersNetworkWait is how long the installer image keeps trying the URL
// the kernel command line gives for the answers. The image starts the
// installer without waiting for the network, and a DHCP lease, or a switch
// port that listens before it forwards, can take a while.
const AnswersNetworkWait = 2 * time.Minute

// BootWait says how FindAnswersAtBoot waits for answers that aren't there
// yet.
type BootWait struct {
	// Every is how often it looks again.
	Every time.Duration
	// Network is how long it keeps trying the answers' URL, such as
	// AnswersNetworkWait.
	Network time.Duration
	// Retrying, when set, is told why the URL didn't answer, and how much
	// longer it is tried: the first time it doesn't, and again whenever the
	// reason turns from a network that isn't up to a server that answered,
	// or back.
	Retrying func(err error, left time.Duration)
}

// FindAnswersAtBoot is FindAnswers for the installer image. The answers' URL
// is tried until it answers or w.Network has passed. Without a URL, while
// the machine has been up for less than AnswersSettle and no volume holds
// answers yet, it looks again every w.Every, a volume it couldn't read
// included, and then returns what kept it from the answers; later starts,
// and systems that don't say how long they've been up, look once.
func FindAnswersAtBoot(ctx context.Context, b *system.Backend, cmdline string, w BootWait) (data []byte, source string, err error) {
	u, err := AnswersURL(cmdline)
	if err != nil {
		return nil, "", err
	}
	if u != "" {
		deadline := time.Now().Add(w.Network)
		told, down := false, false
		for {
			data, source, err := FindAnswers(ctx, b, cmdline)
			if err == nil {
				return data, source, nil
			}
			left := time.Until(deadline)
			if left <= 0 {
				return nil, source, err
			}
			if w.Retrying != nil && (!told || NetworkDown(err) != down) {
				told, down = true, NetworkDown(err)
				w.Retrying(err, left)
			}
			select {
			case <-ctx.Done():
				return nil, source, ctx.Err()
			case <-time.After(min(w.Every, left)):
			}
		}
	}
	// The uptime is read once; the wait is then measured on this process's
	// own clock. A volume that can't be read yet, as one another console's
	// installer has mounted that moment, may be readable next time.
	var deadline time.Time
	for {
		data, source, err := FindAnswers(ctx, b, cmdline)
		if data != nil {
			return data, source, err
		}
		if deadline.IsZero() {
			up, ok := Uptime(ctx, b.Files)
			if !ok || up >= AnswersSettle {
				return nil, source, err
			}
			deadline = time.Now().Add(AnswersSettle - up)
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, source, err
		}
		select {
		case <-ctx.Done():
			return nil, "", ctx.Err()
		case <-time.After(min(w.Every, left)):
		}
	}
}

// NetworkDown reports whether fetching failed before a server answered: no
// address or route yet, no name server, or nothing in time, which the
// network coming up mends. A server that answered, with an error, a refusal
// or a certificate the installer doesn't accept, means the network is up.
func NetworkDown(err error) bool {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		// A name server that says the name doesn't exist answered.
		return !dns.IsNotFound
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	for _, errno := range []syscall.Errno{syscall.ENETUNREACH, syscall.ENETDOWN, syscall.EHOSTUNREACH, syscall.EHOSTDOWN, syscall.EADDRNOTAVAIL, syscall.ETIMEDOUT} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// RetryingAnswers says in the words' language why the installer tries the
// answers' URL again after err, and for how much longer: left.
func RetryingAnswers(w Words, err error, left time.Duration) string {
	wait := HumanDuration(w, left.Round(time.Second))
	if NetworkDown(err) {
		return w.T("installer.image.retrying_network_down", "error", err.Error(), "wait", wait)
	}
	return w.T("installer.image.retrying_network_up", "error", err.Error(), "wait", wait)
}

// HumanDuration says how long a wait is in the words' language, such as
// "a minute" or "90 seconds": in minutes when it is whole minutes, else in
// seconds.
func HumanDuration(w Words, d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return w.T("installer.duration.minutes", "count", int(d/time.Minute))
	}
	return w.T("installer.duration.seconds", "count", int(d.Round(time.Second)/time.Second))
}

// Uptime reads how long the machine has been running from /proc/uptime.
func Uptime(ctx context.Context, f system.Files) (time.Duration, bool) {
	data, err := f.ReadFile(ctx, "/proc/uptime", 256)
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, false
	}
	seconds, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || seconds < 0 {
		return 0, false
	}
	return time.Duration(seconds * float64(time.Second)), true
}

// answersVolume finds the volume labelled RACKSAIL: a partition of a USB
// stick, or a whole device such as a CD or a stick formatted without a
// partition table.
func answersVolume(disks []system.Disk) (dev, fstype string) {
	usable := func(fs, label string) bool {
		return strings.EqualFold(label, AnswersLabel) && (fs == "vfat" || fs == "iso9660" || fs == "exfat")
	}
	for _, d := range disks {
		if d.System {
			continue
		}
		if usable(d.FSType, d.Label) {
			return d.Path, d.FSType
		}
		for _, p := range d.Partitions {
			if usable(p.FSType, p.Label) {
				return p.Path, p.FSType
			}
		}
	}
	return "", ""
}

// readAnswersVolume mounts the volume read-only just long enough to read the
// answers file.
func readAnswersVolume(ctx context.Context, b *system.Backend, dev, fstype string) ([]byte, error) {
	if err := mkdirAll(ctx, b.Files, answersMount); err != nil {
		return nil, err
	}
	// Each installer has a mount point of its own, so it doesn't leave one
	// behind each time the image starts it; one still mounted stays.
	defer func() { _ = b.Files.Remove(ctx, answersMount) }()
	if err := b.Mounts.Mount(ctx, system.Mount{Source: dev, Target: answersMount, FSType: fstype, Options: []string{"ro", "nosuid", "nodev", "noexec"}}); err != nil {
		return nil, err
	}
	data, readErr := b.Files.ReadFile(ctx, path.Join(answersMount, AnswersFile), maxAnswersBytes)
	if err := b.Mounts.Unmount(ctx, answersMount); err != nil && readErr == nil {
		readErr = err
	}
	return data, readErr
}

func mkdirAll(ctx context.Context, f system.Files, p string) error {
	if _, err := f.Stat(ctx, p); err == nil {
		return nil
	}
	if parent := path.Dir(p); parent != p {
		if err := mkdirAll(ctx, f, parent); err != nil {
			return err
		}
	}
	if err := f.Mkdir(ctx, p, 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		return err
	}
	return nil
}

// installedMarker is left in the installer image's memory once an install
// has finished. The image starts the installer again on its consoles
// whenever it exits, and the marker keeps it from installing a second time
// before the machine restarts.
const installedMarker = "/run/racksail/installed"

// MarkInstalled records that this image has finished an install.
func MarkInstalled(ctx context.Context, f system.Files) error {
	if err := mkdirAll(ctx, f, path.Dir(installedMarker)); err != nil {
		return err
	}
	return f.WriteFile(ctx, installedMarker, []byte("installed\n"), 0o644, system.Owner{})
}

// Installed reports whether this image has finished an install since it
// started.
func Installed(ctx context.Context, f system.Files) bool {
	_, err := f.Stat(ctx, installedMarker)
	return err == nil
}

// usbMount is where a USB stick is mounted while the log is written to it.
const usbMount = "/run/racksail/usb"

// LogFile names the install log on a USB stick.
const LogFile = "racksail-install.log"

// logVolume finds the FAT volume of a removable disk to write the log to,
// the one labelled RACKSAIL first.
func logVolume(disks []system.Disk) (dev, fstype string) {
	if dev, fstype := answersVolume(disks); dev != "" && fstype != "iso9660" {
		return dev, fstype
	}
	for _, d := range disks {
		if d.System || !d.Removable {
			continue
		}
		if d.FSType == "vfat" || d.FSType == "exfat" {
			return d.Path, d.FSType
		}
		for _, p := range d.Partitions {
			if p.FSType == "vfat" || p.FSType == "exfat" {
				return p.Path, p.FSType
			}
		}
	}
	return "", ""
}

// ExportLog writes an install's log to a USB stick, so it can be read on
// another computer when an install fails. It returns the stick's device.
func ExportLog(ctx context.Context, b *system.Backend, log []byte) (string, error) {
	disks, err := b.Disks.List(ctx)
	if err != nil {
		return "", err
	}
	dev, fstype := logVolume(disks)
	if dev == "" {
		return "", errors.New("no USB stick with a FAT filesystem is plugged in")
	}
	if err := mkdirAll(ctx, b.Files, usbMount); err != nil {
		return "", err
	}
	if err := b.Mounts.Mount(ctx, system.Mount{Source: dev, Target: usbMount, FSType: fstype, Options: []string{"nosuid", "nodev", "noexec"}}); err != nil {
		return "", err
	}
	writeErr := b.Files.WriteFile(ctx, path.Join(usbMount, LogFile), log, 0o644, system.Owner{})
	if err := b.Mounts.Unmount(ctx, usbMount); err != nil && writeErr == nil {
		writeErr = err
	}
	return dev, writeErr
}

var githubUser = lazyregexp.New(`^[A-Za-z0-9](?:[A-Za-z0-9]|-[A-Za-z0-9]){0,38}$`)

// keyTypes are the SSH public key types the admin's account accepts.
var keyTypes = []string{
	"ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
	"sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com",
}

// ParseAuthorizedKeys returns the public keys of an authorized_keys-style
// list, such as github.com/<user>.keys, with comment set as each key's
// comment. Blank lines and comments are skipped; any other line that isn't a
// key is an error.
func ParseAuthorizedKeys(data []byte, comment string) ([]string, error) {
	var keys []string
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || !slices.Contains(keyTypes, fields[0]) {
			return nil, fmt.Errorf("line %d isn't an SSH public key", i+1)
		}
		if _, err := base64.StdEncoding.DecodeString(fields[1]); err != nil || len(fields[1]) < 16 {
			return nil, fmt.Errorf("line %d isn't an SSH public key", i+1)
		}
		key := fields[0] + " " + fields[1]
		if comment != "" {
			key += " " + comment
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// FetchGitHubKeys returns the public keys GitHub publishes for an
// account.
func FetchGitHubKeys(ctx context.Context, p system.Packages, user string) ([]string, error) {
	if !githubUser.MatchString(user) {
		return nil, fmt.Errorf("%q isn't a GitHub account name", user)
	}
	u := "https://github.com/" + user + ".keys"
	rc, err := p.Fetch(ctx, u)
	if err != nil {
		return nil, fmt.Errorf("fetching %s's keys from GitHub: %w", user, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxAnswersBytes))
	if err != nil {
		return nil, fmt.Errorf("fetching %s's keys from GitHub: %w", user, err)
	}
	keys, err := ParseAuthorizedKeys(data, "github.com/"+user)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", u, err)
	}
	return keys, nil
}

// ImportGitHubKeys adds the public keys GitHub publishes for the answers'
// GitHub account to the admin's SSH keys. An account with no keys is an
// error when the admin has no other way to sign in.
func ImportGitHubKeys(ctx context.Context, p system.Packages, a *Answers) error {
	user := a.Account.GitHubKeys
	if user == "" {
		return nil
	}
	keys, err := FetchGitHubKeys(ctx, p, user)
	if err != nil {
		return err
	}
	if len(keys) == 0 && a.Account.PasswordHash == "" && len(a.Account.SSHKeys) == 0 {
		return fmt.Errorf("the GitHub account %s has no SSH keys, and the admin has no other way to sign in", user)
	}
	for _, k := range keys {
		if !slices.ContainsFunc(a.Account.SSHKeys, func(have string) bool { return sameKey(have, k) }) {
			a.Account.SSHKeys = append(a.Account.SSHKeys, k)
		}
	}
	return nil
}

// sameKey compares two keys without their comments.
func sameKey(a, b string) bool {
	fa, fb := strings.Fields(a), strings.Fields(b)
	return len(fa) >= 2 && len(fb) >= 2 && fa[0] == fb[0] && fa[1] == fb[1]
}

package remote

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Programs every call runs, at the paths Debian installs them.
const (
	programSSH     = "/usr/bin/ssh"
	programKeyscan = "/usr/bin/ssh-keyscan"
	programSSHPass = "/usr/bin/sshpass"
	programRsync   = "/usr/bin/rsync"
	programMbsync  = "/usr/bin/mbsync"
)

// hostAlias is the name a source's host key is kept under in a call's
// known_hosts, whatever address the call reaches it at.
const hostAlias = "racksail-source"

// scratch names the files a call keeps in its private directory.
const (
	keyFile        = "key"
	passwordFile   = "password"
	knownHostsFile = "known_hosts"
	mbsyncFile     = "mbsyncrc"
)

// safeArgument is what the remote shell reads as it is, without quotes.
var safeArgument = regexp.MustCompile(`^[A-Za-z0-9_./=:,@%+-]+$`)

// shellQuote writes an argument so a POSIX shell reads it as one word,
// whatever it holds.
func shellQuote(s string) string {
	if safeArgument.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RemoteCommand is the command line ssh sends the source, whose sshd hands
// it to the user's shell: the argument vector, each argument quoted, run
// with the C locale so programs print what parsers expect.
func RemoteCommand(argv []string) string {
	parts := append([]string(nil), remotePrefix...)
	for _, a := range argv {
		parts = append(parts, shellQuote(a))
	}
	return strings.Join(parts, " ")
}

// sshOptions are the options of every connection to a source: no
// configuration, agent, forwarding or command of this server's, the
// source's host key pinned under an alias, and only the key or the
// password the call was given.
func sshOptions(dir string, port int, password bool) []string {
	if port == 0 {
		port = 22
	}
	opts := []string{
		"-F", "/dev/null",
		"-p", strconv.Itoa(port),
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + dir + "/" + knownHostsFile,
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "HostKeyAlias=" + hostAlias,
		"-o", "CheckHostIP=no",
		"-o", "UpdateHostKeys=no",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no",
		"-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no",
		"-o", "ProxyCommand=none",
		"-o", "ProxyJump=none",
		"-o", "ConnectTimeout=20",
		"-o", "ServerAliveInterval=30",
		"-o", "ServerAliveCountMax=4",
		"-o", "IdentitiesOnly=yes",
		"-o", "LogLevel=ERROR",
	}
	if password {
		return append(opts,
			"-o", "BatchMode=no",
			"-o", "PubkeyAuthentication=no",
			"-o", "PreferredAuthentications=password,keyboard-interactive",
			"-o", "NumberOfPasswordPrompts=1",
		)
	}
	return append(opts,
		"-o", "BatchMode=yes",
		"-o", "IdentityFile="+dir+"/"+keyFile,
		"-o", "PasswordAuthentication=no",
		"-o", "KbdInteractiveAuthentication=no",
		"-o", "PreferredAuthentications=publickey",
	)
}

// sshCommand is the program and arguments that reach a source, ending
// before its destination: ssh, behind sshpass when the call signs in with a
// password, which sshpass reads from the call's directory.
func sshCommand(dir string, port int, password bool) []string {
	var out []string
	if password {
		out = append(out, programSSHPass, "-f", dir+"/"+passwordFile)
	}
	return append(append(out, programSSH), sshOptions(dir, port, password)...)
}

// sshArgs are the arguments of the program sshCommand starts that run a
// command on a source as user at addr.
func sshArgs(dir string, port int, password bool, user string, addr netip.Addr, argv []string) (string, []string) {
	cmd := sshCommand(dir, port, password)
	args := append(cmd[1:], "-l", user, "--", addr.String(), RemoteCommand(argv))
	return cmd[0], args
}

// rsyncHost writes an address as rsync reads the host of a remote path.
func rsyncHost(addr netip.Addr) string {
	if addr.Is6() && !addr.Is4In6() {
		return "[" + addr.String() + "]"
	}
	return addr.Unmap().String()
}

// PullSpec is what a copy with rsync takes.
type PullSpec struct {
	Dir      string
	Port     int
	Password bool
	User     string
	Addr     netip.Addr
	// Source is the path on the source and Dest where it goes; a
	// directory's contents mirror into Dest, files it no longer has
	// removed, and a file is copied as Dest.
	Source, Dest string
	Directory    bool
	Exclude      []string
	// BandwidthKiB caps the copy, in KiB a second; none when zero.
	BandwidthKiB int
}

// rsyncArgs are rsync's arguments for a copy: links kept as links, and
// those that lead out of what is copied left out, permissions without
// set-ID and sticky bits, times, nothing that is a device or a special
// file, and owners left to the user rsync runs as.
func rsyncArgs(p PullSpec) []string {
	args := []string{
		"--recursive", "--links", "--safe-links", "--perms", "--chmod=ug-s,a-t", "--times",
		"--partial", "--timeout=300", "--stats", "--human-readable=0",
		"--rsh=" + strings.Join(sshCommand(p.Dir, p.Port, p.Password), " "),
	}
	if p.Directory {
		args = append(args, "--delete", "--delete-excluded")
	}
	if p.BandwidthKiB > 0 {
		args = append(args, "--bwlimit="+strconv.Itoa(p.BandwidthKiB))
	}
	for _, x := range p.Exclude {
		args = append(args, "--exclude="+x)
	}
	src, dest := p.Source, p.Dest
	if p.Directory {
		src, dest = strings.TrimSuffix(src, "/")+"/", strings.TrimSuffix(dest, "/")+"/"
	}
	return append(args, "--", p.User+"@"+rsyncHost(p.Addr)+":"+src, dest)
}

// PullStats is what rsync's --stats said of a copy.
type PullStats struct {
	Files       int64 `json:"files" doc:"Files the source has"`
	Transferred int64 `json:"transferred" doc:"Files copied this time"`
	Bytes       int64 `json:"bytes" doc:"What the files take, in bytes"`
	Sent        int64 `json:"sent" doc:"Bytes copied this time"`
}

// rsyncStatLines are the lines of rsync's --stats that PullStats keeps.
var rsyncStatLines = map[string]func(*PullStats, int64){
	"Number of files":                     func(s *PullStats, n int64) { s.Files = n },
	"Number of regular files transferred": func(s *PullStats, n int64) { s.Transferred = n },
	"Total file size":                     func(s *PullStats, n int64) { s.Bytes = n },
	"Total transferred file size":         func(s *PullStats, n int64) { s.Sent = n },
}

// ParseRsyncStats reads what rsync's --stats printed. Lines it doesn't
// know are skipped, so a later rsync's additions don't matter.
func ParseRsyncStats(out []byte) PullStats {
	var s PullStats
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	for sc.Scan() {
		name, value, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		set, known := rsyncStatLines[strings.TrimSpace(name)]
		if !known {
			continue
		}
		fields := strings.Fields(strings.ReplaceAll(value, ",", ""))
		if len(fields) == 0 {
			continue
		}
		if n, err := strconv.ParseInt(fields[0], 10, 64); err == nil && n >= 0 {
			set(&s, n)
		}
	}
	return s
}

// HostKey is a key a source's SSH server answered with.
type HostKey struct {
	// Type is the key's algorithm, such as ssh-ed25519.
	Type string `json:"type" doc:"The key's algorithm, such as ssh-ed25519"`
	// Fingerprint is its SHA256 fingerprint, as ssh-keygen -l prints it.
	Fingerprint string `json:"fingerprint" doc:"Its SHA256 fingerprint, as ssh-keygen -l prints it" example:"SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"`
	// Key is the key itself, as known_hosts and authorized_keys write it.
	Key string `json:"key" doc:"The key, as known_hosts writes it after the host"`
}

// Fingerprint is the SHA256 fingerprint of a public key written as
// known_hosts has it after the host, such as "ssh-ed25519 AAAA...".
func Fingerprint(key string) (string, error) {
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key))
	if err != nil {
		return "", fmt.Errorf("the host key can't be read: %w", err)
	}
	return ssh.FingerprintSHA256(pub), nil
}

// maxHostKeys bounds the keys a server's answer may list.
const maxHostKeys = 16

// ParseKeyscan reads what ssh-keyscan printed: one host key a line, after
// the host, with comments and lines it can't read left out.
func ParseKeyscan(out []byte) []HostKey {
	var keys []HostKey
	seen := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	for sc.Scan() && len(keys) < maxHostKeys {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		key := fields[1] + " " + fields[2]
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(key))
		if err != nil || seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, HostKey{Type: pub.Type(), Fingerprint: ssh.FingerprintSHA256(pub), Key: key})
	}
	return keys
}

// knownHosts is the known_hosts of a call: the source's one key, under the
// alias ssh is told to look it up by.
func knownHosts(key string) []byte {
	return []byte(hostAlias + " " + key + "\n")
}

// MatchKey returns the key among keys whose fingerprint is the one pinned.
func MatchKey(keys []HostKey, fingerprint string) (HostKey, bool) {
	for _, k := range keys {
		if k.Fingerprint == fingerprint {
			return k, true
		}
	}
	return HostKey{}, false
}

// checkKnown checks that a host key given with a call is one line of a key
// whose fingerprint is the pinned one.
func checkKnown(key, fingerprint string) error {
	if strings.ContainsAny(key, "\r\n\x00") || len(key) > 16<<10 {
		return errors.New("the host's key is one line")
	}
	fp, err := Fingerprint(key)
	if err != nil {
		return err
	}
	if fp != fingerprint {
		return fmt.Errorf("the host's key has the fingerprint %s, not the pinned %s", fp, fingerprint)
	}
	return nil
}

// IMAPSpec is what a copy of mailboxes with mbsync takes.
type IMAPSpec struct {
	Addr     netip.Addr
	Port     int
	Username string
	Password string
	// STARTTLS speaks plain IMAP and upgrades, as servers on port 143 do;
	// otherwise the connection is TLS from the start, as on port 993.
	STARTTLS bool
	// Dest is the Maildir the mail goes to, with its folders beside the
	// inbox, as Dovecot keeps them.
	Dest string
	// Name is the server's name, which its certificate is checked against.
	Name string
}

// mbsyncQuote writes a value as mbsync reads a quoted string.
func mbsyncQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// mbsyncConfig is mbsync's configuration for one copy: every folder of the
// mailbox pulled into a Maildir, nothing ever deleted on either side, the
// dates mail arrived on kept, and what was copied remembered beside each
// folder, so the next copy only brings what arrived since.
func mbsyncConfig(s IMAPSpec) []byte {
	port := s.Port
	tlsType := "IMAPS"
	if s.STARTTLS {
		tlsType = "STARTTLS"
	}
	if port == 0 {
		port = 993
		if s.STARTTLS {
			port = 143
		}
	}
	host := s.Addr.Unmap().String()
	var b strings.Builder
	fmt.Fprintf(&b, "IMAPAccount source\n")
	fmt.Fprintf(&b, "Host %s\n", host)
	fmt.Fprintf(&b, "Port %d\n", port)
	fmt.Fprintf(&b, "User %s\n", mbsyncQuote(s.Username))
	fmt.Fprintf(&b, "Pass %s\n", mbsyncQuote(s.Password))
	fmt.Fprintf(&b, "TLSType %s\n", tlsType)
	fmt.Fprintf(&b, "TLSVersions +1.2 +1.3\n")
	fmt.Fprintf(&b, "SystemCertificates yes\n")
	if s.Name != "" {
		// The connection goes to the address checked, and the certificate
		// is checked against the server's name.
		fmt.Fprintf(&b, "CertificateName %s\n", mbsyncQuote(s.Name))
	}
	fmt.Fprintf(&b, "Timeout 120\n\n")
	fmt.Fprintf(&b, "IMAPStore far\nAccount source\n\n")
	fmt.Fprintf(&b, "MaildirStore near\nPath %s/\nInbox %s\nSubFolders Maildir++\n\n", mbsyncQuote(s.Dest), mbsyncQuote(s.Dest))
	fmt.Fprintf(&b, "Channel mail\nFar :far:\nNear :near:\nPatterns *\nCreate Near\nSync Pull\nExpunge None\nRemove None\nCopyArrivalDate yes\nSyncState *\n")
	return []byte(b.String())
}

// sha256Key is a public key's SHA256 fingerprint from its wire form, for
// the simulated server's keys.
func sha256Key(wire []byte) string {
	sum := sha256.Sum256(wire)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

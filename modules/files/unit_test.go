package files

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

var update = flag.Bool("update", false, "rewrite golden files")

// golden compares what was rendered with testdata/<name>, rewriting it with
// -update.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run go test -update to write it)", err)
	}
	if string(want) != string(got) {
		t.Errorf("%s differs from what was rendered:\n%s", name, got)
	}
}

// SHA-512 crypt gives the hashes of Drepper's specification, which every
// PAM module reads, and a hash matches only its own password.
func TestSHA512Crypt(t *testing.T) {
	for _, tc := range []struct {
		password, salt string
		rounds         int
		custom         bool
		want           string
	}{
		{"Hello world!", "saltstring", 5000, false, "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"},
		{"Hello world!", "saltstringsaltstring", 10000, true, "$6$rounds=10000$saltstringsaltst$OW1/O6BYHV6BcXZu8QVeXbDWra3Oeqh0sbHbbMCVNSnCM/UrjmM0Dp8vOuZeHBy/YTBmSK6H9qs/y3RnOaw5v."},
	} {
		salt := tc.salt
		if len(salt) > cryptSaltLen {
			salt = salt[:cryptSaltLen]
		}
		if got := sha512Crypt([]byte(tc.password), []byte(salt), tc.rounds, tc.custom); got != tc.want {
			t.Errorf("sha512Crypt(%q, %q) = %s", tc.password, tc.salt, got)
		}
		if !passwordMatches(tc.want, tc.password) || passwordMatches(tc.want, tc.password+"!") {
			t.Errorf("passwordMatches(%s) is wrong", tc.want)
		}
	}
	h := hashPassword("correct horse")
	if !system.ValidCryptHash(h) || !strings.HasPrefix(h, "$6$") || !passwordMatches(h, "correct horse") || hashPassword("correct horse") == h {
		t.Errorf("hashPassword = %s", h)
	}
	if passwordMatches("$y$j9T$abc$def", "anything") {
		t.Error("a yescrypt hash matched")
	}
}

// A file is compared with a snapshot in stretches with three lines around
// what changed, and stretches close together are one.
func TestDiff(t *testing.T) {
	before := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl\nm\n"
	after := "a\nb\nC\nd\ne\nf\ng\nh\ni\nj\nk\nl\nm\nn\n"
	hunks, added, removed, ok := diffText(before, after)
	if !ok || added != 2 || removed != 1 {
		t.Fatalf("added %d, removed %d, ok %v", added, removed, ok)
	}
	if len(hunks) != 2 {
		t.Fatalf("hunks = %+v", hunks)
	}
	first := hunks[0]
	if first.OldStart != 1 || first.NewStart != 1 || first.OldLines != 6 || first.NewLines != 6 {
		t.Errorf("first hunk = %+v", first)
	}
	var kinds []string
	for _, l := range first.Lines {
		kinds = append(kinds, l.Kind[:1]+l.Text)
	}
	if got := strings.Join(kinds, ","); got != "sa,sb,rc,aC,sd,se,sf" {
		t.Errorf("first hunk's lines = %s", got)
	}
	if last := hunks[1]; last.Lines[len(last.Lines)-1] != (DiffLine{Kind: "added", Text: "n"}) || last.OldStart != 11 || last.NewLines != 4 {
		t.Errorf("last hunk = %+v", last)
	}
	if h, a, r, ok := diffText("same\n", "same\n"); !ok || len(h) != 0 || a != 0 || r != 0 {
		t.Errorf("same text = %v %d %d", h, a, r)
	}
	if _, a, r, ok := diffText("", "one\ntwo\n"); !ok || a != 2 || r != 0 {
		t.Errorf("from nothing: added %d removed %d", a, r)
	}
	// Texts that differ everywhere past the edit limit aren't compared.
	var x, y strings.Builder
	for i := range diffMaxEdits + 10 {
		x.WriteString("x" + string(rune('a'+i%26)) + "\n")
		y.WriteString("y" + string(rune('a'+i%26)) + "\n")
	}
	if _, _, _, ok := diffText(x.String(), y.String()); ok {
		t.Error("texts that differ too much were compared")
	}
}

// The SSH server's settings for logins, their keys and the shell hosts'
// units are rendered from typed input alone.
func TestRender(t *testing.T) {
	for name, s := range map[string]loginSettings{
		"sftp-password.conf": {Kind: LoginSFTP, Login: "acme-designer", Account: "acme", Shown: "example.com", Password: true, Keys: true, Tunables: defaultTunables},
		"sftp-readonly.conf": {Kind: LoginSFTP, Login: "acme-backup", Account: "acme", Shown: "acme", ReadOnly: true, Keys: true, Tunables: sshTunables{MaxSessions: 4, UnusedConnectionTimeout: 600}},
		"shell.conf":         {Kind: LoginShell, Login: "acme-shell", Account: "acme", Keys: true, Binary: system.PackagedRacksail, Tunables: defaultTunables},
	} {
		got, err := renderLoginSettings(s)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		golden(t, name, got)
		if err := checkLoginFile(name, got); err != nil {
			t.Errorf("sshd wouldn't take %s: %v", name, err)
		}
	}
	for _, bad := range []loginSettings{
		{Kind: LoginShell, Login: "acme-shell", Account: "acme", Password: true, Binary: system.PackagedRacksail},
		{Kind: LoginShell, Login: "acme-shell", Account: "acme", Keys: true, Binary: "/srv/racksail/accounts/acme/racksail"},
		{Kind: LoginSFTP, Login: "other-designer", Account: "acme", Shown: "x"},
		{Kind: LoginSFTP, Login: "acme-designer", Account: "acme", Shown: "a b"},
		{Kind: LoginSFTP, Login: "acme-designer", Account: "acme", Shown: "x", Tunables: sshTunables{LogLevel: "LOUD"}},
	} {
		if _, err := renderLoginSettings(bad); err == nil {
			t.Errorf("rendered %+v", bad)
		}
	}
	keys, err := renderKeys(LoginShell, []string{testKey, otherKey})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "shell.keys", keys)
	if strings.Contains(string(keys), "ada@laptop") {
		t.Error("the keys file keeps the keys' comments")
	}
	socket, service, err := renderShellUnits("acme", system.PackagedRacksail)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "racksail-shell-acme.socket", socket)
	golden(t, "racksail-shell-acme.service", service)
	golden(t, "shell-sendmail", renderShellSendmail(system.PackagedRacksail))
	golden(t, "shell-sendmail.ini", renderShellPHPINI(system.PackagedRacksail))
	// The agent takes them as an account's units, with the sandbox
	// security.md requires.
	for name, content := range map[string][]byte{shellSocketUnit("acme"): socket, shellServiceUnit("acme"): service} {
		if err := (agent.EnsureUnitInput{Name: name, Content: content}).Validate(); err != nil {
			t.Errorf("the agent refuses %s: %v", name, err)
		}
	}
	// A setting outside the Match block, or one sshd doesn't know, is
	// refused before the SSH server is reloaded.
	if checkLoginFile("x", []byte("PermitRootLogin yes\nMatch User acme-x\n")) == nil || checkLoginFile("x", []byte("Match User acme-x\n\tMadeUp yes\n")) == nil {
		t.Error("the check took settings sshd wouldn't")
	}
}

// Keys are one public key a line, without options, of a safe algorithm.
func TestKeys(t *testing.T) {
	if _, err := keyFingerprint(testKey); err != nil {
		t.Fatal(err)
	}
	for name, line := range map[string]string{
		"options":   `command="id" ` + testKey,
		"two lines": testKey + "\n" + otherKey,
		"not a key": "ssh-ed25519 AAAA",
		"DSA":       "ssh-dss AAAAB3NzaC1kc3MAAACBAP1/U4EddRIpUt9KnC7s5Of2EbdSPO9EAMMeP4C2USZpRV1AIlH7WT2NWPq/xfW6MPbLm1Vs14E7gB00b/JmYLdrmVClpJ+f6AR7ECLCT7up1/63xhv4O1fnxqimFQ8E+4P208UewwI1VBNaFpEy9nXzrith1yrv8iIDGZ3RSAHHAAAAFQCXYFCPFSMLzLKSuYKi64QL8Fgc9QAAAIEA9+GghdabPd7LvKtcNrhXuXmUr7v6OuqC+VdMCz0HgmdRWVeOutRZT+ZxBxCBgLRJFnEj6EwoFhO3zwkyjMim4TwWeotUfI0o4KOuHiuzpnWRbqN/C/ohNWLx+2J6ASQ7zKTxvqhRkImog9/hWuWfBpKLZl6Ae1UlZAFMO/7PSSoAAACBAPFFMgnIJmcs0ePrDZwOwz/VNs0PDeQgmJp8Wb2iffTRvSSHAzZw3cmAbpJMf2dbOuBCPkxrW1KM4bnlxOubHxDwCDE7J0hRgjj8tFBDbzpXrudgMXZaUe9b8w0g1HCmEf49yC4NJXyuqXgcJgJxDZY+PDaZaqDQp8tWGRrRngg0 dsa",
	} {
		if _, err := keyFingerprint(line); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	fields := checkKeys("spec.sshKeys", []SSHKey{{Name: "a", PublicKey: testKey}, {Name: "b", PublicKey: testKey}, {PublicKey: otherKey}})
	if len(fields) != 2 || fields[0].Path != "spec.sshKeys[1].publicKey" || fields[1].Path != "spec.sshKeys[2].name" {
		t.Errorf("fields = %+v", fields)
	}
	if got := ownName("acme", "acme-designer"); got != "designer" {
		t.Errorf("ownName = %s", got)
	}
	if got := ownName("acme", "Designer@Example.com"); got != "designer" {
		t.Errorf("ownName = %s", got)
	}
	if got := ownName("acme", "shell"); got != "user" {
		t.Errorf("ownName = %s", got)
	}
	if h, ok := cryptOf("{SHA512-CRYPT}$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"); !ok || !strings.HasPrefix(h, "$6$") {
		t.Errorf("cryptOf = %s, %v", h, ok)
	}
	if _, ok := cryptOf("{PLAIN-MD5}1a79a4d60de6718e8e5b326e338ae533"); ok {
		t.Error("a plain digest was taken as a crypt hash")
	}
}

// Validation keeps paths in the account and names to what logins take.
func TestValidation(t *testing.T) {
	for _, in := range []interface{ Validate() error }{
		PathInput{accountInput: accountInput{Account: "acme"}, Path: "../other"},
		PathInput{accountInput: accountInput{Account: "acme"}, Path: "/etc/passwd"},
		PathInput{accountInput: accountInput{Account: "Root"}, Path: "x"},
		PathInput{accountInput: accountInput{Account: "acme"}, Path: "a//b"},
		WriteInput{PathInput: PathInput{accountInput: accountInput{Account: "acme"}, Path: ".trash/x"}},
		MoveInput{accountInput: accountInput{Account: "acme"}, From: "", To: "x"},
		LoginInput{Account: "acme", Login: "other-x", Kind: LoginSFTP},
		LoginInput{Account: "acme", Login: "acme-shell", Kind: LoginShell, Password: "secret"},
		LoginInput{Account: "acme", Login: "acme-x", Kind: LoginSFTP, Keys: []string{`command="sh" ` + testKey}},
		ReadInput{PathInput: PathInput{accountInput: accountInput{Account: "acme"}, Path: "x"}, Version: "/.snapshots/racksail-system/l/root-8a5edab2"},
		agent.TerminalInput{Account: "acme", Dir: "../../etc"},
		agent.TerminalInput{Dir: "x"},
	} {
		if err := in.Validate(); err == nil {
			t.Errorf("%T %+v was taken", in, in)
		}
	}
	if err := (PathInput{accountInput: accountInput{Account: "acme"}, Path: "sites/example.com"}).Validate(); err != nil {
		t.Error(err)
	}
}

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// siteMailPanel is a panel's API as far as a site's mail goes. Its PHP
// answers as the site's would, as the test has it.
type siteMailPanel struct {
	t *testing.T
	// sent is what the site's first script prints, after the RESULT line,
	// and busy how many times sendmail ends with 75 first.
	sent siteMailResult
	busy int
	// down is what mail() does with Postfix stopped.
	down string
	// hostname is the mail server's, and unready how many times the panel
	// lists none first; giveUp, if set, is called at the last of them.
	hostname string
	unready  int
	giveUp   func()

	mu      sync.Mutex
	did     []string
	runs    map[string]string
	mailbox string
}

// mailboxPassword is the password the mailbox was given.
func (p *siteMailPanel) mailboxPassword() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mailbox
}

func (p *siteMailPanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var body map[string]any
	if r.Method != http.MethodGet {
		json.NewDecoder(r.Body).Decode(&body)
	}
	text := func(v any) string { data, _ := json.Marshal(v); return string(data) }
	what := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1")
	switch what {
	case "GET /auth/setup":
		fmt.Fprint(w, `{"required":false}`)
		return
	case "POST /auth/links/use":
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "first", Path: "/", Secure: true, HttpOnly: true})
		fmt.Fprint(w, `{"signedIn":true}`)
		return
	}
	if c, err := r.Cookie("session"); err != nil || c.Value != "first" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case strings.HasPrefix(what, "GET /modules/"):
		fmt.Fprint(w, `{"state":"off"}`)
	case strings.HasPrefix(what, "POST /modules/"):
		p.did = append(p.did, "turn on "+strings.Split(what, "/")[2])
		fmt.Fprint(w, `{"id":"chg_module","state":"applied"}`)
	case what == "POST /core/accounts/open":
		slug, _ := body["slug"].(string)
		p.did = append(p.did, "open "+text(body))
		fmt.Fprintf(w, `{"changeSet":{"id":"chg_%[1]s","state":"applied","changes":[{"op":"create","kind":"core.account","id":"acct_%[1]s"}]}}`, slug)
	case what == "POST /mail/domains", what == "POST /mail/mailboxes":
		if secrets, ok := body["secrets"].(map[string]any); ok && len(secrets["password"].(string)) >= 16 {
			p.mailbox = secrets["password"].(string)
			delete(body, "secrets")
			body["password"] = "given"
		}
		p.did = append(p.did, strings.TrimPrefix(what, "POST ")+" "+text(body))
		fmt.Fprint(w, `{"id":"chg_mail","state":"applied"}`)
	case what == "GET /mail/servers" && p.unready > 0:
		if p.unready--; p.unready == 0 && p.giveUp != nil {
			p.giveUp()
		}
		fmt.Fprint(w, `{"items":[]}`)
	case what == "GET /mail/servers":
		fmt.Fprintf(w, `{"items":[{"id":"mxs_1","spec":{"spam":{"junkScore":6},"protocols":{}},"status":{"phase":"ready","hostname":%q}}]}`, p.hostname)
	case what == "PUT /mail/servers/mxs_1":
		p.did = append(p.did, "mail server "+text(body))
		fmt.Fprint(w, `{"id":"chg_mail","state":"applied"}`)
	case what == "POST /files/shells":
		p.did = append(p.did, "shell "+text(body))
		fmt.Fprint(w, `{"id":"chg_shell","state":"applied"}`)
	case what == "POST /web/sites":
		p.did = append(p.did, "site "+text(body))
		fmt.Fprint(w, `{"id":"chg_site","state":"applied","changes":[{"op":"create","kind":"web.site","id":"site_1"}]}`)
	case what == "POST /web/sites/site_1/actions/run":
		args, _ := body["args"].([]any)
		if body["tool"] != "php" || len(args) != 2 || args[0] != "-r" {
			p.t.Errorf("the site was asked to run %s", text(body))
		}
		code, _ := args[1].(string)
		output := ""
		switch {
		case strings.Contains(code, "Sent while Postfix is stopped"):
			p.did = append(p.did, "send with Postfix stopped")
			output = p.down
		case p.busy > 0:
			p.busy--
			p.did = append(p.did, "send while busy")
			output = `RESULT {"mail":false,"sendmail":75,"sendmailError":"sendmail: nothing was sent: Postfix refused the message: 451 4.7.1 Service unavailable - try again later\n","forged":false,"postfix":{"exit":69,"seconds":0.01}}`
		default:
			p.did = append(p.did, "send")
			result, _ := json.Marshal(p.sent)
			output = "PHP Warning: something\nRESULT " + string(result) + "\n"
		}
		id := fmt.Sprintf("chg_run_%d", len(p.runs))
		p.runs[id] = output
		fmt.Fprintf(w, `{"id":%q,"state":"applied"}`, id)
	case strings.HasPrefix(what, "GET /changesets/chg_run_"):
		id := strings.TrimPrefix(what, "GET /changesets/")
		fmt.Fprintf(w, `{"id":%q,"state":"applied","changes":[{"op":"action","output":{"exitCode":0,"output":%s}}]}`, id, text(p.runs[id]))
	case strings.HasPrefix(what, "GET /changesets/"):
		fmt.Fprintf(w, `{"id":%q,"state":"applied"}`, strings.TrimPrefix(what, "GET /changesets/"))
	default:
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"detail":%q}`, what)
	}
}

// siteMailSudo stands in for the server's sudo: Cyrus's spool has the
// messages $DELIVERED names, with the headers in $HEADERS, and those other
// machines sent, in $TAKEN; systemctl notes what it was asked in $STATE,
// and in the account's shell PHP prints $SHELL_PHP, the sendmail in its
// path ends with $SHELL_SENDMAIL and Postfix's with $SHELL_POSTFIX.
const siteMailSudo = `#!/bin/sh
case "$*" in
"-n -u acme env SSH_ORIGINAL_COMMAND="*" racksail shell join acme")
	cat >/dev/null
	case "${5#SSH_ORIGINAL_COMMAND=}" in
	php) printf '%s\n' "$SHELL_PHP" ;;
	"sendmail -t -i") exit "$SHELL_SENDMAIL" ;;
	"timeout 30 /usr/sbin/sendmail -t -i")
		echo "sendmail: fatal: chdir /var/spool/postfix: No such file or directory"
		exit "$SHELL_POSTFIX" ;;
	*) echo "bash: $5: command not found" >&2; exit 127 ;;
	esac ;;
"-n racksail console reset-password admin")
	printf 'Open this link to choose a new password for admin:\n\n  https://10.0.2.15:8443/activate#rsi_once\n' ;;
"-n grep -rlsF -- "*" /var/spool/cyrus/mail")
	case " $DELIVERED " in
	" sudo ") echo "sudo: a password is required" >&2; exit 1 ;;
	*" ${5%% *} "*)
		echo /var/spool/cyrus/mail/domain/acme.example/user/jo/cyrus.cache
		echo /var/spool/cyrus/mail/domain/acme.example/user/jo/1. ;;
	esac
	case "${5%% *}" in
	from-outside) [ ! -e "$TAKEN/from-outside" ] || echo /var/spool/cyrus/mail/domain/acme.example/user/jo/2. ;;
	signed-in) [ ! -e "$TAKEN/signed-in" ] || echo /var/spool/cyrus/mail/domain/acme.example/user/jo/3. ;;
	esac ;;
"-n sed -n 1,/^\r*$/p /var/spool/cyrus/mail/domain/acme.example/user/jo/1.") printf "$HEADERS" ;;
"-n sed -n 1,/^\r*$/p /var/spool/cyrus/mail/domain/acme.example/user/jo/2.") cat "$TAKEN/from-outside" ;;
"-n sed -n 1,/^\r*$/p /var/spool/cyrus/mail/domain/acme.example/user/jo/3.") cat "$TAKEN/signed-in" ;;
"-n systemctl "*) echo "$*" >> "$STATE" ;;
"-n journalctl "*) echo "postfix/sites/smtpd[123]: connect from localhost[127.0.0.1]" ;;
*) echo "sudo: $*: command not found" >&2; exit 1 ;;
esac
`

// siteMailPython stands in for Python, which connects to a program that
// stopped: $HANGS is what it says when that isn't refused.
const siteMailPython = `#!/bin/sh
cat >/dev/null
[ -z "$HANGS" ] || { echo "$HANGS" >&2; exit 1; }
`

// siteMailSent is what the site's first script prints when all is well, and
// siteMailAll are the messages that arrive then, with the headers in
// siteMailTagged.
var siteMailSent = func() siteMailResult {
	r := siteMailResult{Mail: true}
	r.Postfix.Exit, r.Postfix.Seconds, r.Postfix.Said = 75, 0.02, "sendmail: fatal: chdir /var/spool/postfix: No such file or directory"
	return r
}()

const (
	siteMailAll    = "mail() sendmail shell-mail() shell-sendmail"
	siteMailTagged = "Return-Path: <acme@mail.example.net>\r\nX-Racksail-Account: acme\r\nSubject: mail() token\r\n\r\n"
)

// siteMailRun is one run of checkSiteMail against stand-ins: all is well
// but what it says.
type siteMailRun struct {
	ctx                context.Context
	panel              *siteMailPanel
	delivered, headers string
	shell              map[string]string
	fault              string // what the mail server gets wrong for other machines
	timeout            time.Duration
}

// checkSite runs checkSiteMail, and returns what it asked systemctl for.
func checkSite(t *testing.T, r siteMailRun) (string, error) {
	t.Helper()
	siteMailRetry = time.Millisecond
	p := cmp.Or(r.panel, &siteMailPanel{})
	if p.sent == (siteMailResult{}) {
		p.sent = siteMailSent
	}
	p.t, p.runs, p.hostname = t, map[string]string{}, cmp.Or(p.hostname, "example.com")
	p.down = cmp.Or(p.down, "sendmail: nothing was sent: Postfix isn't taking mail; try again later\nRESULT {\"mail\":false,\"seconds\":0.05}\n")
	mail := newMailServer(t, p, r.fault)
	state := filepath.Join(t.TempDir(), "systemctl")
	for k, v := range map[string]string{
		"SHELL_PHP": `RESULT {"mail":true}`, "SHELL_SENDMAIL": "0", "SHELL_POSTFIX": "75",
		"DELIVERED": cmp.Or(r.delivered, siteMailAll), "HEADERS": cmp.Or(r.headers, siteMailTagged), "STATE": state, "TAKEN": mail.taken,
	} {
		t.Setenv(k, v)
	}
	for k, v := range r.shell {
		t.Setenv(k, v)
	}
	installStubs(t, map[string]string{"ssh": sshStub, "sudo": siteMailSudo, "python3": siteMailPython})
	srv := httptest.NewTLSServer(p)
	defer srv.Close()
	ctx := r.ctx
	if ctx == nil {
		ctx = t.Context()
	}
	err := checkSiteMail(ctx, SSH{Key: "unused", Port: 22, User: "admin"}, srv.URL, mail.dial, filepath.Join(t.TempDir(), "panel-password"), cmp.Or(r.timeout, time.Minute), time.Millisecond)
	asked, _ := os.ReadFile(state)
	return strings.TrimSpace(string(asked)), err
}

func TestCheckSiteMail(t *testing.T) {
	const all, tagged = siteMailAll, siteMailTagged
	good := siteMailSent
	p := &siteMailPanel{sent: good, busy: 2, unready: 1}
	asked, err := checkSite(t, siteMailRun{panel: p})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"turn on network", "turn on web", "turn on mail", "turn on files",
		`open {"name":"Acme","slug":"acme"}`, `open {"name":"Beta","slug":"beta"}`,
		`/mail/domains {"scope":{"id":"acct_acme","level":"account"},"spec":{"name":"acme.example"}}`,
		`/mail/domains {"scope":{"id":"acct_beta","level":"account"},"spec":{"name":"beta.example"}}`,
		`/mail/mailboxes {"password":"given","scope":{"id":"acct_acme","level":"account"},"spec":{"address":"jo@acme.example","name":"Jo"}}`,
		`site {"scope":{"id":"acct_acme","level":"account"},"spec":{"name":"mailer","stack":"php"}}`,
		`shell {"scope":{"id":"acct_acme","level":"account"},"spec":{}}`,
		"send while busy", "send while busy", "send",
		`mail server {"spec":{"protocols":{"jmap":true,"pop3":true},"spam":{"junkScore":6}}}`,
		"send with Postfix stopped",
	}
	if !slices.Equal(p.did, want) {
		t.Errorf("asked the panel for\n%s\nwant\n%s", strings.Join(p.did, "\n"), strings.Join(want, "\n"))
	}
	if asked != "-n systemctl stop postfix.service\n-n systemctl start postfix.service" {
		t.Errorf("asked systemctl for %q", asked)
	}

	forged := good
	forged.Forged = true
	postfix := good
	postfix.Postfix.Exit = 0
	slow := good
	slow.Postfix.Seconds = 75
	failing := good
	failing.Sendmail, failing.SendmailError = 67, "sendmail: nothing was sent: user 20001 has no name on this server\n"
	for _, tc := range []struct {
		name               string
		panel              *siteMailPanel
		delivered, headers string
		want               string
		shell              map[string]string
	}{
		{"mail() that fails", &siteMailPanel{sent: siteMailResult{Postfix: good.Postfix}}, all, tagged, "mail() didn't send", nil},
		{"sendmail that fails", &siteMailPanel{sent: failing}, all, tagged, "the sendmail in the site's path ended with 67: sendmail: nothing was sent: user 20001 has no name on this server", nil},
		{"a busy server", &siteMailPanel{sent: good, busy: 5}, all, tagged, "the sendmail in the site's path ended with 75", nil},
		{"a forged sender", &siteMailPanel{sent: forged}, all, tagged, "mail() sent a message from beta.example, another account's domain", nil},
		{"a forged sender let through", &siteMailPanel{sent: good}, all + " forged", tagged, "the message from another account's domain arrived", nil},
		{"Postfix's sendmail sending", &siteMailPanel{sent: postfix}, all, tagged, "the sendmail of Postfix's own ended with 0", nil},
		{"Postfix's sendmail hanging", &siteMailPanel{sent: slow}, all, tagged, "after 75.0 seconds", nil},
		{"a message without its account", &siteMailPanel{sent: good}, all, "Subject: mail() token\r\n\r\n", `the message "mail() `, nil},
		{"a message naming its user still", &siteMailPanel{sent: good}, all, tagged + "X-Racksail-Uid: 20001\r\n", "arrived with the headers", nil},
		{"a message that never arrives", &siteMailPanel{sent: good}, "mail()", tagged, `the message "sendmail `, nil},
		{"a spool sudo won't read", &siteMailPanel{sent: good}, "sudo", tagged, `didn't arrive, and looking for it said: sudo: a password is required: context deadline exceeded`, nil},
		{"mail() with Postfix stopped", &siteMailPanel{sent: good, down: "RESULT {\"mail\":true,\"seconds\":0.1}\n"}, all, tagged, "with Postfix stopped, mail() returned true", nil},
		{"mail() waiting with Postfix stopped", &siteMailPanel{sent: good, down: "sendmail: nothing was sent: Postfix isn't taking mail; try again later\nRESULT {\"mail\":false,\"seconds\":31}\n"}, all, tagged, "after 31.0 seconds", nil},
		{"PHP that prints nothing", &siteMailPanel{sent: good, down: "PHP Parse error: syntax error\n"}, all, tagged, "PHP ended with 0, and printed: PHP Parse error: syntax error", nil},
		{"mail() in the shell that fails", &siteMailPanel{sent: good}, all, tagged, "mail() in acme's shell didn't send", map[string]string{"SHELL_PHP": `RESULT {"mail":false}`}},
		{"a shell without PHP", &siteMailPanel{sent: good}, all, tagged, "running PHP in acme's shell: PHP printed no result, and it printed: bash: php: command not found", map[string]string{"SHELL_PHP": "bash: php: command not found"}},
		{"sendmail in the shell that fails", &siteMailPanel{sent: good}, all, tagged, "the sendmail in acme's shell: exit status 69", map[string]string{"SHELL_SENDMAIL": "69"}},
		{"Postfix's sendmail in the shell sending", &siteMailPanel{sent: good}, all, tagged, "the sendmail of Postfix's own in acme's shell ended after", map[string]string{"SHELL_POSTFIX": "0"}},
		{"a shell's messages that never arrive", &siteMailPanel{sent: good}, "mail() sendmail", tagged, `the message "shell-mail() `, nil},
		{"a stopped program that keeps connections waiting", &siteMailPanel{sent: good}, all, tagged, "a connection to a program that stopped: exit status 1: it isn't refused: timed out", map[string]string{"HANGS": "it isn't refused: timed out"}},
	} {
		timeout := time.Minute
		if tc.name == "a message that never arrives" || tc.name == "a spool sudo won't read" || tc.name == "a shell's messages that never arrive" {
			timeout = 2 * time.Second
		}
		_, err := checkSite(t, siteMailRun{panel: tc.panel, delivered: tc.delivered, headers: tc.headers, timeout: timeout, shell: tc.shell})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s must fail with %q: %v", tc.name, tc.want, err)
		} else if !strings.Contains(err.Error(), "the mail server logged: postfix/sites/smtpd[123]") {
			t.Errorf("%s doesn't say what the mail server logged: %v", tc.name, err)
		}
	}
}

// The script finds a connection to a program that stopped refused, on a
// kernel that refuses it: with tcp_rfc1337 Linux leaves it waiting.
func TestStoppedProgramRefuses(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	if v, err := os.ReadFile("/proc/sys/net/ipv4/tcp_rfc1337"); err == nil && strings.TrimSpace(string(v)) != "0" {
		t.Skip("this kernel ignores the resets of new connections")
	}
	installStubs(t, map[string]string{"ssh": sshStub})
	if err := stoppedProgramRefuses(t.Context(), SSH{Key: "unused", Port: 22, User: "admin"}); err != nil {
		t.Error(err)
	}
}

// A site's mail is checked on a server the harness sets up itself, not on
// one an item's trial or a USB stick brings.
func TestSiteMailFlags(t *testing.T) {
	if c, err := parseFlags([]string{"-cloud-image", "debian-13-genericcloud-amd64.qcow2", "-binary", "racksail", "-site-mail"}); err != nil || !c.SiteMail {
		t.Errorf("-site-mail = %+v, %v", c.SiteMail, err)
	}
	for _, args := range [][]string{
		{"-usb-image", "racksail-1.2.3-amd64-usb.img.xz", "-site-mail"},
		{"-iso", "racksail-1.2.3-amd64.iso", "-app", "catalog/apps/notes", "-site-mail"},
	} {
		if _, err := parseFlags(args); err == nil || !strings.Contains(err.Error(), "-site-mail") {
			t.Errorf("%q = %v", args, err)
		}
	}
}

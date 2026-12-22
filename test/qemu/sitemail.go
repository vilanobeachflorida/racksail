package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

// What a PHP site sends, checked on a server: the harness opens two
// accounts, gives each a mail domain, the first a mailbox and a PHP site,
// and has the site send from inside its sandbox, as the panel's Run a tool
// runs PHP there. The message the site sends to its account's mailbox
// arrives tagged with the account; the one that claims the other account's
// domain is refused; Postfix's own sendmail says at once that it can't
// send from there; and with Postfix stopped, sending fails at once, as
// does any connection to a program that stopped. In between, other machines
// use the mail server (mailclients.go).
const (
	siteMailAccount     = "acme"
	siteMailOther       = "beta"
	siteMailDomain      = "acme.example"
	siteMailOtherDomain = "beta.example"
	siteMailbox         = "jo@" + siteMailDomain
	siteMailSite        = "mailer"
	// siteMailSpool is where Cyrus keeps the mailboxes' messages.
	siteMailSpool = "/var/spool/cyrus/mail"
	// siteMailWithin is how long sending may take when it can't be done.
	siteMailWithin = 10 * time.Second
	// siteMailOnTheWay is how long a message the server took may take to
	// arrive in the mailbox.
	siteMailOnTheWay = 3 * time.Minute
)

// siteMailRetry is how long the harness waits before it sends again, while
// the mail server isn't taking mail yet.
var siteMailRetry = 15 * time.Second

// siteMailScript is what the site runs with PHP, with the run's token for
// %[1]s: a message to the account's mailbox from the site's own address
// through mail(), and one through the sendmail in the site's path; one
// that claims the other account's domain; and Postfix's own sendmail, by
// its path. It prints what came of each as JSON.
const siteMailScript = `$r = [];
$r["mail"] = mail("` + siteMailbox + `", "mail() %[1]s", "Sent with mail().\n");
$p = proc_open("sendmail -t -i", [0 => ["pipe", "r"], 2 => ["pipe", "w"]], $pipes);
fwrite($pipes[0], "To: ` + siteMailbox + `\nSubject: sendmail %[1]s\n\nSent with sendmail.\n");
fclose($pipes[0]);
$r["sendmailError"] = stream_get_contents($pipes[2]);
$r["sendmail"] = proc_close($p);
$r["forged"] = mail("` + siteMailbox + `", "forged %[1]s", "Claims another account's domain.\n", "From: ceo@` + siteMailOtherDomain + `");
$t = microtime(true);
exec("/usr/sbin/sendmail -t -i </dev/null 2>&1", $o, $c);
$r["postfix"] = ["exit" => $c, "seconds" => microtime(true) - $t, "said" => implode(" ", $o)];
echo "RESULT ", json_encode($r), "\n";`

// siteMailDownScript sends once more, with Postfix stopped.
const siteMailDownScript = `$t = microtime(true);
$ok = mail("` + siteMailbox + `", "down %[1]s", "Sent while Postfix is stopped.\n");
echo "RESULT ", json_encode(["mail" => $ok, "seconds" => microtime(true) - $t]), "\n";`

// siteMailResult is what siteMailScript prints.
type siteMailResult struct {
	Mail          bool
	Sendmail      int
	SendmailError string
	Forged        bool
	Postfix       struct {
		Exit    int
		Seconds float64
		Said    string
	}
}

// checkSiteMail checks that a PHP site sends mail, and that other machines
// can use the mail server at the ports dial connects to, as the panel's
// first admin, whose password goes in passwordFile, within timeout.
func checkSiteMail(ctx context.Context, s SSH, panel string, dial dialer, passwordFile string, timeout, every time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	log.Print("sending mail from a site")
	password := rand.Text()
	if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0o600); err != nil {
		return err
	}
	p, err := signIn(ctx, s, panel, password)
	if err != nil {
		return err
	}
	mailbox := rand.Text()
	site, err := p.siteToSendFrom(ctx, mailbox, every)
	if err != nil {
		return err
	}
	token := strings.ToLower(rand.Text()[:12])
	// None of these needs another to have worked, and a run that says all
	// that's wrong saves the next.
	var errs []error
	for _, check := range []func() error{
		func() error { return siteSends(ctx, s, p, site, token, every) },
		func() error { return shellSends(ctx, s, token, every) },
		func() error { return clientsUseMail(ctx, s, p, dial, mailbox, token, every) },
		func() error { return siteSendsWithPostfixDown(ctx, s, p, site, token, every) },
		func() error { return stoppedProgramRefuses(ctx, s) },
	} {
		if err := check(); err != nil {
			errs = append(errs, err)
		}
		if ctx.Err() != nil {
			break
		}
	}
	if len(errs) > 0 {
		return errors.Join(append(errs, siteMailLogs(ctx, s))...)
	}
	log.Print("the site's and the shell's mail went out as their account's, what can't go out failed at once, and other machines send the server mail and read it there")
	return nil
}

// siteToSendFrom turns mail, web hosting and shells on, opens the accounts
// with their domains and the mailbox, whose password is given, makes the
// site, whose ID it returns, and gives the first account a shell.
func (p *session) siteToSendFrom(ctx context.Context, mailbox string, every time.Duration) (string, error) {
	if err := p.turnOnAll(ctx, []string{"network", "web", "mail", "files"}, every); err != nil {
		return "", err
	}
	scopes := map[string]map[string]string{}
	for _, slug := range []string{siteMailAccount, siteMailOther} {
		var opened struct{ ChangeSet changeSet }
		if err := p.call(ctx, http.MethodPost, "/core/accounts/open", map[string]string{"slug": slug, "name": strings.ToUpper(slug[:1]) + slug[1:]}, &opened); err != nil {
			return "", fmt.Errorf("opening the account %s: %w", slug, err)
		}
		if err := p.applied(ctx, opened.ChangeSet, every); err != nil {
			return "", fmt.Errorf("opening the account %s: %w", slug, err)
		}
		scopes[slug] = map[string]string{"level": "account", "id": opened.ChangeSet.made("core.account")}
	}
	for _, c := range []struct {
		what, path string
		in         map[string]any
	}{
		{"the mail domain " + siteMailDomain, "/mail/domains", map[string]any{"scope": scopes[siteMailAccount], "spec": map[string]any{"name": siteMailDomain}}},
		{"the mail domain " + siteMailOtherDomain, "/mail/domains", map[string]any{"scope": scopes[siteMailOther], "spec": map[string]any{"name": siteMailOtherDomain}}},
		{"the mailbox " + siteMailbox, "/mail/mailboxes", map[string]any{"scope": scopes[siteMailAccount], "spec": map[string]any{"address": siteMailbox, "name": "Jo"},
			"secrets": map[string]string{"password": mailbox}}},
	} {
		if err := p.change(ctx, c.path, c.in, every); err != nil {
			return "", fmt.Errorf("making %s: %w", c.what, err)
		}
	}
	var set changeSet
	site := map[string]any{"scope": scopes[siteMailAccount], "spec": map[string]any{"name": siteMailSite, "stack": "php"}}
	if err := p.call(ctx, http.MethodPost, "/web/sites", site, &set); err != nil {
		return "", fmt.Errorf("making the site: %w", err)
	}
	id := set.made("web.site")
	if id == "" {
		return "", fmt.Errorf("the panel didn't say which site it made: %+v", set)
	}
	if err := p.applied(ctx, set, every); err != nil {
		return "", fmt.Errorf("making the site: %w", err)
	}
	// The shell the panel's terminal opens, which SSH sign-ins join too.
	if err := p.change(ctx, "/files/shells", map[string]any{"scope": scopes[siteMailAccount], "spec": map[string]any{}}, every); err != nil {
		return "", fmt.Errorf("giving %s a shell: %w", siteMailAccount, err)
	}
	return id, nil
}

// runPHP runs PHP code in a site's sandbox, and reads the line it starts
// with RESULT into out. It returns what PHP printed.
func (p *session) runPHP(ctx context.Context, site, code string, out any, every time.Duration) (string, error) {
	var ran struct {
		ExitCode int
		Output   string
	}
	if err := p.act(ctx, "/web/sites/"+site+"/actions/run", map[string]any{"tool": "php", "args": []string{"-r", code}}, &ran, every); err != nil {
		return "", fmt.Errorf("running PHP in the site: %w", err)
	}
	if found, err := readResult(ran.Output, out); found {
		return ran.Output, err
	}
	return ran.Output, fmt.Errorf("PHP ended with %d, and printed%s", ran.ExitCode, quote(strings.Split(strings.TrimSpace(ran.Output), "\n")))
}

// readResult reads the line PHP printed that starts with RESULT into out,
// and reports whether there was one.
func readResult(output string, out any) (bool, error) {
	for line := range strings.Lines(output) {
		if result, ok := strings.CutPrefix(strings.TrimSpace(line), "RESULT "); ok {
			if err := json.Unmarshal([]byte(result), out); err != nil {
				return true, fmt.Errorf("PHP printed %q: %w", result, err)
			}
			return true, nil
		}
	}
	return false, nil
}

// shellMailScript is what PHP runs in the account's shell, with the run's
// token for %[1]s: mail() to the account's mailbox.
const shellMailScript = `<?php
$ok = mail("` + siteMailbox + `", "shell-mail() %[1]s", "Sent with mail() in the account's shell.\n");
echo "RESULT ", json_encode(["mail" => $ok]), "\n";
`

// shellSends has the account's shell send, as an SSH sign-in to its shell
// login would: with mail() in PHP, and with the sendmail first on its
// path, whose messages must arrive as the site's do; and with Postfix's
// own sendmail, which must fail at once.
func shellSends(ctx context.Context, s SSH, token string, every time.Duration) error {
	out, _, err := inShell(ctx, s, "php", fmt.Sprintf(shellMailScript, token))
	var r struct{ Mail bool }
	found, readErr := readResult(string(out), &r)
	if err == nil && readErr == nil && !found {
		readErr = errors.New("PHP printed no result")
	}
	switch {
	case err != nil || readErr != nil:
		return fmt.Errorf("running PHP in %s's shell: %w, and it printed%s", siteMailAccount, errors.Join(err, readErr), quote(strings.Split(strings.TrimSpace(string(out)), "\n")))
	case !r.Mail:
		return fmt.Errorf("mail() in %s's shell didn't send, and PHP printed%s", siteMailAccount, quote(strings.Split(strings.TrimSpace(string(out)), "\n")))
	}
	message := "To: " + siteMailbox + "\nSubject: shell-sendmail " + token + "\n\nSent with the sendmail in the shell's path.\n"
	if out, _, err := inShell(ctx, s, "sendmail -t -i", message); err != nil {
		return fmt.Errorf("the sendmail in %s's shell: %w: %s", siteMailAccount, err, bytes.TrimSpace(out))
	}
	out, took, err := inShell(ctx, s, "timeout 30 /usr/sbin/sendmail -t -i", "")
	if err == nil || took > siteMailWithin {
		return fmt.Errorf("the sendmail of Postfix's own in %s's shell ended after %.1f seconds (%v): %s", siteMailAccount, took.Seconds(), err, bytes.TrimSpace(out))
	}
	for _, subject := range []string{"shell-mail() " + token, "shell-sendmail " + token} {
		if err := delivered(ctx, s, subject, every); err != nil {
			return err
		}
	}
	return nil
}

// inShell runs a command in the account's shell, with input on its input,
// as an SSH sign-in to the shell's login does, and returns what it printed
// and how long it took.
func inShell(ctx context.Context, s SSH, command, input string) ([]byte, time.Duration, error) {
	start := time.Now()
	out, err := s.Run(ctx, "printf %s '"+base64.StdEncoding.EncodeToString([]byte(input))+"' | base64 -d | sudo -n -u "+siteMailAccount+
		" env SSH_ORIGINAL_COMMAND='"+command+"' racksail shell join "+siteMailAccount)
	return out, time.Since(start), err
}

// siteSends has the site send, once Postfix and Rspamd take mail, and
// checks what came of it.
func siteSends(ctx context.Context, s SSH, p *session, site, token string, every time.Duration) error {
	// Rspamd answers Postfix's milter once it has started, and until then
	// Postfix asks to try again later, as sendmail says with 75.
	var r siteMailResult
	var said string
	for tries := 1; ; tries++ {
		var err error
		if said, err = p.runPHP(ctx, site, fmt.Sprintf(siteMailScript, token), &r, every); err != nil {
			return err
		}
		if r.Sendmail != 75 || tries == 5 {
			break
		}
		log.Printf("the mail server isn't taking mail yet: %s", strings.TrimSpace(r.SendmailError))
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(siteMailRetry):
		}
	}
	var errs []error
	if !r.Mail {
		errs = append(errs, errors.New("mail() didn't send"))
	}
	if r.Sendmail != 0 {
		errs = append(errs, fmt.Errorf("the sendmail in the site's path ended with %d: %s", r.Sendmail, strings.TrimSpace(r.SendmailError)))
	}
	if r.Forged {
		errs = append(errs, fmt.Errorf("mail() sent a message from %s, another account's domain", siteMailOtherDomain))
	}
	if r.Postfix.Exit == 0 || r.Postfix.Seconds > siteMailWithin.Seconds() {
		errs = append(errs, fmt.Errorf("the sendmail of Postfix's own ended with %d after %.1f seconds: %s", r.Postfix.Exit, r.Postfix.Seconds, r.Postfix.Said))
	}
	if len(errs) > 0 {
		return fmt.Errorf("sending from the site: %w; PHP printed%s", errors.Join(errs...), quote(strings.Split(strings.TrimSpace(said), "\n")))
	}
	for _, subject := range []string{"mail() " + token, "sendmail " + token} {
		if err := delivered(ctx, s, subject, every); err != nil {
			return err
		}
	}
	// The refused message would have arrived with the others.
	files, _, err := spoolFiles(ctx, s, "forged "+token)
	if err != nil {
		return err
	}
	if len(files) > 0 {
		return fmt.Errorf("the message from another account's domain arrived: %s", strings.Join(files, ", "))
	}
	return nil
}

// delivered waits for a message to arrive in the mailbox, and checks that it
// is tagged with the account whose site sent it, and with nothing else that
// says who sent it.
func delivered(ctx context.Context, s SSH, subject string, every time.Duration) error {
	headers, err := arrived(ctx, s, subject, every)
	if err != nil {
		return err
	}
	if !strings.Contains(headers, "\nX-Racksail-Account: "+siteMailAccount+"\n") || strings.Contains(headers, "\nX-Racksail-Uid:") {
		return fmt.Errorf("the message %q arrived with the headers\n%s", subject, headers)
	}
	return nil
}

// arrived waits for a message to arrive in the mailbox, and returns its
// headers, each after a line break.
func arrived(ctx context.Context, s SSH, subject string, every time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, siteMailOnTheWay)
	defer cancel()
	var said string
	late := func() error {
		if said != "" {
			said = ", and looking for it said: " + said
		}
		return fmt.Errorf("the message %q didn't arrive%s: %w", subject, said, context.Cause(ctx))
	}
	for {
		files, saying, err := spoolFiles(ctx, s, subject)
		switch {
		case err != nil && ctx.Err() != nil:
			return "", late()
		case err != nil:
			return "", err
		}
		said = saying
		if len(files) > 0 {
			out, err := s.Run(ctx, "sudo -n sed -n '1,/^\\r*$/p' "+files[0])
			if err != nil {
				return "", fmt.Errorf("reading the message %q: %w: %s", subject, err, bytes.TrimSpace(out))
			}
			return "\n" + strings.ReplaceAll(string(out), "\r", ""), nil
		}
		select {
		case <-ctx.Done():
			return "", late()
		case <-time.After(every):
		}
	}
}

// messageFile is the name Cyrus gives a message's file in a mailbox.
var messageFile = regexp.MustCompile(`/[0-9]+\.$`)

// spoolFiles are the files of messages in the mailboxes whose text has
// what is given, which is letters, digits, spaces, hyphens and
// parentheses, and what else looking for them said, such as sudo
// refusing.
func spoolFiles(ctx context.Context, s SSH, text string) (files []string, said string, err error) {
	// grep also ends with 1 when it finds nothing, and with 2 when a file
	// went while it looked, as Cyrus's own files do.
	out, err := s.Run(ctx, "sudo -n grep -rlsF -- '"+text+"' "+siteMailSpool+" || true")
	if err != nil {
		return nil, "", fmt.Errorf("looking for the message %q: %w: %s", text, err, bytes.TrimSpace(out))
	}
	var other []string
	for line := range strings.Lines(string(out)) {
		switch line = strings.TrimSpace(line); {
		case line == "":
		case messageFile.MatchString(line):
			files = append(files, line)
		case !strings.HasPrefix(line, siteMailSpool+"/"):
			other = append(other, line)
		}
	}
	return files, strings.Join(other, " / "), nil
}

// siteSendsWithPostfixDown stops Postfix, has the site send, and starts
// Postfix again.
func siteSendsWithPostfixDown(ctx context.Context, s SSH, p *session, site, token string, every time.Duration) error {
	if out, err := s.Run(ctx, "sudo -n systemctl stop postfix.service"); err != nil {
		return fmt.Errorf("stopping Postfix: %w: %s", err, bytes.TrimSpace(out))
	}
	var r struct {
		Mail    bool
		Seconds float64
	}
	said, err := p.runPHP(ctx, site, fmt.Sprintf(siteMailDownScript, token), &r, every)
	if out, startErr := s.Run(context.WithoutCancel(ctx), "sudo -n systemctl start postfix.service"); startErr != nil {
		err = errors.Join(err, fmt.Errorf("starting Postfix again: %w: %s", startErr, bytes.TrimSpace(out)))
	}
	switch {
	case err != nil:
		return err
	case r.Mail || r.Seconds > siteMailWithin.Seconds() || !strings.Contains(said, "Postfix isn't taking mail"):
		return fmt.Errorf("with Postfix stopped, mail() returned %t after %.1f seconds, and PHP printed%s", r.Mail, r.Seconds, quote(strings.Split(strings.TrimSpace(said), "\n")))
	}
	return nil
}

// refusedScript connects to a program that just stopped from the port an
// earlier connection to it had. The program ended that connection itself, so
// the server still remembers it at the program's end, and what it remembers
// mustn't leave the new connection waiting. The kernel picks a port again
// only now and then, so sending with Postfix stopped alone seldom shows it.
const refusedScript = `exec python3 -I - <<'END'
import socket, sys, time

program = socket.create_server(("127.0.0.1", 0))
address = program.getsockname()
first = socket.create_connection(address)
port = first.getsockname()
served, _ = program.accept()
served.close()
first.recv(1)
first.close()
program.close()
time.sleep(0.5)

again = socket.socket()
again.settimeout(10)
again.bind(port)
try:
    again.connect(address)
except ConnectionRefusedError:
    sys.exit()
except OSError as error:
    sys.exit(f"it isn't refused: {error}")
sys.exit("something took it")
END`

// stoppedProgramRefuses checks that the server refuses a connection to a
// program that stopped at once. What sends a site's mail counts on that for
// Postfix, and edge.WakeProxy for the program of a site that restarts.
func stoppedProgramRefuses(ctx context.Context, s SSH) error {
	if out, err := s.Run(ctx, refusedScript); err != nil {
		return fmt.Errorf("a connection to a program that stopped: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// siteMailLogs is what the mail service, Postfix, Rspamd and Cyrus logged,
// for errors.
func siteMailLogs(ctx context.Context, s SSH) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	out, err := s.Run(ctx, "sudo -n journalctl --unit=racksail-mail-auth.service --unit='postfix@*' --unit=rspamd.service --unit=cyrus-imapd.service --since=-30min --lines=80 --output=cat --no-pager")
	if err != nil {
		return nil
	}
	return fmt.Errorf("the mail server logged%s", quote(strings.Split(strings.TrimSpace(string(out)), "\n")))
}

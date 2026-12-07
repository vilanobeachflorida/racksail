package tui

import (
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/installer"
)

// restoreScreen asks where the old server's backups are and for the backup
// key, then goes on to the install's own questions. The panel restores the
// server once the new one runs.
type restoreScreen struct {
	form form
	err  string
}

// destinationFields are each destination type's fields: the key in the
// destination, the message of its label, and whether it is one of the
// destination's secrets, which the answer carries apart from it.
var destinationFields = map[string][][3]string{
	"s3":    {{"endpoint", "installer.restore.endpoint", ""}, {"bucket", "installer.restore.bucket", ""}, {"prefix", "installer.restore.folder", ""}, {"region", "installer.restore.region", ""}, {"accessKeyId", "installer.restore.access_key_id", ""}, {"secretAccessKey", "installer.restore.secret_key", "secret"}},
	"b2":    {{"bucket", "installer.restore.bucket", ""}, {"prefix", "installer.restore.folder", ""}, {"accountId", "installer.restore.key_id", ""}, {"accountKey", "installer.restore.application_key", "secret"}},
	"sftp":  {{"host", "installer.restore.host", ""}, {"port", "installer.restore.port", ""}, {"user", "installer.restore.user", ""}, {"path", "installer.restore.directory", ""}, {"hostKey", "installer.restore.host_key", ""}, {"privateKey", "installer.restore.private_key", "secret"}},
	"rest":  {{"url", "installer.restore.url", ""}, {"username", "installer.restore.user", ""}, {"password", "installer.restore.password", "secret"}},
	"local": {{"path", "installer.restore.directory", ""}},
}

// destinationExamples show what goes in a field, as it is written.
var destinationExamples = map[string]string{
	"s3.endpoint": "s3.amazonaws.com", "sftp.port": "22", "sftp.hostKey": "ssh-ed25519 AAAA…",
	"rest.url": "https://backup.example.com:8000/web1", "local.path": "/mnt/racksail/usb1/backups",
}

// destinationHints say what goes in a field in words, as the messages
// named.
var destinationHints = map[string]string{
	"s3.prefix": "installer.form.optional", "s3.region": "installer.form.optional", "b2.prefix": "installer.form.optional",
	"sftp.privateKey": "installer.restore.private_key.placeholder", "rest.username": "installer.form.optional",
}

func newRestoreScreen(m *Model) *restoreScreen {
	s := &restoreScreen{}
	typ := choice("type", m.say("installer.restore.type"), []string{m.say("installer.restore.type.s3"), m.say("installer.restore.type.b2"), m.say("installer.restore.type.sftp"), m.say("installer.restore.type.rest"), m.say("installer.restore.type.local")}, []string{"s3", "b2", "sftp", "rest", "local"})
	s.form.fields = []*field{typ}
	for _, t := range typ.values {
		for _, spec := range destinationFields[t] {
			var f *field
			if spec[2] == "secret" {
				f = secret(t+"."+spec[0], m.say(spec[1]))
				f.input.CharLimit = 16 << 10
			} else {
				placeholder := destinationExamples[t+"."+spec[0]]
				if hint, ok := destinationHints[t+"."+spec[0]]; ok {
					placeholder = m.say(hint)
				}
				f = text(t+"."+spec[0], m.say(spec[1]), placeholder, 1024)
			}
			want := t
			f.shown = func() bool { return typ.value() == want }
			s.form.fields = append(s.form.fields, f)
		}
	}
	key := secret("key", m.say("installer.restore.key"))
	key.input.CharLimit = 1024
	snap := text("snapshot", m.say("installer.restore.snapshot"), m.say("installer.restore.snapshot.placeholder"), 64)
	s.form.fields = append(s.form.fields, key, snap)
	if r := m.answers.Restore; r != nil {
		t, _ := r.Destination["type"].(string)
		typ.set(t)
		if fields, ok := r.Destination[t].(map[string]any); ok {
			for k, v := range fields {
				if f := s.form.get(t + "." + k); f != nil {
					switch v := v.(type) {
					case string:
						f.set(v)
					case int:
						f.set(strconv.Itoa(v))
					}
				}
			}
		}
		for k, v := range r.Secrets {
			if f := s.form.get(k); f != nil {
				f.set(v)
			}
		}
		key.set(r.Key)
		snap.set(r.Snapshot)
	}
	return s
}

func (*restoreScreen) title(m *Model) string { return m.say("installer.restore.title") }
func (*restoreScreen) help(m *Model) string  { return m.say("installer.help.form") }

func (s *restoreScreen) focus() tea.Cmd { return s.form.focusField() }

// privateKey puts back the line breaks of an OpenSSH private key pasted
// into a field of one line, which turns them into spaces.
func privateKey(v string) string {
	const begin, end = "-----BEGIN OPENSSH PRIVATE KEY-----", "-----END OPENSSH PRIVATE KEY-----"
	i, j := strings.Index(v, begin), strings.Index(v, end)
	if i < 0 || j < i {
		return v
	}
	body := strings.Join(strings.Fields(v[i+len(begin):j]), "")
	var b strings.Builder
	b.WriteString(begin + "\n")
	for len(body) > 70 {
		b.WriteString(body[:70] + "\n")
		body = body[70:]
	}
	if body != "" {
		b.WriteString(body + "\n")
	}
	b.WriteString(end + "\n")
	return b.String()
}

// read turns the form into the restore answer.
func (s *restoreScreen) read() *installer.Restore {
	f := &s.form
	t := f.value("type")
	dest := map[string]any{}
	r := &installer.Restore{Destination: map[string]any{"type": t, t: dest}, Key: f.get("key").input.Value(), Snapshot: f.value("snapshot")}
	for _, spec := range destinationFields[t] {
		v := f.value(t + "." + spec[0])
		if v == "" {
			continue
		}
		switch {
		case spec[2] == "secret":
			if spec[0] == "privateKey" {
				v = privateKey(f.get(t + "." + spec[0]).input.Value())
			}
			if r.Secrets == nil {
				r.Secrets = map[string]string{}
			}
			r.Secrets[t+"."+spec[0]] = v
		case spec[0] == "port":
			if n, err := strconv.Atoi(v); err == nil {
				dest["port"] = n
			} else {
				dest["port"] = v
			}
		default:
			dest[spec[0]] = v
		}
	}
	return r
}

func (s *restoreScreen) update(m *Model, msg tea.Msg) (screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok && k.String() == "esc" {
		return nil, m.goBack()
	}
	cmd, submit := s.form.update(msg)
	if !submit {
		return nil, cmd
	}
	r := s.read()
	if err := r.Check(); err != nil {
		s.err = err.Error()
		return nil, nil
	}
	s.err = ""
	m.answers.Mode, m.answers.Restore = installer.ModeRestore, r
	return nil, m.go2(newNetworkScreen(m, false))
}

func (s *restoreScreen) view(m *Model) string {
	var b strings.Builder
	b.WriteString(wrap(m.say("installer.restore.lead"), 76))
	b.WriteString("\n\n" + s.form.view(m.st))
	if s.err != "" {
		b.WriteString("\n" + m.st.danger(wrap(s.err, 76)) + "\n")
	}
	return b.String()
}

// describeDestination says where backups are without their credentials.
func describeDestination(w i18n.Words, dest map[string]any) string {
	t, _ := dest["type"].(string)
	fields, _ := dest[t].(map[string]any)
	get := func(k string) string { v, _ := fields[k].(string); return v }
	switch t {
	case "s3":
		return w.Say("installer.restore.destination.s3", "bucket", get("bucket"), "endpoint", get("endpoint"))
	case "b2":
		return w.Say("installer.restore.destination.b2", "bucket", get("bucket"))
	case "sftp":
		return get("host") + ":" + get("path")
	case "rest":
		return get("url")
	case "local":
		return get("path")
	}
	return t
}

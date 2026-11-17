package tui

import (
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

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
// destination, the label, and whether it is one of the destination's
// secrets, which the answer carries apart from it.
var destinationFields = map[string][][3]string{
	"s3":    {{"endpoint", "Endpoint", ""}, {"bucket", "Bucket", ""}, {"prefix", "Folder", ""}, {"region", "Region", ""}, {"accessKeyId", "Access key ID", ""}, {"secretAccessKey", "Secret key", "secret"}},
	"b2":    {{"bucket", "Bucket", ""}, {"prefix", "Folder", ""}, {"accountId", "Key ID", ""}, {"accountKey", "Application key", "secret"}},
	"sftp":  {{"host", "Host", ""}, {"port", "Port", ""}, {"user", "User", ""}, {"path", "Directory", ""}, {"hostKey", "Host key", ""}, {"privateKey", "Private key", "secret"}},
	"rest":  {{"url", "URL", ""}, {"username", "User", ""}, {"password", "Password", "secret"}},
	"local": {{"path", "Directory", ""}},
}

var destinationPlaceholders = map[string]string{
	"s3.endpoint": "s3.amazonaws.com", "s3.prefix": "optional", "s3.region": "optional", "b2.prefix": "optional",
	"sftp.port": "22", "sftp.hostKey": "ssh-ed25519 AAAA…", "sftp.privateKey": "paste the whole key",
	"rest.url": "https://backup.example.com:8000/web1", "rest.username": "optional", "local.path": "/mnt/racksail/usb1/backups",
}

func newRestoreScreen(m *Model) *restoreScreen {
	s := &restoreScreen{}
	typ := choice("type", "Backups are on", []string{"S3-compatible storage", "Backblaze B2", "An SFTP server", "A rest-server", "A disk of this server"}, []string{"s3", "b2", "sftp", "rest", "local"})
	s.form.fields = []*field{typ}
	for _, t := range typ.values {
		for _, spec := range destinationFields[t] {
			var f *field
			if spec[2] == "secret" {
				f = secret(t+"."+spec[0], spec[1])
				f.input.CharLimit = 16 << 10
			} else {
				f = text(t+"."+spec[0], spec[1], destinationPlaceholders[t+"."+spec[0]], 1024)
			}
			want := t
			f.shown = func() bool { return typ.value() == want }
			s.form.fields = append(s.form.fields, f)
		}
	}
	key := secret("key", "Backup key")
	key.input.CharLimit = 1024
	snap := text("snapshot", "Backup", "the newest", 64)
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

func (*restoreScreen) title() string { return "Restore" }
func (*restoreScreen) help() string  { return "↑↓ move · ←→ change · Enter next · Esc back" }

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
	b.WriteString(wrap("Racksail is installed as usual, then the panel restores the old server from its backup: its settings, sites, apps and data. Give the destination as the old server had it, and the backup key saved when its backups were set up.", 76))
	b.WriteString("\n\n" + s.form.view(m.st))
	if s.err != "" {
		b.WriteString("\n" + m.st.danger(wrap(s.err, 76)) + "\n")
	}
	return b.String()
}

// describeDestination says where backups are without their credentials.
func describeDestination(dest map[string]any) string {
	t, _ := dest["type"].(string)
	fields, _ := dest[t].(map[string]any)
	get := func(k string) string { v, _ := fields[k].(string); return v }
	switch t {
	case "s3":
		return "the bucket " + get("bucket") + " on " + get("endpoint")
	case "b2":
		return "the B2 bucket " + get("bucket")
	case "sftp":
		return get("host") + ":" + get("path")
	case "rest":
		return get("url")
	case "local":
		return get("path")
	}
	return t
}

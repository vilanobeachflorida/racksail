package installer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/spec"
)

// Mode is what the installer does.
type Mode string

// Modes.
const (
	// ModeInstall erases the chosen disks and installs from scratch.
	ModeInstall Mode = "install"
	// ModeConvert turns the running Debian 13 system into a Racksail server.
	ModeConvert Mode = "convert"
	// ModeRestore installs and then restores a backup.
	ModeRestore Mode = "restore"
)

// Answers are the answers to the installer's questions.
type Answers struct {
	Format   int      `yaml:"format" json:"format"`
	Mode     Mode     `yaml:"mode" json:"mode"`
	Locale   string   `yaml:"locale,omitempty" json:"locale,omitempty"`
	Keyboard string   `yaml:"keyboard,omitempty" json:"keyboard,omitempty"`
	Hostname string   `yaml:"hostname,omitempty" json:"hostname,omitempty"`
	Mirror   string   `yaml:"mirror,omitempty" json:"mirror,omitempty"`
	Channel  string   `yaml:"channel,omitempty" json:"channel,omitempty"`
	Network  Network  `yaml:"network" json:"network"`
	Disks    Disks    `yaml:"disks" json:"disks"`
	Account  Account  `yaml:"account" json:"account"`
	Restore  *Restore `yaml:"restore,omitempty" json:"restore,omitempty"`
	Reboot   bool     `yaml:"reboot,omitempty" json:"reboot,omitempty"`
}

// Network answers the network question.
type Network struct {
	Mode      string   `yaml:"mode" json:"mode"`
	Interface string   `yaml:"interface,omitempty" json:"interface,omitempty"`
	Address   string   `yaml:"address,omitempty" json:"address,omitempty"`
	Gateway   string   `yaml:"gateway,omitempty" json:"gateway,omitempty"`
	DNS       []string `yaml:"dns,omitempty" json:"dns,omitempty"`
	VLAN      int      `yaml:"vlan,omitempty" json:"vlan,omitempty"`
	IPv6      *IPv6    `yaml:"ipv6,omitempty" json:"ipv6,omitempty"`
}

// IPv6 configures IPv6.
type IPv6 struct {
	Mode    string `yaml:"mode" json:"mode"`
	Address string `yaml:"address,omitempty" json:"address,omitempty"`
	Gateway string `yaml:"gateway,omitempty" json:"gateway,omitempty"`
}

// Disks answers the disks question.
type Disks struct {
	Layout      string   `yaml:"layout" json:"layout"`
	Devices     []string `yaml:"devices,omitempty" json:"devices,omitempty"`
	KeepData    bool     `yaml:"keepData,omitempty" json:"keepData,omitempty"`
	Profile     string   `yaml:"profile,omitempty" json:"profile,omitempty"`
	ConfirmWipe bool     `yaml:"confirmWipe,omitempty" json:"confirmWipe,omitempty"`
}

// Account answers the account question.
type Account struct {
	Username     string   `yaml:"username" json:"username"`
	PasswordHash string   `yaml:"passwordHash,omitempty" json:"passwordHash,omitempty"`
	SSHKeys      []string `yaml:"sshKeys,omitempty" json:"sshKeys,omitempty"`
	GitHubKeys   string   `yaml:"githubKeys,omitempty" json:"githubKeys,omitempty"`
}

// Restore says where the old server's backups are and which to bring back:
// the destination as the old server had it, with its secret fields left
// out, the credentials those fields held, and the backup key saved at the
// key ceremony. Together they are what the backups module calls a server
// source; the newest backup of the server is restored when Snapshot is
// empty.
type Restore struct {
	Destination map[string]any    `yaml:"destination" json:"destination"`
	Secrets     map[string]string `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Key         string            `yaml:"key" json:"key"`
	Snapshot    string            `yaml:"snapshot,omitempty" json:"snapshot,omitempty"`
}

// RestoreFile is where the installer leaves a restore's source in the panel's
// state directory, readable by the panel's user only. The backups module
// starts the restore from it once it runs and removes it.
const RestoreFile = "restore.json"

// RestoreHandover is what the backups module reads from RestoreFile.
type RestoreHandover struct {
	Source struct {
		Destination map[string]any    `json:"destination"`
		Secrets     map[string]string `json:"secrets,omitempty"`
		Key         string            `json:"key"`
	} `json:"source"`
	Snapshot string `json:"snapshot,omitempty"`
}

// Handover renders the restore for RestoreFile.
func (r *Restore) Handover() ([]byte, error) {
	if r == nil {
		return nil, errors.New("the restore mode needs the restore answer")
	}
	var h RestoreHandover
	h.Source.Destination, h.Source.Secrets, h.Source.Key = r.Destination, r.Secrets, r.Key
	h.Snapshot = r.Snapshot
	return json.Marshal(h)
}

// restoreSecretFields are the destination fields that hold credentials,
// which the destination itself leaves empty.
var restoreSecretFields = map[string]string{"s3.secretAccessKey": "s3", "sftp.privateKey": "sftp", "rest.password": "rest", "b2.accountKey": "b2"}

// check enforces what the backups module asks of a server source before it
// reaches the backups, so a typing mistake shows before the disks are
// erased rather than after the new server starts.
func (r *Restore) check() []error {
	var errs []error
	typ, _ := r.Destination["type"].(string)
	switch typ {
	case "local", "s3", "sftp", "rest", "b2":
		if _, ok := r.Destination[typ].(map[string]any); !ok {
			errs = append(errs, fmt.Errorf("restore.destination.%s holds where the %s backups are", typ, typ))
		}
	case "provider":
		errs = append(errs, errors.New("an add-on's destination isn't there until the panel it belongs to is; restore from it in the setup wizard"))
	default:
		errs = append(errs, fmt.Errorf("restore.destination.type %q isn't local, s3, sftp, rest or b2", typ))
	}
	for field, value := range r.Secrets {
		want, ok := restoreSecretFields[field]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("restore.secrets.%s isn't one of a destination's secrets", field))
		case want != typ:
			errs = append(errs, fmt.Errorf("restore.secrets.%s belongs to a %s destination, not %s", field, want, typ))
		case value == "":
			errs = append(errs, fmt.Errorf("restore.secrets.%s is empty", field))
		}
	}
	if key := strings.Join(strings.Fields(r.Key), ""); len(key) < 16 {
		errs = append(errs, errors.New("restore.key is the backup key as it was saved at the key ceremony"))
	}
	return errs
}

// ParseAnswers reads an answers file and checks it.
func ParseAnswers(data []byte) (*Answers, error) {
	if err := spec.ValidateYAML(spec.Answers, data); err != nil {
		return nil, err
	}
	var a Answers
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("reading the answers: %w", err)
	}
	if err := a.Check(); err != nil {
		return nil, err
	}
	return &a, nil
}

// Check enforces the rules the schema can't express.
func (a *Answers) Check() error {
	var errs []error
	if a.Network.Mode == "static" {
		prefix, err := netip.ParsePrefix(a.Network.Address)
		if err != nil || !prefix.Addr().Is4() {
			errs = append(errs, fmt.Errorf("network.address %q must be an IPv4 address with a prefix length, such as 203.0.113.10/24", a.Network.Address))
		}
		gw, err := netip.ParseAddr(a.Network.Gateway)
		if err != nil {
			errs = append(errs, fmt.Errorf("network.gateway %q isn't an address", a.Network.Gateway))
		} else if err == nil && prefix.IsValid() && !prefix.Masked().Contains(gw) {
			errs = append(errs, fmt.Errorf("the gateway %s isn't on the network %s", gw, prefix.Masked()))
		}
	}
	for _, d := range a.Network.DNS {
		if _, err := netip.ParseAddr(d); err != nil {
			errs = append(errs, fmt.Errorf("network.dns: %q isn't an address", d))
		}
	}
	if v6 := a.Network.IPv6; v6 != nil && v6.Mode == "static" {
		if p, err := netip.ParsePrefix(v6.Address); err != nil || !p.Addr().Is6() {
			errs = append(errs, fmt.Errorf("network.ipv6.address %q must be an IPv6 address with a prefix length", v6.Address))
		}
	}
	if a.Mode == ModeRestore {
		if a.Restore == nil {
			errs = append(errs, errors.New("the restore mode needs the restore answer"))
		} else {
			errs = append(errs, a.Restore.check()...)
		}
	}
	if a.Mode != ModeConvert {
		switch a.Disks.Layout {
		case "single":
			if len(a.Disks.Devices) > 1 {
				errs = append(errs, errors.New("the single layout takes one disk"))
			}
		case "mirror":
			if len(a.Disks.Devices) != 2 {
				errs = append(errs, errors.New("the mirror layout takes exactly two disks"))
			}
		case "custom":
			if len(a.Disks.Devices) == 0 || a.Disks.Profile == "" {
				errs = append(errs, errors.New("the custom layout needs devices and a profile"))
			}
		}
		for _, d := range a.Disks.Devices {
			if !strings.HasPrefix(d, "/dev/") {
				errs = append(errs, fmt.Errorf("disk %q must be a /dev path", d))
			}
		}
		if !a.Disks.KeepData && !a.Disks.ConfirmWipe {
			errs = append(errs, fmt.Errorf("the %s mode erases the chosen disks; set disks.confirmWipe to true to go ahead", a.Mode))
		}
	}
	return errors.Join(errs...)
}

// Validate checks answers built in code, as the terminal installer and the
// browser mode build them, as strictly as an answers file is checked.
func (a *Answers) Validate() error {
	data, err := yaml.Marshal(a)
	if err != nil {
		return err
	}
	_, err = ParseAnswers(data)
	return err
}

// Check checks the restore answer on its own, as the terminal installer's
// restore screen does before it asks anything else.
func (r *Restore) Check() error { return errors.Join(r.check()...) }

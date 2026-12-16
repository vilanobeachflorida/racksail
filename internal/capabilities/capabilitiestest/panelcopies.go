package capabilitiestest

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// PanelCopies is a fake of backups.panel-copies, whose copies hold the
// settings a test gives it. They look like the encrypted ones of the
// backups module, and only the key they were written with opens them.
type PanelCopies struct {
	// Err, when set, is what writing a copy answers, and NoKey what
	// everything does that lacks the right key.
	Err, NoKey error

	// BackupKey is the key and its fingerprint in one; there is none yet
	// while it is empty.
	BackupKey string
	// Settings are what a copy holds, and Restored what came back from the
	// last one.
	Settings, Restored string
}

var _ capabilities.PanelCopier = (*PanelCopies)(nil)

// NewPanelCopies returns a fake with a backup key.
func NewPanelCopies(key, settings string) *PanelCopies {
	return &PanelCopies{NoKey: errors.New("the key doesn't open the copy"), BackupKey: key, Settings: settings}
}

// copyHead starts every file that age encrypted.
const copyHead = "age-encryption.org/v1\n"

func (c *PanelCopies) Key(context.Context, store.Reader) (string, error) {
	if c.BackupKey == "" {
		return "", c.NoKey
	}
	return c.BackupKey, nil
}

func (c *PanelCopies) Write(_ context.Context, w io.Writer) error {
	if c.Err != nil {
		return c.Err
	}
	_, err := io.WriteString(w, copyHead+c.BackupKey+" "+c.Settings)
	return err
}

func (c *PanelCopies) Restore(_ context.Context, copied io.Reader, key string, check bool) error {
	data, err := io.ReadAll(copied)
	if err != nil {
		return err
	}
	settings, ok := strings.CutPrefix(string(data), copyHead+key+" ")
	if !ok {
		return c.NoKey
	}
	if !check {
		c.Restored = settings
	}
	return nil
}

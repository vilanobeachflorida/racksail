package capabilities

import (
	"context"
	"io"

	"github.com/vilanobeachflorida/racksail/internal/store"
)

// PanelCopies is backups.panel-copies: the panel's settings in a file that
// only the server's backup key opens. The backups module provides it; a
// server that runs from a USB stick keeps such a copy there, for the day
// the pool with its data is lost.
var PanelCopies = Define[PanelCopier](Info{
	Name: "backups.panel-copies", Title: "The encrypted copy of the panel's settings",
	Description: "Writes the panel's settings, users and secrets to a file that only the backup key opens, and puts them back from one.",
})

// PanelCopier writes copies of the panel's settings, and restores them.
type PanelCopier interface {
	// Key returns the fingerprint of the backup key that copies are
	// encrypted with. While there is none it fails, and says what to do.
	Key(ctx context.Context, rd store.Reader) (fingerprint string, err error)
	// Write writes a copy of the panel's settings to w.
	Write(ctx context.Context, w io.Writer) error
	// Restore puts the settings of a copy in the place of the panel's,
	// which restarts with them. key is the backup key of the server the
	// copy is from, as it was saved. With check, it only makes sure that
	// the copy can be restored.
	Restore(ctx context.Context, copied io.Reader, key string, check bool) error
}

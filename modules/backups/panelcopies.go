package backups

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"

	"filippo.io/age"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// panelCopies provides capabilities.PanelCopies: the copy of the panel's
// state that a backup of the server has, in a file of its own that is
// encrypted with the backup key.
type panelCopies struct{ m *Module }

// copyArchive is where a copy's archive waits for RestorePanelState.
const copyArchive = StagingDir + "/panel-copy/state.tar.gz"

func (c panelCopies) Key(ctx context.Context, rd store.Reader) (string, error) {
	k, err := c.key(ctx, rd)
	return k.Fingerprint, err
}

func (c panelCopies) key(ctx context.Context, rd store.Reader) (backupKey, error) {
	svc := c.m.services()
	if svc == nil {
		return backupKey{}, errors.New("the backups module isn't started")
	}
	return currentKey(ctx, rd, svc.Secrets)
}

func (c panelCopies) Write(ctx context.Context, w io.Writer) error {
	svc := c.m.services()
	if svc == nil {
		return errors.New("the backups module isn't started")
	}
	k, err := c.key(ctx, svc.Store)
	if err != nil {
		return err
	}
	to, err := age.ParseX25519Recipient(k.Recipient)
	if err != nil {
		return fmt.Errorf("the backup key's recipient: %w", err)
	}
	state := c.m.stater(svc)
	if state == nil {
		return errors.New("the panel's state can't be copied here")
	}
	sealed, err := age.Encrypt(w, to)
	if err != nil {
		return err
	}
	if err := state.Save(ctx, sealed); err != nil {
		return err
	}
	return sealed.Close()
}

func (c panelCopies) Restore(ctx context.Context, copied io.Reader, key string, check bool) error {
	svc := c.m.services()
	if svc == nil || svc.Config.Paths.State == "" {
		return errors.New("the panel's state can't be restored here")
	}
	typed, ok := normalizeKey(key)
	if !ok {
		return ErrCopyKey.New()
	}
	id, err := keyIdentity(typed)
	if err != nil {
		return err
	}
	opened, err := age.Decrypt(copied, id)
	var other *age.NoIdentityMatchError
	if errors.As(err, &other) {
		return ErrCopyKey.New()
	}
	if err != nil {
		return ErrCopyFile.Wrap(err)
	}
	dir, err := os.MkdirTemp(svc.Config.Paths.State, ".restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	// age vouches for what it read only once it has read all of it.
	archive := filepath.Join(dir, path.Base(copyArchive))
	if err := writeFrom(archive, opened); err != nil {
		return err
	}
	if err := c.readable(ctx, svc, archive, dir); err != nil || check {
		return err
	}
	streamer, ok := svc.Agent.(agent.Streamer)
	if !ok {
		return errors.New("the agent can't take files here")
	}
	if _, err := agent.EnsureDir.Call(ctx, svc.Agent, agent.EnsureDirInput{Path: path.Dir(copyArchive), Mode: 0o700, Parents: true}, agent.CallOptions{}); err != nil {
		return err
	}
	in, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := streamer.Upload(ctx, agent.UploadInput{Path: copyArchive, Mode: 0o600}, in); err != nil {
		return err
	}
	_, err = RestorePanelState.Call(ctx, svc.Agent, PanelStateInput{Archive: copyArchive}, agent.CallOptions{})
	return err
}

// readable makes sure that this panel can go on with the database in an
// archive of a panel's state, with dir for its work: one from a newer
// Racksail it can't read.
func (c panelCopies) readable(ctx context.Context, svc *modules.Services, archive, dir string) error {
	own, ok := svc.Store.(*store.SQLite)
	if !ok {
		return errors.New("the panel's state can't be restored here")
	}
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return ErrCopyFile.Wrap(err)
	}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err != nil {
			// It ends without a database too.
			return ErrCopyFile.Wrap(err)
		}
		if h.Name != stateDatabase || h.Typeflag != tar.TypeReg {
			continue
		}
		file := filepath.Join(dir, stateDatabase)
		if err := writeFrom(file, tr); err != nil {
			return err
		}
		reads, err := own.DB().Reads(ctx, file)
		if err != nil {
			return ErrCopyFile.Wrap(err)
		}
		if !reads {
			return ErrCopyNewer.New()
		}
		return nil
	}
}

// writeFrom writes a file only the panel reads. What can't be read is the
// copy's fault.
func writeFrom(file string, in io.Reader) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	from := &readFails{r: in}
	_, err = io.Copy(f, from)
	err = errors.Join(err, f.Close())
	if from.err != nil {
		return ErrCopyFile.Wrap(from.err)
	}
	return err
}

// readFails keeps what reading failed with, apart from what writing did.
type readFails struct {
	r   io.Reader
	err error
}

func (f *readFails) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && err != io.EOF {
		f.err = err
	}
	return n, err
}

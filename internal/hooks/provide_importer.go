package hooks

import (
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/secrets"
)

// Importer is what provide.importer providers implement: a source that
// migrations import from, such as another panel reached over SSH or its
// API, or its backup archives. The migration module provides the sources it
// comes with, and add-ons can provide more. Open connects one with the
// settings saved for a migration, whose secret fields hold references.
//
// What a source holds is described in the items of the portable account
// archive, so the modules that import archives import migrations too.
type Importer interface {
	// Scan reads what the source holds, changing nothing there.
	Scan(ctx context.Context) (*ImportInventory, error)
	// Transfers says how the data of the items chosen for import comes
	// over. The migration copies it into its staging directory, where the
	// items' Data paths then point, and copies what changed again just
	// before cutover.
	Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]ImportTransfer, error)
}

// ImportInventory is what a source holds.
type ImportInventory struct {
	// Source describes it, such as "CWP 0.9.8 on old.example.com".
	Source string `json:"source" doc:"What the source is" example:"CWP 0.9.8 on old.example.com"`
	// Accounts are its accounts, each described as a portable archive's
	// manifest describes one.
	Accounts []capabilities.ArchiveManifest `json:"accounts" doc:"The source's accounts with what each has"`
	// Items are what it holds besides its accounts, such as its plans, or
	// a home server's shares, apps and VMs.
	Items []capabilities.ArchiveItem `json:"items,omitempty" doc:"What the source holds besides its accounts, such as plans, shares, apps and VMs"`
	// Warnings are what won't come over as it is, for the migration's plan.
	Warnings []ImportWarning `json:"warnings,omitempty" doc:"What won't come over as it is"`
}

// Validate checks every item of the inventory, and that keys are unique
// within each account and among the source's own items.
func (inv *ImportInventory) Validate() error {
	var errs []error
	check := func(where string, items []capabilities.ArchiveItem) {
		seen := map[string]bool{}
		for _, it := range items {
			if err := it.Validate(); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", where, err))
			}
			if seen[it.Key] {
				errs = append(errs, fmt.Errorf("%s: two items are %s", where, it.Key))
			}
			seen[it.Key] = true
		}
	}
	for _, acct := range inv.Accounts {
		if acct.Account.Slug == "" {
			errs = append(errs, errors.New("an account of the source has no name"))
			continue
		}
		check("account "+acct.Account.Slug, acct.Items)
	}
	check("the source", inv.Items)
	return errors.Join(errs...)
}

// ImportWarning is something of the source that won't come over as it is.
type ImportWarning struct {
	// Item is the key of the item it is about, if any.
	Item    string `json:"item,omitempty" doc:"The key of the item it is about"`
	Message string `json:"message" doc:"What won't come over, and what happens instead"`
}

// TransferMethod is how data comes over from a source.
type TransferMethod string

// Transfer methods.
const (
	// TransferRsync copies a directory or file over SSH with rsync.
	TransferRsync TransferMethod = "rsync"
	// TransferDump runs a command on the source over SSH, such as
	// mysqldump, and keeps what it writes.
	TransferDump TransferMethod = "dump"
	// TransferIMAP copies a mailbox from an IMAP server.
	TransferIMAP TransferMethod = "imap"
	// TransferArchive takes a file out of an archive a person uploaded.
	TransferArchive TransferMethod = "archive"
)

// ImportTransfer says how some of an item's data comes over.
type ImportTransfer struct {
	// Item and Data are the key of the item and the name of its data the
	// transfer fills.
	Item   string         `json:"item" doc:"The key of the item whose data it is"`
	Data   string         `json:"data" doc:"The name of the item's data it fills" example:"files"`
	Method TransferMethod `json:"method" enum:"rsync,dump,imap,archive" doc:"How the data comes over"`
	// SSH is how rsync and dump transfers reach the source.
	SSH *SSHEndpoint `json:"ssh,omitempty" doc:"How the source is reached over SSH"`
	// Path is the directory or file on the source for rsync, or in the
	// uploaded archive.
	Path string `json:"path,omitempty" doc:"The directory or file on the source, or in the uploaded archive"`
	// Exclude are rsync patterns left out, such as caches.
	Exclude []string `json:"exclude,omitempty" doc:"Patterns of what rsync leaves out"`
	// Command is what a dump runs on the source, as an argument vector.
	Command []string `json:"command,omitempty" doc:"What a dump runs on the source, as an argument vector"`
	// IMAP is the server and user a mailbox is copied from.
	IMAP *IMAPEndpoint `json:"imap,omitempty" doc:"The IMAP server and user a mailbox is copied from"`
	// SizeBytes estimates what comes over, for the plan.
	SizeBytes int64 `json:"sizeBytes,omitempty" doc:"About how much comes over, in bytes"`
}

// SSHEndpoint is how a source is reached over SSH.
type SSHEndpoint struct {
	Host string `json:"host" doc:"The source's address" example:"old.example.com"`
	Port int    `json:"port,omitempty" doc:"Its SSH port; 22 when left out"`
	User string `json:"user" doc:"The user to sign in as" example:"root"`
	// HostKey is the SHA256 fingerprint of the source's host key, which
	// every connection checks.
	HostKey string `json:"hostKey" doc:"The SHA256 fingerprint of the source's host key" example:"SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"`
	// Key and Password refer to the secret the transfer signs in with.
	Key      secrets.Ref `json:"key,omitempty" doc:"A reference to the private key it signs in with"`
	Password secrets.Ref `json:"password,omitempty" doc:"A reference to the password it signs in with"`
}

// IMAPEndpoint is an IMAP server a mailbox is copied from.
type IMAPEndpoint struct {
	Host     string      `json:"host" doc:"The IMAP server" example:"mail.example.com"`
	Port     int         `json:"port,omitempty" doc:"Its port; 993 when left out"`
	Username string      `json:"username" doc:"The mailbox's user"`
	Password secrets.Ref `json:"password" doc:"A reference to its password"`
}

// Validate checks that a transfer says what it fills and has what its
// method needs.
func (t ImportTransfer) Validate() error {
	if t.Item == "" || t.Data == "" {
		return errors.New("a transfer needs the item and the data it fills")
	}
	switch t.Method {
	case TransferRsync, TransferDump:
		if t.SSH == nil || t.SSH.Host == "" || t.SSH.User == "" || t.SSH.HostKey == "" {
			return fmt.Errorf("the %s transfer of %s needs the source's address, user and host key", t.Method, t.Item)
		}
		if t.SSH.Key == "" && t.SSH.Password == "" {
			return fmt.Errorf("the %s transfer of %s needs a key or a password to sign in with", t.Method, t.Item)
		}
		if t.Method == TransferRsync && (t.Path == "" || !path.IsAbs(t.Path)) {
			return fmt.Errorf("the rsync transfer of %s needs an absolute path on the source", t.Item)
		}
		if t.Method == TransferDump && (len(t.Command) == 0 || !path.IsAbs(t.Command[0])) {
			return fmt.Errorf("the dump of %s needs a command starting with an absolute path", t.Item)
		}
	case TransferIMAP:
		if t.IMAP == nil || t.IMAP.Host == "" || t.IMAP.Username == "" || t.IMAP.Password == "" {
			return fmt.Errorf("the IMAP transfer of %s needs the server, the user and its password", t.Item)
		}
	case TransferArchive:
		if clean, err := capabilities.CleanRelativePath(t.Path); err != nil || clean == "" {
			return fmt.Errorf("the archive transfer of %s needs a path inside the archive", t.Item)
		}
	default:
		return fmt.Errorf("the transfer of %s has the method %q", t.Item, t.Method)
	}
	return nil
}

// The methods of provide.importer, as add-ons answer them at
// POST /provide/importer/<method>.
const (
	// MethodImportScan takes nothing and answers with an ImportInventory.
	MethodImportScan = "scan"
	// MethodImportTransfers takes an ImportItems and answers with an
	// ImportTransferList.
	MethodImportTransfers = "transfers"
)

// ImportItems are the items chosen for import.
type ImportItems struct {
	Items []capabilities.ArchiveItem `json:"items"`
}

// ImportTransferList is how the chosen items' data comes over.
type ImportTransferList struct {
	Transfers []ImportTransfer `json:"transfers"`
}

// RemoteImporter returns a Caller, as an add-on's provider opens to, as
// an Importer speaking the methods above, checking what it answers.
func RemoteImporter(c auth.Caller) Importer { return remoteImporter{c} }

type remoteImporter struct{ c auth.Caller }

func (r remoteImporter) Scan(ctx context.Context) (*ImportInventory, error) {
	var inv ImportInventory
	if err := r.c.Call(ctx, MethodImportScan, struct{}{}, &inv); err != nil {
		return nil, err
	}
	if err := inv.Validate(); err != nil {
		return nil, fmt.Errorf("the source's inventory isn't valid: %w", err)
	}
	return &inv, nil
}

func (r remoteImporter) Transfers(ctx context.Context, items []capabilities.ArchiveItem) ([]ImportTransfer, error) {
	var out ImportTransferList
	if err := r.c.Call(ctx, MethodImportTransfers, ImportItems{Items: items}, &out); err != nil {
		return nil, err
	}
	for _, t := range out.Transfers {
		if err := t.Validate(); err != nil {
			return nil, fmt.Errorf("the source answered with a transfer that isn't valid: %w", err)
		}
	}
	return out.Transfers, nil
}

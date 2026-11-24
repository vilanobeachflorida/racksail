package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An archive is uploaded to a migration in pieces of UploadChunkBytes,
// each kept as a file of its own in the migration's upload directory as
// it arrives, so a dropped connection loses one piece at most and the
// upload carries on where it was. The pieces are read as the one file
// they make, never put together, so the archive takes its room once.

// UploadDir is where the pieces of the archive uploaded to a migration
// are.
func UploadDir(id store.ID) string { return StagingDir(id) + "/.upload" }

// maxUploadParts bounds the pieces of one upload: a TiB.
const maxUploadParts = (1 << 40) / UploadChunkBytes

// UploadPartInput writes one piece of an upload.
type UploadPartInput struct {
	Dir   string `json:"dir" doc:"The upload's directory, in a migration's staging directory"`
	Index int    `json:"index" minimum:"0" doc:"The piece's number, from 0"`
	Data  []byte `json:"data" doc:"What the piece holds: 8 MiB, or what is left for the last"`
}

// Validate implements agent.Input.
func (in UploadPartInput) Validate() error {
	if err := checkUploadDir(in.Dir); err != nil {
		return err
	}
	if in.Index < 0 || in.Index >= maxUploadParts {
		return fmt.Errorf("an upload has up to %d pieces", maxUploadParts)
	}
	if len(in.Data) == 0 || len(in.Data) > UploadChunkBytes {
		return fmt.Errorf("a piece holds 1 to %d bytes", UploadChunkBytes)
	}
	return nil
}

func checkUploadDir(dir string) error {
	if err := checkStaging(dir); err != nil {
		return err
	}
	if path.Base(dir) != ".upload" || path.Dir(path.Dir(dir)) != StagingRoot {
		return fmt.Errorf("%s isn't a migration's upload directory", dir)
	}
	return nil
}

// UploadProgress is which pieces of an upload are there.
type UploadProgress struct {
	Parts []int `json:"parts" doc:"The pieces there are, by number"`
	Bytes int64 `json:"bytes" doc:"The bytes they hold"`
}

// UploadPart writes one piece of an archive uploaded to a migration.
var UploadPart = agent.Register(agent.Def[UploadPartInput, UploadProgress]{
	Name:        "migration.UploadPart",
	Summary:     "Keep a piece of an archive uploaded to a migration",
	Description: "Writes one piece of an archive uploaded to a migration into its upload directory, replacing the piece when it was sent before.",
	Effects: func(in UploadPartInput) []system.Effect {
		return []system.Effect{{Type: system.EffectFile, Action: "write", Target: path.Join(in.Dir, PartName(in.Index))}}
	},
	Run: func(ctx context.Context, env *agent.Env, in UploadPartInput) (UploadProgress, error) {
		if env.Check {
			return UploadProgress{}, nil
		}
		files := env.System.Files.Beneath(StagingRoot)
		p := path.Join(in.Dir, PartName(in.Index))
		if err := stagingParents(ctx, files, p); err != nil {
			return UploadProgress{}, err
		}
		if err := files.WriteFile(ctx, p, in.Data, 0o600, system.Owner{User: User}); err != nil {
			return UploadProgress{}, err
		}
		return progressOf(ctx, files, in.Dir)
	},
})

// UploadStatusInput names an upload's directory.
type UploadStatusInput struct {
	Dir string `json:"dir" doc:"The upload's directory, in a migration's staging directory"`
}

// Validate implements agent.Input.
func (in UploadStatusInput) Validate() error { return checkUploadDir(in.Dir) }

// UploadStatus says which pieces of an upload are there.
var UploadStatus = agent.Register(agent.Def[UploadStatusInput, UploadProgress]{
	Name:        "migration.UploadStatus",
	Summary:     "Show an upload to a migration",
	Description: "Says which pieces of an archive uploaded to a migration are there, so an upload that was cut off carries on with the rest.",
	Effects:     func(UploadStatusInput) []system.Effect { return nil },
	Run: func(ctx context.Context, env *agent.Env, in UploadStatusInput) (UploadProgress, error) {
		return progressOf(ctx, env.System.Files.Beneath(StagingRoot), in.Dir)
	},
})

func progressOf(ctx context.Context, files system.Files, dir string) (UploadProgress, error) {
	out := UploadProgress{Parts: []int{}}
	list, err := files.ReadDir(ctx, dir)
	if missing(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	for _, f := range list {
		if i := PartIndex(path.Base(f.Path)); i >= 0 && f.Mode.Type() == 0 {
			out.Parts = append(out.Parts, i)
			out.Bytes += f.Size
		}
	}
	slices.Sort(out.Parts)
	return out, nil
}

// CheckUploadInput checks an upload is whole.
type CheckUploadInput struct {
	Dir       string `json:"dir" doc:"The upload's directory, in a migration's staging directory"`
	SizeBytes int64  `json:"sizeBytes" minimum:"1" doc:"The archive's size, in bytes"`
	// SHA256 is compared with what the pieces hold, when it is given.
	SHA256 string `json:"sha256,omitempty" doc:"The archive's SHA-256 in hex, compared when given"`
}

// Validate implements agent.Input.
func (in CheckUploadInput) Validate() error {
	if err := checkUploadDir(in.Dir); err != nil {
		return err
	}
	if in.SizeBytes <= 0 || in.SizeBytes > maxUploadParts*UploadChunkBytes {
		return errors.New("an upload takes 1 byte to 1 TiB")
	}
	if in.SHA256 != "" && (len(in.SHA256) != 64 || !isHex(in.SHA256)) {
		return errors.New("the SHA-256 is 64 hex digits")
	}
	return nil
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}

// CheckedUpload is an upload found whole.
type CheckedUpload struct {
	SHA256 string `json:"sha256" doc:"What its pieces hold, as a SHA-256 in hex"`
}

// ErrUploadMismatch reports an upload whose pieces don't make the archive
// people said. It carries its code, so it reaches the panel as itself
// from an agent on another server too.
var ErrUploadMismatch = i18n.Define("migration.upload_mismatch", http.StatusUnprocessableEntity,
	"The uploaded archive isn't the one described: {reason}. Upload it again.")

// CheckUpload checks an upload is whole: every piece there, of the size
// it has to be, and, when given, the SHA-256 they make.
var CheckUpload = agent.Register(agent.Def[CheckUploadInput, CheckedUpload]{
	Name:        "migration.CheckUpload",
	Summary:     "Check an archive uploaded to a migration",
	Description: "Checks every piece of an archive uploaded to a migration is there, of the size it has to be, and that they make the SHA-256 given.",
	Effects:     func(CheckUploadInput) []system.Effect { return nil },
	Run: func(ctx context.Context, env *agent.Env, in CheckUploadInput) (CheckedUpload, error) {
		dir, name := ArchiveRef{Path: in.Dir}.staging()
		tree, err := env.System.Files.Beneath(StagingRoot).OpenTree(ctx, dir)
		if err != nil {
			return CheckedUpload{}, err
		}
		defer tree.Close()
		r, err := openStaged(tree, name)
		if err != nil {
			return CheckedUpload{}, err
		}
		defer r.Close()
		if r.Size() != in.SizeBytes {
			return CheckedUpload{}, ErrUploadMismatch.New("reason", fmt.Sprintf("it has %d of its %d bytes", r.Size(), in.SizeBytes))
		}
		h := sha256.New()
		if _, err := io.Copy(h, io.NewSectionReader(r, 0, r.Size())); err != nil {
			return CheckedUpload{}, err
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if in.SHA256 != "" && sum != in.SHA256 {
			return CheckedUpload{}, ErrUploadMismatch.New("reason", "its SHA-256 is "+sum)
		}
		return CheckedUpload{SHA256: sum}, nil
	},
})

// PartsOf is how many pieces an upload of size bytes comes in, and the
// size of the piece i.
func PartsOf(size int64) int { return int((size + UploadChunkBytes - 1) / UploadChunkBytes) }

// PartSize is the size of an upload's piece i.
func PartSize(size int64, i int) int64 {
	if i == PartsOf(size)-1 {
		return size - int64(i)*UploadChunkBytes
	}
	return UploadChunkBytes
}

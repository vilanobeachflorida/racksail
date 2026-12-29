// Package stick is the panel's side of a server that runs from a USB stick
// (decision R6): on which pool the server keeps its own data, who
// administers it, and how the stick is doing. internal/usb does the work on
// the machine, through the agent. On a server that was installed to a disk
// nothing here does anything.
package stick

import (
	"net/http"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/events"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// USBStickSpec is what can be set about the stick.
type USBStickSpec struct{}

// Where the server's own data is.
const (
	// DataMemory says nobody has chosen a pool yet, so a restart forgets
	// everything.
	DataMemory = "memory"
	// DataPool says it is on a pool.
	DataPool = "pool"
)

// USBStickStatus is what the panel last saw of the server and its stick.
type USBStickStatus struct {
	store.Status
	Image string `json:"image,omitempty" doc:"The image the server runs: Racksail's version and the day its Debian system was built" example:"1.2.3+20261215"`
	// Data is memory or pool. The panel doesn't run while the pool is
	// missing.
	Data string `json:"data,omitempty" enum:"memory,pool" doc:"Where the server keeps its own data: on a pool, or in memory until one is chosen, which a restart clears"`
	Pool string `json:"pool,omitempty" doc:"The name of the pool with the server's own data"`
	// Restored says that the panel's settings came from a copy since the
	// server started: it is another server again, which lacks its data.
	Restored bool `json:"restored,omitempty" doc:"Whether a new server has the panel's settings of another one, brought back from a copy. Nothing but its pools is set up until its own data has one."`
	// PoolID is the pool's resource, when the storage module has it.
	PoolID   store.ID `json:"poolId,omitempty" doc:"The pool with the server's own data, when the storage module manages it"`
	Degraded bool     `json:"degraded,omitempty" doc:"Whether that pool lacked a disk when the server started"`
	// MoveProblem says why the data didn't move to the pool chosen last.
	MoveProblem string `json:"moveProblem,omitempty" doc:"Why the server's data didn't move to the pool chosen last; it stayed where it was"`
	Admin       string `json:"admin,omitempty" doc:"The login that administers the server over SSH and at its screen"`
	Present     bool   `json:"present" doc:"Whether the stick is plugged in"`
	Pending     bool   `json:"pending,omitempty" doc:"Whether the stick lacks something the server has, which is written once it is plugged in again"`
	// Available is nil when the server has the newest image.
	Available  *updates.SystemImage `json:"available,omitempty" doc:"The newest system image on the server's channel, when it is newer than what the server runs"`
	CheckedAt  *time.Time           `json:"checkedAt,omitempty" doc:"When a newer image was last looked for"`
	CheckError string               `json:"checkError,omitempty" doc:"Why the last look for a newer image failed"`
	// Next runs after the next restart, unless it doesn't work.
	Next     string        `json:"next,omitempty" doc:"The newer image on the stick, which the next start tries" example:"1.2.3+20261222"`
	Previous string        `json:"previous,omitempty" doc:"The other image on the stick, which the server can go back to" example:"1.2.2+20261201"`
	Trial    bool          `json:"trial,omitempty" doc:"Whether the server tries its image for the first time. Unless it works, the server goes back to the one before within fifteen minutes."`
	Chosen   bool          `json:"chosen,omitempty" doc:"Whether someone picked the image in the menu the stick starts with, so that the next start uses the other one again"`
	WentBack *usb.WentBack `json:"wentBack,omitempty" doc:"The last image the server went back from"`
	// CopiedAt is when the stick got its newest copy of the panel's
	// settings, which the backup key with the fingerprint CopyKey opens.
	CopiedAt *time.Time `json:"copiedAt,omitempty" doc:"When the stick last got an encrypted copy of the panel's settings, which it does at most once a day"`
	CopyKey  string     `json:"copyKey,omitempty" doc:"The fingerprint of the backup key that opens that copy" example:"1a2b-3c4d"`
	// CopyProblem says what keeps the stick from getting copies, such as
	// that there is no backup key yet.
	CopyProblem *StickProblem `json:"copyProblem,omitempty" doc:"Why the stick gets no new copies"`
}

// UseImageInput names the image to put on the stick.
type UseImageInput struct {
	// Version must be the one the last look found, so that one that
	// appeared since isn't installed unseen.
	Version string `json:"version,omitempty" doc:"The image the last check found; empty takes it" example:"1.2.3+20261222"`
	// KeepRacksail is how Debian's updates come without a new Racksail.
	KeepRacksail bool `json:"keepRacksail,omitempty" doc:"Take only the image's Debian system, and keep the version of Racksail the server runs"`
}

// Validate implements the check every action input gets.
func (in UseImageInput) Validate() error {
	if in.Version != "" && !system.ValidImageVersion(in.Version) {
		return i18n.Invalid(i18n.Field("input.version", i18n.ErrBadValue, "reason", "use an image's version such as 1.2.3+20261222"))
	}
	return nil
}

// FoundImage is what a look for a newer image found.
type FoundImage struct {
	Running   string               `json:"running" doc:"The image the server runs"`
	Available *updates.SystemImage `json:"available,omitempty" doc:"The newer image; empty when the server has the newest"`
}

// NextImage is what putting an image on the stick did.
type NextImage struct {
	Image string `json:"image" doc:"The image the next start tries"`
}

// UsePoolInput names the pool the server's own data goes on.
type UsePoolInput struct {
	Pool store.ID `json:"pool" doc:"The pool to keep the server's own data on"`
	// Instead is for a pool that had another server's data.
	Instead bool `json:"instead,omitempty" doc:"When the pool has the data of another server that ran from a USB stick, give that another name and go on as this server; such a pool is refused otherwise"`
}

// BringBackInput names the pool with the data of the server to bring back.
type BringBackInput struct {
	Pool store.ID `json:"pool" doc:"The pool with the server's data"`
}

// Validate implements the check every action input gets.
func (in BringBackInput) Validate() error { return UsePoolInput{Pool: in.Pool}.Validate() }

// Validate implements the check every action input gets.
func (in UsePoolInput) Validate() error {
	if in.Pool == "" {
		return i18n.Invalid(i18n.Field("input.pool", i18n.ErrRequired))
	}
	return nil
}

// Errors.
var (
	ErrNoStick   = i18n.Define("stick.none", http.StatusConflict, "This server runs from a disk, not from a USB stick.")
	ErrNoPool    = i18n.Define("stick.no_pool", http.StatusNotFound, "There is no such pool on this server.")
	ErrNoStorage = i18n.Define("stick.no_storage", http.StatusConflict, "Turn the storage module on first. It makes the pool the server keeps its own data on.")
	ErrNotThere  = i18n.Define("stick.pool_not_mounted", http.StatusConflict, "The pool {pool} isn't mounted now.")
	ErrSamePool  = i18n.Define("stick.same_pool", http.StatusConflict, "The server keeps its own data on the pool {pool} already.")
	ErrLogin     = i18n.Define("stick.login", http.StatusUnprocessableEntity, "The login needs a password or an SSH key to sign in with.")
	ErrAway      = i18n.Define("stick.away", http.StatusConflict, "The USB stick isn't plugged in. Plug it in first.")
	ErrOther     = i18n.Define("stick.other_server", http.StatusConflict, "The pool {pool} has the data of another server that ran from a USB stick. Bring that server back, or have its data set aside.")
	ErrNoServer  = i18n.Define("stick.no_server", http.StatusConflict, "The pool {pool} has no data of a server that ran from a USB stick.")
	ErrDamaged   = i18n.Define("stick.server_damaged", http.StatusConflict, "The settings of the server whose data is on the pool {pool} are missing or damaged, so it can't be brought back.")
	ErrOlder     = i18n.Define("stick.server_newer", http.StatusConflict, "The server {server} used Racksail {version} last, which is newer than the one on this stick. Write a stick with that version or a newer one.")
	ErrHasData   = i18n.Define("stick.has_data", http.StatusConflict, "This server keeps its own data already. Only a new one can become the server it was before.")
	ErrNoCopy    = i18n.Define("stick.no_copy", http.StatusConflict, "There is no copy of a panel's settings to bring back. Upload one first.")
	ErrNotKept   = i18n.Define("stick.not_kept", http.StatusConflict, "Choose a pool for the server's own data first. Until then a restart forgets everything.")
	ErrNoOther   = i18n.Define("stick.no_other_image", http.StatusConflict, "The stick has no other image to go back to.")
	ErrNotPicked = i18n.Define("stick.not_picked", http.StatusConflict, "The stick starts the image {image} from now on already.")
	ErrTrial     = i18n.Define("stick.trial", http.StatusConflict, "The server is still trying the image {image}. Wait until it has proved itself.")
)

// Kind is core.usb_stick.
var Kind = store.Define[USBStickSpec, USBStickStatus](store.KindInfo{
	Name: "core.usb_stick", Prefix: "usb", Scope: store.ScopeServer, Singleton: true,
	Title: "USB stick", Plural: "usb-stick",
	Description: "The USB stick a server runs from instead of a system disk: which pool of its disks keeps the server's own data, who administers the server, " +
		"which system image it starts, and whether the stick has everything it should. A server that was installed to a disk has none.",
	Actions: []store.Action{{
		Name: "use_pool", Title: "Keep the server's data on a pool", ChangeTitle: "Move the server's own data to a pool", Summary: "Choose the pool that keeps the server's own data",
		Description: "Moves everything the server has to remember to a pool: Racksail's settings and users, its logs, and what its services and apps keep outside their " +
			"own volumes. It goes into a folder of its own, and the pool's other files stay as they are. The server restarts for it, which takes a few minutes, or " +
			"longer when there is much to move. If it doesn't work, the data stays where it was. An SSD suits it best, since it is written to all the time and hard disks won't sleep.",
		Risk: store.RiskHigh, Input: UsePoolInput{}, Past: "moved", StopsServer: true,
	}, {
		Name: "bring_back", Title: "Bring a server back", ChangeTitle: "Bring back the server whose data is on a pool", Summary: "Start the server whose data is on a pool from this stick",
		Description: "For a new stick that takes the place of one that broke or was written anew: writes the settings of the server whose data is on a pool to the stick, and " +
			"restarts as that server, with its name, network, users, shares and apps. What was set up on the new stick until then is gone.",
		Risk: store.RiskHigh, Input: BringBackInput{}, Past: "brought_back", StopsServer: true,
	}, {
		Name: "make_spare", Title: "Make a spare stick", ChangeTitle: "Make a spare USB stick", Summary: "Make a second stick that starts this server",
		Description: "Erases another USB stick and makes one of it that starts this server too, with the image the server's own stick starts, its settings and the newest " +
			"encrypted copy of the panel's. The server goes on with its own stick. Make the spare one again after Racksail was updated, since an older Racksail " +
			"can't read what a newer one has written. It takes a few minutes, and the stick can be pulled out afterwards.",
		Risk: store.RiskHigh, Input: MakeSpareInput{}, Destructive: true, Long: true, Past: "spare_made",
	}, {
		Name: "check_image", Title: "Look for a new image", ChangeTitle: "Look for a new system image", Summary: "Look for a newer system image on the server's channel",
		Description: "Looks through the releases on the channel of the update settings for a system image with newer updates from Debian, or with a newer Racksail, " +
			"than the one the server runs, and checks its signature.",
		Risk: store.RiskLow, Output: FoundImage{}, Past: "checked",
	}, {
		Name: "install_image", Title: "Put a new image on the stick", ChangeTitle: "Put a new system image on the USB stick", Summary: "Put the image the last check found on the stick",
		Description: "Downloads what the stick lacks of the image, checks it, and writes it to the stick beside the one the server runs. Nothing changes until the server " +
			"restarts: it tries the new image then, and goes back to the one before by itself if it doesn't work.",
		Risk: store.RiskMedium, Input: UseImageInput{}, Output: NextImage{}, Long: true, Past: "image_installed",
	}, {
		Name: "restart", Title: "Restart the server", ChangeTitle: "Restart the server", Summary: "Restart the server, into the new image if the stick has one",
		Description: "Restarts the server, which takes a minute or two. Everything it serves stops until then. With a new image on the stick it tries that one, and goes back to " +
			"the one before by itself if it doesn't work.",
		Risk: store.RiskHigh, Past: "restarting", StopsServer: true,
	}, {
		Name: "go_back", Title: "Go back to the image before", ChangeTitle: "Go back to the system image before", Summary: "Restart the server into the other image on the stick",
		Description: "Has the stick start the image before the one the server runs, and restarts the server into it. When that image has an earlier Racksail, the panel's own " +
			"settings are the ones from before the update; what has changed since is kept on the data pool. Files, apps and their data stay as they are.",
		Risk: store.RiskHigh, Destructive: true, Past: "went_back", StopsServer: true,
	}, {
		Name: "keep_image", Title: "Keep the image that was picked", ChangeTitle: "Start the running system image from now on", Summary: "Have the stick start the image someone picked in its menu from now on",
		Description: "An image that someone picks in the menu the stick starts with runs once, and the next start uses the other one again. This has the stick start the " +
			"picked image from now on, and the panel goes on with the settings it has now.",
		Risk: store.RiskMedium, Past: "image_kept",
	}},
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "usb", TitleField: "image", Hidden: true,
	},
	Backup: store.Backup{Exclude: true, Reason: "It says how this server starts. Its stick keeps that, and so does the pool with the server's own data."},
})

// Events.
var (
	EventMissing = events.Type{Name: "core.usb_stick.missing", Description: "The USB stick the server runs from was pulled out. The server goes on, and needs the stick to start again.", Severity: events.SeverityWarning, Data: USBStickStatus{}}
	EventBack    = events.Type{Name: "core.usb_stick.back", Description: "The USB stick the server runs from was plugged in again.", Severity: events.SeverityInfo, Data: USBStickStatus{}, Ends: []string{EventMissing.Name}}
	EventMoved   = events.Type{Name: "core.usb_stick.data_moved", Description: "The server's own data moved to a pool.", Severity: events.SeverityNotice, Data: USBStickStatus{}, Ends: []string{EventStayed.Name}}
	EventStayed  = events.Type{Name: "core.usb_stick.move_failed", Description: "The server's own data couldn't be moved to a pool, and stayed where it was.", Severity: events.SeverityError, Data: USBStickStatus{}}
	EventFound   = events.Type{Name: "core.usb_stick.image_found", Description: "A check found a newer system image for a server that runs from a USB stick.", Severity: events.SeverityNotice, Data: USBStickStatus{}}
	EventReady   = events.Type{Name: "core.usb_stick.image_ready", Description: "A newer system image is on the USB stick the server runs from, and the next start tries it.", Severity: events.SeverityNotice, Data: USBStickStatus{}}
	EventWorks   = events.Type{Name: "core.usb_stick.image_works", Description: "A server that runs from a USB stick started a new system image, and it works.", Severity: events.SeverityNotice, Data: USBStickStatus{}, Ends: []string{EventFailed.Name}}
	EventFailed  = events.Type{Name: "core.usb_stick.image_failed", Description: "A new system image didn't work, so the server went back to the one before.", Severity: events.SeverityError, Data: USBStickStatus{}}
)

func init() {
	store.RegisterKind(Kind)
	for _, t := range []events.Type{EventMissing, EventBack, EventMoved, EventStayed, EventFound, EventReady, EventWorks, EventFailed} {
		events.RegisterType(t)
	}
}

// dataOf says where the data is in the phase a start found.
func dataOf(phase string) string {
	if phase == system.StickNew {
		return DataMemory
	}
	return DataPool
}

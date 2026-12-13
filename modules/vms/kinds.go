package vms

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// MachineType is what a machine is.
type MachineType string

// Machine types.
const (
	TypeVM        MachineType = "vm"
	TypeContainer MachineType = "container"
)

// PowerState is whether a machine should run.
type PowerState string

// Power states.
const (
	StateRunning PowerState = "running"
	StateStopped PowerState = "stopped"
	StatePaused  PowerState = "paused"
)

// MachineSpec is a virtual machine or a system container as it should be.
type MachineSpec struct {
	Name        string      `json:"name" minLength:"1" maxLength:"63" pattern:"^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$" doc:"The machine's name, which is also its host name: lowercase letters, digits and dashes, starting with a letter. It can't be changed." example:"debian-web"`
	Description string      `json:"description,omitempty" maxLength:"500" doc:"What the machine is for"`
	Type        MachineType `json:"type" enum:"vm,container" doc:"vm for a virtual machine with its own kernel and firmware, or container for a system container that shares the server's kernel. It can't be changed."`
	// OS is the guest's operating system, which picks sensible hardware.
	OS     string `json:"os,omitempty" enum:"linux,windows,other," doc:"The guest's operating system: linux, windows or other"`
	Source Source `json:"source" doc:"What the machine is made from; it only matters when the machine is made"`
	CPUs   int    `json:"cpus" minimum:"1" maximum:"256" doc:"How many virtual CPUs it has" example:"2"`
	// CPUSet pins the machine's CPUs to the server's.
	CPUSet   []int `json:"cpuSet,omitempty" maxItems:"256" doc:"The server's CPUs the machine runs on, by number, as many as it has CPUs; any of them when left out"`
	MemoryMB int   `json:"memoryMB" minimum:"128" maximum:"4194304" doc:"Its memory, in MiB" example:"2048"`
	// Hugepages backs a virtual machine's memory with the huge pages the
	// server keeps for it.
	Hugepages bool     `json:"hugepages,omitempty" doc:"Whether a virtual machine's memory is kept in huge pages the server sets aside for it, which is faster and is never swapped out"`
	Disks     []Disk   `json:"disks" minItems:"1" maxItems:"16" doc:"Its disks; the first, root, is the one it boots from"`
	Networks  []NIC    `json:"networks,omitempty" maxItems:"8" doc:"Its network cards"`
	Firmware  Firmware `json:"firmware,omitzero" doc:"How a virtual machine boots"`
	// Media are ISO images of the library in the machine's CD drives.
	Media []Media `json:"media,omitempty" maxItems:"4" doc:"ISO images from the library in its CD drives"`
	// PCI and USB are devices of the server passed through to the machine.
	PCI       []PCIDevice      `json:"pci,omitempty" maxItems:"8" doc:"The server's PCI devices it has, such as a graphics card, which nothing else on the server uses meanwhile"`
	USB       []USBDevice      `json:"usb,omitempty" maxItems:"16" doc:"The server's USB devices it has"`
	CloudInit *CloudInit       `json:"cloudInit,omitempty" doc:"What a cloud image sets up when it first boots: a user, SSH keys, packages and more"`
	Autostart Autostart        `json:"autostart,omitzero" doc:"Whether it starts with the server, and in which order"`
	Snapshots SnapshotSchedule `json:"snapshots,omitzero" doc:"Snapshots taken on a schedule"`
	State     PowerState       `json:"state" enum:"running,stopped,paused" doc:"Whether it should be running, stopped or paused"`
	// Nesting lets a system container run containers of its own.
	Nesting bool `json:"nesting,omitempty" doc:"Whether a system container may run containers of its own, such as Docker"`
	// StoragePool keeps the machine's disks on a pool of the storage
	// module.
	StoragePool store.ID `json:"storagePool,omitempty" doc:"The storage pool its disks are on, from the Storage module; the system disk when left out. It can't be changed."`
	// LiveMigration lets a virtual machine move to another server while it
	// runs.
	LiveMigration bool `json:"liveMigration,omitempty" doc:"Whether a virtual machine can move to another server while it runs, which rules out huge pages and devices of the server"`
}

// Source is what a machine is made from.
type Source struct {
	// Type is image, empty, clone, import or backup.
	Type string `json:"type" enum:"image,empty,clone,import,backup" doc:"image for an image of images.linuxcontainers.org, empty to install from an ISO image, clone to copy another machine, import for disk images from another hypervisor, or backup for a backup Racksail made"`
	// Image is an alias on images.linuxcontainers.org.
	Image string `json:"image,omitempty" maxLength:"100" doc:"For image: the image's alias on images.linuxcontainers.org; those ending in /cloud run cloud-init" example:"debian/13/cloud"`
	// Machine and Snapshot are what a clone copies.
	Machine  store.ID `json:"machine,omitempty" doc:"For clone: the machine it copies"`
	Snapshot string   `json:"snapshot,omitempty" doc:"For clone: the snapshot of that machine it copies; its disks as they are when left out"`
	// Disks are the images an import is made from, one per disk.
	Disks []ImportDisk `json:"disks,omitempty" maxItems:"16" doc:"For import: the disk images it is made from, in the order of its disks"`
	// Definition is what the machine was imported from, such as libvirt's
	// XML, kept for reference.
	Definition string `json:"definition,omitempty" maxLength:"262144" doc:"For import: the definition it was imported from, such as libvirt's XML"`
	// Backup is a backup Racksail made of a machine, to make it from.
	Backup string `json:"backup,omitempty" doc:"For backup: the backup on the server it is made from"`
}

// ImportDisk is a disk image a machine is imported from.
type ImportDisk struct {
	Path   string `json:"path" doc:"The disk image on the server, on a data disk or under /srv/racksail/vms/imports" example:"/mnt/racksail/disk1/domains/windows11/vdisk1.img"`
	Format string `json:"format" enum:"raw,qcow2,vmdk,vdi,vhdx" doc:"The image's format"`
	// SHA256 is checked before the image is written, when it is given.
	SHA256 string `json:"sha256,omitempty" pattern:"^([0-9a-f]{64})?$" doc:"The image's SHA-256, checked before it is written"`
}

// Disk is one of a machine's disks.
type Disk struct {
	Name   string `json:"name" pattern:"^[a-z][a-z0-9]{0,15}$" doc:"root for the first disk; data, data2 and so on for the rest" example:"root"`
	SizeGB int    `json:"sizeGB" minimum:"1" maximum:"65536" doc:"Its size, in GiB; disks grow but don't shrink" example:"20"`
	// Bus is how a virtual machine sees the disk.
	Bus string `json:"bus,omitempty" enum:"virtio-scsi,virtio-blk,nvme," doc:"How a virtual machine sees it: virtio-scsi, virtio-blk or nvme; virtio-scsi when left out"`
	// Path is where a system container's disk is mounted.
	Path string `json:"path,omitempty" doc:"Where a system container's disk other than its root is mounted, such as /data"`
}

// NIC is one of a machine's network cards.
type NIC struct {
	Name string `json:"name" pattern:"^[a-z][a-z0-9]{0,14}$" doc:"Its name in the guest" example:"eth0"`
	// Mode is how it reaches the network.
	Mode string `json:"mode" enum:"lan,nat,isolated" doc:"lan puts it on the local network beside the server, nat gives it a private address behind the server's, and isolated reaches only the other machines on the isolated network"`
	// Uplink is the server's interface a lan card's bridge bridges.
	Uplink string `json:"uplink,omitempty" doc:"For lan: the server's interface it bridges; the one with the default route when left out"`
	MAC    string `json:"mac,omitempty" pattern:"^([0-9a-f]{2}(:[0-9a-f]{2}){5})?$" doc:"Its MAC address; one that stays the same is chosen when left out"`
	VLAN   int    `json:"vlan,omitempty" minimum:"0" maximum:"4094" doc:"For lan: the VLAN it is tagged with; none when left out"`
	// Address is a fixed address cloud-init sets in the guest.
	Address string `json:"address,omitempty" doc:"For nat and isolated: a fixed IPv4 address with its prefix, which cloud-init sets in the guest; from DHCP when left out" example:"10.64.0.20/24"`
	// Forwards are ports of the server sent on to a nat card's address.
	Forwards []Forward `json:"forwards,omitempty" maxItems:"32" doc:"For nat: ports of the server sent on to the machine, which need a fixed address"`
}

// Forward sends one of the server's ports on to a machine.
type Forward struct {
	Protocol string `json:"protocol" enum:"tcp,udp" doc:"tcp or udp"`
	Port     int    `json:"port" minimum:"1" maximum:"65535" doc:"The server's port" example:"2222"`
	ToPort   int    `json:"toPort,omitempty" minimum:"0" maximum:"65535" doc:"The machine's port; the same as the server's when left out" example:"22"`
	// From lets in only some networks.
	From []string `json:"from,omitempty" maxItems:"32" doc:"The networks let in, such as 192.0.2.0/24; everyone when left out"`
}

// Firmware is how a virtual machine boots.
type Firmware struct {
	// Type is uefi, or bios for systems that can't boot with UEFI.
	Type       string `json:"type,omitempty" enum:"uefi,bios," doc:"uefi, or bios for systems that can't boot with UEFI; uefi when left out"`
	SecureBoot bool   `json:"secureBoot,omitempty" doc:"Whether UEFI Secure Boot is on, which Windows 11 needs"`
	TPM        bool   `json:"tpm,omitempty" doc:"Whether it has a virtual TPM 2.0, which Windows 11 needs"`
}

// Media is an ISO image of the library in a machine's CD drive.
type Media struct {
	ISO store.ID `json:"iso" doc:"The ISO image, from the library"`
	// Boot starts the machine from the image before its disks, as for
	// installing.
	Boot bool `json:"boot,omitempty" doc:"Whether the machine boots from it before its disks, as for installing an operating system"`
}

// PCIDevice is a PCI device of the server passed through.
type PCIDevice struct {
	Address string `json:"address" pattern:"^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\\.[0-7]$" doc:"The device's PCI address on the server" example:"0000:01:00.0"`
	// GPU passes a graphics card through as one.
	GPU bool `json:"gpu,omitempty" doc:"Whether it is a graphics card: a virtual machine gets it whole, and a system container its render and display devices"`
}

// USBDevice is a USB device of the server passed through.
type USBDevice struct {
	VendorID  string `json:"vendorId" pattern:"^[0-9a-f]{4}$" doc:"The vendor's ID, four hexadecimal digits" example:"10c4"`
	ProductID string `json:"productId" pattern:"^[0-9a-f]{4}$" doc:"The product's ID, four hexadecimal digits" example:"ea60"`
	// Serial picks one of several alike devices.
	Serial string `json:"serial,omitempty" maxLength:"64" doc:"Its serial number, to pick one of several alike devices"`
	Name   string `json:"name,omitempty" maxLength:"128" doc:"What the device is, for people" example:"Zigbee stick"`
}

// CloudInit is what a cloud image sets up when it first boots.
type CloudInit struct {
	// User is made on first boot, with sudo and the SSH keys.
	User     string   `json:"user,omitempty" pattern:"^([a-z_][a-z0-9_-]{0,31})?$" doc:"A user made on first boot, who may use sudo; the image's own default user when left out" example:"ana"`
	SSHKeys  []string `json:"sshKeys,omitempty" maxItems:"32" doc:"SSH public keys that may sign in as the user"`
	Packages []string `json:"packages,omitempty" maxItems:"64" doc:"Packages installed on first boot" example:"[\"nginx\"]"`
	Timezone string   `json:"timezone,omitempty" maxLength:"64" doc:"The guest's time zone; UTC when left out" example:"Europe/Madrid"`
	// UserData is more cloud-config, merged after what the fields above
	// make.
	UserData string `json:"userData,omitempty" maxLength:"65536" doc:"More cloud-config in YAML, merged after what the settings above make"`
}

// Autostart says whether and when a machine starts with the server.
type Autostart struct {
	Enabled bool `json:"enabled,omitempty" doc:"Whether it starts when the server starts"`
	// Order starts machines with lower numbers first, and stops them last.
	Order        int `json:"order,omitempty" minimum:"0" maximum:"100" doc:"Machines with a lower number start first and stop last; 0 starts it in no particular order"`
	DelaySeconds int `json:"delaySeconds,omitempty" minimum:"0" maximum:"600" doc:"How long to wait after starting it before the next machine starts, in seconds"`
}

// SnapshotSchedule takes snapshots of a machine on a schedule.
type SnapshotSchedule struct {
	// Schedule is hourly, daily, weekly, monthly or five cron fields.
	Schedule string `json:"schedule,omitempty" maxLength:"64" doc:"When to take a snapshot: hourly, daily, weekly, monthly, or five cron fields such as 0 3 * * *; never when left out" example:"daily"`
	KeepDays int    `json:"keepDays,omitempty" minimum:"0" maximum:"3650" doc:"How many days a scheduled snapshot is kept; until someone deletes it when 0"`
	// WhenStopped takes the snapshots while the machine is stopped too.
	WhenStopped bool `json:"whenStopped,omitempty" doc:"Whether snapshots are taken while the machine is stopped too"`
}

// MachineStatus is what the reconciler last saw of a machine.
type MachineStatus struct {
	store.Status
	// State is what the machine is doing now.
	State     string     `json:"state,omitempty" enum:"running,stopped,paused,error,missing," doc:"What the machine is doing now: running, stopped, paused, error, or missing when it isn't there"`
	Instance  string     `json:"instance,omitempty" doc:"Its name in Incus"`
	Pool      string     `json:"pool,omitempty" doc:"The Incus storage pool its disks are in"`
	StartedAt *time.Time `json:"startedAt,omitempty" doc:"When it last started"`
	// Addresses are what the guest reports.
	Addresses []Address  `json:"addresses,omitempty" doc:"Its network addresses, as the guest reports them"`
	Usage     Usage      `json:"usage,omitzero" doc:"What it uses now"`
	Snapshots []Snapshot `json:"snapshots,omitempty" doc:"Its snapshots, oldest first"`
	// Consoles are the consoles it has: serial, and vga for a screen.
	Consoles []string `json:"consoles,omitempty" doc:"The consoles it has: serial, and vga for a virtual machine's screen"`
	Guest    *Guest   `json:"guest,omitempty" doc:"What the guest says about itself"`
	// Bridges are the bridges its network cards are on, by card.
	Bridges map[string]string `json:"bridges,omitempty" doc:"The bridges its network cards are on, by card"`
	// Volume is where its disks are on a pool of the storage module.
	Volume string `json:"volume,omitempty" doc:"Where its disks are, on a pool of the Storage module"`
	// Problem says why Incus couldn't be asked about the machine.
	Problem string `json:"problem,omitempty" doc:"Why Incus couldn't be asked about the machine"`
	// Imported says the disks or the backup a machine is made from were
	// written, so they aren't again.
	Imported bool `json:"imported,omitempty" doc:"Whether the disk images or the backup it is made from were written into it"`
	// Hugepages says the server keeps huge pages for it.
	Hugepages bool `json:"hugepages,omitempty" doc:"Whether the server keeps huge pages for it"`
	// AppliedState is the state the panel last put it in, and LastRunning
	// when it was last seen running. A machine that should run but doesn't
	// is started again when it stopped by itself, and left to Incus when
	// the server restarted since: Incus starts those that autostart, in
	// their order.
	AppliedState string    `json:"appliedState,omitempty" doc:"The state the panel last put the machine in"`
	LastRunning  time.Time `json:"lastRunning,omitzero" doc:"When the machine was last seen running"`
}

// Address is one of a machine's network addresses.
type Address struct {
	NIC     string `json:"nic" doc:"The network card, as the guest names it"`
	Address string `json:"address" doc:"The address"`
	Prefix  int    `json:"prefix,omitempty" doc:"The length of its network's prefix"`
}

// Usage is what a machine uses.
type Usage struct {
	CPUSeconds  float64 `json:"cpuSeconds,omitempty" doc:"CPU time used since it started, in seconds"`
	MemoryBytes int64   `json:"memoryBytes,omitempty" doc:"Memory in use, in bytes"`
	DiskBytes   int64   `json:"diskBytes,omitempty" doc:"What its root disk takes, in bytes"`
	Processes   int     `json:"processes,omitempty" doc:"How many processes run in it"`
	RxBytes     int64   `json:"rxBytes,omitempty" doc:"Bytes its network cards received"`
	TxBytes     int64   `json:"txBytes,omitempty" doc:"Bytes its network cards sent"`
}

// Snapshot is one of a machine's snapshots.
type Snapshot struct {
	Name      string     `json:"name" doc:"The snapshot's name"`
	CreatedAt time.Time  `json:"createdAt" doc:"When it was taken"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty" doc:"When it is deleted by itself"`
	Stateful  bool       `json:"stateful,omitempty" doc:"Whether it holds the running machine's memory too"`
	SizeBytes int64      `json:"sizeBytes,omitempty" doc:"What keeping it takes, in bytes"`
	// Scheduled snapshots were taken by the schedule.
	Scheduled bool `json:"scheduled,omitempty" doc:"Whether the schedule took it"`
}

// Guest is what a guest's agent says about it.
type Guest struct {
	OS       string `json:"os,omitempty" doc:"Its operating system"`
	Version  string `json:"version,omitempty" doc:"The operating system's version"`
	Hostname string `json:"hostname,omitempty" doc:"Its host name"`
}

// Action inputs and outputs.
type (
	// StopInput stops or restarts a machine.
	StopInput struct {
		Force bool `json:"force,omitempty" doc:"Whether to cut the power without asking the guest to shut down first"`
	}
	// SnapshotInput takes a snapshot.
	SnapshotInput struct {
		Name string `json:"name,omitempty" maxLength:"63" pattern:"^([A-Za-z0-9][A-Za-z0-9._-]{0,62})?$" doc:"The snapshot's name; one with the date and time when left out" example:"before-upgrade"`
		// Stateful keeps a running virtual machine's memory.
		Stateful bool `json:"stateful,omitempty" doc:"Whether to keep a running virtual machine's memory too, so restoring it resumes where it was; it needs live migration on"`
		KeepDays int  `json:"keepDays,omitempty" minimum:"0" maximum:"3650" doc:"How many days to keep it; until someone deletes it when 0"`
	}
	// SnapshotNameInput names one of a machine's snapshots.
	SnapshotNameInput struct {
		Snapshot string `json:"snapshot" minLength:"1" maxLength:"63" doc:"The snapshot's name"`
	}
	// MigrateInput moves a machine to another server.
	MigrateInput struct {
		Server store.ID `json:"server,omitempty" doc:"The server of the cluster to move it to; the one the panel runs on when left out"`
		Live   bool     `json:"live,omitempty" doc:"Whether a running virtual machine moves without stopping; it needs live migration on"`
	}
	// MigrateOutput says where a machine went.
	MigrateOutput struct {
		Server store.ID `json:"server" doc:"The server it runs on now"`
		Live   bool     `json:"live" doc:"Whether it moved while it ran"`
	}
	// SnapshotOutput names the snapshot an action took.
	SnapshotOutput struct {
		Snapshot string `json:"snapshot" doc:"The snapshot taken"`
	}
)

// Validate implements the check every action input gets.
func (in StopInput) Validate() error { return nil }

// Validate implements the check every action input gets.
func (in SnapshotInput) Validate() error {
	if in.Name != "" && !system.ValidSnapshotName(in.Name) {
		return i18n.Invalid(i18n.Field("input.name", i18n.ErrBadValue, "reason", "use letters, digits, dots, dashes and underscores"))
	}
	if strings.HasPrefix(in.Name, scheduledPrefix) {
		return i18n.Invalid(i18n.Field("input.name", i18n.ErrBadValue, "reason", "names starting with "+scheduledPrefix+" are the schedule's"))
	}
	return nil
}

// Validate implements the check every action input gets.
func (in SnapshotNameInput) Validate() error {
	if !system.ValidSnapshotName(in.Snapshot) {
		return i18n.Invalid(i18n.Field("input.snapshot", i18n.ErrBadValue, "reason", "it isn't a snapshot's name"))
	}
	return nil
}

// Validate implements the check every action input gets.
func (in MigrateInput) Validate() error {
	if in.Server != "" && !in.Server.Valid() {
		return i18n.Invalid(i18n.Field("input.server", i18n.ErrBadValue, "reason", "it isn't a server's ID"))
	}
	return nil
}

// scheduledPrefix starts the names of snapshots the schedule takes.
const scheduledPrefix = "auto-"

// Errors.
var (
	ErrNameTaken        = i18n.Define("vms.name_taken", http.StatusConflict, "{value} is already the name of another machine.")
	ErrNoKVM            = i18n.Define("vms.no_kvm", http.StatusConflict, "This server can't run virtual machines: {reason}. System containers still work.")
	ErrNoIOMMU          = i18n.Define("vms.no_iommu", http.StatusConflict, "{device} can't be passed through because the IOMMU is off. Turn on VT-d or AMD-Vi in the firmware, and intel_iommu=on or amd_iommu=on on the kernel's command line.")
	ErrDeviceUnknown    = i18n.Define("vms.device_unknown", http.StatusUnprocessableEntity, "The server has no {kind} device {device}.")
	ErrDeviceShared     = i18n.Define("vms.device_shared", http.StatusConflict, "{device} shares its IOMMU group with {others}, which would have to go to the machine too. Pass them through together, or move the card to another slot.")
	ErrDeviceHost       = i18n.Define("vms.device_host", http.StatusConflict, "{device} is {use}, so passing it through would take it away from the server.")
	ErrDeviceTaken      = i18n.Define("vms.device_taken", http.StatusConflict, "{device} is already passed through to {machine}.")
	ErrNoBridges        = i18n.Define("vms.no_bridges", http.StatusConflict, "Network cards need bridges, which the network module makes, and it doesn't on this server yet: {reason}.")
	ErrISOMissing       = i18n.Define("vms.iso_missing", http.StatusUnprocessableEntity, "{iso} isn't in the ISO library.")
	ErrISONotReady      = i18n.Define("vms.iso_not_ready", http.StatusConflict, "{iso} isn't ready yet; wait until it is downloaded or uploaded.")
	ErrISOInUse         = i18n.Define("vms.iso_in_use", http.StatusConflict, "{iso} is in the CD drive of {machines}. Take it out first.")
	ErrMachineMissing   = i18n.Define("vms.machine_missing", http.StatusUnprocessableEntity, "{machine} isn't one of your machines.")
	ErrSnapshotMissing  = i18n.Define("vms.snapshot_missing", http.StatusNotFound, "{machine} has no snapshot called {snapshot}.")
	ErrHugepages        = i18n.Define("vms.hugepages", http.StatusConflict, "The server can set aside at most {max} MiB of huge pages, and its machines would need {need} MiB.")
	ErrClusterNeeded    = i18n.Define("vms.cluster_needed", http.StatusConflict, "Moving machines between servers needs the Multi-server module: {reason}.")
	ErrMigrate          = i18n.Define("vms.migrate", http.StatusConflict, "{machine} can't move to {server}: {reason}.")
	ErrStorageNeeded    = i18n.Define("vms.storage_needed", http.StatusConflict, "Keeping disks on a storage pool needs the Storage module: {reason}.")
	ErrUploadMissing    = i18n.Define("vms.upload_missing", http.StatusNotFound, "There is no upload {upload}; it may have been finished or given up.")
	ErrUploadChunk      = i18n.Define("vms.upload_chunk", http.StatusUnprocessableEntity, "Piece {index} of the upload is {size} bytes; it should be {want}.")
	ErrUploadIncomplete = i18n.Define("vms.upload_incomplete", http.StatusConflict, "The upload is missing {missing} of its {chunks} pieces.")
	ErrUploadMismatch   = i18n.Define("vms.upload_mismatch", http.StatusUnprocessableEntity, "The image doesn't match its upload: {reason}.")
	ErrCloneType        = i18n.Define("vms.clone_type", http.StatusUnprocessableEntity, "{machine} is a {type}, and a clone is the same kind of machine as what it copies.")
	ErrImportDefinition = i18n.Define("vms.import_definition", http.StatusUnprocessableEntity, "The definition can't be read: {reason}.")
	ErrConsole          = i18n.Define("vms.console", http.StatusConflict, "{machine} has no {console} console now: {reason}.")
	ErrPortTaken        = i18n.Define("vms.port_taken", http.StatusConflict, "Port {port} of the server can't be forwarded to {machine}: {reason}.")
	ErrAddressTaken     = i18n.Define("vms.address_taken", http.StatusConflict, addressTakenMessage)
	ErrAccountLimit     = i18n.Define("vms.account_limit", http.StatusConflict, "The account's machines would have {total} of {what}, and its limit is {limit}.")
	ErrNetworkFull      = i18n.Define("vms.network_full", http.StatusConflict, "The network {network} has no free address left for the card {card}.")
	ErrNoSpace          = i18n.Define("vms.no_space", http.StatusInsufficientStorage, "{what} need {need}, and the server has only {room} to spare beyond what it keeps free for itself.")
	ErrTooMany          = i18n.Define("vms.too_many", http.StatusConflict, "The account has {count} {what} under way already. Wait until one is done, or give one up.")
)

// addressTakenMessage says why an address can't be a card's: why picks the
// words, which a translation has for each reason (refusal), and the
// addresses and names fill them.
const addressTakenMessage = "{address} can't be the address of the card {card}: {why, select, " +
	"network {it's the address of the {network} network itself} " +
	"gateway {it's the gateway of {network}} " +
	"broadcast {it's the broadcast address of {network}} " +
	"taken {another machine's card has it} " +
	"outside {the {mode, select, nat {nat} isolated {isolated} other {{mode}}} network it is on is {network}} " +
	"leased {the DHCP server of {bridge} hands out {first} to {last} to machines without a fixed address} " +
	"other {it's taken}}."

var (
	namePattern     = lazyregexp.New(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	diskNamePattern = lazyregexp.New(`^[a-z][a-z0-9]{0,15}$`)
	nicNamePattern  = lazyregexp.New(`^[a-z][a-z0-9]{0,14}$`)
	sshKeyPattern   = lazyregexp.New(`^(ssh-(ed25519|rsa|dss)|ecdsa-sha2-nistp(256|384|521)|sk-(ssh-ed25519|ecdsa-sha2-nistp256)@openssh\.com) [A-Za-z0-9+/=]+( [^\n]*)?$`)
	packagePattern  = lazyregexp.New(`^[a-z0-9][a-z0-9+.-]{0,99}$`)
	zonePattern     = lazyregexp.New(`^(UTC|[A-Z][A-Za-z_-]+(/[A-Za-z0-9_+-]+){1,2})$`)
	uplinkPattern   = lazyregexp.New(`^[A-Za-z0-9_.-]{1,15}$`)
	isoNamePattern  = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._+ ()-]{0,120}\.(iso|ISO)$`)
)

// Machine is vms.machine.
var Machine = store.Define[MachineSpec, MachineStatus](store.KindInfo{
	Name: "vms.machine", Prefix: "vm", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Machine", Plural: "machines",
	Description: "A virtual machine with its own kernel and firmware, or a system container that shares the server's kernel, run by Incus: " +
		"its CPUs, memory, disks and network cards, the server's devices passed through to it, its CD drives, snapshots and console. " +
		"It is made from an image, an ISO image of the library, a copy of another machine or disk images from another hypervisor.",
	Indexes: []store.Index{
		{Name: "name", Path: "name", Unique: true, PerScope: true, Fold: true, Conflict: ErrNameTaken},
		{Name: "type", Path: "type"},
		{Name: "storagePool", Path: "storagePool"},
	},
	Actions: []store.Action{
		{Name: "start", Title: "Start", Summary: "Start the machine", Description: "Starts the machine and keeps it running: it starts again if it stops by itself.", Risk: store.RiskLow, Reversible: true},
		{Name: "stop", Title: "Stop", Summary: "Stop the machine", Description: "Asks the guest to shut down and cuts its power if it doesn't within a minute, or at once when forced. It stays stopped until it is started.", Risk: store.RiskMedium, Input: StopInput{}, Reversible: true},
		{Name: "restart", Title: "Restart", Summary: "Restart the machine", Description: "Asks the guest to restart, or cuts its power and starts it again when forced.", Risk: store.RiskMedium, Input: StopInput{}},
		{Name: "pause", Title: "Pause", Summary: "Pause the machine", Description: "Freezes the machine where it is, keeping its memory; it uses no CPU until it resumes.", Risk: store.RiskMedium, Past: "paused", Reversible: true},
		{Name: "resume", Title: "Resume", Summary: "Resume a paused machine", Description: "Lets a paused machine carry on where it was.", Risk: store.RiskLow, Past: "resumed", Reversible: true},
		{Name: "snapshot", Title: "Take snapshot", ChangeTitle: "Take a snapshot of a machine", Summary: "Take a snapshot of the machine", Description: "Takes a snapshot of the machine's disks, and of a running virtual machine's memory when asked, to restore it to later.", Risk: store.RiskLow, Past: "snapshot_taken", Input: SnapshotInput{}, Output: SnapshotOutput{}},
		{Name: "restore", Title: "Restore snapshot", ChangeTitle: "Restore a machine's snapshot", Summary: "Put the machine back as a snapshot has it", Description: "Puts the machine's disks back as one of its snapshots has them, and its memory when the snapshot holds it. What changed on the machine since the snapshot is lost.", Risk: store.RiskHigh, Past: "restored", Input: SnapshotNameInput{}, Destructive: true},
		{Name: "delete_snapshot", Title: "Delete snapshot", ChangeTitle: "Delete a machine's snapshot", Summary: "Delete one of the machine's snapshots", Description: "Deletes a snapshot, which can't be restored afterwards.", Risk: store.RiskHigh, Past: "snapshot_deleted", Input: SnapshotNameInput{}, Destructive: true},
		{Name: "migrate", Title: "Move to another server", ChangeTitle: "Move a machine to another server", Summary: "Move the machine to another server of the cluster", Description: "Moves the machine to another server of the cluster with its disks: while it runs for a virtual machine with live migration on, otherwise stopped and started again there. It needs the Multi-server module.", Risk: store.RiskHigh, Past: "migrated", Input: MigrateInput{}, Output: MigrateOutput{}, Long: true},
	},
	// Deleting a machine deletes its disks; changing its hardware may
	// restart it.
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskMedium, Delete: store.RiskHigh},
	UI: store.UIHints{
		Icon: "monitor-cog", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.type", Format: "badge"}, {Field: "status.state", Format: "status"}, {Field: "spec.cpus"}, {Field: "spec.memoryMB"}, {Field: "createdAt", Format: "date"}},
		Groups: []store.FieldGroup{
			{Name: "Machine", Fields: []string{"name", "description", "type", "os", "source", "state"}},
			{Name: "Hardware", Fields: []string{"cpus", "memoryMB", "disks", "firmware", "media"}},
			{Name: "Network", Fields: []string{"networks"}},
			{Name: "Devices", Fields: []string{"pci", "usb"}, Advanced: true},
			{Name: "First boot", Fields: []string{"cloudInit"}, Advanced: true},
			{Name: "Running", Fields: []string{"autostart", "snapshots", "cpuSet", "hugepages", "nesting", "liveMigration", "storagePool"}, Advanced: true},
		},
		Fields: map[string]store.FieldHint{
			"name":        {Order: 0, CreateOnly: true},
			"type":        {Order: 1, CreateOnly: true},
			"source":      {CreateOnly: true},
			"storagePool": {CreateOnly: true, Widget: "resource", Kind: "storage.pool"},
		},
	},
	Backup: store.Backup{},
}).WithDefaults(defaultMachine).WithValidator(validateMachine)

// defaultMachine fills in what a new machine leaves out: it runs, a
// virtual machine boots with UEFI, and its first disk is root.
func defaultMachine(ctx context.Context, obj *store.Object[MachineSpec, MachineStatus]) error {
	s := &obj.Spec
	if s.State == "" {
		s.State = StateRunning
	}
	if s.Type == TypeVM && s.Firmware.Type == "" {
		s.Firmware.Type = "uefi"
	}
	if len(s.Disks) > 0 && s.Disks[0].Name == "" {
		s.Disks[0].Name = "root"
	}
	if s.Source.Type == "" {
		s.Source.Type = "empty"
		if s.Type == TypeContainer {
			s.Source.Type = "image"
		}
	}
	return nil
}

// validateMachine checks what the schema can't: how the settings go
// together. What the server has, such as its devices, is checked when the
// machine is planned, against the server's facts.
func validateMachine(ctx context.Context, obj, old *store.Object[MachineSpec, MachineStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	vm := s.Type == TypeVM
	switch {
	case !namePattern.MatchString(s.Name) || strings.Contains(s.Name, "--"):
		bad("spec.name", "use lowercase letters, digits and single dashes, starting with a letter")
	case obj.Scope.Level != store.ScopeServer && len(s.Name) > maxAccountName:
		bad("spec.name", fmt.Sprintf("an account's machine's name is at most %d characters", maxAccountName))
	default:
		// A disk past the root is a volume named after the instance and
		// the disk, which Incus takes up to 63 characters long.
		for i, d := range s.Disks {
			if long := len(instanceName(obj.Scope, s.Name)) + 1 + len(d.Name); i > 0 && long > 63 {
				bad(fmt.Sprintf("spec.disks[%d].name", i), fmt.Sprintf("the machine's name and the disk's are %d characters too long together; shorten either", long-63))
			}
		}
	}
	if old != nil {
		if old.Spec.Name != s.Name {
			fields = append(fields, i18n.Field("spec.name", i18n.ErrImmutable))
		}
		if old.Spec.Type != s.Type {
			fields = append(fields, i18n.Field("spec.type", i18n.ErrImmutable))
		}
		if old.Spec.StoragePool != s.StoragePool {
			fields = append(fields, i18n.Field("spec.storagePool", i18n.ErrImmutable))
		}
		for i, d := range s.Disks {
			if j := slices.IndexFunc(old.Spec.Disks, func(o Disk) bool { return o.Name == d.Name }); j >= 0 && d.SizeGB < old.Spec.Disks[j].SizeGB {
				bad(fmt.Sprintf("spec.disks[%d].sizeGB", i), "disks grow but don't shrink")
			}
		}
	}
	if s.Type != TypeVM && s.Type != TypeContainer {
		bad("spec.type", "use vm or container")
	}
	if obj.Scope.Level != store.ScopeServer {
		// An account's machine runs beside other people's, so what the server
		// has to itself, its devices, CPUs, memory set aside and storage
		// pools, stays the admin's to hand out.
		if len(s.PCI) > 0 {
			bad("spec.pci", "only the server's own machines get its PCI devices")
		}
		if len(s.USB) > 0 {
			bad("spec.usb", "only the server's own machines get its USB devices")
		}
		if len(s.CPUSet) > 0 {
			bad("spec.cpuSet", "only the server's own machines are pinned to its CPUs")
		}
		if s.Hugepages {
			bad("spec.hugepages", "only the server's own machines keep memory in huge pages")
		}
		if s.StoragePool != "" {
			bad("spec.storagePool", "only the server's own machines keep their disks on its storage pools")
		}
		// A lan card would put the account's machine on the server's own
		// network. Its NAT cards are on a network of the account's own,
		// each with a fixed address, the only one it may send from, which
		// is chosen when left out.
		for i, n := range s.Networks {
			if n.Mode != "nat" {
				bad(fmt.Sprintf("spec.networks[%d].mode", i), "an account's machine reaches the network through NAT")
			}
		}
	}
	fields = append(fields, validateSource(s, old == nil, obj.Scope)...)
	if len(s.CPUSet) > 0 {
		if len(s.CPUSet) != s.CPUs {
			bad("spec.cpuSet", fmt.Sprintf("give %d of the server's CPUs, one for each of the machine's", s.CPUs))
		}
		seen := map[int]bool{}
		for _, c := range s.CPUSet {
			if c < 0 || c > 4095 || seen[c] {
				bad("spec.cpuSet", "give each of the server's CPUs once, by number")
				break
			}
			seen[c] = true
		}
	}
	if s.Hugepages {
		if !vm {
			bad("spec.hugepages", "only virtual machines use huge pages")
		}
		if s.LiveMigration {
			bad("spec.hugepages", "a machine with live migration on can't use huge pages")
		}
		if s.MemoryMB%2 != 0 {
			bad("spec.memoryMB", "memory in huge pages comes in 2 MiB pieces")
		}
	}
	if len(s.Disks) == 0 || s.Disks[0].Name != "root" {
		bad("spec.disks", "the first disk is root")
	}
	disks := map[string]bool{}
	for i, d := range s.Disks {
		p := fmt.Sprintf("spec.disks[%d]", i)
		if !diskNamePattern.MatchString(d.Name) || disks[d.Name] || (i > 0 && d.Name == "root") {
			bad(p+".name", "give each disk a name of its own: root for the first, such as data for the rest")
		}
		disks[d.Name] = true
		if d.Bus != "" && !vm {
			bad(p+".bus", "only a virtual machine's disks have a bus")
		}
		switch {
		case vm && d.Path != "":
			bad(p+".path", "a virtual machine's disks aren't mounted by the server")
		case !vm && i > 0 && !validMountPath(d.Path):
			bad(p+".path", "give where the container mounts it, such as /data")
		case !vm && i == 0 && d.Path != "" && d.Path != "/":
			bad(p+".path", "the root disk is mounted at /")
		}
	}
	fields = append(fields, validateNetworks(s, obj.Scope.Level != store.ScopeServer)...)
	if !vm {
		if s.Firmware.Type == "bios" || s.Firmware.SecureBoot || s.Firmware.TPM {
			bad("spec.firmware", "system containers boot with the server's kernel and have no firmware")
		}
		if len(s.Media) > 0 {
			bad("spec.media", "only virtual machines have CD drives")
		}
		if s.LiveMigration {
			bad("spec.liveMigration", "only virtual machines move while they run")
		}
		for i, p := range s.PCI {
			if !p.GPU {
				bad(fmt.Sprintf("spec.pci[%d]", i), "a system container only takes graphics cards")
			}
		}
	} else {
		if s.Nesting {
			bad("spec.nesting", "only system containers run containers of their own this way")
		}
		if s.Firmware.Type == "bios" && (s.Firmware.SecureBoot || s.Firmware.TPM) {
			bad("spec.firmware", "Secure Boot and the TPM need UEFI")
		}
	}
	isos := map[store.ID]bool{}
	boots := 0
	for i, m := range s.Media {
		if !m.ISO.Valid() || isos[m.ISO] {
			bad(fmt.Sprintf("spec.media[%d].iso", i), "give each ISO image of the library once")
		}
		isos[m.ISO] = true
		if m.Boot {
			boots++
		}
	}
	if boots > 1 {
		bad("spec.media", "the machine boots from one of its CD drives at most")
	}
	addrs := map[string]bool{}
	for i, p := range s.PCI {
		if addrs[p.Address] {
			bad(fmt.Sprintf("spec.pci[%d].address", i), "give each device once")
		}
		addrs[p.Address] = true
	}
	if s.LiveMigration && (len(s.PCI) > 0 || len(s.USB) > 0) {
		bad("spec.liveMigration", "a machine with the server's devices can't move while it runs")
	}
	usb := map[string]bool{}
	for i, u := range s.USB {
		key := u.VendorID + ":" + u.ProductID + ":" + u.Serial
		if usb[key] {
			bad(fmt.Sprintf("spec.usb[%d]", i), "give each device once")
		}
		usb[key] = true
	}
	if c := s.CloudInit; c != nil {
		for i, k := range c.SSHKeys {
			if !sshKeyPattern.MatchString(strings.TrimSpace(k)) {
				bad(fmt.Sprintf("spec.cloudInit.sshKeys[%d]", i), "paste an SSH public key such as ssh-ed25519 AAAA... you@laptop")
			}
		}
		for i, p := range c.Packages {
			if !packagePattern.MatchString(p) {
				bad(fmt.Sprintf("spec.cloudInit.packages[%d]", i), "use a package's name")
			}
		}
		if c.Timezone != "" && !zonePattern.MatchString(c.Timezone) {
			bad("spec.cloudInit.timezone", "use a time zone such as Europe/Madrid")
		}
		if c.UserData != "" {
			if err := checkUserData(c.UserData); err != nil {
				bad("spec.cloudInit.userData", err.Error())
			}
		}
	}
	if sch := s.Snapshots.Schedule; sch != "" {
		if _, err := snapshotSchedule(sch); err != nil {
			bad("spec.snapshots.schedule", err.Error())
		}
	}
	if s.Snapshots.KeepDays > 0 && s.Snapshots.Schedule == "" {
		bad("spec.snapshots.keepDays", "give a schedule for the snapshots to keep")
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

func validateSource(s MachineSpec, create bool, scope store.Scope) []i18n.FieldError {
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	src := s.Source
	switch src.Type {
	case "image":
		if !imageAliasPattern.MatchString(src.Image) {
			bad("spec.source.image", "give an image's alias on images.linuxcontainers.org, such as debian/13/cloud")
		}
	case "empty":
		if s.Type != TypeVM {
			bad("spec.source.type", "a system container is made from an image")
		}
	case "clone":
		if !src.Machine.Valid() {
			bad("spec.source.machine", "give the machine to copy")
		}
		if src.Snapshot != "" && !system.ValidSnapshotName(src.Snapshot) {
			bad("spec.source.snapshot", "give one of the machine's snapshots")
		}
	case "import":
		if s.Type != TypeVM {
			bad("spec.source.type", "disk images are imported as virtual machines")
		}
		if create && len(src.Disks) == 0 {
			bad("spec.source.disks", "give the disk images to import")
		}
		if len(src.Disks) > len(s.Disks) {
			bad("spec.source.disks", "give the machine a disk for every image")
		}
		for i, d := range src.Disks {
			if !importAllowed(d.Path, scope) {
				bad(fmt.Sprintf("spec.source.disks[%d].path", i), "the image must be under "+importsDirOf(scope)+importsOr(scope))
			}
		}
	case "backup":
		if !importAllowed(src.Backup, scope) {
			bad("spec.source.backup", "the backup must be under "+importsDirOf(scope)+importsOr(scope))
		}
	default:
		bad("spec.source.type", "use image, empty, clone, import or backup")
	}
	if src.Type != "image" && src.Image != "" {
		bad("spec.source.image", "only machines made from an image name one")
	}
	return fields
}

var imageAliasPattern = lazyregexp.New(`^[a-z0-9][a-z0-9._-]*(/[a-z0-9][a-z0-9._-]*){0,3}$`)

func validMountPath(p string) bool {
	return strings.HasPrefix(p, "/") && p != "/" && !strings.Contains(p, "..") && !strings.ContainsAny(p, " \n\x00") && len(p) < 256
}

// validateNetworks checks a machine's network cards; an account's are
// given their fixed addresses when they leave them out.
func validateNetworks(s MachineSpec, account bool) []i18n.FieldError {
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	names := map[string]bool{}
	ports := map[string]bool{}
	for i, n := range s.Networks {
		p := fmt.Sprintf("spec.networks[%d]", i)
		if !nicNamePattern.MatchString(n.Name) || names[n.Name] {
			bad(p+".name", "give each network card a name of its own, such as eth0")
		}
		names[n.Name] = true
		if n.Mode != "lan" && n.Mode != "nat" && n.Mode != "isolated" {
			bad(p+".mode", "use lan, nat or isolated")
		}
		if n.Uplink != "" && (n.Mode != "lan" || !uplinkPattern.MatchString(n.Uplink)) {
			bad(p+".uplink", "only a lan card bridges an interface of the server")
		}
		if n.VLAN != 0 && n.Mode != "lan" {
			bad(p+".vlan", "only a lan card is tagged with a VLAN")
		}
		if n.MAC != "" && !unicastMAC(n.MAC) {
			bad(p+".mac", "use a unicast MAC address in lowercase")
		}
		if n.Address != "" {
			pfx, err := netip.ParsePrefix(n.Address)
			if n.Mode == "lan" || err != nil || !pfx.Addr().Is4() || pfx.Bits() < 8 || pfx.Bits() > 30 || pfx.Addr() == pfx.Masked().Addr() {
				bad(p+".address", "give a nat or isolated card an IPv4 address with its prefix, such as 10.64.0.20/24")
			}
		}
		if len(n.Forwards) > 0 && (n.Mode != "nat" || n.Address == "" && !account) {
			bad(p+".forwards", "ports are forwarded to a nat card with a fixed address")
		}
		for j, f := range n.Forwards {
			key := f.Protocol + "/" + fmt.Sprint(f.Port)
			if ports[key] {
				bad(fmt.Sprintf("%s.forwards[%d].port", p, j), "the machine forwards this port of the server already")
			}
			ports[key] = true
			for _, from := range f.From {
				if _, err := netip.ParsePrefix(from); err != nil {
					bad(fmt.Sprintf("%s.forwards[%d].from", p, j), "give networks such as 192.0.2.0/24")
					break
				}
			}
		}
	}
	return fields
}

// unicastMAC reports whether a MAC address is a unicast one.
func unicastMAC(mac string) bool {
	var b byte
	if _, err := fmt.Sscanf(mac[:2], "%02x", &b); err != nil {
		return false
	}
	return b&1 == 0
}

// ISOSpec is an ISO image of the library.
type ISOSpec struct {
	// Name is what the image is called in the library.
	Name        string `json:"name" minLength:"5" maxLength:"124" doc:"What the image is called in the library, ending in .iso" example:"debian-13.1.0-amd64-netinst.iso"`
	Description string `json:"description,omitempty" maxLength:"500" doc:"What the image is"`
	// OS is what installs from the image.
	OS     string    `json:"os,omitempty" enum:"linux,windows,other," doc:"What the image installs: linux, windows or other, such as drivers"`
	Source ISOSource `json:"source" doc:"Where the image comes from. It can't be changed."`
	// Drivers injects the virtio drivers into Windows installation media.
	Drivers store.ID `json:"drivers,omitempty" doc:"For Windows installation media: the ISO image of the virtio drivers to put into it, so Windows Setup sees a virtual machine's disks and network"`
	// WindowsVersion is the Windows the media installs, for injecting
	// drivers.
	WindowsVersion string `json:"windowsVersion,omitempty" enum:"w11,w10,2k25,2k22,2k19,2k16," doc:"For Windows media with drivers put into it: which Windows it installs, w11, w10, 2k25, 2k22, 2k19 or 2k16"`
}

// ISOSource is where an ISO image comes from.
type ISOSource struct {
	// Type is url or upload.
	Type string `json:"type" enum:"url,upload" doc:"url to download it, or upload for one sent from the browser"`
	URL  string `json:"url,omitempty" maxLength:"2048" doc:"For url: where to download it, over https" example:"https://cdimage.debian.org/debian-cd/current/amd64/iso-cd/debian-13.1.0-amd64-netinst.iso"`
	// Checksum is what a download is checked against.
	Checksum *ISOChecksum `json:"checksum,omitempty" doc:"For url: what the download is checked against"`
	// Upload names an upload that was sent piece by piece.
	Upload    string `json:"upload,omitempty" pattern:"^([a-z0-9]{8,40})?$" doc:"For upload: the upload it is put together from"`
	SizeBytes int64  `json:"sizeBytes,omitempty" minimum:"0" doc:"For upload: the image's size, in bytes"`
	SHA256    string `json:"sha256,omitempty" pattern:"^([0-9a-f]{64})?$" doc:"For upload: its SHA-256, checked when given"`
}

// ISOChecksum is what a download is checked against: its checksum, or the
// list of checksums published beside it.
type ISOChecksum struct {
	Algorithm string `json:"algorithm" enum:"sha256,sha512" doc:"sha256 or sha512"`
	Value     string `json:"value,omitempty" pattern:"^([0-9a-f]{64}|[0-9a-f]{128})?$" doc:"The checksum, in lowercase hexadecimal"`
	// List is a list of checksums published beside the image, such as
	// SHA256SUMS, read for the entry of the image's file name.
	List string `json:"list,omitempty" maxLength:"2048" doc:"A list of checksums published beside the image, such as SHA256SUMS, read for the image's file name" example:"https://cdimage.debian.org/debian-cd/current/amd64/iso-cd/SHA256SUMS"`
}

// ISOStatus is what the reconciler last saw of an ISO image.
type ISOStatus struct {
	store.Status
	Path      string `json:"path,omitempty" doc:"Where the image is on the server"`
	SizeBytes int64  `json:"sizeBytes,omitempty" doc:"The image's size, in bytes"`
	SHA256    string `json:"sha256,omitempty" doc:"The image's SHA-256"`
	// ModTime is when the image was written, which with its size tells
	// that it is still the image that was checked without reading it.
	ModTime time.Time `json:"modTime,omitzero" doc:"When the image was written on the server"`
	// Prepared is the Windows media with the drivers in it, and
	// PreparedFrom what it was made from.
	Prepared     string `json:"prepared,omitempty" doc:"Where the Windows media with the virtio drivers in it is"`
	PreparedFrom string `json:"preparedFrom,omitempty" doc:"What the Windows media with the drivers was made from: the Windows version, the architecture and the drivers image"`
}

// ISO is vms.iso.
var ISO = store.Define[ISOSpec, ISOStatus](store.KindInfo{
	Name: "vms.iso", Prefix: "iso", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "ISO image", Plural: "isos",
	Description: "An ISO image in the library, which machines boot from to install an operating system or read drivers from: downloaded over https and " +
		"checked against its checksum, or uploaded from the browser piece by piece. Windows installation media can have the virtio drivers put into it.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, PerScope: true, Fold: true}},
	Risks:   store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	Backup: store.Backup{ArchiveExclude: true, ArchiveReason: "Installation media stay out of the archive: they are large, a machine installed from one carries its own disks, " +
		"and an image is downloaded or uploaded again where it is needed."},
	UI: store.UIHints{
		Icon: "disc-3", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.os", Format: "badge"}, {Field: "status.sizeBytes", Format: "bytes"}, {Field: "status.phase", Format: "status"}, {Field: "createdAt", Format: "date"}},
		Fields: map[string]store.FieldHint{
			"name":    {Order: 0},
			"source":  {Order: 2, CreateOnly: true},
			"drivers": {Widget: "resource", Kind: "vms.iso", Advanced: true},
		},
	},
}).WithValidator(validateISO)

func validateISO(ctx context.Context, obj, old *store.Object[ISOSpec, ISOStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	if !isoNamePattern.MatchString(s.Name) {
		bad("spec.name", "use letters, digits, dots, dashes, spaces and brackets, ending in .iso")
	}
	if old != nil && !sameISOSource(old.Spec.Source, s.Source) {
		fields = append(fields, i18n.Field("spec.source", i18n.ErrImmutable))
	}
	src := s.Source
	// An account's downloads only reach the public internet, which the
	// agent checks again once names resolve.
	check := system.CheckFetchURL
	if obj.Scope.Level != store.ScopeServer {
		check = system.CheckPublicURL
	}
	switch src.Type {
	case "url":
		if err := check(src.URL); err != nil || !strings.HasPrefix(src.URL, "https://") {
			bad("spec.source.url", "give an https URL of a public address")
		}
		switch c := src.Checksum; {
		case c == nil:
			bad("spec.source.checksum", "a download is checked against its checksum or the list of them published beside it")
		case c.Algorithm != "sha256" && c.Algorithm != "sha512":
			bad("spec.source.checksum.algorithm", "use sha256 or sha512")
		case (c.Value == "") == (c.List == ""):
			bad("spec.source.checksum", "give the checksum or the list of checksums, one of them")
		case c.Value != "" && len(c.Value) != map[string]int{"sha256": 64, "sha512": 128}[c.Algorithm]:
			bad("spec.source.checksum.value", "the checksum's length doesn't fit the algorithm")
		case c.List != "" && (!strings.HasPrefix(c.List, "https://") || check(c.List) != nil):
			bad("spec.source.checksum.list", "give an https URL of a public address")
		}
		if src.Upload != "" || src.SizeBytes != 0 || src.SHA256 != "" {
			bad("spec.source", "a download has no upload")
		}
	case "upload":
		if src.Upload == "" {
			bad("spec.source.upload", "give the upload to put together")
		}
		if src.SizeBytes <= 0 {
			bad("spec.source.sizeBytes", "give the image's size")
		}
		if src.URL != "" || src.Checksum != nil {
			bad("spec.source", "an upload has no URL")
		}
	default:
		bad("spec.source.type", "use url or upload")
	}
	switch {
	case s.Drivers != "" && s.Drivers == obj.ID:
		bad("spec.drivers", "the drivers are another ISO image")
	case s.Drivers != "" && s.OS != "windows":
		bad("spec.drivers", "drivers are put into Windows installation media")
	case s.Drivers != "" && s.WindowsVersion == "":
		bad("spec.windowsVersion", "say which Windows the media installs")
	case s.Drivers == "" && s.WindowsVersion != "":
		bad("spec.windowsVersion", "it only matters for media the drivers are put into")
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

func sameISOSource(a, b ISOSource) bool {
	if a.Type != b.Type || a.URL != b.URL || a.Upload != b.Upload || a.SizeBytes != b.SizeBytes || a.SHA256 != b.SHA256 {
		return false
	}
	if (a.Checksum == nil) != (b.Checksum == nil) {
		return false
	}
	return a.Checksum == nil || *a.Checksum == *b.Checksum
}

// TemplateSpec is a starting point for new machines: their kind, what they
// are made from and their hardware, which the wizard fills in.
type TemplateSpec struct {
	Name        string      `json:"name" minLength:"1" maxLength:"64" doc:"What the template is called" example:"Web server"`
	Description string      `json:"description,omitempty" maxLength:"500" doc:"What machines made from it are for"`
	Type        MachineType `json:"type" enum:"vm,container" doc:"vm or container"`
	OS          string      `json:"os,omitempty" enum:"linux,windows,other," doc:"The guest's operating system"`
	// Image or ISO is what machines are made from.
	Image string   `json:"image,omitempty" maxLength:"100" doc:"An image's alias on images.linuxcontainers.org machines are made from" example:"debian/13/cloud"`
	ISO   store.ID `json:"iso,omitempty" doc:"An ISO image of the library machines install from"`
	// Drivers is an ISO image of drivers put in a second CD drive.
	Drivers   store.ID   `json:"drivers,omitempty" doc:"An ISO image of drivers put in a second CD drive, such as the virtio drivers for Windows"`
	CPUs      int        `json:"cpus" minimum:"1" maximum:"256" doc:"How many virtual CPUs machines get"`
	MemoryMB  int        `json:"memoryMB" minimum:"128" maximum:"4194304" doc:"Their memory, in MiB"`
	DiskGB    int        `json:"diskGB" minimum:"1" maximum:"65536" doc:"The size of their root disk, in GiB"`
	Network   string     `json:"network,omitempty" enum:"lan,nat,isolated," doc:"How their network card reaches the network; none when left out"`
	Firmware  Firmware   `json:"firmware,omitzero" doc:"How virtual machines made from it boot"`
	CloudInit *CloudInit `json:"cloudInit,omitempty" doc:"What a cloud image sets up when machines first boot"`
	Nesting   bool       `json:"nesting,omitempty" doc:"Whether system containers made from it may run containers of their own"`
}

// TemplateStatus is a template's status, which only says it is stored.
type TemplateStatus struct {
	store.Status
}

// Template is vms.template.
var Template = store.Define[TemplateSpec, TemplateStatus](store.KindInfo{
	Name: "vms.template", Prefix: "vmtpl", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeAccount},
	Title: "Machine template", Plural: "templates",
	Description: "A starting point for new machines, saved to use again: whether they are virtual machines or system containers, the image or ISO " +
		"image they are made from, their hardware and what cloud-init sets up. The wizard offers it beside the templates Racksail comes with.",
	Indexes: []store.Index{{Name: "name", Path: "name", Unique: true, PerScope: true, Fold: true}},
	// A template is settings only; deleting one takes nothing from the server.
	Risks: store.Risks{Create: store.RiskLow, Update: store.RiskLow, Delete: store.RiskMedium},
	UI: store.UIHints{
		Icon: "layout-template", TitleField: "name", SubtitleField: "description",
		Columns: []store.Column{{Field: "spec.type", Format: "badge"}, {Field: "spec.image"}, {Field: "createdAt", Format: "date"}},
		Fields: map[string]store.FieldHint{
			"iso":     {Widget: "resource", Kind: "vms.iso"},
			"drivers": {Widget: "resource", Kind: "vms.iso", Advanced: true},
		},
	},
	Backup: store.Backup{Exclude: true, Reason: "A template is only settings, which the panel's own backups keep."},
}).WithValidator(validateTemplate)

func validateTemplate(ctx context.Context, obj, old *store.Object[TemplateSpec, TemplateStatus]) error {
	s := obj.Spec
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	if s.Image != "" && !imageAliasPattern.MatchString(s.Image) {
		bad("spec.image", "give an image's alias on images.linuxcontainers.org, such as debian/13/cloud")
	}
	if (s.Image == "") == (s.ISO == "") && s.Type == TypeVM {
		bad("spec.image", "give an image or an ISO image, one of them")
	}
	if s.Type == TypeContainer && (s.Image == "" || s.ISO != "" || s.Drivers != "") {
		bad("spec.image", "system containers are made from an image")
	}
	if s.Type == TypeContainer && (s.Firmware != Firmware{}) {
		bad("spec.firmware", "system containers have no firmware")
	}
	if s.Type == TypeVM && s.Nesting {
		bad("spec.nesting", "only system containers run containers of their own this way")
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

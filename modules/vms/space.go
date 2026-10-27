package vms

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Machines' disks, ISO images and uploads share the filesystem of the
// module's directory with the server, so what they may take is bounded:
// the server keeps some of it free, as agent.KeptFree says, and an
// account's machines may not be promised more than is left, nor may one
// account have more than a few uploads and downloads under way.
const (
	// maxScopeUploads is how many unfinished uploads an account or a
	// reseller may have at once.
	maxScopeUploads = 3
	// maxScopeDownloads is how many ISO images an account or a reseller
	// may have downloading at once.
	maxScopeDownloads = 2
)

// room is how much more the filesystem of the module's directory takes
// before it cuts into what the server keeps free, and false when the
// server doesn't say.
func room(ctx context.Context, svc *modules.Services) (int64, bool, error) {
	if svc == nil || svc.Agent == nil {
		return 0, false, nil
	}
	m, err := agent.GetMetrics.Call(ctx, svc.Agent, agent.MetricsInput{}, agent.CallOptions{})
	if err != nil {
		return 0, false, err
	}
	fs := filesystemOf(m.System.Filesystems, system.VirtDir)
	if fs == nil {
		return 0, false, nil
	}
	return fs.FreeBytes - agent.KeptFree(fs.SizeBytes), true, nil
}

// filesystemOf is the mounted filesystem a path is on: the one mounted
// deepest above it.
func filesystemOf(list []system.FSUsage, p string) *system.FSUsage {
	var out *system.FSUsage
	for i, f := range list {
		if (f.Mount == "/" || p == f.Mount || strings.HasPrefix(p, f.Mount+"/")) && (out == nil || len(f.Mount) > len(out.Mount)) {
			out = &list[i]
		}
	}
	return out
}

// bytesText writes a size as people read it, in GiB or MiB.
func bytesText(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MiB", max(n, 0)>>20)
}

// diskBytes is what a machine's disks may hold, their sizes together.
func diskBytes(s MachineSpec) int64 {
	var n int64
	for _, d := range s.Disks {
		n += int64(d.SizeGB) << 30
	}
	return n
}

// checkDiskRoom keeps the machines of accounts and resellers, whose disks
// are on the server's own filesystem, from being promised more than it
// has to spare: what each of them may still write, its disks' sizes less
// what its root disk holds now, has to fit in what the filesystem takes
// before it cuts into what the server keeps free. It is checked when a
// machine's disks grow, so other changes to it go through on a full
// server.
func (m *Module) checkDiskRoom(ctx context.Context, rd store.Reader, ch *changeset.ResourceChange, s MachineSpec) error {
	if ch.Scope.Level == store.ScopeServer || s.StoragePool != "" {
		return nil
	}
	want := diskBytes(s)
	var held int64
	if len(ch.Before) > 0 {
		obj, err := Machine.Get(ctx, rd, ch.ID)
		if err == nil {
			if diskBytes(obj.Spec) >= want {
				return nil
			}
			held = obj.Status.Usage.DiskBytes
		}
	}
	free, ok, err := room(ctx, m.services())
	if err != nil || !ok {
		// The agent answers again when the machine is made, which needs it.
		return nil
	}
	others, err := listMachines(ctx, rd, &ch.Server)
	if err != nil {
		return err
	}
	promised := max(want-held, 0)
	for _, o := range others {
		if o.ID == ch.ID || o.Deleted() || o.Scope.Level == store.ScopeServer || o.Spec.StoragePool != "" {
			continue
		}
		promised += max(diskBytes(o.Spec)-o.Status.Usage.DiskBytes, 0)
	}
	if promised > free {
		return ErrNoSpace.New("what", "The disks of "+s.Name, "need", bytesText(max(want-held, 0)), "room", bytesText(max(free-(promised-max(want-held, 0)), 0)))
	}
	return nil
}

// checkUploadRoom refuses an upload that one account has too many of under
// way, or that the server has no room for: its pieces and the file they
// are put together into take twice its size until the pieces go, beside
// what the other uploads under way still have to send.
func checkUploadRoom(ctx context.Context, svc *modules.Services, scope store.Scope, size int64) error {
	uploads, err := pendingUploads(ctx, svc)
	if err != nil {
		return err
	}
	var mine int
	var coming int64
	for _, u := range uploads {
		if u.Scope == scope {
			mine++
		}
		coming += u.SizeBytes*2 - u.Bytes
	}
	if scope.Level != store.ScopeServer && mine >= maxScopeUploads {
		return ErrTooMany.New("count", mine, "what", "uploads")
	}
	free, ok, err := room(ctx, svc)
	if err != nil || !ok {
		return err
	}
	if size*2 > free-coming {
		return ErrNoSpace.New("what", "The upload", "need", bytesText(size*2), "room", bytesText(max(free-coming, 0)))
	}
	return nil
}

// pendingUploads are the uploads the server has that aren't finished yet,
// or that were finished but not yet kept or made into an ISO image.
func pendingUploads(ctx context.Context, svc *modules.Services) ([]*Upload, error) {
	if svc == nil || svc.Agent == nil {
		return nil, nil
	}
	list, err := agent.ListDir.Call(ctx, svc.Agent, agent.PathInput{Path: path.Join(system.VirtDir, "uploads")}, agent.CallOptions{})
	if err != nil {
		// No upload was ever started.
		return nil, nil
	}
	var out []*Upload
	for _, e := range list.Entries {
		id := path.Base(e.Path)
		if !e.Mode.IsDir() || !agent.ValidUpload(id) {
			continue
		}
		u, err := readUpload(ctx, svc, id)
		if err != nil || time.Since(u.CreatedAt) >= uploadMaxAge {
			continue
		}
		st, err := uploadStatus(ctx, svc, u)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// checkDownloads refuses an ISO image to download for an account or a
// reseller that has too many downloading already.
func checkDownloads(ctx context.Context, rd store.Reader, ch *changeset.ResourceChange, s ISOSpec) error {
	if ch.Scope.Level == store.ScopeServer || s.Source.Type != "url" {
		return nil
	}
	isos, _, err := ISO.List(ctx, rd, store.Query{Scope: &ch.Scope, Limit: store.MaxLimit})
	if err != nil {
		return err
	}
	var downloading int
	for _, iso := range isos {
		if iso.ID != ch.ID && !iso.Deleted() && iso.Spec.Source.Type == "url" && iso.Status.Path == "" && iso.Status.Phase != store.PhaseFailed {
			downloading++
		}
	}
	if downloading >= maxScopeDownloads {
		return ErrTooMany.New("count", downloading, "what", "downloads")
	}
	return nil
}

// usage gives plans what an account's machines and ISO images take.
type usage struct{}

var _ capabilities.UsageReporter = usage{}

// Meters implements capabilities.UsageReporter.
func (usage) Meters() []capabilities.UsageMeter {
	return []capabilities.UsageMeter{
		{Name: "vms.machines", Title: "Virtual machines", Description: "Virtual machines and system containers.", Unit: capabilities.UsageCount, Kind: Machine.Name()},
		{Name: "vms.disk", Title: "Machines' disks", Description: "The sizes of the machines' disks, which they can fill.", Unit: capabilities.UsageBytes},
		{Name: "vms.isos", Title: "ISO images", Description: "What the images of the account's ISO library take.", Unit: capabilities.UsageBytes},
	}
}

// Usage implements capabilities.UsageReporter.
func (usage) Usage(ctx context.Context, rd store.Reader, account store.ID) ([]capabilities.UsageMeasurement, error) {
	scope := store.AccountScope(account)
	machines, err := listMachines(ctx, rd, nil)
	if err != nil {
		return nil, err
	}
	var count, disk int64
	for _, mc := range machines {
		if mc.Scope == scope && !mc.Deleted() {
			count++
			disk += diskBytes(mc.Spec)
		}
	}
	isos, _, err := ISO.List(ctx, rd, store.Query{Scope: &scope, Limit: store.MaxLimit})
	if err != nil {
		return nil, err
	}
	var library int64
	for _, iso := range isos {
		if !iso.Deleted() {
			library += iso.Status.SizeBytes
		}
	}
	now := time.Now().UTC()
	return []capabilities.UsageMeasurement{
		{Meter: "vms.machines", Value: count, At: now},
		{Meter: "vms.disk", Value: disk, At: now},
		{Meter: "vms.isos", Value: library, At: now},
	}, nil
}

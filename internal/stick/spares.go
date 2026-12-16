package stick

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/reconcile"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// Why a stick can't become a spare one.
var (
	ErrNoSpare     = i18n.Define("stick.no_spare", http.StatusNotFound, "That USB stick isn't plugged in. Plug it in and try again.")
	ErrSpareSmall  = i18n.Define("stick.spare_small", http.StatusConflict, "The stick {stick} is too small. It needs at least 4 GB.")
	ErrSpareInUse  = i18n.Define("stick.spare_in_use", http.StatusConflict, "The server uses something on the stick {stick}. Stop that first.")
	ErrSpareOfPool = i18n.Define("stick.spare_of_pool", http.StatusConflict, "The stick {stick} belongs to a pool, or is encrypted. Erase it first if you don't need what is on it.")
	ErrSpareUnraid = i18n.Define("stick.spare_unraid", http.StatusConflict, "The stick {stick} is Unraid's, which is the way back to it. Erase it on another computer once you don't need it.")
)

// SpareChoice is a USB stick that could become a spare one for the server.
type SpareChoice struct {
	// ID is the stick's name under /dev/disk/by-id, which has its model and
	// serial number in it.
	ID        string `json:"id" doc:"What the make_spare action calls the stick" example:"usb-SanDisk_Ultra_4C530001-0:0"`
	Model     string `json:"model,omitempty" doc:"The stick's model" example:"SanDisk Ultra"`
	Serial    string `json:"serial,omitempty" doc:"The stick's serial number"`
	SizeBytes int64  `json:"sizeBytes" doc:"The stick's size, in bytes"`
	// Labels are the names of what is on it, which helps to tell sticks
	// apart.
	Labels []string `json:"labels,omitempty" doc:"The names of the file systems on it, which are erased"`
	Usable bool     `json:"usable" doc:"Whether it can become a spare stick"`
	// Problem says why not.
	Problem *StickProblem `json:"problem,omitempty" doc:"Why it can't"`
}

// MakeSpareInput names the stick that becomes a spare one.
type MakeSpareInput struct {
	Stick string `json:"stick" doc:"The stick's name under /dev/disk/by-id, as the list of sticks has it" example:"usb-SanDisk_Ultra_4C530001-0:0"`
}

// Validate implements the check every action input gets.
func (in MakeSpareInput) Validate() error {
	if in.Stick == "" {
		return i18n.Invalid(i18n.Field("input.stick", i18n.ErrRequired))
	}
	if err := (agent.SpareStickInput{Disk: in.disk()}).Validate(); err != nil || strings.Contains(in.Stick, "/") {
		return i18n.Invalid(i18n.Field("input.stick", i18n.ErrBadValue, "reason", "use a name from the list of sticks"))
	}
	return nil
}

func (in MakeSpareInput) disk() string { return system.DiskByIDDir + "/" + in.Stick }

// Spares lists the USB sticks that are plugged in beside the one the server
// runs from.
func (s *Service) Spares(ctx context.Context) ([]SpareChoice, error) {
	facts, err := s.onStick(ctx)
	if err != nil {
		return nil, err
	}
	list, err := agent.ListDisks.Call(ctx, s.opts.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return nil, err
	}
	out := []SpareChoice{}
	for _, d := range list.Disks {
		problem := spareProblem(d)
		if usb.Runs(d, facts.Stick.UUID) || ErrNoSpare.Is(problem) {
			continue
		}
		c := SpareChoice{ID: path.Base(d.ByID), Model: d.Model, Serial: d.Serial, SizeBytes: d.SizeBytes, Labels: labelsOf(d), Usable: problem == nil}
		if problem != nil {
			c.Problem = problemOf(problem)
		}
		out = append(out, c)
	}
	return out, nil
}

// labelsOf returns the names of the file systems on a disk.
func labelsOf(d system.Disk) []string {
	var out []string
	for _, p := range append([]system.Partition{{FSType: d.FSType, Label: d.Label}}, d.Partitions...) {
		if p.FSType != "" && p.Label != "" && !slices.Contains(out, p.Label) {
			out = append(out, p.Label)
		}
	}
	return out
}

// spareProblem says why a disk can't become a spare stick, in words people
// know it by.
func spareProblem(d system.Disk) error {
	name := d.Model
	if name == "" {
		name = path.Base(d.ByID)
	}
	switch err := usb.CheckSpare(d); {
	case err == nil:
		return nil
	case errors.Is(err, usb.ErrNotUSB):
		return ErrNoSpare.New()
	case errors.Is(err, usb.ErrDiskSmall):
		return ErrSpareSmall.New("stick", name)
	case errors.Is(err, usb.ErrDiskInUse):
		return ErrSpareInUse.New("stick", name)
	case errors.Is(err, usb.ErrUnraid):
		return ErrSpareUnraid.New("stick", name)
	default:
		return ErrSpareOfPool.New("stick", name)
	}
}

func (r reconciler) planMakeSpare(ctx context.Context, req reconcile.ActionRequest) (reconcile.ActionPlan, error) {
	var in MakeSpareInput
	if err := json.Unmarshal(req.Input, &in); err != nil {
		return reconcile.ActionPlan{}, err
	}
	st, err := statusOf(req)
	switch {
	case err != nil:
		return reconcile.ActionPlan{}, err
	case st.Data != DataPool:
		return reconcile.ActionPlan{}, ErrNotKept.New()
	case !st.Present:
		return reconcile.ActionPlan{}, ErrAway.New()
	case st.Trial:
		// The spare gets the image the stick starts, which changes when
		// this one has proved itself.
		return reconcile.ActionPlan{}, ErrTrial.New("image", st.Image)
	}
	list, err := agent.ListDisks.Call(ctx, r.s.opts.Agent, agent.Empty{}, agent.CallOptions{})
	if err != nil {
		return reconcile.ActionPlan{}, err
	}
	i := slices.IndexFunc(list.Disks, func(d system.Disk) bool { return d.ByID == in.disk() })
	if i < 0 || usb.Runs(list.Disks[i], req.Facts.Stick.UUID) {
		return reconcile.ActionPlan{}, ErrNoSpare.New()
	}
	d := list.Disks[i]
	if err := spareProblem(d); err != nil {
		return reconcile.ActionPlan{}, err
	}
	name := d.Model
	if name == "" {
		name = in.Stick
	}
	step := agent.MakeSpareStick.Titled("Erase the stick "+name+" and make a spare one of it", agent.SpareStickInput{Disk: in.disk()})
	return reconcile.ActionPlan{Plan: reconcile.Plan{Steps: []agent.Step{step}}}, nil
}

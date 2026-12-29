package vms

import (
	"context"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

type underWay struct{}

var _ capabilities.WorkUnderWay = underWay{}

// UnderWay implements capabilities.WorkUnderWay: the machines that run on
// the panel's own server and don't start with it. The others are back by
// themselves, as everything else the server runs is.
func (underWay) UnderWay(ctx context.Context, rd store.Reader) ([]capabilities.Work, error) {
	own := store.ID("")
	machines, err := listMachines(ctx, rd, &own)
	if err != nil {
		return nil, err
	}
	var out []capabilities.Work
	for _, mc := range machines {
		up := mc.Status.State == string(StateRunning) || mc.Status.State == string(StatePaused)
		if !up || mc.Deleted() || mc.Spec.Autostart.Enabled || mc.Spec.State == StateStopped {
			continue
		}
		what := "The virtual machine "
		if mc.Spec.Type == TypeContainer {
			what = "The system container "
		}
		out = append(out, capabilities.Work{Title: what + mc.Spec.Name, After: capabilities.WorkStaysOff})
	}
	return out, nil
}

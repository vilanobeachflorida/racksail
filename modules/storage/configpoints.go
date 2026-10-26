package storage

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The configuration the module generates besides SnapRAID's, which hooks
// may patch before it is written. Each offers what a hook can change
// without breaking what the module manages: which disks and directories
// are in play stays the module's. The mdadm.conf.d file names an array by
// its UUID alone, which no patch could change without the array failing
// to assemble, so it has no point.
var configPoints = []hooks.ConfigService{
	{
		Point: "system.smartd.config", Check: checkSmartdDoc,
		Description: "Patches how smartd watches the disks before smartd.conf is written: when the short and long self-tests run and the temperatures that warn and are critical.",
	},
	{
		Point: "system.mergerfs.config", Check: checkUnionDoc,
		Description: "Patches how a parity pool joins its disks with mergerfs before its mount unit is written: the policy that picks where new files go, and each directory's mode and free space.",
	},
	{
		Point: "system.hdidle.config", Check: checkSpinDownDoc,
		Description: "Patches how long each disk hd-idle watches stays idle before it spins down, before hd-idle's unit is written.",
	},
	{
		Point: "system.mover.config", Check: checkMoverDoc,
		Description: "Patches when a cache's mover moves its files onto the pool's disks, before the mover's timer is written.",
	},
}

// declareConfigPoints declares the module's configuration points once.
func declareConfigPoints(reg *hooks.Registry) {
	for _, c := range append([]hooks.ConfigService{{Point: snapraidPoint, Check: checkSnapraidDoc, Description: snapraidDescription}}, configPoints...) {
		if _, ok := reg.ConfigService(c.Point); !ok {
			_ = reg.DeclareConfig(c)
		}
	}
}

// patch offers a document to the hooks at system.<service>.config and
// returns what they made of it, or the document itself while the panel has
// no hooks.
func (m *Module) patch(ctx context.Context, service string, doc map[string]any) (map[string]any, error) {
	svc := m.services()
	if svc == nil || svc.Hooks == nil {
		return doc, nil
	}
	res, err := svc.Hooks.PatchConfig(ctx, service, "config", doc)
	if err != nil {
		return nil, err
	}
	return res.Config, nil
}

// docInt reads a number of a patched document, which JSON may have made a
// float.
func docInt(doc map[string]any, key string) (int, error) {
	switch v := doc[key].(type) {
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		if v != float64(int(v)) {
			return 0, fmt.Errorf("%s is %v, not a whole number", key, v)
		}
		return int(v), nil
	case json.Number:
		n, err := v.Int64()
		return int(n), err
	}
	return 0, fmt.Errorf("%s isn't a number", key)
}

func docString(doc map[string]any, key string) (string, error) {
	if v, ok := doc[key].(string); ok {
		return v, nil
	}
	if _, ok := doc[key]; !ok {
		return "", nil
	}
	return "", fmt.Errorf("%s isn't text", key)
}

func docList(doc map[string]any, key string) ([]map[string]any, error) {
	raw, ok := doc[key].([]any)
	if !ok {
		if list, ok := doc[key].([]map[string]any); ok {
			return list, nil
		}
		return nil, fmt.Errorf("%s isn't a list", key)
	}
	out := make([]map[string]any, len(raw))
	for i, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s holds %v, which isn't an object", key, item)
		}
		out[i] = m
	}
	return out, nil
}

func smartdDoc(c system.SmartdConfig) map[string]any {
	return map[string]any{"shortTest": c.ShortTest, "longTest": c.LongTest, "hour": c.Hour, "warnC": c.WarnC, "critC": c.CritC}
}

func fromSmartdDoc(doc map[string]any) (system.SmartdConfig, error) {
	var c system.SmartdConfig
	var err error
	if c.ShortTest, err = docString(doc, "shortTest"); err != nil {
		return c, err
	}
	if c.LongTest, err = docString(doc, "longTest"); err != nil {
		return c, err
	}
	if c.Hour, err = docInt(doc, "hour"); err != nil {
		return c, err
	}
	if c.WarnC, err = docInt(doc, "warnC"); err != nil {
		return c, err
	}
	c.CritC, err = docInt(doc, "critC")
	return c, err
}

func checkSmartdDoc(ctx context.Context, doc map[string]any) error {
	c, err := fromSmartdDoc(doc)
	if err != nil {
		return err
	}
	_, err = c.Render()
	return err
}

// patchSmartd has the hooks at system.smartd.config patch how smartd
// watches the disks.
func (m *Module) patchSmartd(ctx context.Context, c *system.SmartdConfig) error {
	doc, err := m.patch(ctx, "smartd", smartdDoc(*c))
	if err != nil {
		return err
	}
	patched, err := fromSmartdDoc(doc)
	if err != nil {
		return err
	}
	*c = patched
	return nil
}

func unionDoc(in agent.UnionMountInput) map[string]any {
	branches := make([]any, len(in.Branches))
	for i, b := range in.Branches {
		branches[i] = map[string]any{"path": b.Path, "mode": b.Mode, "minFreeGB": b.MinFreeGB}
	}
	return map[string]any{"name": in.Name, "create": in.Create, "branches": branches}
}

// fromUnionDoc takes back the policy and each directory's mode and free
// space; the directories themselves stay as the pool has them.
func fromUnionDoc(doc map[string]any, in *agent.UnionMountInput) error {
	create, err := docString(doc, "create")
	if err != nil {
		return err
	}
	list, err := docList(doc, "branches")
	if err != nil {
		return err
	}
	if len(list) != len(in.Branches) {
		return fmt.Errorf("the union joins %d directories, not %d", len(in.Branches), len(list))
	}
	branches := make([]system.UnionBranch, len(list))
	for i, b := range list {
		p, err := docString(b, "path")
		if err != nil {
			return err
		}
		if p != in.Branches[i].Path {
			return fmt.Errorf("the union's directory %d is %s, not %s", i+1, in.Branches[i].Path, p)
		}
		mode, err := docString(b, "mode")
		if err != nil {
			return err
		}
		free, err := docInt(b, "minFreeGB")
		if err != nil {
			return err
		}
		branches[i] = system.UnionBranch{Path: p, Mode: mode, MinFreeGB: free}
	}
	in.Create, in.Branches = create, branches
	return nil
}

func checkUnionDoc(ctx context.Context, doc map[string]any) error {
	list, err := docList(doc, "branches")
	if err != nil {
		return err
	}
	in := agent.UnionMountInput{Name: "check", Description: "Check"}
	for _, b := range list {
		p, _ := docString(b, "path")
		in.Branches = append(in.Branches, system.UnionBranch{Path: p})
	}
	if err := fromUnionDoc(doc, &in); err != nil {
		return err
	}
	_, err = system.UnionMount{Description: in.Description, Where: system.DataDisksDir + "/check", Branches: in.Branches, Create: in.Create}.Render()
	return err
}

// patchUnion has the hooks at system.mergerfs.config patch how a parity
// pool joins its disks.
func (m *Module) patchUnion(ctx context.Context, in *agent.UnionMountInput) error {
	doc, err := m.patch(ctx, "mergerfs", unionDoc(*in))
	if err != nil {
		return err
	}
	return fromUnionDoc(doc, in)
}

func spinDownDoc(disks []system.SpinDownDisk) map[string]any {
	list := make([]any, len(disks))
	for i, d := range disks {
		list[i] = map[string]any{"device": d.Device, "idleMinutes": d.IdleMinutes}
	}
	return map[string]any{"disks": list}
}

// fromSpinDownDoc takes back how long each disk stays idle; a hook may
// leave a disk out, but not add one hd-idle doesn't watch.
func fromSpinDownDoc(doc map[string]any, offered []system.SpinDownDisk) ([]system.SpinDownDisk, error) {
	list, err := docList(doc, "disks")
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, d := range offered {
		known[d.Device] = true
	}
	out := make([]system.SpinDownDisk, 0, len(list))
	for _, d := range list {
		device, err := docString(d, "device")
		if err != nil {
			return nil, err
		}
		if offered != nil && !known[device] {
			return nil, fmt.Errorf("hd-idle doesn't watch %s", device)
		}
		minutes, err := docInt(d, "idleMinutes")
		if err != nil {
			return nil, err
		}
		out = append(out, system.SpinDownDisk{Device: device, IdleMinutes: minutes})
	}
	return out, nil
}

func checkSpinDownDoc(ctx context.Context, doc map[string]any) error {
	disks, err := fromSpinDownDoc(doc, nil)
	if err != nil {
		return err
	}
	return agent.SpinDownInput{Disks: disks}.Validate()
}

// patchSpinDown has the hooks at system.hdidle.config patch how long each
// disk stays idle before it spins down.
func (m *Module) patchSpinDown(ctx context.Context, disks []system.SpinDownDisk) ([]system.SpinDownDisk, error) {
	doc, err := m.patch(ctx, "hdidle", spinDownDoc(disks))
	if err != nil {
		return nil, err
	}
	return fromSpinDownDoc(doc, disks)
}

func moverDoc(in agent.MoverInput) map[string]any {
	s := in.Schedule
	return map[string]any{"pool": in.Pool, "every": s.Every, "at": s.At, "weekday": s.Weekday, "day": s.Day}
}

func fromMoverDoc(doc map[string]any) (system.Schedule, error) {
	var s system.Schedule
	var err error
	if s.Every, err = docString(doc, "every"); err != nil {
		return s, err
	}
	if s.At, err = docString(doc, "at"); err != nil {
		return s, err
	}
	if s.Weekday, err = docString(doc, "weekday"); err != nil {
		return s, err
	}
	s.Day, err = docInt(doc, "day")
	return s, err
}

func checkMoverDoc(ctx context.Context, doc map[string]any) error {
	s, err := fromMoverDoc(doc)
	if err != nil {
		return err
	}
	return s.Validate()
}

// patchMover has the hooks at system.mover.config patch when a cache's
// mover runs.
func (m *Module) patchMover(ctx context.Context, in *agent.MoverInput) error {
	doc, err := m.patch(ctx, "mover", moverDoc(*in))
	if err != nil {
		return err
	}
	s, err := fromMoverDoc(doc)
	if err != nil {
		return err
	}
	in.Schedule = s
	return nil
}

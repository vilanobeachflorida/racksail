package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Freezing an account's slice freezes what runs in it, once; a slice with
// nothing running yet is started frozen, so what starts in it later is
// frozen too, and Racksail's own units are out of reach.
func TestFreezeUnit(t *testing.T) {
	ctx := context.Background()
	_, c := newLocal(t)
	newAccount(t, c, "blog", 20001)
	slice, err := system.AccountSliceSpec("blog", system.ResourceLimits{}).Render()
	if err != nil {
		t.Fatal(err)
	}
	sliceName := system.AccountSlice("blog")
	if _, err := EnsureUnit.Call(ctx, c, EnsureUnitInput{Name: sliceName, Content: slice}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	site := EnsureUnitInput{Name: "racksail-site-blog.service", Content: sandboxed("[Service]\nUser=blog\nSlice=" + sliceName + "\nExecStart=/usr/bin/sleep infinity\n")}
	if _, err := EnsureUnit.Call(ctx, c, site, CallOptions{}); err != nil {
		t.Fatal(err)
	}

	// Nothing runs in the slice yet: it starts frozen, and so does the site
	// once something wakes it. A service that doesn't run isn't frozen.
	if res, err := FreezeUnit.Call(ctx, c, FreezeInput{Name: site.Name}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("freezing a service that doesn't run = %+v, %v", res, err)
	}
	if res, err := FreezeUnit.Call(ctx, c, FreezeInput{Name: sliceName}, CallOptions{Check: true}); err != nil || !res.Changed || len(res.Effects) != 2 {
		t.Errorf("checking a slice that doesn't run = %+v, %v", res, err)
	}
	if st, _ := UnitStatus.Call(ctx, c, UnitStatusInput{Name: sliceName}, CallOptions{}); st.Active() {
		t.Error("check mode started the slice")
	}
	if res, err := FreezeUnit.Call(ctx, c, FreezeInput{Name: sliceName}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("freezing a slice that doesn't run = %+v, %v", res, err)
	}
	if _, err := StartUnit.Call(ctx, c, UnitInput{Name: site.Name}, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if st, _ := UnitStatus.Call(ctx, c, UnitStatusInput{Name: site.Name}, CallOptions{}); !st.Frozen() {
		t.Errorf("a site started in a frozen slice = %+v", st)
	}
	if res, err := ThawUnit.Call(ctx, c, FreezeInput{Name: sliceName}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("thawing = %+v, %v", res, err)
	}
	if st, _ := UnitStatus.Call(ctx, c, UnitStatusInput{Name: site.Name}, CallOptions{}); st.Frozen() {
		t.Errorf("a site once its slice thawed = %+v", st)
	}
	// A slice that doesn't run isn't frozen, so there is nothing to thaw.
	if res, err := ThawUnit.Call(ctx, c, FreezeInput{Name: "racksail-accounts-other.slice"}, CallOptions{}); err != nil || res.Changed {
		t.Errorf("thawing a slice that doesn't run = %+v, %v", res, err)
	}
	if res, err := FreezeUnit.Call(ctx, c, FreezeInput{Name: sliceName}, CallOptions{Check: true}); err != nil || !res.Changed {
		t.Errorf("check = %+v, %v", res, err)
	}
	if st, _ := UnitStatus.Call(ctx, c, UnitStatusInput{Name: site.Name}, CallOptions{}); st.Frozen() {
		t.Error("check mode froze the site")
	}
	if res, err := FreezeUnit.Call(ctx, c, FreezeInput{Name: sliceName}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("freeze = %+v, %v", res, err)
	}
	if res, _ := FreezeUnit.Call(ctx, c, FreezeInput{Name: sliceName}, CallOptions{}); res.Changed {
		t.Error("freezing a frozen slice changes nothing")
	}
	if st, _ := UnitStatus.Call(ctx, c, UnitStatusInput{Name: site.Name}, CallOptions{}); !st.Frozen() || st.ActiveState != "active" {
		t.Errorf("a site in a frozen slice = %+v", st)
	}
	if res, err := ThawUnit.Call(ctx, c, FreezeInput{Name: sliceName}, CallOptions{}); err != nil || !res.Changed {
		t.Fatalf("thaw = %+v, %v", res, err)
	}
	if res, _ := ThawUnit.Call(ctx, c, FreezeInput{Name: sliceName}, CallOptions{}); res.Changed {
		t.Error("thawing a slice that isn't frozen changes nothing")
	}
	if st, _ := UnitStatus.Call(ctx, c, UnitStatusInput{Name: site.Name}, CallOptions{}); st.Frozen() || st.FreezerState != "running" {
		t.Errorf("a site after thawing = %+v", st)
	}

	for _, name := range []string{system.AgentUnit, "racksail-.slice", "ssh.service", "systemd-networkd.service"} {
		if _, err := FreezeUnit.Call(ctx, c, FreezeInput{Name: name}, CallOptions{}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("freezing %s: %v", name, err)
		}
	}
}

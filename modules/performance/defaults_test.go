package performance

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
)

// Before the server's own figures are measured, as when the agent can't be
// asked, they don't bound a site's workers, and nothing divides by them.
func TestMaxWorkersWithoutMeasuredDefaults(t *testing.T) {
	s := testPHPSite(`{"stack":"php"}`).site
	f := &ruleFacts{t: target{site: s}, sites: 1}
	if n := f.maxWorkers(false); n != maxSiteWorkers {
		t.Errorf("without defaults a site may have %d workers", n)
	}
	f.profile = &ProfileSpec{AutoTune: AutoTune{Enabled: true}}
	if n := f.maxWorkers(true); n != maxSiteWorkers {
		t.Errorf("without defaults auto-tune bounds a site to %d workers", n)
	}
	f.limits = account.AccountLimits{MemoryMax: 1 << 30}
	// 70% of 1 GiB holds 14 requests of 48 MB.
	if n := f.maxWorkers(false); n != 14 {
		t.Errorf("within 1 GiB a site may have %d workers", n)
	}

	wants, held := presetSettings(s, 1, PresetSpec{Site: s.res.ID, App: "wordpress", PHP: PresetPHP{Workers: 12}}, nil, Defaults{})
	var workers int
	if err := json.Unmarshal(wants["php.workers"], &workers); err != nil || workers != 12 || len(held) > 0 {
		t.Errorf("without defaults a preset gives %d workers and holds back %v", workers, held)
	}
}

// A new site gets no more workers than its share of its account's memory
// and processes holds, which it splits with the account's other PHP sites,
// nor an OPcache past a quarter of its share of the memory.
func TestNewSitesShareTheirAccount(t *testing.T) {
	e := newEnv(t)
	d := e.m.currentDefaults(context.Background())
	if d.Workers <= 3 || d.RequestMB != estimatedRequestMB {
		t.Fatalf("defaults: %+v", d)
	}
	e.limitAccount(t, account.AccountLimits{MemoryMax: 256 << 20})
	// 70% of 256 MB holds three requests of 48 MB.
	first := e.site(t, "first", nil)
	if first.Spec.PHP.Workers != 3 || first.Spec.PHP.OPcache.MemoryMB != min(d.OPcacheMB, 64) {
		t.Errorf("the account's only site got %+v", first.Spec.PHP)
	}
	// Two sites split it: one worker each, and 32 MiB of OPcache.
	second := e.site(t, "second", nil)
	if second.Spec.PHP.Workers != 1 || second.Spec.PHP.OPcache.MemoryMB != min(d.OPcacheMB, 32) {
		t.Errorf("the account's second site got %+v", second.Spec.PHP)
	}
	// A site's own memory limit holds its workers too.
	own := e.site(t, "own", map[string]any{"limits": map[string]any{"memoryMB": 64}})
	if own.Spec.PHP.Workers != 1 {
		t.Errorf("a site with 64 MiB got %d workers", own.Spec.PHP.Workers)
	}

	e.limitAccount(t, account.AccountLimits{Tasks: 32})
	// Each worker is two processes, past the 16 an account keeps for the
	// rest: four sites share 16 processes, two workers each.
	fourth := e.site(t, "fourth", nil)
	if fourth.Spec.PHP.Workers != 2 || fourth.Spec.PHP.OPcache.MemoryMB != d.OPcacheMB {
		t.Errorf("a site sharing 32 processes got %+v", fourth.Spec.PHP)
	}

	e.limitAccount(t, account.AccountLimits{})
	free := e.site(t, "free", nil)
	if free.Spec.PHP.Workers != d.Workers || free.Spec.PHP.OPcache.MemoryMB != d.OPcacheMB {
		t.Errorf("a site of an account without limits got %+v", free.Spec.PHP)
	}
}

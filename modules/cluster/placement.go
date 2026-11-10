package cluster

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// Candidate is a server as placement sees it.
type Candidate struct {
	ID   store.ID `json:"server,omitempty" doc:"The server; empty for the panel's own"`
	Name string   `json:"name" doc:"The server's name"`
	// Panel is the panel's own server.
	Panel                bool              `json:"panel,omitempty" doc:"Whether this is the server the panel runs on"`
	Roles                []string          `json:"roles,omitempty" doc:"The server's roles"`
	Labels               map[string]string `json:"labels,omitempty" doc:"The server's labels"`
	Drain                bool              `json:"drain,omitempty" doc:"Whether the server is drained"`
	Online               bool              `json:"online" doc:"Whether the server's agent answers"`
	Skew                 string            `json:"skew,omitempty" doc:"How the server's release stands to the panel's"`
	MaxAccounts          int               `json:"maxAccounts,omitempty" doc:"The server's own cap on accounts"`
	Accounts             int               `json:"accounts" doc:"Accounts placed on the server"`
	MemoryBytes          int64             `json:"memoryBytes,omitempty" doc:"The server's memory, in bytes"`
	MemoryAvailableBytes int64             `json:"memoryAvailableBytes,omitempty" doc:"Memory it can still give out, in bytes"`
	DiskBytes            int64             `json:"diskBytes,omitempty" doc:"The size of its data filesystem, in bytes"`
	DiskFreeBytes        int64             `json:"diskFreeBytes,omitempty" doc:"Free space there, in bytes"`
}

// Ranked is a candidate with what placement makes of it.
type Ranked struct {
	Candidate
	// Eligible servers can take a new account; Score orders them, highest
	// first.
	Eligible bool    `json:"eligible" doc:"Whether the server can take a new account now"`
	Score    float64 `json:"score" doc:"How well the server fits, from 0 to 1; the highest takes the next account"`
	Reason   string  `json:"reason,omitempty" doc:"Why the server can't take a new account"`
}

// free is the share of a total still free, or -1 when it isn't known.
func free(avail, total int64) float64 {
	if total <= 0 {
		return -1
	}
	return float64(avail) / float64(total)
}

// Rank orders servers for a new resource that needs a role: the eligible
// first, best first, then the rest with why they can't take it. A server
// whose capacity isn't known yet counts as empty, so a server that just
// joined takes accounts before its first reading, as long as it answers.
func Rank(p PlacementSpec, role string, cands []Candidate) []Ranked {
	p = p.policy()
	out := make([]Ranked, 0, len(cands))
	for _, c := range cands {
		r := Ranked{Candidate: c}
		r.Reason = refusal(p, role, c)
		if r.Reason == "" {
			r.Eligible = true
			mem, disk := free(c.MemoryAvailableBytes, c.MemoryBytes), free(c.DiskFreeBytes, c.DiskBytes)
			if mem < 0 {
				mem = 1
			}
			if disk < 0 {
				disk = 1
			}
			room := min(mem, disk)
			if p.Strategy == StrategyPacked {
				// The fullest server that still has room comes first.
				r.Score = 1 - room
			} else {
				r.Score = room
			}
		}
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b Ranked) int {
		if a.Eligible != b.Eligible {
			if a.Eligible {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}
		// Fewer accounts first, then by name, so ties end the same way
		// every time.
		if c := cmp.Compare(a.Accounts, b.Accounts); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}

// refusal says why a candidate can't take a new resource needing role, or
// returns "" when it can.
func refusal(p PlacementSpec, role string, c Candidate) string {
	switch {
	case c.Panel && !p.IncludePanel:
		return "the placement settings keep accounts off the panel's own server"
	case c.Drain:
		return "it is drained"
	case !c.Online:
		return "its agent doesn't answer"
	case !Placeable(c.Skew):
		return "its Racksail release doesn't work with the panel's; upgrade it"
	case role != "" && !c.Panel && !slices.Contains(c.Roles, role):
		return "it doesn't have the " + role + " role"
	}
	for _, k := range sortedKeys(p.Labels) {
		if c.Labels[k] != p.Labels[k] {
			return fmt.Sprintf("it doesn't have the label %s=%s", k, p.Labels[k])
		}
	}
	limit := p.MaxAccounts
	if c.MaxAccounts > 0 {
		limit = c.MaxAccounts
	}
	if limit > 0 && c.Accounts >= limit {
		return fmt.Sprintf("it has %d accounts, as many as it may", c.Accounts)
	}
	if m := free(c.MemoryAvailableBytes, c.MemoryBytes); m >= 0 && m*100 < float64(p.MemoryReserve) {
		return fmt.Sprintf("less than %d%% of its memory is free", p.MemoryReserve)
	}
	if d := free(c.DiskFreeBytes, c.DiskBytes); d >= 0 && d*100 < float64(p.DiskReserve) {
		return fmt.Sprintf("less than %d%% of its disk is free", p.DiskReserve)
	}
	return ""
}

// placementPolicy reads the placement settings, or the defaults when none
// were saved.
func placementPolicy(ctx context.Context, rd store.Reader) (PlacementSpec, error) {
	list, _, err := Placement.List(ctx, rd, store.Query{Limit: 1})
	if err != nil {
		return PlacementSpec{}, err
	}
	if len(list) == 0 {
		return PlacementSpec{}.policy(), nil
	}
	return list[0].Spec.policy(), nil
}

// candidates lists the cluster's servers, the panel's own first, as
// placement sees them.
func (m *Module) candidates(ctx context.Context, rd store.Reader) ([]Candidate, error) {
	servers, err := listServers(ctx, rd)
	if err != nil {
		return nil, err
	}
	counts, err := accountCounts(ctx, rd)
	if err != nil {
		return nil, err
	}
	own := m.panelCandidate(ctx)
	own.Accounts = counts[""]
	out := []Candidate{own}
	for _, s := range servers {
		if s.Deleted() {
			continue
		}
		out = append(out, Candidate{
			ID: s.ID, Name: s.Spec.Name, Roles: s.Spec.Roles, Labels: s.Spec.Labels, Drain: s.Spec.Drain,
			Online: s.Status.Online && s.Status.JoinedAt != nil, Skew: s.Status.Skew, MaxAccounts: s.Spec.MaxAccounts,
			Accounts: counts[s.ID], MemoryBytes: s.Status.MemoryBytes, MemoryAvailableBytes: s.Status.MemoryAvailableBytes,
			DiskBytes: s.Status.DiskBytes, DiskFreeBytes: s.Status.DiskFreeBytes,
		})
	}
	return out, nil
}

// accountCounts counts the accounts placed on each server, the panel's own
// under "".
func accountCounts(ctx context.Context, rd store.Reader) (map[store.ID]int, error) {
	out := map[store.ID]int{}
	cursor := ""
	for {
		page, err := rd.List(ctx, store.Query{Kind: "core.account", Cursor: cursor, Limit: store.MaxLimit})
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if !r.Deleted() {
				out[r.Server]++
			}
		}
		if page.Next == "" {
			return out, nil
		}
		cursor = page.Next
	}
}

// checkPlacement refuses placing a new account, or anything else, on a
// server of the cluster that can't take it, or that isn't one.
func (m *Module) checkPlacement(ctx context.Context, c *hooks.Context) error {
	ch := c.Change
	if ch == nil || ch.Op != changeset.OpCreate || ch.Server == "" {
		return nil
	}
	rd := readerOf(ctx, m.services())
	if rd == nil {
		return nil
	}
	srv, err := Server.Get(ctx, rd, ch.Server)
	if err != nil || srv.Deleted() {
		return ErrNoServer.New("server", string(ch.Server))
	}
	// Only accounts are held to the capacity rules; whatever else is placed
	// by hand needs the server to be there and answer.
	cands, err := m.candidates(ctx, rd)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(cands, func(c Candidate) bool { return c.ID == ch.Server })
	if i < 0 {
		return ErrNoServer.New("server", srv.Spec.Name)
	}
	if ch.Kind != "core.account" {
		if !cands[i].Online {
			return ErrNotPlaceable.New("server", srv.Spec.Name, "reason", "its agent doesn't answer")
		}
		return nil
	}
	p, err := placementPolicy(ctx, rd)
	if err != nil {
		return err
	}
	// The panel's own server is never this one, so the panel rule doesn't
	// apply to a choice made by hand.
	if reason := refusal(p, RoleWeb, cands[i]); reason != "" {
		return ErrNotPlaceable.New("server", srv.Spec.Name, "reason", reason)
	}
	return nil
}

// Suggest picks the server for a new resource that needs a role, by the
// placement settings, or says why none can take it.
func (m *Module) Suggest(ctx context.Context, rd store.Reader, role string) (Ranked, []Ranked, error) {
	p, err := placementPolicy(ctx, rd)
	if err != nil {
		return Ranked{}, nil, err
	}
	cands, err := m.candidates(ctx, rd)
	if err != nil {
		return Ranked{}, nil, err
	}
	ranked := Rank(p, role, cands)
	if len(ranked) == 0 || !ranked[0].Eligible {
		reason := "the cluster has no server"
		if len(ranked) > 0 {
			reason = ranked[0].Name + ": " + ranked[0].Reason
		}
		return Ranked{}, ranked, ErrNoCapacity.New("reason", reason)
	}
	return ranked[0], ranked, nil
}

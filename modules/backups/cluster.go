package backups

import (
	"context"
	"log/slog"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/jobs"
	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// In a cluster, what an account runs, such as its sites and its SFTP
// users, is on the server the account runs on, and a database is on its
// database server's. Backups, snapshots, replicas, restores and archives
// work with the panel's own server: what runs on another server is left
// out of them, and said to be, rather than taken from where it isn't.

// leaveOut takes what runs on another server of the cluster out of each
// scope's work, and says what each scope left out.
func leaveOut(ctx context.Context, svc *modules.Services, work []scopeWork) map[store.Scope][]string {
	out := map[store.Scope][]string{}
	var names map[store.ID]string
	for i := range work {
		w := &work[i]
		w.Resources = slices.DeleteFunc(w.Resources, func(r workResource) bool {
			if r.Resource.Server == "" {
				return false
			}
			if names == nil {
				names = serverNames(ctx, svc)
			}
			out[w.Scope] = append(out[w.Scope], otherServer(names, kindTitle(svc.Kinds, r.Resource.Kind)+" "+r.Title, r.Resource.Server).Error())
			return true
		})
	}
	return out
}

// logLeftOut tells a job's log what of the work it left out.
func logLeftOut(r jobs.Reporter, away map[store.Scope][]string) {
	for _, list := range away {
		for _, p := range list {
			r.Log(slog.LevelWarn, "Leaving out what runs on another server of the cluster", "reason", p)
		}
	}
}

// onPanel says why what is restored or archived of a resource can't be
// put back or read: it runs on another server of the cluster. It is nil
// for what runs on the panel's own server.
func onPanel(ctx context.Context, svc *modules.Services, res *store.Resource) error {
	if res.Server == "" {
		return nil
	}
	what := kindTitle(svc.Kinds, res.Kind) + " " + titleOf(svc.Kinds, res)
	if res.Kind == account.Kind.Name() {
		if acct, err := account.Kind.Decode(res); err == nil {
			what = "Account " + acct.Spec.Slug
		}
	}
	return otherServer(serverNames(ctx, svc), what, res.Server)
}

// otherServer is the error that what runs on a server of the cluster.
func otherServer(names map[store.ID]string, what string, server store.ID) error {
	name := names[server]
	if name == "" {
		name = string(server)
	}
	return ErrOtherServer.New("what", what, "server", name)
}

// serverNames names the cluster's other servers by their IDs; it is empty
// when Multi-server is off.
func serverNames(ctx context.Context, svc *modules.Services) map[store.ID]string {
	out := map[store.ID]string{}
	cluster, err := capabilities.Servers.Get(svc.Capabilities)
	if err != nil {
		return out
	}
	list, err := cluster.Servers(ctx, svc.Store)
	if err != nil {
		return out
	}
	for _, s := range list {
		if s.ID != "" {
			out[s.ID] = s.Name
		}
	}
	return out
}

// kindTitle is what a kind's screens call one of its resources.
func kindTitle(kinds *store.KindRegistry, kind string) string {
	if kinds != nil {
		if k, ok := kinds.Get(kind); ok && k.Info().Title != "" {
			return k.Info().Title
		}
	}
	return kind
}

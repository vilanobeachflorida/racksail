package capabilities

import (
	"context"
	"fmt"
	"maps"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/store"
)

// OwnerLabel is the label of what a capability makes for a resource, such
// as the database made for a site; its value is that resource's ID. The
// provider's screens say what the resource is for from it, and releasing
// the owner finds what to remove with it.
const OwnerLabel = "racksail.com/owner"

// Owner is the resource a capability makes something for, such as the
// site a database is for or the app a volume is for. What is made for it
// belongs where it belongs.
type Owner struct {
	ID    store.ID    `json:"id" doc:"The resource something is made for"`
	Kind  string      `json:"kind" doc:"Its kind, such as web.site"`
	Scope store.Scope `json:"scope" doc:"Who it belongs to; what is made for it belongs there too"`
}

// OwnerOf returns a resource as an owner.
func OwnerOf(r *store.Resource) Owner {
	return Owner{ID: r.ID, Kind: r.Kind, Scope: r.Scope}
}

// Validate checks that an owner names a resource and where it belongs.
func (o Owner) Validate() error {
	switch {
	case !o.ID.Valid():
		return fmt.Errorf("capabilities: the owner %q isn't a resource ID", o.ID)
	case o.Kind == "":
		return fmt.Errorf("capabilities: the owner %s has no kind", o.ID)
	case o.Scope.Level == "":
		return fmt.Errorf("capabilities: the owner %s has no scope", o.ID)
	}
	return nil
}

// Labels returns labels with OwnerLabel set to the owner, for what a
// capability makes for it.
func (o Owner) Labels(labels map[string]string) map[string]string {
	out := maps.Clone(labels)
	if out == nil {
		out = map[string]string{}
	}
	out[OwnerLabel] = string(o.ID)
	return out
}

// OwnedBy lists the resources of a kind made for an owner, as their
// OwnerLabel says, leaving out those being deleted. What a capability makes
// for an owner belongs in the owner's scope, or to the server, as a
// dedicated address does, so only resources there count: one elsewhere
// that names the owner wasn't made for it, and releasing the owner never
// reaches into a scope its own people can't touch. OwnerLabel is reserved
// for the panel (store.ReservedLabelPrefix), so nothing outside it can name
// an owner either. An owner that isn't in rd, as one already purged, is
// looked for in every scope.
func OwnedBy(ctx context.Context, rd store.Reader, kind string, owner store.ID) ([]*store.Resource, error) {
	var out []*store.Resource
	q := store.Query{Kind: kind, Labels: map[string]string{OwnerLabel: string(owner)}, Limit: store.MaxLimit}
	switch o, err := rd.Get(ctx, owner); {
	case err == nil:
		q.Scopes = []store.Scope{o.Scope}
		if o.Scope.Level != store.ScopeServer {
			q.Scopes = append(q.Scopes, store.ServerScope())
		}
	case !store.ErrNotFound.Is(err):
		return nil, err
	}
	for {
		page, err := rd.List(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			if !r.Deleted() {
				out = append(out, r)
			}
		}
		if page.Next == "" {
			return out, nil
		}
		q.Cursor = page.Next
	}
}

// ReleaseOwned returns the deletes of every resource of the given kinds
// made for an owner, for providers whose Release removes what they made.
// Kinds are released in the order given, and each kind's resources newest
// first.
func ReleaseOwned(ctx context.Context, rd store.Reader, owner store.ID, kinds ...string) ([]changeset.Change, error) {
	var out []changeset.Change
	for _, kind := range kinds {
		owned, err := OwnedBy(ctx, rd, kind, owner)
		if err != nil {
			return nil, err
		}
		for i := len(owned) - 1; i >= 0; i-- {
			out = append(out, changeset.Change{Op: changeset.OpDelete, Kind: kind, ID: owned[i].ID})
		}
	}
	return out, nil
}

// Contribute adds the changes a capability answered with to the change set
// a modify hook works on, after the changes already there; the hook runner
// labels them with the hook that added them, and the pipeline authorizes,
// validates and plans them as the actor's own. Hooks only add creates,
// updates and deletes, and never handle secret values, so a change that
// carries either is refused, and none of them is added: a consumer that
// needs them submits the changes in its own request instead.
func Contribute(cs *changeset.ChangeSet, changes []changeset.Change) error {
	added := make([]changeset.ResourceChange, 0, len(changes))
	for i, c := range changes {
		switch {
		case c.Op != changeset.OpCreate && c.Op != changeset.OpUpdate && c.Op != changeset.OpDelete:
			return fmt.Errorf("capabilities: change %d is a %s, and hooks only add creates, updates and deletes", i, c.Op)
		case len(c.Secrets) > 0:
			return fmt.Errorf("capabilities: change %d of %s carries secret values, which hooks can't add; submit it in the request instead", i, c.Kind)
		case c.Op != changeset.OpCreate && c.ID == "":
			return fmt.Errorf("capabilities: change %d of %s names no resource", i, c.Kind)
		}
		added = append(added, changeset.ResourceChange{
			Op: c.Op, Kind: c.Kind, ID: c.ID, Scope: c.Scope, Server: c.Server, Revision: c.Revision,
			Labels: maps.Clone(c.Labels), After: c.Spec,
		})
	}
	cs.Changes = append(cs.Changes, added...)
	return nil
}

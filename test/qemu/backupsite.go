package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// An account whose plan limits its disk space has its files in a Btrfs
// subvolume of its own, which a snapshot of what is around it shows as an
// empty folder. Its site is backed up from a snapshot of that subvolume.
const (
	// trialSite is the account's site.
	trialSite = "welcome"
	// tightSpace is less than muchScript writes, and wideSpace more.
	tightSpace = 32 << 20
	wideSpace  = 1 << 30
)

// pageScript writes a site's pages as its account, and muchScript more than
// the account may have at first.
const (
	pageScript = `# Writes the pages of a site.
set -e
cd "$2"
mkdir -p "über uns"
echo "$3" >index.html
echo "$3" >"über uns/team.html"
chown "$1:$1" index.html "über uns" "über uns/team.html"
chmod 640 index.html
chmod 2750 "über uns"
chmod 600 "über uns/team.html"
`
	muchScript = `# Writes 48 MB into a folder, and says whether that fits.
cd "$1" || exit 1
if head -c 48M /dev/urandom >much && sync much; then
	echo fits
else
	echo "doesn't fit"
fi 2>/dev/null
rm -f much
`
)

// account opens an account on a plan with little disk space, which its files
// must not go over, and has the plan give it more once it has files. Then it
// backs up all the account has, loses its site and restores that, replaces it
// and puts it back, and takes its other one back to what was live by then.
func (b *backupTrial) account(ctx context.Context) error {
	if err := b.turnOnAll(ctx, []string{"web", "hosting"}, b.every); err != nil {
		return err
	}
	var opened struct{ ChangeSet changeSet }
	if err := b.call(ctx, http.MethodPost, "/core/accounts/open", map[string]string{"slug": trialAccount, "name": "Acme"}, &opened); err != nil {
		return fmt.Errorf("opening it: %w", err)
	}
	if err := b.applied(ctx, opened.ChangeSet, b.every); err != nil {
		return fmt.Errorf("opening it: %w", err)
	}
	id := opened.ChangeSet.made("core.account")
	scope := map[string]string{"level": "account", "id": id}
	plan := func(space int64) map[string]any {
		return map[string]any{"name": "Trial", "code": "trial", "limits": map[string]int64{"hosting.disk": space}}
	}
	planID, err := b.create(ctx, "/hosting/plans", map[string]any{"scope": b.scope, "spec": plan(tightSpace)})
	if err != nil {
		return fmt.Errorf("making a plan for it: %w", err)
	}
	if _, err := b.create(ctx, "/hosting/customers", map[string]any{"scope": scope, "spec": map[string]any{"plan": planID}}); err != nil {
		return fmt.Errorf("putting it on a plan: %w", err)
	}
	site, err := b.create(ctx, "/web/sites", map[string]any{"scope": scope, "spec": map[string]any{"name": trialSite, "stack": "static"}})
	if err != nil {
		return fmt.Errorf("making its site: %w", err)
	}
	var made struct{ Status struct{ Dir string } }
	if err := b.call(ctx, http.MethodGet, "/web/sites/"+site, nil, &made); err != nil {
		return err
	}
	if !strings.HasPrefix(made.Status.Dir, "/srv/racksail/accounts/"+trialAccount+"/") {
		return fmt.Errorf("the panel says that its site is in %q", made.Status.Dir)
	}
	folder := made.Status.Dir + "/files"
	if _, err := b.script(ctx, pageScript, trialAccount, folder, "Willkommen"); err != nil {
		return fmt.Errorf("writing its site: %w", err)
	}
	if err := b.fits(ctx, folder, tightSpace, false); err != nil {
		return err
	}
	if err := b.apply(ctx, http.MethodPut, "/hosting/plans/"+planID, map[string]any{"spec": plan(wideSpace)}, b.every); err != nil {
		return fmt.Errorf("giving its plan more space: %w", err)
	}
	if err := b.fits(ctx, folder, wideSpace, true); err != nil {
		return err
	}
	shop, err := b.openShop(ctx, scope)
	if err != nil {
		return fmt.Errorf("the site that is deployed: %w", err)
	}

	policy, err := b.create(ctx, "/backups/policies", map[string]any{"scope": b.scope, "spec": map[string]any{
		"name": trialAccount, "target": map[string]any{"accounts": []string{id}}, "frequency": "weekly", "paused": true, "destinations": []string{b.destination},
	}})
	if err != nil {
		return fmt.Errorf("adding a backup policy: %w", err)
	}
	held, err := b.script(ctx, holdsScript, folder)
	if err != nil {
		return fmt.Errorf("listing its site: %w", err)
	}
	point, err := b.run(ctx, policy, false)
	if err != nil {
		return fmt.Errorf("backing it up: %w", err)
	}
	if _, err := b.script(ctx, emptyScript, folder); err != nil {
		return fmt.Errorf("losing its site: %w", err)
	}
	_, err = b.bringBack(ctx, map[string]any{"point": point, "resources": []map[string]string{{"id": site}}, "noSnapshot": true})
	if err == nil {
		err = b.compare(ctx, folder, held)
	}
	if err != nil {
		return fmt.Errorf("restoring its site: %w", err)
	}
	if _, err := b.script(ctx, pageScript, trialAccount, folder, "Bis bald"); err != nil {
		return fmt.Errorf("changing its site: %w", err)
	}
	if err := b.replace(ctx, point, folder, held); err != nil {
		return err
	}
	if err := b.goBack(ctx, shop, point); err != nil {
		return fmt.Errorf("the site that is deployed: %w", err)
	}
	return nil
}

// fits checks whether 48 MB fit in the files of an account with so much disk
// space.
func (b *backupTrial) fits(ctx context.Context, folder string, space int64, want bool) error {
	said, err := b.script(ctx, muchScript, folder)
	switch {
	case err != nil:
		return fmt.Errorf("filling its site: %w", err)
	case (said == "fits") == want:
		return nil
	}
	return errors.New("with a plan of " + fmt.Sprint(space>>20) + " MB of disk space, writing 48 MB into its site " + said)
}

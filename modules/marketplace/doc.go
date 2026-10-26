// Package marketplace installs apps and more from catalogs: the official
// catalog and third-party catalogs signed by keys you trust, with license
// classes on every item, permission previews, fit checks against the server's
// memory, disk and hardware, an install wizard built from each recipe's
// inputs, upgrades and uninstalls that keep data.
//
// Catalogs and installations are the core's (internal/recipes), since the
// setup wizard, automations and modules install recipes too, so the module
// keeps no resources of its own. It describes items for the screens, with
// their fit, trust, license notice, an add-on's permissions and a theme's
// colors; installs add-ons, whose recipes create nothing, from their
// manifests with the permissions someone approved; and through hooks on
// the installation kinds, whichever way an item is installed, makes a theme
// the server's, takes what it installed away on uninstall, refuses an
// add-on installed without its approval and holds every install to the
// free disk space its recipe needs. While it is on, it announces upgrades,
// items their catalogs flag and catalogs that can't be fetched, as events
// and in the attention inbox.
//
// Its screens live in ui/src/modules/marketplace and its documentation in
// docs/site/src/content/docs/modules/marketplace.md.
package marketplace

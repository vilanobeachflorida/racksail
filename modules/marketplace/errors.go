package marketplace

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors of the marketplace.
var (
	// ErrAddonFromMarketplace refuses an add-on's installation made without
	// the add-on, as installing it as a plain recipe would: what it may do
	// has to be approved first.
	ErrAddonFromMarketplace = i18n.Define("marketplace.addon_from_marketplace", http.StatusConflict,
		"{name} is an add-on. Install it from the marketplace, which asks you to approve what it may do.")
	// ErrAddonUpgrade refuses moving an add-on's installation to another
	// version without moving the add-on with it.
	ErrAddonUpgrade = i18n.Define("marketplace.addon_upgrade", http.StatusConflict,
		"Upgrade {name} from the marketplace, which moves the add-on to {version} with the permissions you approve for it.")
	// ErrNewPermissions asks for the approval a new version needs.
	ErrNewPermissions = i18n.Define("marketplace.new_permissions", http.StatusConflict,
		"{name} {version} asks for {permission}, which wasn't approved. Approve what the new version may do to upgrade it.")
	ErrNoProgram = i18n.Define("marketplace.no_program", http.StatusConflict,
		"{name} {version} has no program for {arch} servers in its catalog.")
	ErrNotFromCatalog = i18n.Define("marketplace.not_from_catalog", http.StatusConflict,
		"{name} wasn't installed from a catalog, so the marketplace can't upgrade it.")
	ErrAccountAddon = i18n.Define("marketplace.account_addon", http.StatusConflict,
		"{name} can't be installed for an account: {reason}. A server admin can install it for the whole server.")
	ErrThemeScope = i18n.Define("marketplace.theme_scope", http.StatusUnprocessableEntity,
		"{name} is a theme, which the whole server has. Install it onto the server.")
	ErrThemePackage = i18n.Define("marketplace.theme_package", http.StatusBadGateway,
		"The {catalog} catalog's {name} can't be used as a theme: {reason}.")
)

// Package capabilitiestest has fakes of every capability in
// internal/capabilities, and of the provide.dns and provide.importer
// interfaces of internal/hooks, for the tests of the modules that consume
// them.
//
// Each fake keeps in memory what its provider would keep, as if every plan
// it answered with had been applied, so a consumer's test asks it what
// came of its requests. Fakes answer with no changes of their own, since
// the provider's kinds aren't in the consumer's test; Requests lists what
// was asked, and Err, when set, is what every call answers. Hand them to
// modulestest as the provider module's. When the consumer's manifest
// requires or uses that module, as most require network, a stand-in of it
// provides them, there while the manager has it on:
//
//	firewall := capabilitiestest.NewFirewall()
//	e := modulestest.New(t, modulestest.Options{},
//		modulestest.StandIn("network", capabilities.Firewall.Provide(firewall)),
//		&Module{Base: modules.NewBase(manifest)})
//
// Otherwise Options.Capabilities takes them by the module's id, there
// until SetAvailable turns it off:
//
//	dns := capabilitiestest.NewDNS("example.com")
//	e := modulestest.New(t, modulestest.Options{
//		Capabilities: map[string][]capabilities.Provision{"dns": {capabilities.DNS.Provide(dns)}},
//	}, &Module{Base: modules.NewBase(manifest)})
//
// The Importer fake is a source, answering what it holds as it is; use it
// through hooks.ScopedImporter, as the migration does, to see what the
// migration's checks make of it.
//
// Fakes refuse what their providers refuse, so consumers' tests see it:
// Edge refuses panel access unless PanelAccess is set, as the web module
// does until the core can check requests with the panel, and Archive
// refuses items imported into a scope their type doesn't belong in.
package capabilitiestest

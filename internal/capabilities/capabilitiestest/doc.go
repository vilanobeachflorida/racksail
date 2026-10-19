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
// modulestest as the provider module's:
//
//	dns := capabilitiestest.NewDNS("example.com")
//	e := modulestest.New(t, modulestest.Options{
//		Capabilities: map[string][]capabilities.Provision{"dns": {capabilities.DNS.Provide(dns)}},
//	}, &Module{Base: modules.NewBase(manifest)})
package capabilitiestest

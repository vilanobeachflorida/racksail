// Package capabilities is how modules work together without importing each
// other. One module provides a capability, such as the DNS module keeping
// records in the zones it serves; others consume it, such as the web module
// publishing the records a site's domains need.
//
// A capability is a Go interface defined here with its request and answer
// types, and a name, such as dns.records, which manifests list under
// capabilities.provides and needs. Modules provide implementations from
// modules.CapabilityProvider, and the panel keeps them in a Registry. A
// consumer asks the registry with the capability's Get, which answers
// ErrUnavailable while the module that provides it is off and
// ErrNotProvided when nothing does, so the consumer can say what to turn on
// or carry on without it. Capabilities several modules provide, each for
// what it keeps, such as usage reporting for plans, are asked of every
// provider with All, and Get refuses them with ErrMany. What the panel
// provides itself, such as core.data and what the edge does for modules,
// edge.routes and edge.certificates, is always there: manifests may list
// it under needs, never under provides.
//
// Capabilities that make something exist never write to the store or the
// server themselves. They answer with the changes that would make it exist
// among the provider's own kinds, planned against the store.Reader they're
// given, which is the state the consumer's change set leaves when they're
// asked while it is planned. The consumer adds those changes to its own
// change set, in the request it submits or from a modify hook with
// Contribute, so one preview shows them, one transaction writes them and
// one undo takes them back. What a capability makes for a resource carries
// OwnerLabel with that resource's ID, so releasing the resource finds it.
//
// The fakes in capabilitiestest stand in for every capability in
// consumers' tests.
package capabilities

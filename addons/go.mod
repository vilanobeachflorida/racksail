module github.com/vilanobeachflorida/racksail/addons

go 1.27

toolchain go1.27.5

require github.com/vilanobeachflorida/racksail/sdk/go v0.0.0

// The add-ons build with the SDK in this repository, so a change to the SDK
// and the add-ons that use it go in together.
replace github.com/vilanobeachflorida/racksail/sdk/go => ../sdk/go

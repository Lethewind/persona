module github.com/nwverse/persona-extensions/extensions/macro-radar

go 1.27.1

require (
	github.com/nwverse/persona-extensions/pluginkit v0.0.0
	github.com/nwverse/persona/sdk/go v0.0.0
	golang.org/x/image v0.41.0
)

require golang.org/x/text v0.37.0 // indirect

replace github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit

replace github.com/nwverse/persona/sdk/go => ../../sdk/go

module github.com/nwverse/persona-extensions/extensions/bookshelf

go 1.27.1

replace github.com/nwverse/persona/sdk/go => ../../sdk/go

require (
	github.com/nwverse/persona-extensions/pluginkit v0.0.0
	github.com/nwverse/persona/sdk/go v0.0.0
	golang.org/x/text v0.44.0
)

replace github.com/nwverse/persona-extensions/pluginkit => ../../pluginkit

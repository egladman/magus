module github.com/egladman/magus/types

go 1.27.0

require (
	github.com/Masterminds/semver/v3 v3.5.0
	github.com/bmatcuk/doublestar/v4 v4.10.0
	github.com/egladman/magus/libs/codec v0.1.0
	github.com/egladman/magus/libs/diagnostics v0.2.0
	github.com/egladman/magus/libs/reagent v0.1.0
	github.com/egladman/magus/libs/safetyscissors v0.1.0
	github.com/egladman/magus/libs/spell v0.1.0
	github.com/egladman/magus/libs/text v0.1.0
	github.com/stretchr/testify v1.12.1
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/dlclark/regexp2 v1.12.0 // indirect
	github.com/ebitengine/purego v0.10.0 // indirect
	github.com/egladman/magus/libs/gopherbuzz v0.2.0 // indirect
	github.com/stretchr/objx v0.5.3 // indirect
	github.com/twitchyliquid64/golang-asm v0.15.1 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
)

replace github.com/egladman/magus/libs/clikit => ../libs/clikit

replace github.com/egladman/magus/libs/codec => ../libs/codec

replace github.com/egladman/magus/libs/diagnostics => ../libs/diagnostics

replace github.com/egladman/magus/libs/gopherbuzz => ../libs/gopherbuzz

replace github.com/egladman/magus/libs/reagent => ../libs/reagent

replace github.com/egladman/magus/libs/safetyscissors => ../libs/safetyscissors

replace github.com/egladman/magus/libs/spell => ../libs/spell

replace github.com/egladman/magus/libs/text => ../libs/text

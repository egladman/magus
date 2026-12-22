module github.com/egladman/magus/libs/scry

go 1.27.0

require (
	github.com/ebitengine/purego v0.10.2
	github.com/egladman/magus/libs/clikit v0.1.0
	github.com/egladman/magus/libs/codec v0.1.0
	github.com/stretchr/testify v1.12.1
	golang.org/x/sys v0.51.0
)

require (
	github.com/egladman/magus/libs/reagent v0.1.0 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/egladman/magus/libs/clikit => ../clikit

replace github.com/egladman/magus/libs/codec => ../codec

replace github.com/egladman/magus/libs/reagent => ../reagent

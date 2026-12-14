module github.com/egladman/magus/libs/gopherbuzz

go 1.27

require (
	github.com/dlclark/regexp2 v1.12.0
	github.com/ebitengine/purego v0.10.0
	github.com/egladman/magus/libs/clikit v0.1.0
	github.com/egladman/magus/libs/diagnostics v0.2.0
	github.com/stretchr/testify v1.11.1
	github.com/twitchyliquid64/golang-asm v0.15.1
	golang.org/x/crypto v0.53.0
	golang.org/x/sys v0.51.0
	golang.org/x/tools v0.54.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/davecgh/go-spew v1.1.1 // indirect
	github.com/egladman/magus/libs/apiversion v0.1.0 // indirect
	github.com/pmezard/go-difflib v1.0.0 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
)

replace github.com/egladman/magus/libs/diagnostics => ../diagnostics

replace github.com/egladman/magus/libs/clikit => ../clikit

replace github.com/egladman/magus/libs/apiversion => ../apiversion

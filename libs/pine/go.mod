module github.com/egladman/magus/libs/pine

go 1.27.0

require (
	github.com/egladman/magus/libs/gopherbuzz v0.2.0
	github.com/egladman/magus/libs/result v0.1.0
	github.com/stretchr/testify v1.12.1
	golang.org/x/tools v0.54.0
)

require (
	github.com/dlclark/regexp2 v1.12.0 // indirect
	github.com/ebitengine/purego v0.10.0 // indirect
	github.com/egladman/magus/libs/diagnostics v0.2.0 // indirect
	github.com/twitchyliquid64/golang-asm v0.15.1 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/crypto v0.53.0 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/egladman/magus/libs/gopherbuzz => ../gopherbuzz

replace github.com/egladman/magus/libs/result => ../result

replace github.com/egladman/magus/libs/diagnostics => ../diagnostics

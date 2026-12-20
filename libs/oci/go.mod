module github.com/egladman/magus/libs/oci

go 1.27.0

require (
	github.com/egladman/magus/libs/codec v0.1.0
	github.com/egladman/magus/libs/secrets v0.1.0
	github.com/opencontainers/go-digest v1.0.0
	github.com/opencontainers/image-spec v1.1.1
	github.com/stretchr/testify v1.11.1
)

require (
	github.com/davecgh/go-spew v1.1.1 // indirect
	github.com/pmezard/go-difflib v1.0.0 // indirect
	golang.org/x/sync v0.23.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/egladman/magus/libs/codec => ../codec

replace github.com/egladman/magus/libs/secrets => ../secrets

module github.com/egladman/magus

go 1.27.0

require (
	buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go v1.36.11-20260415201107-50325440f8f2.1
	connectrpc.com/connect v1.20.0
	github.com/Masterminds/semver/v3 v3.5.0
	github.com/Masterminds/sprig/v3 v3.3.0
	github.com/bmatcuk/doublestar/v4 v4.10.0
	github.com/cbroglie/mustache v1.4.0
	github.com/ebitengine/purego v0.10.2
	github.com/egladman/magus/libs/clikit v0.1.0
	github.com/egladman/magus/libs/codec v0.1.0
	github.com/egladman/magus/libs/diagnostics v0.2.0
	github.com/egladman/magus/libs/embed v0.1.0
	github.com/egladman/magus/libs/gopherbuzz v0.2.0
	github.com/egladman/magus/libs/oci v0.1.0
	github.com/egladman/magus/libs/reagent v0.1.0
	github.com/egladman/magus/libs/result v0.1.0
	github.com/egladman/magus/libs/safetyscissors v0.1.0
	github.com/egladman/magus/libs/scipbuzz v0.1.0
	github.com/egladman/magus/libs/secrets v0.1.0
	github.com/egladman/magus/libs/spell v0.1.0
	github.com/egladman/magus/libs/termkit v0.1.0
	github.com/egladman/magus/libs/text v0.1.0
	github.com/egladman/magus/libs/xdg v0.1.0
	github.com/egladman/magus/proto/gen/go v0.1.0
	github.com/egladman/magus/types v0.1.0
	github.com/fatih/color v1.19.0
	github.com/fsnotify/fsnotify v1.10.1
	github.com/go-playground/validator/v10 v10.30.3
	github.com/gofrs/flock v0.13.0
	github.com/google/jsonschema-go v0.4.2
	github.com/google/uuid v1.6.0
	github.com/klauspost/compress v1.20.2
	github.com/klauspost/pgzip v1.2.6
	github.com/mark3labs/mcp-go v0.48.0
	github.com/opencontainers/go-digest v1.0.0
	github.com/opencontainers/image-spec v1.1.1
	github.com/pelletier/go-toml/v2 v2.4.3
	github.com/pmezard/go-difflib v1.0.1-0.20181226105442-5d4384ee4fb2
	github.com/rogpeppe/go-internal v1.14.1
	github.com/samber/lo v1.53.0
	github.com/scip-code/scip/bindings/go/scip v0.9.0
	github.com/stretchr/testify v1.12.1
	github.com/ulikunitz/xz v0.5.16
	github.com/yuin/goldmark v1.8.4
	go.opentelemetry.io/otel v1.47.0
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc v1.47.0
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp v1.47.0
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc v1.47.0
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp v1.47.0
	go.opentelemetry.io/otel/metric v1.47.0
	go.opentelemetry.io/otel/sdk v1.47.0
	go.opentelemetry.io/otel/sdk/metric v1.47.0
	go.opentelemetry.io/otel/trace v1.47.0
	go.opentelemetry.io/proto/otlp v1.11.0
	golang.org/x/mod v0.44.0
	golang.org/x/sync v0.25.0
	golang.org/x/sys v0.51.0
	golang.org/x/term v0.49.0
	golang.org/x/tools v0.54.0
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260928230214-8a89bd6388cc
	google.golang.org/protobuf v1.36.12
	gopkg.in/yaml.v3 v3.0.1
	mvdan.cc/sh/v3 v3.13.1
)

require (
	dario.cat/mergo v1.0.2 // indirect
	github.com/Masterminds/goutils v1.1.1 // indirect
	github.com/brunoga/deep v1.2.4 // indirect
	github.com/cenkalti/backoff/v5 v5.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dlclark/regexp2 v1.12.0 // indirect
	github.com/fatih/structs v1.1.0 // indirect
	github.com/gabriel-vasile/mimetype v1.4.15 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-playground/locales v0.14.1 // indirect
	github.com/go-playground/universal-translator v0.18.1 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/grpc-ecosystem/grpc-gateway/v2 v2.30.0 // indirect
	github.com/huandu/xstrings v1.5.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/jedib0t/go-pretty/v6 v6.6.7 // indirect
	github.com/knadh/koanf/maps v0.1.2 // indirect
	github.com/knadh/koanf/parsers/yaml v0.1.0 // indirect
	github.com/knadh/koanf/providers/env v1.0.0 // indirect
	github.com/knadh/koanf/providers/file v1.1.2 // indirect
	github.com/knadh/koanf/providers/posflag v0.1.0 // indirect
	github.com/knadh/koanf/providers/structs v0.1.0 // indirect
	github.com/knadh/koanf/v2 v2.2.1 // indirect
	github.com/leodido/go-urn v1.5.0 // indirect
	github.com/mattn/go-colorable v0.1.15 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/mattn/go-runewidth v0.0.16 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/rivo/uniseg v0.4.7 // indirect
	github.com/rs/zerolog v1.33.0 // indirect
	github.com/shopspring/decimal v1.4.0 // indirect
	github.com/sourcegraph/beaut v0.0.0-20240611013027-627e4c25335a // indirect
	github.com/spf13/cast v1.10.0 // indirect
	github.com/spf13/cobra v1.8.1 // indirect
	github.com/spf13/pflag v1.0.5 // indirect
	github.com/stretchr/objx v0.5.3 // indirect
	github.com/twitchyliquid64/golang-asm v0.15.1 // indirect
	github.com/vektra/mockery/v3 v3.5.4 // indirect
	github.com/xeipuuv/gojsonpointer v0.0.0-20180127040702-4e3ac2762d5f // indirect
	github.com/xeipuuv/gojsonreference v0.0.0-20180127040603-bd5ef7bd5415 // indirect
	github.com/xeipuuv/gojsonschema v1.2.0 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace v1.47.0 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/exp v0.0.0-20240719175910-8a7402abbf56 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20260928230214-8a89bd6388cc // indirect
	google.golang.org/grpc v1.83.2 // indirect
)

tool (
	connectrpc.com/connect/cmd/protoc-gen-connect-go
	github.com/vektra/mockery/v3
	google.golang.org/protobuf/cmd/protoc-gen-go
)

// These replace directives are LOCAL-DEV ONLY: replace is never transitive, so a
// downstream `go get` of this module resolves the tagged versions the requires
// above name and never sees them. In this repo they build against the working tree instead, so a change to
// a nested module is exercised by the commit that makes it, with no
// tag-then-bump round trip. Not something to "clean up": without them every
// in-repo build (go run ./cmd/magus, magus run build) compiles the last tag, not
// the code beside it. `go install github.com/egladman/magus/cmd/magus@...` refuses any
// module whose go.mod carries a replace directive, so `magus run release` tags a commit
// that drops them and restores them in the next (docs/guides/releasing.md).
replace github.com/egladman/magus/libs/reagent => ./libs/reagent

replace github.com/egladman/magus/libs/clikit => ./libs/clikit

replace github.com/egladman/magus/libs/codec => ./libs/codec

replace github.com/egladman/magus/libs/diagnostics => ./libs/diagnostics

replace github.com/egladman/magus/libs/embed => ./libs/embed

replace github.com/egladman/magus/libs/gopherbuzz => ./libs/gopherbuzz

replace github.com/egladman/magus/libs/safetyscissors => ./libs/safetyscissors

replace github.com/egladman/magus/libs/scipbuzz => ./libs/scipbuzz

replace github.com/egladman/magus/libs/oci => ./libs/oci

replace github.com/egladman/magus/libs/secrets => ./libs/secrets

replace github.com/egladman/magus/libs/spell => ./libs/spell

replace github.com/egladman/magus/libs/termkit => ./libs/termkit

replace github.com/egladman/magus/libs/text => ./libs/text

replace github.com/egladman/magus/libs/xdg => ./libs/xdg

replace github.com/egladman/magus/libs/result => ./libs/result

replace github.com/egladman/magus/proto/gen/go => ./proto/gen/go

replace github.com/egladman/magus/types => ./types

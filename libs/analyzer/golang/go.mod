module github.com/egladman/magus/libs/analyzer/golang

go 1.27

require (
	github.com/egladman/magus/libs/conventions v0.1.0
	github.com/egladman/magus/libs/testpairing v0.1.0
	golang.org/x/mod v0.44.0
	golang.org/x/tools v0.54.0
)

require (
	github.com/egladman/magus/libs/diagnostics v0.2.0 // indirect
	github.com/egladman/magus/libs/proofread v0.1.0 // indirect
	github.com/egladman/magus/libs/text v0.1.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/egladman/magus/libs/conventions => ../../conventions

replace github.com/egladman/magus/libs/diagnostics => ../../diagnostics

replace github.com/egladman/magus/libs/proofread => ../../proofread

replace github.com/egladman/magus/libs/testpairing => ../../testpairing

replace github.com/egladman/magus/libs/text => ../../text

package plugin

import (
	"fmt"

	"github.com/egladman/magus/libs/testpairing"
	"github.com/golangci/plugin-module-register/register"
	"golang.org/x/tools/go/analysis"
)

// This subpackage keeps golangci-lint dependencies out of the analyzers.
// golangci-lint reports each analyzer under its plugin's name, so testpair
// registers separately to keep //nolint:testpairing from silencing it.
func init() { //nolint:gochecknoinits // golangci-lint's plugin-module-register API registers only from init
	register.Plugin("testpairing", newPlugin)
	register.Plugin("testpair", newPairingPlugin)
}

// newPlugin builds the plugin from its linters.settings.custom.testpairing.settings
// block. It decodes into [testpairing.Options] directly rather than into a copy
// declared here: a parallel struct plus a field-by-field transpose is a place
// where adding an option compiles clean while silently ignoring the user's yaml.
func newPlugin(raw any) (register.LinterPlugin, error) {
	opts, err := register.DecodeSettings[testpairing.Options](raw)
	if err != nil {
		return nil, fmt.Errorf("decode linters.settings.custom.testpairing.settings: %w", err)
	}

	return &linter{analyzer: testpairing.New(opts)}, nil
}

// newPairingPlugin builds testpair, which takes no settings. Decoding into an
// empty struct is what refuses one: DecodeSettings rejects unknown keys, so an
// allow list or a marker switch in the yaml fails the config load instead of
// becoming an exemption.
func newPairingPlugin(raw any) (register.LinterPlugin, error) {
	if _, err := register.DecodeSettings[struct{}](raw); err != nil {
		return nil, fmt.Errorf("testpair: takes no settings: %w", err)
	}

	return &linter{analyzer: testpairing.Pairing}, nil
}

type linter struct {
	analyzer *analysis.Analyzer
}

// BuildAnalyzers returns the one analyzer the plugin wraps.
func (l *linter) BuildAnalyzers() ([]*analysis.Analyzer, error) {
	return []*analysis.Analyzer{l.analyzer}, nil
}

// GetLoadMode reports that syntax is enough: the analyzers read file names and
// package clauses and never consult type information.
func (l *linter) GetLoadMode() string {
	return register.LoadModeSyntax
}

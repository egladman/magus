package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/diagnostics"
	"github.com/egladman/magus/types"
)

// configSuite is the package's one testify suite: add tests here as methods.
type configSuite struct {
	suite.Suite
}

func TestConfigSuite(t *testing.T) {
	suite.Run(t, new(configSuite))
}

// SetupSuite registers the MGS catalog as magus's startup does, so a workspace prefix has
// a built-in one to collide with.
func (s *configSuite) SetupSuite() {
	s.Require().NoError(diagnostics.RegisterCatalog(types.DiagnosticOwnerMagus, types.AllDiagnosticCodes()))
}

// diagnosticsFailure is the one failure Validate reports for d on a valid config.
func (s *configSuite) diagnosticsFailure(d Diagnostics) FieldFailure {
	cfg := Defaults()
	cfg.CI.MaxShards = -1
	cfg.Diagnostics = d
	var ve *ValidationError
	s.Require().ErrorAs(Validate(cfg), &ve)
	s.Require().Len(ve.Failures, 1)
	return ve.Failures[0]
}

func (s *configSuite) TestDiagnosticsAcceptsAPrefixAndATemplate() {
	cfg := Defaults()
	cfg.CI.MaxShards = -1
	cfg.Diagnostics = Diagnostics{Prefix: "WS", Docs: "docs/codes/{code}.md"}
	s.NoError(Validate(cfg))
}

func (s *configSuite) TestGeneratedAllowRequiresAPathAndAReason() {
	cfg := Defaults()
	cfg.CI.MaxShards = -1
	cfg.Generated.Allow = []GeneratedPath{{Path: "go.sum", Reason: "go reads it beside go.mod"}}
	s.Require().NoError(Validate(cfg))

	cfg.Generated.Allow = []GeneratedPath{{Path: "go.sum"}, {Reason: "go reads it"}}
	err := Validate(cfg)
	s.ErrorContains(err, "allow[0].reason")
	s.ErrorContains(err, "allow[1].path")
}

func (s *configSuite) TestDiagnosticsRefusesTheMGSPrefix() {
	f := s.diagnosticsFailure(Diagnostics{Prefix: "MGS"})
	s.Equal("diagnostics.prefix", f.Field)
	s.Contains(f.String(), "collides with MGS")
}

func (s *configSuite) TestDiagnosticsRefusesAPrefixOfAReservedOne() {
	s.Contains(s.diagnosticsFailure(Diagnostics{Prefix: "MG"}).String(), "collides with MGS")
}

func (s *configSuite) TestDiagnosticsRefusesADocsTemplateWithoutTheCode() {
	f := s.diagnosticsFailure(Diagnostics{Prefix: "WS", Docs: "https://ws.example/codes/"})
	s.Equal("diagnostics.docs", f.Field)
	s.Contains(f.String(), "must hold {code}")
}

func (s *configSuite) TestDiagnosticsRefusesDocsWithNoPrefix() {
	s.Contains(s.diagnosticsFailure(Diagnostics{Docs: "docs/codes/{code}.md"}).String(), "declares none")
}

func (s *configSuite) sourcesFailures(sources ...Source) []FieldFailure {
	cfg := Defaults()
	cfg.CI.MaxShards = -1
	cfg.User.Sources = sources
	var ve *ValidationError
	s.Require().ErrorAs(Validate(cfg), &ve)
	return ve.Failures
}

func (s *configSuite) TestSourcesAcceptsEveryVerdict() {
	cfg := Defaults()
	cfg.CI.MaxShards = -1
	cfg.User.Sources = []Source{
		{URL: "https://go.dev/doc/", Verdict: SourceFollow},
		{URL: "https://blog.example/go", Verdict: SourceCaveat, Why: "dated"},
		{URL: "https://spam.example/", Verdict: SourceSkip},
	}
	s.NoError(Validate(cfg))
}

func (s *configSuite) TestSourcesRefusesAnUnknownVerdictNamingTheEntry() {
	failures := s.sourcesFailures(
		Source{URL: "https://go.dev/doc/", Verdict: SourceFollow},
		Source{URL: "https://blog.example/go", Verdict: "trust"},
	)
	s.Require().Len(failures, 1)
	s.Equal("user.sources[1].verdict", failures[0].Field)
	s.Equal(`user.sources[1].verdict: entry https://blog.example/go must be one of: follow, caveat, skip (got "trust")`,
		failures[0].String())
}

func (s *configSuite) TestSourcesRefusesAMissingVerdict() {
	failures := s.sourcesFailures(Source{URL: "https://go.dev/doc/"})
	s.Require().Len(failures, 1)
	s.Equal("source_verdict", failures[0].Tag)
}

func (s *configSuite) TestSourcesRefusesAnEntryWithNoURL() {
	failures := s.sourcesFailures(Source{Topic: "go", Verdict: SourceFollow})
	s.Require().Len(failures, 1)
	s.Equal(FieldFailure{Field: "user.sources[0].url", Tag: "required"}, failures[0])
}

func (s *configSuite) TestCheckoutInputsLeavingTheWorkspaceIsRefused() {
	cfg := Defaults()
	cfg.CI.MaxShards = -1
	cfg.Checkout.Inputs = "../x"
	var ve *ValidationError
	s.Require().ErrorAs(Validate(cfg), &ve)
	s.Equal([]FieldFailure{{Field: "checkout.inputs", Tag: "checkout_script_path", Value: "../x"}}, ve.Failures)
	s.Equal(`checkout.inputs: must be a script inside the workspace, relative to magus.yaml (got "../x")`, ve.Failures[0].String())
}

func TestValidate_ValidMinimal(t *testing.T) {
	// ci.max_shards must be -1 (unlimited) or in [1,256]; use -1 for a minimal valid config.
	// The duplication and conformance thresholds have no valid zero, so they carry their defaults.
	cfg := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console}
	require.NoError(t, Validate(cfg), "Validate(minimal valid Config)")
}

func TestValidate_InvalidConcurrency(t *testing.T) {
	cfg := Config{Concurrency: -1}
	assert.Error(t, Validate(cfg), "Validate(Concurrency=-1): expected error")
}

// jsonl withholds every target's output for a report stream only -o jsonl opens, so a
// magus.yaml asking for it would drop per-target results with nowhere to send them.
func TestValidate_LogFormatRefusesJSONL(t *testing.T) {
	cfg := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console}
	cfg.Log.Format = "jsonl"
	require.ErrorContains(t, Validate(cfg), "log.format")
	cfg.Log.Format = "json"
	require.NoError(t, Validate(cfg))
}

func TestValidationError_Error(t *testing.T) {
	cfg := Config{Concurrency: -5}
	err := Validate(cfg)
	if err == nil {
		t.Skip("need a validation error to test ValidationError type")
	}
	var ve *ValidationError
	require.ErrorAs(t, err, &ve)
	assert.NotEmpty(t, ve.Error(), "ValidationError.Error() is empty")
}

// A registry entry that no reference could match, or that names no credential, fails
// at load: a silently unused credential is a push that later reads as a permissions bug.
func TestValidate_SpellRegistries(t *testing.T) {
	valid := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console}
	valid.Spells.Registries = []SpellRegistry{
		{Host: "ghcr.io", Username: "ci", PasswordRef: "GITHUB_TOKEN"},
		{Host: "localhost:5000", Username: "me", PasswordRef: "op://dev/registry/token"},
	}
	require.NoError(t, Validate(valid))

	for name, tc := range map[string]struct {
		regs []SpellRegistry
		want FieldFailure
	}{
		"scheme": {
			regs: []SpellRegistry{{Host: "https://ghcr.io", Username: "u", PasswordRef: "P"}},
			want: FieldFailure{Field: "spells.registries[0].host", Tag: "registry_host", Value: "https://ghcr.io"},
		},
		"uppercase": {
			regs: []SpellRegistry{{Host: "GHCR.io", Username: "u", PasswordRef: "P"}},
			want: FieldFailure{Field: "spells.registries[0].host", Tag: "registry_host", Value: "GHCR.io"},
		},
		"no password ref": {
			regs: []SpellRegistry{{Host: "ghcr.io", Username: "u"}},
			want: FieldFailure{Field: "spells.registries[0].password", Tag: "required"},
		},
		"duplicate host": {
			regs: []SpellRegistry{{Host: "ghcr.io", Username: "a", PasswordRef: "A"}, {Host: "ghcr.io", Username: "b", PasswordRef: "B"}},
			want: FieldFailure{Field: "spells.registries", Tag: "unique", Param: "Host"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := valid
			cfg.Spells.Registries = tc.regs
			var ve *ValidationError
			require.ErrorAs(t, Validate(cfg), &ve)
			require.Len(t, ve.Failures, 1)
			got := ve.Failures[0]
			if tc.want.Tag == "unique" {
				got.Value = ""
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// A spell declaration magus could not honor fails at load: an entry the resolver
// would skip is a remote import that later reads as undeclared.
func TestValidate_SpellImports(t *testing.T) {
	valid := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console}
	valid.Spells.Imports = map[string]SpellImport{
		"ghcr.io/egladman/magus/spells/cursor": {Tag: "1.4"},
		"localhost:5000/team/spells/lint":      {Path: "vendor/lint"},
		"magus/spell/go":                       {Path: "spells/go"},
		"ghcr.io/team/modules/strings":         {Tag: "2.0"},
	}
	require.NoError(t, Validate(valid))

	for name, tc := range map[string]struct {
		imports map[string]SpellImport
		want    []FieldFailure
	}{
		"misspelled reserved key": {
			imports: map[string]SpellImport{"registires": {}},
			want:    []FieldFailure{{Field: "spells.registires", Tag: "spell_import_path", Param: "registries", Value: "registires"}},
		},
		"workspace path": {
			imports: map[string]SpellImport{"spells/lint": {Path: "spells/lint"}},
			want:    []FieldFailure{{Field: "spells.spells/lint", Tag: "spell_import_path", Value: "spells/lint"}},
		},
		"uppercase registry path": {
			imports: map[string]SpellImport{"ghcr.io/Team/lint": {Tag: "1"}},
			want:    []FieldFailure{{Field: "spells.ghcr.io/Team/lint", Tag: "spell_import_path", Value: "ghcr.io/Team/lint"}},
		},
		"tag and path": {
			imports: map[string]SpellImport{"ghcr.io/team/lint": {Tag: "1", Path: "vendor/lint"}},
			want:    []FieldFailure{{Field: "spells.ghcr.io/team/lint", Tag: "spell_tag_or_path"}},
		},
		"neither tag nor path": {
			imports: map[string]SpellImport{"ghcr.io/team/lint": {}},
			want:    []FieldFailure{{Field: "spells.ghcr.io/team/lint", Tag: "spell_tag_or_path"}},
		},
		"bad tag": {
			imports: map[string]SpellImport{"ghcr.io/team/lint": {Tag: "-1.4"}},
			want:    []FieldFailure{{Field: "spells.ghcr.io/team/lint.tag", Tag: "spell_tag", Value: "-1.4"}},
		},
		"embedded with a tag": {
			imports: map[string]SpellImport{"magus/spell/go": {Tag: "1.4"}},
			want: []FieldFailure{
				{Field: "spells.magus/spell/go.path", Tag: "required"},
				{Field: "spells.magus/spell/go.tag", Tag: "spell_embedded_tag", Value: "1.4"},
			},
		},
		"override escapes the workspace": {
			imports: map[string]SpellImport{"magus/spell/go": {Path: "../go"}},
			want:    []FieldFailure{{Field: "spells.magus/spell/go.path", Tag: "spell_override_path", Value: "../go"}},
		},
		"module library with neither tag nor path": {
			imports: map[string]SpellImport{"ghcr.io/team/modules/strings": {}},
			want:    []FieldFailure{{Field: "spells.ghcr.io/team/modules/strings", Tag: "spell_tag_or_path"}},
		},
		"nested remote paths": {
			imports: map[string]SpellImport{"ghcr.io/team/lint": {Tag: "1"}, "ghcr.io/team/lint/extra": {Tag: "1"}},
			want:    []FieldFailure{{Field: "spells.ghcr.io/team/lint/extra", Tag: "spell_path_nested", Param: "ghcr.io/team/lint", Value: "ghcr.io/team/lint/extra"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := valid
			cfg.Spells.Imports = tc.imports
			var ve *ValidationError
			require.ErrorAs(t, Validate(cfg), &ve)
			assert.Equal(t, tc.want, ve.Failures)
		})
	}
}

// Each cache tier is written independently. The local tier off with the remote tier
// explicitly on is the one incoherent pair, refused rather than quietly writing nothing.
func TestValidate_CacheTierWrites(t *testing.T) {
	on, off := new(true), new(false)
	for name, tc := range map[string]struct {
		local, remote         *bool
		wantLocal, wantRemote bool
		wantFailures          []FieldFailure
	}{
		"defaults":                 {wantLocal: true, wantRemote: true},
		"remote follows local off": {local: off},
		"local tier only":          {remote: off, wantLocal: true},
		"both on":                  {local: on, remote: on, wantLocal: true, wantRemote: true},
		"both off":                 {local: off, remote: off},
		"remote on without local": {
			local: off, remote: on,
			wantFailures: []FieldFailure{{Field: "cache.remote.write.enabled", Tag: "cache_write_required", Value: "true"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console}
			cfg.Cache.Write.Enabled = tc.local
			cfg.Cache.Remote.Write.Enabled = tc.remote
			assert.Equal(t, tc.wantLocal, cfg.Cache.WriteEnabled(), "WriteEnabled")
			assert.Equal(t, tc.wantRemote, cfg.Cache.RemoteWriteEnabled(), "RemoteWriteEnabled")

			err := Validate(cfg)
			if tc.wantFailures == nil {
				require.NoError(t, err)
				return
			}
			var ve *ValidationError
			require.ErrorAs(t, err, &ve)
			assert.Equal(t, tc.wantFailures, ve.Failures)
			assert.Contains(t, ve.Error(), "cannot be true while cache.write.enabled is false")
		})
	}
}

type AllowedOriginsSuite struct{ suite.Suite }

func TestAllowedOriginsSuite(t *testing.T) { suite.Run(t, new(AllowedOriginsSuite)) }

func (s *AllowedOriginsSuite) validate(origins ...string) error {
	cfg := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console}
	cfg.MCP.AllowedOrigins = origins
	return Validate(cfg)
}

func (s *AllowedOriginsSuite) TestEmptyIsValid() {
	s.NoError(s.validate())
}

func (s *AllowedOriginsSuite) TestExactOriginIsValid() {
	s.NoError(s.validate("https://example.com", "http://localhost:8080"))
}

func (s *AllowedOriginsSuite) TestAPathIsNamed() {
	var ve *ValidationError
	s.Require().ErrorAs(s.validate("https://example.com/console"), &ve)
	s.Equal([]FieldFailure{{Field: "mcp.allowed_origins", Tag: "exact_origin", Value: "https://example.com/console"}}, ve.Failures)
	s.Contains(ve.Error(), "exact http or https scheme://host origin")
}

func (s *AllowedOriginsSuite) TestABareHostIsRefused() {
	s.Error(s.validate("example.com"))
}

// mcp.http is honored only while the server serves MCP at all; an explicit true beside
// mcp.enabled false is refused rather than ignored.
func TestValidate_MCPHTTP(t *testing.T) {
	on, off := new(true), new(false)
	for name, tc := range map[string]struct {
		enabled, http *bool
		wantHTTP      bool
		wantFailure   bool
	}{
		"defaults":                   {wantHTTP: true},
		"http off":                   {http: off},
		"http on":                    {http: on, wantHTTP: true},
		"mcp off, http unset":        {enabled: off, wantHTTP: true},
		"mcp off, http off":          {enabled: off, http: off},
		"http on without mcp":        {enabled: off, http: on, wantHTTP: true, wantFailure: true},
		"mcp on explicitly, http on": {enabled: on, http: on, wantHTTP: true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console}
			cfg.MCP.Enabled, cfg.MCP.HTTP = tc.enabled, tc.http
			assert.Equal(t, tc.wantHTTP, cfg.MCP.HTTPEnabled())

			err := Validate(cfg)
			if !tc.wantFailure {
				require.NoError(t, err)
				return
			}
			var ve *ValidationError
			require.ErrorAs(t, err, &ve)
			assert.Equal(t, []FieldFailure{{Field: "mcp.http", Tag: "mcp_enabled_required", Value: "true"}}, ve.Failures)
			assert.Contains(t, ve.Error(), "cannot be true while mcp.enabled is false")
		})
	}
}

func TestSpellsConfigRegistry(t *testing.T) {
	s := SpellsConfig{Registries: []SpellRegistry{{Host: "ghcr.io", Username: "ci", PasswordRef: "GITHUB_TOKEN"}}}
	got, ok := s.Registry("GHCR.IO")
	assert.True(t, ok, "a reference's host matches case-insensitively")
	assert.Equal(t, SpellRegistry{Host: "ghcr.io", Username: "ci", PasswordRef: "GITHUB_TOKEN"}, got)
	_, ok = s.Registry("docker.io")
	assert.False(t, ok)
}

// A knowledge.conformance value magus could not honor fails at load: a check keyed by a
// metric nothing measures would pass without anyone noticing.
func TestValidate_Conformance(t *testing.T) {
	valid := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console}
	require.NoError(t, Validate(valid))

	for name, tc := range map[string]struct {
		edit func(*ConformanceConfig)
		want FieldFailure
	}{
		"empty exclude pattern": {
			edit: func(c *ConformanceConfig) { c.Exclude = []string{""} },
			want: FieldFailure{Field: "knowledge.conformance.exclude[0]", Tag: "required"},
		},
		"malformed exclude glob": {
			edit: func(c *ConformanceConfig) { c.Exclude = []string{"vendor/**", "third/[a-"} },
			want: FieldFailure{Field: "knowledge.conformance.exclude[1]", Tag: "conformance_exclude_glob", Value: "third/[a-"},
		},
		"unknown metric": {
			edit: func(c *ConformanceConfig) {
				c.Checks["file-line"] = map[types.ConformancePopulation]ConformanceLimitConfig{types.ConformancePopSource: {Percentile: 95, Anchor: 1}}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.file-line", Tag: "conformance_metric", Param: strings.Join(types.ConformanceFileLines.Values(), " "), Value: "file-line"},
		},
		"unknown population": {
			edit: func(c *ConformanceConfig) {
				c.Checks[types.ConformanceFileLines]["tests"] = ConformanceLimitConfig{Percentile: 95, Anchor: 1}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.file-lines.tests", Tag: "conformance_population", Param: strings.Join(types.ConformancePopSource.Values(), " "), Value: "tests"},
		},
		"zero percentile": {
			edit: func(c *ConformanceConfig) {
				c.Checks[types.ConformanceFileLines][types.ConformancePopSource] = ConformanceLimitConfig{Anchor: 2200}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.file-lines.source.percentile", Tag: "gt", Param: "0", Value: "0"},
		},
		"percentile past 100": {
			edit: func(c *ConformanceConfig) {
				c.Checks[types.ConformanceFileLines][types.ConformancePopSource] = ConformanceLimitConfig{Percentile: 101, Anchor: 2200}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.file-lines.source.percentile", Tag: "lte", Param: "100", Value: "101"},
		},
		"zero anchor": {
			edit: func(c *ConformanceConfig) {
				c.Checks[types.ConformanceFileLines][types.ConformancePopSource] = ConformanceLimitConfig{Percentile: 95}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.file-lines.source.anchor", Tag: "gte", Param: "1", Value: "0"},
		},
		"mode-knobs below a zero anchor": {
			edit: func(c *ConformanceConfig) {
				c.Checks[types.ConformanceModeKnobs][types.ConformancePopSource] = ConformanceLimitConfig{Anchor: -1}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.mode-knobs.source.anchor", Tag: "gte", Param: "0", Value: "-1"},
		},
		"export-scope below a zero anchor": {
			edit: func(c *ConformanceConfig) {
				c.Checks[types.ConformanceExportScope] = map[types.ConformancePopulation]ConformanceLimitConfig{types.ConformancePopMain: {Anchor: -1}}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.export-scope.main.anchor", Tag: "gte", Param: "0", Value: "-1"},
		},
		"store-path-export below a zero anchor, beside a percentile-0 main-logic and file-split": {
			edit: func(c *ConformanceConfig) {
				c.Checks[types.ConformanceMainLogic] = map[types.ConformancePopulation]ConformanceLimitConfig{types.ConformancePopMain: {Anchor: 119}}
				c.Checks[types.ConformanceFileSplit] = map[types.ConformancePopulation]ConformanceLimitConfig{types.ConformancePopSource: {Anchor: 1500}}
				c.Checks[types.ConformanceStorePathExport] = map[types.ConformancePopulation]ConformanceLimitConfig{types.ConformancePopSource: {Anchor: -1}}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.store-path-export.source.anchor", Tag: "gte", Param: "0", Value: "-1"},
		},
		"scope on a metric without scopes": {
			edit: func(c *ConformanceConfig) {
				c.Checks[types.ConformanceFileLines][types.ConformancePopSource] = ConformanceLimitConfig{Percentile: 95, Anchor: 2200, Scopes: map[string]int{"cmd": 3000}}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.file-lines.source.scopes.cmd", Tag: "conformance_scope_metric", Param: "imported-packages", Value: "cmd"},
		},
		"scope outside the workspace": {
			edit: func(c *ConformanceConfig) {
				c.Checks[types.ConformanceImportedPackages][types.ConformancePopSource] = ConformanceLimitConfig{Percentile: 95, Anchor: 62, Scopes: map[string]int{"../x": 89}}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.imported-packages.source.scopes.../x", Tag: "conformance_scope_path", Value: "../x"},
		},
		"scope with a zero anchor": {
			edit: func(c *ConformanceConfig) {
				c.Checks[types.ConformanceImportedPackages][types.ConformancePopSource] = ConformanceLimitConfig{Percentile: 95, Anchor: 62, Scopes: map[string]int{"cmd/magus": 0}}
			},
			want: FieldFailure{Field: "knowledge.conformance.checks.imported-packages.source.scopes.cmd/magus", Tag: "gte", Param: "1", Value: "0"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := valid
			cfg.Knowledge.Conformance = conformanceDefaults()
			tc.edit(&cfg.Knowledge.Conformance)
			var ve *ValidationError
			require.ErrorAs(t, Validate(cfg), &ve)
			require.Len(t, ve.Failures, 1)
			assert.Equal(t, tc.want, ve.Failures[0])
		})
	}
}

// The scalar knobs are graded by struct tag, so the failure names the yaml path.
func TestValidate_ConformanceScalars(t *testing.T) {
	for name, tc := range map[string]struct {
		edit  func(*ConformanceConfig)
		field string
	}{
		"min_sample":       {func(c *ConformanceConfig) { c.MinSample = 0 }, "min_sample"},
		"step zero":        {func(c *ConformanceConfig) { c.Step = 0 }, "step"},
		"step one":         {func(c *ConformanceConfig) { c.Step = 1 }, "step"},
		"gates.min_cohort": {func(c *ConformanceConfig) { c.Gates.MinCohort = 0 }, "min_cohort"},
		"gates.min_share":  {func(c *ConformanceConfig) { c.Gates.MinShare = 1.5 }, "min_share"},
		"gates.bar":        {func(c *ConformanceConfig) { c.Gates.Bar = -0.1 }, "bar"},
		"gates.max":        {func(c *ConformanceConfig) { c.Gates.MaxFindings = 0 }, "max_findings"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console}
			cfg.Knowledge.Conformance = conformanceDefaults()
			tc.edit(&cfg.Knowledge.Conformance)
			var ve *ValidationError
			require.ErrorAs(t, Validate(cfg), &ve)
			require.Len(t, ve.Failures, 1)
			assert.Contains(t, ve.Failures[0].Field, "conformance")
			assert.Contains(t, ve.Failures[0].Field, tc.field)
		})
	}
}

func TestValidate_ModuleLibraryFixLine(t *testing.T) {
	cfg := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console}
	cfg.Spells.Imports = map[string]SpellImport{"ghcr.io/team/modules/strings": {}}
	err := Validate(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "spells.ghcr.io/team/modules/strings: declare exactly one of tag (the remote spell or module library magus.lock pins)")
}

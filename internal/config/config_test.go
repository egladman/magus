package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gopkg.in/yaml.v3"

	"github.com/egladman/magus/internal/config/gen/settings"
	"github.com/egladman/magus/internal/stamp"
	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
)

// Note: ApplyEnv tests moved to internal/config/gen/env_test.go.

func TestDefaults_VolatilityEnabled(t *testing.T) {
	t.Parallel()
	cfg := Defaults()
	assert.True(t, cfg.Volatility.Enabled, "Defaults().Volatility.Enabled should be true")
}

func TestDefaults_ARunWaitsHalfAnHourForTheBudget(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 30*time.Minute, Defaults().BudgetWait)
}

func TestConfigurationStartsWithTheGeneratedTable(t *testing.T) {
	t.Parallel()
	assert.Equal(t, settings.Settings, Spec.Settings[:len(settings.Settings)])
}

func TestAVariableNoKeyCarriesIsInTheConfiguration(t *testing.T) {
	t.Parallel()
	s, ok := Spec.Variable("MAGUS_OFFLINE")
	require.True(t, ok)
	assert.Empty(t, s.YamlPath)
	assert.False(t, s.Internal)
}

func TestAVariableMagusSetsForItsChildrenIsInternal(t *testing.T) {
	t.Parallel()
	s, ok := Spec.Variable("MAGUS_LEVEL")
	require.True(t, ok)
	assert.True(t, s.Internal)
}

func TestJobsClaimBounds(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		yaml         string
		files, projs int
		wantErr      string
	}{
		"absent takes the defaults":    {files: 50, projs: 1},
		"written numbers are taken":    {yaml: "jobs:\n  max_claim_files: 80\n  max_claim_projects: 3\n", files: 80, projs: 3},
		"one written leaves the other": {yaml: "jobs:\n  max_claim_files: 80\n", files: 80, projs: 1},
		"a written zero is an error":   {yaml: "jobs:\n  max_claim_files: 0\n", wantErr: "max_claim_files"},
		"a negative is an error":       {yaml: "jobs:\n  max_claim_projects: -1\n", wantErr: "max_claim_projects"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if tc.yaml != "" {
				require.NoError(t, os.WriteFile(filepath.Join(root, Filename), []byte(tc.yaml), 0o644))
			}
			cfg, err := LoadWorkspaceOnly(root)
			require.NoError(t, err)
			if tc.wantErr != "" {
				assert.ErrorContains(t, Validate(cfg), tc.wantErr)
				return
			}
			require.NoError(t, Validate(cfg))
			want := Defaults().Jobs
			want.MaxClaimFiles, want.MaxClaimProjects = tc.files, tc.projs
			assert.Equal(t, want, cfg.Jobs)
		})
	}
}

// TestCacheIncludeDefaultsOff pins the OFF default deliberately, against the pull to
// "fix" it toward the safe-looking direction. Keying the host platform is not what makes
// a replay safe (Manifest.Platform refuses a cross-platform hit whatever these say), and
// a key free of host facts is what lets an output ref name the same run on every machine
// (see internal/cache's TestCacheKeyUnaffectedByPlatform). Turning these on by default
// would break that and rekey every existing entry.
func TestCacheIncludeDefaultsOff(t *testing.T) {
	t.Parallel()
	cfg := Defaults()
	assert.False(t, cfg.Cache.IncludeOS(), "cache.include.os.enabled must default off")
	assert.False(t, cfg.Cache.IncludeArch(), "cache.include.arch.enabled must default off")
}

func TestCacheIncludeExplicit(t *testing.T) {
	t.Parallel()
	on := Cache{Include: cacheInclude{
		OS:   cacheIncludeFlag{Enabled: new(true)},
		Arch: cacheIncludeFlag{Enabled: new(true)},
	}}
	assert.True(t, on.IncludeOS())
	assert.True(t, on.IncludeArch())

	off := Cache{Include: cacheInclude{
		OS:   cacheIncludeFlag{Enabled: new(false)},
		Arch: cacheIncludeFlag{Enabled: new(false)},
	}}
	assert.False(t, off.IncludeOS())
	assert.False(t, off.IncludeArch())
}

// TestSave_Concurrent verifies that 10 goroutines concurrently calling Save
// on the same path do not panic and leave a valid YAML file behind.
func TestSave_Concurrent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magus.yaml")

	const goroutines = 10
	var wg sync.WaitGroup
	wg.Add(goroutines)
	errs := make([]error, goroutines)
	for i := 0; i < goroutines; i++ {
		i := i
		go func() {
			defer wg.Done()
			errs[i] = Save(stamp.Judge{}, path, "concurrency", fmt.Sprintf("%d", i+1))
		}()
	}
	wg.Wait()

	// At least one write must have succeeded.
	anyOK := false
	for _, err := range errs {
		if err == nil {
			anyOK = true
			break
		}
	}
	require.True(t, anyOK, "all concurrent Save calls failed")

	// Final file must be valid YAML.
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var m map[string]interface{}
	require.NoError(t, yaml.Unmarshal(data, &m), "final file is not valid YAML:\n%s", data)
}

func TestDefaults_ConformanceIsValidAndFlagless(t *testing.T) {
	t.Parallel()
	cfg := Defaults()
	require.NoError(t, Validate(cfg))
	require.NoError(t, cfg.Knowledge.Conformance.Options().Validate())

	field, ok := reflect.TypeOf(cfg.Knowledge).FieldByName("Conformance")
	require.True(t, ok)
	assert.Equal(t, "-", field.Tag.Get("cli"), "an anchor is committed policy: no flag, no env var")
}

func TestConformanceDefaults(t *testing.T) {
	t.Parallel()
	c := Defaults().Knowledge.Conformance
	// An exclusion names one workspace's layout, so none ships.
	assert.Equal(t, ConformanceConfig{
		MinSample: 30,
		Step:      0.05,
		Gates:     conformanceGatesConfig{MinCohort: 5, MinShare: 0.8, Bar: 0.5, MaxFindings: 5},
		Checks:    c.Checks, // pinned below
	}, c)

	assert.Equal(t, map[types.ConformancePopulation]ConformanceLimitConfig{
		types.ConformancePopSource: {Percentile: 95, Anchor: 2200},
		types.ConformancePopMain:   {Percentile: 95, Anchor: 3000},
		types.ConformancePopTest:   {Percentile: 99, Anchor: 1900},
	}, c.Checks[types.ConformanceFileLines])
	assert.Equal(t, 92, c.Checks[types.ConformanceFuncLines][types.ConformancePopSource].Anchor)
	assert.Equal(t, 140, c.Checks[types.ConformanceFuncLines][types.ConformancePopMain].Anchor)
	assert.Equal(t, 73, c.Checks[types.ConformanceFuncLines][types.ConformancePopTest].Anchor)
	assert.Equal(t, 49, c.Checks[types.ConformanceTypeMethods][types.ConformancePopSource].Anchor)
	assert.Equal(t, 22, c.Checks[types.ConformanceTypeMethods][types.ConformancePopMain].Anchor)
	assert.Equal(t, 32, c.Checks[types.ConformanceTypeMethods][types.ConformancePopTest].Anchor)
	assert.Equal(t, 82, c.Checks[types.ConformanceFileSymbols][types.ConformancePopSource].Anchor)
	assert.Equal(t, ConformanceLimitConfig{Percentile: 50, Anchor: 80}, c.Checks[types.ConformanceCloneTokens][types.ConformancePopSource])
	assert.Equal(t, ConformanceLimitConfig{Percentile: 95, Anchor: 62}, c.Checks[types.ConformanceImportedPackages][types.ConformancePopSource],
		"a scope names one workspace's directory, so it ships in none")
	assert.Equal(t, map[types.ConformancePopulation]ConformanceLimitConfig{
		types.ConformancePopSource: {Percentile: 99, Anchor: 7},
		types.ConformancePopMain:   {Percentile: 99, Anchor: 7},
	}, c.Checks[types.ConformanceCallSequence], "7 sits below the run of 8 that caught B1, B7 and B15; tests are never measured")
	assert.Equal(t, map[types.ConformanceMetric]map[types.ConformancePopulation]ConformanceLimitConfig{
		types.ConformanceSharedBody:   {types.ConformancePopSource: {Percentile: 90, Anchor: 94}},
		types.ConformanceSharedReach:  {types.ConformancePopSource: {Percentile: 95, Anchor: 7}},
		types.ConformanceCallerSpread: {types.ConformancePopSource: {Percentile: 95, Anchor: 3}},
		types.ConformanceModeKnobs:    {types.ConformancePopSource: {Percentile: 0, Anchor: 0}},
	}, map[types.ConformanceMetric]map[types.ConformancePopulation]ConformanceLimitConfig{
		types.ConformanceSharedBody:   c.Checks[types.ConformanceSharedBody],
		types.ConformanceSharedReach:  c.Checks[types.ConformanceSharedReach],
		types.ConformanceCallerSpread: c.Checks[types.ConformanceCallerSpread],
		types.ConformanceModeKnobs:    c.Checks[types.ConformanceModeKnobs],
	}, "the coupling keys pool source and main; a knob past the rule is a list item")
	assert.Equal(t, map[types.ConformancePopulation]ConformanceLimitConfig{
		types.ConformancePopSource: {Percentile: 95, Anchor: 100, MinSubject: 5},
	}, c.Checks[types.ConformanceAliasShare])
	assert.Equal(t, map[types.ConformancePopulation]ConformanceLimitConfig{
		types.ConformancePopSource: {Percentile: 99, Anchor: 62, MinSubject: 5},
	}, c.Checks[types.ConformanceNameClash], "62 is internal/queue/types, the one clash measured")
}

func TestConformanceDefaultsAreNotShared(t *testing.T) {
	t.Parallel()
	a, b := Defaults(), Defaults()
	a.Knowledge.Conformance.Checks[types.ConformanceFileLines][types.ConformancePopSource] = ConformanceLimitConfig{Percentile: 1, Anchor: 1}
	assert.Equal(t, 2200, b.Knowledge.Conformance.Checks[types.ConformanceFileLines][types.ConformancePopSource].Anchor)
}

func TestConformanceOptions(t *testing.T) {
	t.Parallel()
	c := ConformanceConfig{
		MinSample: 12,
		Step:      0.1,
		Exclude:   []string{"vendor/**"},
		Gates:     conformanceGatesConfig{MinCohort: 3, MinShare: 0.7, Bar: 0.4, MaxFindings: 9},
		Checks: map[types.ConformanceMetric]map[types.ConformancePopulation]ConformanceLimitConfig{
			types.ConformanceFileLines:        {types.ConformancePopTest: {Percentile: 99, Anchor: 1900}},
			types.ConformanceImportedPackages: {types.ConformancePopSource: {Percentile: 95, Anchor: 62, Scopes: map[string]int{"cmd/magus": 89}}},
			types.ConformanceAliasShare:       {types.ConformancePopSource: {Percentile: 95, Anchor: 100, MinSubject: 5}},
		},
	}
	fileLines := types.ConformanceKey{Metric: types.ConformanceFileLines, Population: types.ConformancePopTest}
	fanout := types.ConformanceKey{Metric: types.ConformanceImportedPackages, Population: types.ConformancePopSource}
	scoped := types.ConformanceKey{Metric: types.ConformanceImportedPackages, Population: types.ConformancePopSource, Scope: "cmd/magus"}
	alias := types.ConformanceKey{Metric: types.ConformanceAliasShare, Population: types.ConformancePopSource}
	want := types.ConformanceOptions{
		Limits: map[types.ConformanceKey]types.ConformanceLimit{
			fileLines: {Percentile: 99, Anchor: 1900},
			fanout:    {Percentile: 95, Anchor: 62},
			scoped:    {Percentile: 95, Anchor: 89},
			alias:     {Percentile: 95, Anchor: 100, MinSubject: 5},
		},
		MinSample: 12,
		Step:      0.1,
		Exclude:   []string{"vendor/**"},
		Gates:     types.ConformanceGates{MinCohort: 3, MinShare: 0.7, Bar: 0.4, MaxFindings: 9},
	}
	got := c.Options()
	assert.Equal(t, want, got)

	got.Exclude[0] = "changed"
	assert.Equal(t, "vendor/**", c.Exclude[0], "the options own their exclusions")
}

// A scope pin lives above the population's anchor as its own scoped value, so the anchor
// every other package answers to stays tight.
func TestConformanceScopedLimitKeepsTheAnchorTight(t *testing.T) {
	t.Parallel()
	scoped := types.ConformanceKey{Metric: types.ConformanceImportedPackages, Population: types.ConformancePopSource, Scope: "cmd/magus"}
	other := types.ConformanceKey{Metric: types.ConformanceImportedPackages, Population: types.ConformancePopSource, Scope: "internal/server"}

	c := Defaults().Knowledge.Conformance
	c.Checks[types.ConformanceImportedPackages][types.ConformancePopSource] = ConformanceLimitConfig{Percentile: 95, Anchor: 62, Scopes: map[string]int{"cmd/magus": 89}}
	o := c.Options()
	require.NoError(t, o.Validate())

	v, ok := o.Effective(scoped)
	assert.True(t, ok)
	assert.Equal(t, 89, v)

	v, ok = o.Effective(other)
	assert.True(t, ok)
	assert.Equal(t, 62, v)
}

func TestConformanceLoadsFromYAML(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), Filename)
	require.NoError(t, os.WriteFile(path, []byte(`knowledge:
  conformance:
    min_sample: 10
    checks:
      imported-packages:
        source:
          percentile: 90
          anchor: 20
          scopes:
            cmd/tool: 31
`), 0o644))
	cfg, err := LoadFile(path, true)
	require.NoError(t, err)
	c := cfg.Knowledge.Conformance
	assert.Equal(t, ConformanceConfig{
		MinSample: 10,
		Step:      0.05,
		Gates:     conformanceGatesConfig{MinCohort: 5, MinShare: 0.8, Bar: 0.5, MaxFindings: 5},
		Checks: map[types.ConformanceMetric]map[types.ConformancePopulation]ConformanceLimitConfig{
			types.ConformanceImportedPackages: {types.ConformancePopSource: {Percentile: 90, Anchor: 20, Scopes: map[string]int{"cmd/tool": 31}}},
		},
	}, c, "keys left out keep their defaults and written checks replace the defaults")

	scoped := types.ConformanceKey{Metric: types.ConformanceImportedPackages, Population: types.ConformancePopSource, Scope: "cmd/tool"}
	assert.Equal(t, types.ConformanceLimit{Percentile: 90, Anchor: 31}, c.Options().Limits[scoped])
}

func TestConformanceLoadRefusesAnUnknownMetric(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), Filename)
	require.NoError(t, os.WriteFile(path, []byte(`knowledge:
  conformance:
    checks:
      file-line:
        source: {percentile: 95, anchor: 100}
`), 0o644))
	_, err := LoadFile(path, true)
	require.ErrorContains(t, err, "knowledge.conformance.checks.file-line")
	assert.ErrorContains(t, err, "file-lines")
}

func TestJobsMaxClaims(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		yaml    string
		want    int
		wantErr string
	}{
		"absent takes the default":   {want: 10},
		"a written number is taken":  {yaml: "jobs:\n  max_claims: 4\n", want: 4},
		"a written zero is an error": {yaml: "jobs:\n  max_claims: 0\n", wantErr: "max_claims"},
		"a negative is an error":     {yaml: "jobs:\n  max_claims: -2\n", wantErr: "max_claims"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if tc.yaml != "" {
				require.NoError(t, os.WriteFile(filepath.Join(root, Filename), []byte(tc.yaml), 0o644))
			}
			cfg, err := LoadWorkspaceOnly(root)
			require.NoError(t, err)
			if tc.wantErr != "" {
				assert.ErrorContains(t, Validate(cfg), tc.wantErr)
				return
			}
			require.NoError(t, Validate(cfg))
			assert.Equal(t, tc.want, cfg.Jobs.MaxClaims)
		})
	}
}

func TestPathKeyedFilesRefusesAnUnknownKeysValue(t *testing.T) {
	t.Parallel()

	load := func(yaml string) error {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, Filename), []byte(yaml), 0o644))
		cfg, err := LoadWorkspaceOnly(root)
		require.NoError(t, err)
		return Validate(cfg)
	}

	assert.NoError(t, load("jobs:\n  path_keyed_files:\n    - {glob: \"**/baseline.yaml\", keys: file}\n    - {glob: baseline.yaml, keys: workspace}\n"))
	assert.NoError(t, load(""), "an absent list declares no path-keyed file")
	assert.ErrorContains(t, load("jobs:\n  path_keyed_files:\n    - {glob: \"**/baseline.yaml\", keys: project}\n"), "path_keyed_files[0].keys")
	assert.ErrorContains(t, load("jobs:\n  path_keyed_files:\n    - {glob: \"**/baseline.yaml\"}\n"), "path_keyed_files[0].keys")
	assert.ErrorContains(t, load("jobs:\n  path_keyed_files:\n    - {keys: file}\n"), "path_keyed_files[0].glob")
}

type SymbolIndexersSuite struct {
	suite.Suite
}

func TestSymbolIndexersSuite(t *testing.T) {
	suite.Run(t, new(SymbolIndexersSuite))
}

func (s *SymbolIndexersSuite) TestExternalIndexerWaitsForTheOptIn() {
	si := &spell.SymbolIndexer{Format: spell.SymbolFormatSCIP, Command: spell.Command{Bin: "scip-typescript", Args: []string{"index"}}}
	s.False(SpellsConfig{}.RunsSymbolIndexer("typescript", si))
	s.False(SpellsConfig{SymbolIndexers: []string{"python"}}.RunsSymbolIndexer("typescript", si))
	s.True(SpellsConfig{SymbolIndexers: []string{"typescript"}}.RunsSymbolIndexer("typescript", si))
}

func (s *SymbolIndexersSuite) TestInProcessGoIndexerNeedsNoOptIn() {
	si := &spell.SymbolIndexer{Format: spell.SymbolFormatGoPackages, Command: spell.Command{Bin: "go", Args: []string{"./..."}}}
	s.True(SpellsConfig{}.RunsSymbolIndexer("go", si))
}

func (s *SymbolIndexersSuite) TestInProcessBuzzIndexerNeedsNoOptIn() {
	si := &spell.SymbolIndexer{Format: spell.SymbolFormatBuzzModule}
	s.True(SpellsConfig{}.RunsSymbolIndexer("buzz", si))
}

func (s *SymbolIndexersSuite) TestNoIndexerNeverRuns() {
	s.False(SpellsConfig{SymbolIndexers: []string{"typescript"}}.RunsSymbolIndexer("typescript", nil))
}

func (s *SymbolIndexersSuite) TestLoadsBesideSpellImports() {
	path := filepath.Join(s.T().TempDir(), Filename)
	s.Require().NoError(os.WriteFile(path, []byte(`spells:
  symbol_indexers: [typescript]
  magus/spell/go:
    path: spells/go
`), 0o644))
	cfg, err := LoadFile(path, true)
	s.Require().NoError(err)
	want := cfg.Spells // only the two keys the file sets are under test here
	want.SymbolIndexers = []string{"typescript"}
	want.Imports = map[string]SpellImport{"magus/spell/go": {Path: "spells/go"}}
	s.Equal(want, cfg.Spells)
}

func (s *SymbolIndexersSuite) TestValidateRefusesADuplicate() {
	cfg := Config{CI: CI{MaxShards: -1}, Knowledge: Defaults().Knowledge, Jobs: Defaults().Jobs, Console: Defaults().Console,
		Spells: SpellsConfig{SymbolIndexers: []string{"typescript", "typescript"}}}
	s.ErrorContains(Validate(cfg), "spells.symbol_indexers")
}

// SettingsSuite pins the generated settings table against config.go.
type SettingsSuite struct{ suite.Suite }

func TestSettingsSuite(t *testing.T) { suite.Run(t, new(SettingsSuite)) }

func (s *SettingsSuite) TestTableIsNotEmpty() {
	s.NotEmpty(settings.Settings)
}

func (s *SettingsSuite) TestEveryEnvVarStartsWithMAGUS() {
	for _, f := range settings.Settings {
		if f.EnvVar != "" {
			s.Truef(strings.HasPrefix(f.EnvVar, "MAGUS_"), "%s: EnvVar %q", f.GoPath, f.EnvVar)
		}
	}
}

func (s *SettingsSuite) TestAFileOnlyKeyHasNoEnvVar() {
	for _, f := range settings.Settings {
		if f.YamlPath == "required_version" {
			s.Empty(f.EnvVar)
			s.Empty(f.Flag.Long)
			return
		}
	}
	s.Fail("no required_version setting: the generator lost cli:\"-\" keys")
}

func (s *SettingsSuite) TestNoEnvVarRepeats() {
	seen := make(map[string]string, len(settings.Settings))
	for _, f := range settings.Settings {
		if f.EnvVar == "" {
			continue
		}
		prev, ok := seen[f.EnvVar]
		s.Falsef(ok, "%s names both %s and %s", f.EnvVar, prev, f.GoPath)
		seen[f.EnvVar] = f.GoPath
	}
}

func (s *SettingsSuite) TestNoGoPathRepeats() {
	seen := make(map[string]bool, len(settings.Settings))
	for _, f := range settings.Settings {
		s.Falsef(seen[f.GoPath], "%s repeats", f.GoPath)
		seen[f.GoPath] = true
	}
}

func (s *SettingsSuite) TestOptionalBoolHasNoFlag() {
	for _, f := range settings.Settings {
		if f.Kind == command.OptionalBool {
			s.Emptyf(f.Flag.Long, "%s is an optional bool", f.GoPath)
		}
	}
}

func (s *SettingsSuite) TestADurationSettingIsFound() {
	found := false
	for _, f := range settings.Settings {
		found = found || f.Kind == command.Duration
	}
	s.True(found, "no duration setting: the generator lost time.Duration")
}

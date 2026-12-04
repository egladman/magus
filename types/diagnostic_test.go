package types

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/diagnostics"
)

// TestAllDiagnosticCodesEnumerated guards the hand-maintained allDiagnosticCodes
// slice against the const declarations: every declared MGS#### code must be enumerated,
// so tooling that lists codes (the knowledge graph builds a node per code) never
// silently drops one. Mirrors the source-scan idiom in diagnostic_doc_test.go.
func TestAllDiagnosticCodesEnumerated(t *testing.T) {
	// go test's cwd is this package dir, regardless of -trimpath.
	root, err := filepath.Abs("..")
	require.NoError(t, err)

	var src []byte
	for _, name := range []string{"diagnostic.go", "emit.go"} {
		body, err := os.ReadFile(filepath.Join(root, "types", name))
		require.NoError(t, err)
		src = append(src, body...)
	}

	declared := regexp.MustCompile(`DiagnosticCode = "(MGS\d+)"`).FindAllStringSubmatch(string(src), -1)
	require.NotEmpty(t, declared)

	enumerated := map[DiagnosticCode]bool{}
	for _, c := range AllDiagnosticCodes() {
		assert.Falsef(t, enumerated[c], "duplicate code %s in AllDiagnosticCodes", c)
		enumerated[c] = true
	}

	for _, m := range declared {
		code := DiagnosticCode(m[1])
		assert.Truef(t, enumerated[code], "%s is declared but missing from allDiagnosticCodes", code)
	}
	assert.Len(t, AllDiagnosticCodes(), len(declared), "allDiagnosticCodes has entries without a const")
}

func TestManifestScriptDelegationRoutesToMagusfileDocs(t *testing.T) {
	assert.Equal(t, "https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1049/", CodeURL(ManifestScriptDelegation))
}

func TestSpellContractViolatedRoutesToMagusfileDocs(t *testing.T) {
	assert.Equal(t, "https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1051/", CodeURL(SpellContractViolated))
}

// typesSuite is the package's one testify suite: add a type's tests here as methods
// named Test<Type>..., not a suite of their own.
type typesSuite struct{ suite.Suite }

func TestTypesSuite(t *testing.T) { suite.Run(t, new(typesSuite)) }

// SetupSuite registers the MGS catalog as magus's startup does, since origin and collisions
// derive from the registry.
func (s *typesSuite) SetupSuite() {
	s.Require().NoError(diagnostics.RegisterCatalog(DiagnosticOwnerMagus, AllDiagnosticCodes()))
}

func (s *typesSuite) TestCodeURLRoutesAWorkspaceScopeCodeToSandboxDocs() {
	s.Equal("https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3044/", CodeURL("MGS3044"))
}

func (s *typesSuite) TestCodeURLOfAnUnknownPrefixIsEmpty() {
	s.Empty(CodeURL("ACME1001"))
}

func (s *typesSuite) TestDiagnosticDocsResolveTheWorkspacePrefix() {
	d := DiagnosticDocs{Prefix: "WS", Docs: "docs/codes/{code}.md"}
	s.Equal("docs/codes/WS1003.md", d.URL("WS1003"))
}

func (s *typesSuite) TestDiagnosticDocsKeepABuiltinCodeOnItsOwnPage() {
	d := DiagnosticDocs{Prefix: "WS", Docs: "docs/codes/{code}.md"}
	s.Equal(CodeURL(WorkspaceNeedsNewerMagus), d.URL(WorkspaceNeedsNewerMagus))
}

func (s *typesSuite) TestDiagnosticDocsOfAForeignPrefixIsEmpty() {
	d := DiagnosticDocs{Prefix: "WS", Docs: "docs/codes/{code}.md"}
	s.Empty(d.URL("ACME1001"))
}

func (s *typesSuite) TestOriginOfAnMGSCodeIsBuiltin() {
	s.Equal(DiagnosticOriginBuiltin, CodeOrigin(WorkspaceNeedsNewerMagus))
}

func (s *typesSuite) TestOriginOfAnUnregisteredPrefixIsUnknown() {
	s.Equal(DiagnosticOriginUnknown, CodeOrigin("ZQ1001"))
}

func (s *typesSuite) TestOriginOfARegisteredWorkspacePrefixIsWorkspace() {
	s.Require().NoError(RegisterDiagnosticPrefix("WQ"))
	s.Equal(DiagnosticOriginWorkspace, CodeOrigin("WQ1001"))
}

// MGS is this package's own catalog, so its origin holds when nothing registered it.
func (s *typesSuite) TestOriginOfMGSNeedsNoRegistration() {
	s.Equal(DiagnosticOriginBuiltin, CodeOrigin("MGS9999"))
}

func (s *typesSuite) TestRegisterDiagnosticPrefixAcceptsWS() {
	s.NoError(RegisterDiagnosticPrefix("WS"))
}

func (s *typesSuite) TestRegisterDiagnosticPrefixRefusesMGS() {
	s.ErrorContains(RegisterDiagnosticPrefix("MGS"), "collides with MGS")
}

func (s *typesSuite) TestRegisterDiagnosticPrefixRefusesAPrefixOfMGS() {
	s.ErrorContains(RegisterDiagnosticPrefix("MG"), "collides with MGS")
}

func (s *typesSuite) TestRegisterDiagnosticPrefixRefusesOneMGSStarts() {
	s.ErrorContains(RegisterDiagnosticPrefix("MGSX"), "collides with MGS")
}

func (s *typesSuite) TestRegisterDiagnosticPrefixRefusesLowercase() {
	s.ErrorContains(RegisterDiagnosticPrefix("ws"), "capital letters")
}

func (s *typesSuite) TestWorkspaceDiagnosticCodeMintsUnderThePrefix() {
	c, err := WorkspaceDiagnosticCode("WS", "WS1003")
	s.Require().NoError(err)
	s.Equal(DiagnosticCode("WS1003"), c)
}

func (s *typesSuite) TestWorkspaceDiagnosticCodeRefusesWithNoPrefixDeclared() {
	_, err := WorkspaceDiagnosticCode("", "WS1003")
	s.ErrorContains(err, "diagnostics.prefix in magus.yaml")
}

func (s *typesSuite) TestWorkspaceDiagnosticCodeRefusesAnMGSCode() {
	_, err := WorkspaceDiagnosticCode("WS", "MGS1021")
	s.ErrorContains(err, "MGS catalog magus ships")
}

func (s *typesSuite) TestWorkspaceDiagnosticCodeRefusesAForeignPrefix() {
	_, err := WorkspaceDiagnosticCode("WS", "ACME1001")
	s.ErrorContains(err, "not under this workspace's prefix WS")
}

func (s *typesSuite) TestWorkspaceDiagnosticCodeRefusesAMalformedCode() {
	_, err := WorkspaceDiagnosticCode("WS", "WS12")
	s.ErrorContains(err, "four digits")
}

func (s *typesSuite) TestEveryDegradedCauseIsARegisteredCodeWithAFixLine() {
	for _, cause := range DegradedCauses() {
		s.Contains(AllDiagnosticCodes(), cause.Code)
		s.NotEmpty(cause.Lost, cause.Code)
		s.NotEmpty(cause.Fix, cause.Code)
	}
}

func (s *typesSuite) TestDegradedCausesAreTheFourAGatedRunMet() {
	var codes []DiagnosticCode
	for _, cause := range DegradedCauses() {
		codes = append(codes, cause.Code)
	}
	s.Equal([]DiagnosticCode{BytecodeStoreUnavailable, SessionNotRecorded, PolicySnapshotUnavailable, CapacityNotArbitrated}, codes)
}

func (s *typesSuite) TestDegradedWarningCarriesTheCodeTheFixAndThePage() {
	line := DegradedWarning(CapacityNotArbitrated, "no broker answered")
	s.Equal(fmt.Sprintf("[MGS3064] no broker answered; %s (see https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3064/)", degradedCauses[3].Fix), line)
}

func (s *typesSuite) TestDegradedFixOfACodeNamingNoCauseSaysSo() {
	s.Equal("MGS3059 names no degraded cause, so there is no fix line", DegradedFix(LeaseHolderQuiet))
}

type degradedSink struct{ events []DiagnosticEvent }

func (d *degradedSink) Record(ev DiagnosticEvent) { d.events = append(d.events, ev) }

func (s *typesSuite) TestNoteDegradedKeepsOneRecordPerCodeUnderTheRun() {
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	sink := &degradedSink{}
	ctx, _ := WithDegradedRun(WithDiagnosticSink(s.T().Context(), sink))

	NoteDegraded(ctx, log, SessionNotRecorded, "first")
	NoteDegraded(ctx, log, SessionNotRecorded, "second")

	met := DegradedMet(ctx)
	i := slices.IndexFunc(met, func(r DegradedRecord) bool { return r.Code == SessionNotRecorded })
	s.Require().GreaterOrEqual(i, 0)
	s.Equal("first", met[i].Message, "the first message is kept")
	s.Equal(degradedCauses[1].Lost, met[i].Lost)
	s.Equal(degradedCauses[1].Fix, met[i].Fix)
	s.Len(sink.events, 2, "every call reaches the run's collector")
	s.Equal(SessionNotRecorded, sink.events[0].Code)
	s.Equal(2, strings.Count(logged.String(), "[MGS3062]"), "every call warns")
}

func (s *typesSuite) TestACauseNotedUnderOneRunIsNotAnothers() {
	first, _ := WithDegradedRun(s.T().Context())
	second, _ := WithDegradedRun(s.T().Context())
	NoteDegraded(first, slog.New(slog.DiscardHandler), CapacityNotArbitrated, "no broker")

	s.NotContains(DegradedMet(second), DegradedRecord{
		Code: CapacityNotArbitrated, Message: "no broker", URL: mgs.URL(CapacityNotArbitrated),
		Lost: degradedCauses[3].Lost, Fix: degradedCauses[3].Fix,
	})
}

func (s *typesSuite) TestADegradedRecordLineRoundTrips() {
	rec := DegradedRecord{Run: "inv1", At: time.Unix(1700000000, 0).UTC(), Code: BytecodeStoreUnavailable, Lost: "lost", Fix: "fix", Message: "msg", URL: "u"}
	b, err := json.Marshal(rec)
	s.Require().NoError(err)
	s.Contains(string(b), `"api_version":"magus.degraded/v1alpha1"`)
	var got DegradedRecord
	s.Require().NoError(json.Unmarshal(b, &got))
	s.Equal(rec, got)
}

func (s *typesSuite) TestADegradedRecordLineOfAnotherVersionIsRefused() {
	var got DegradedRecord
	s.ErrorContains(json.Unmarshal([]byte(`{"api_version":"magus.degraded/v2","run":"r"}`), &got), "not magus.degraded/v1alpha1")
}

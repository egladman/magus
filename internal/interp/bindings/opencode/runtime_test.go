package opencode

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

type runtimeSuite struct {
	suite.Suite
	source string
}

func TestOpenCodeRuntime(t *testing.T) { suite.Run(t, new(runtimeSuite)) }
func (s *runtimeSuite) SetupSuite() {
	s.source = pluginSource
}
func (s *runtimeSuite) open(invoke invoker) *buzzRuntime {
	runtime, err := openRuntime(context.Background(), s.source, invoke)
	s.Require().NoError(err)
	t := s.T()
	t.Cleanup(func() { assert.NoError(t, runtime.Close()) })
	return runtime
}

func (s *runtimeSuite) TestGuardVersionIsTheAgentContract() {
	s.Equal("safetyscissors.verdict/v1alpha1", guardAPIVersion)
}

// The workspace Buzz audit leaves plugin.buzz to this check: only this
// session declares the opencode module it imports.
func (s *runtimeSuite) TestPluginHasNoDiagnostics() {
	sess, err := newSession(context.Background(), func(context.Context, magusCall) (processOutput, error) { return processOutput{}, nil })
	s.Require().NoError(err)
	defer func() { s.NoError(sess.Close()) }()
	s.Empty(sess.Diagnostics(pluginSource))
}
func (s *runtimeSuite) nativeVerdict(body string, expected dispatchResult, permission string) {
	runtime := s.open(func(context.Context, magusCall) (processOutput, error) { return processOutput{Stdout: body}, nil })
	event := hookEvent{Kind: "before", Tool: "bash", ArgsJSON: `{"command":"git status"}`, SessionID: "s", CallID: "c"}
	result, err := runtime.Dispatch(context.Background(), event)
	s.Require().NoError(err)
	s.Equal(expected, result)
	event.Kind = "permission"
	event.Command = "git status"
	result, err = runtime.Dispatch(context.Background(), event)
	s.Require().NoError(err)
	s.Equal(dispatchResult{Status: permission}, result)
}
func (s *runtimeSuite) TestDeferLetsToolThroughAndLeavesPermissionToOpenCode() {
	s.nativeVerdict(`{"api_version":"safetyscissors.verdict/v1alpha1","decision":"defer"}`, dispatchResult{}, "")
}
func (s *runtimeSuite) TestAdviseLetsToolThroughAndLeavesPermissionToOpenCode() {
	s.nativeVerdict(`{"api_version":"safetyscissors.verdict/v1alpha1","decision":"advise","context":"use magus"}`, dispatchResult{Context: "use magus"}, "")
}
func (s *runtimeSuite) TestRetiredPassBlocksToolAndPermission() {
	s.nativeVerdict(`{"api_version":"safetyscissors.verdict/v1alpha1","decision":"pass"}`, dispatchResult{Block: true, Reason: `[magus guard] magus guard returned the decision "pass", which this plugin does not know, so it refuses the call rather than allow it. Update the plugin from the magus docs.`}, "deny")
}
func (s *runtimeSuite) TestAskBlocksToolAndPreservesPermissionAsk() {
	s.nativeVerdict(`{"api_version":"safetyscissors.verdict/v1alpha1","decision":"ask","reason":"approval required"}`, dispatchResult{Block: true, Reason: "[magus guard] approval required\n\nThis call needs the approval of the person you work for, and OpenCode will not ask them: only a plain git push, hg push, sl push or jj git push, or a plain magus run of a needs-approval target, reaches the prompt its own \"permission.bash\" entries configure, which magus describe harness opencode prints. Ask them to run it from their own terminal. If they saw no such message, relay this one to them verbatim."}, "ask")
}
func (s *runtimeSuite) TestDenyBlocksToolAndPermission() {
	s.nativeVerdict(`{"api_version":"safetyscissors.verdict/v1alpha1","decision":"deny","reason":"blocked"}`, dispatchResult{Block: true, Reason: "[magus guard] blocked"}, "deny")
}
func (s *runtimeSuite) TestMalformedAdviceBlocksToolAndPermission() {
	s.nativeVerdict(`{"api_version":"safetyscissors.verdict/v1alpha1","decision":"advise"}`, dispatchResult{Block: true, Reason: `[magus guard] magus guard returned the decision "advise", which this plugin does not know, so it refuses the call rather than allow it. Update the plugin from the magus docs.`}, "deny")
}
func (s *runtimeSuite) TestFutureSchemaBlocksToolAndPreservesPrompt() {
	s.nativeVerdict(`{"api_version":"safetyscissors.verdict/v1alpha2","decision":"defer"}`, dispatchResult{Block: true, Reason: "[magus guard] magus guard could not judge this call: magus answered verdict safetyscissors.verdict/v1alpha2, not safetyscissors.verdict/v1alpha1; update this plugin from the magus docs; refused.\nInstall magus (https://eli.gladman.cc/magus/guides/setup/), build it from source (https://eli.gladman.cc/magus/guides/setup/build-from-source/), or set __MAGUS_BIN to its path."}, "")
}
func (s *runtimeSuite) TestUnknownDecisionBlocksToolAndPermission() {
	s.nativeVerdict(`{"api_version":"safetyscissors.verdict/v1alpha1","decision":"future"}`, dispatchResult{Block: true, Reason: `[magus guard] magus guard returned the decision "future", which this plugin does not know, so it refuses the call rather than allow it. Update the plugin from the magus docs.`}, "deny")
}
func (s *runtimeSuite) TestNonJSONBlocksToolAndPreservesPrompt() {
	s.nativeVerdict(`not json`, dispatchResult{Block: true, Reason: "[magus guard] magus guard could not judge this call: magus answered something that is not JSON; refused.\nInstall magus (https://eli.gladman.cc/magus/guides/setup/), build it from source (https://eli.gladman.cc/magus/guides/setup/build-from-source/), or set __MAGUS_BIN to its path."}, "")
}
func (s *runtimeSuite) TestPromptableAskUsesHostApproval() {
	runtime := s.open(func(context.Context, magusCall) (processOutput, error) {
		s.Fail("direct mapping must not invoke native magus")
		return processOutput{}, nil
	})
	result, err := runtime.Dispatch(context.Background(), hookEvent{Kind: "decide", Promptable: true, Verdict: &guardVerdict{APIVersion: guardAPIVersion, Decision: "ask", Reason: "human required"}})
	s.Require().NoError(err)
	s.Equal(dispatchResult{}, result)
}
func (s *runtimeSuite) TestUnpromptableAskRefusesTool() {
	runtime := s.open(func(context.Context, magusCall) (processOutput, error) {
		s.Fail("direct mapping must not invoke native magus")
		return processOutput{}, nil
	})
	result, err := runtime.Dispatch(context.Background(), hookEvent{Kind: "decide", Verdict: &guardVerdict{APIVersion: guardAPIVersion, Decision: "ask", Reason: "human required"}})
	s.Require().NoError(err)
	s.True(result.Block)
	s.Contains(result.Reason, "human required")
	s.Contains(result.Reason, "OpenCode will not ask")
	s.Empty(result.Context)
	s.Empty(result.Status)
	s.False(result.MCP)
}
func (s *runtimeSuite) TestUnjudgedAdapterMappingPreservesHostPrompt() {
	runtime := s.open(func(context.Context, magusCall) (processOutput, error) {
		s.Fail("direct mapping must not invoke native magus")
		return processOutput{}, nil
	})
	result, err := runtime.Dispatch(context.Background(), hookEvent{Kind: "permission-map", Verdict: &guardVerdict{Decision: "unjudged", Why: "unavailable"}})
	s.Require().NoError(err)
	s.Equal(dispatchResult{}, result)
}
func (s *runtimeSuite) TestNativeArgumentsAndLegacyRetry() {
	var calls []magusCall
	runtime := s.open(func(_ context.Context, inv magusCall) (processOutput, error) {
		calls = append(calls, inv)
		if len(calls) == 1 {
			return processOutput{}, nil
		}
		return processOutput{Stdout: `{"api_version":"safetyscissors.verdict/v1alpha1","decision":"defer"}`}, nil
	})
	result, err := runtime.Dispatch(context.Background(), hookEvent{Kind: "before", Tool: "edit", Path: "a;$(secret).go", RootSessionID: "root", AgentID: "worker"})
	s.Require().NoError(err)
	s.Equal(dispatchResult{}, result)
	s.Equal([]magusCall{
		{Args: []string{"shell", "--path", "--agent-name", "opencode", "--renders-ask", "-o", "json", "--session", "root", "--agent", "worker"}, Input: "a;$(secret).go"},
		{Args: []string{"shell", "--path", "-o", "json"}, Input: "a;$(secret).go"},
	}, calls, "untrusted payload remains stdin across compatibility retry")
}
func (s *runtimeSuite) TestEnvelopesAndSessionScopedAdvisories() {
	var captured magusCall
	runtime := s.open(func(_ context.Context, inv magusCall) (processOutput, error) {
		captured = inv
		return processOutput{Stdout: `{"api_version":"safetyscissors.verdict/v1alpha1","decision":"advise","context":"first advice"}`}, nil
	})
	event := hookEvent{Kind: "before", Tool: "mcp__magus__magus_query", SessionID: "a", CallID: "same", RootSessionID: "root", AgentID: "child", Cwd: "/workspace", ArgsJSON: `{"query":"hello"}`, MCP: true}
	result, err := runtime.Dispatch(context.Background(), event)
	s.Require().NoError(err)
	s.Equal(dispatchResult{Context: "first advice"}, result)
	var body map[string]any
	s.Require().NoError(codecjson.Unmarshal([]byte(captured.Input), &body))
	s.Equal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "mcp__magus__magus_query", "session_id": "root", "agent_id": "child", "cwd": "/workspace", "tool_input": map[string]any{"query": "hello"}}, body)
	_, err = runtime.Dispatch(context.Background(), hookEvent{Kind: "remember", SessionID: "b", CallID: "same", Context: "other advice"})
	s.Require().NoError(err)
	result, err = runtime.Dispatch(context.Background(), hookEvent{Kind: "take", SessionID: "b", CallID: "same"})
	s.Require().NoError(err)
	s.Equal(dispatchResult{Context: "other advice"}, result)
	result, err = runtime.Dispatch(context.Background(), hookEvent{Kind: "take", SessionID: "a", CallID: "same"})
	s.Require().NoError(err)
	s.Equal(dispatchResult{Context: "first advice", MCP: true}, result)
	result, err = runtime.Dispatch(context.Background(), hookEvent{Kind: "take", SessionID: "a", CallID: "same"})
	s.Require().NoError(err)
	s.Equal(dispatchResult{}, result)
}
func (s *runtimeSuite) TestOverlappingCallsAreSerialized() {
	var active, maxActive atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	runtime := s.open(func(ctx context.Context, inv magusCall) (processOutput, error) {
		count := active.Add(1)
		if count > maxActive.Load() {
			maxActive.Store(count)
		}
		defer active.Add(-1)
		var envelope struct {
			ToolInput struct {
				Command string `json:"command"`
			} `json:"tool_input"`
		}
		if err := codecjson.Unmarshal([]byte(inv.Input), &envelope); err != nil {
			return processOutput{}, err
		}
		if envelope.ToolInput.Command == "first" {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return processOutput{}, ctx.Err()
			}
		}
		encoded, _ := codecjson.Marshal(map[string]any{"api_version": "safetyscissors.verdict/v1alpha1", "decision": "advise", "context": envelope.ToolInput.Command})
		return processOutput{Stdout: string(encoded)}, nil
	})
	var wg sync.WaitGroup
	wg.Add(2)
	results := make(chan response, 2)
	go func() {
		defer wg.Done()
		v, err := runtime.Dispatch(context.Background(), hookEvent{Kind: "before", Tool: "bash", ArgsJSON: `{"command":"first"}`, SessionID: "s", CallID: "1"})
		results <- response{v, err}
	}()
	select {
	case <-entered:
	case early := <-results:
		s.T().Fatalf("first command returned before reaching the native guard: %+v", early)
	}
	go func() {
		defer wg.Done()
		v, err := runtime.Dispatch(context.Background(), hookEvent{Kind: "before", Tool: "bash", ArgsJSON: `{"command":"second"}`, SessionID: "s", CallID: "2"})
		results <- response{v, err}
	}()
	close(release)
	wg.Wait()
	s.Equal(int32(1), maxActive.Load())
	s.NoError((<-results).err)
	s.NoError((<-results).err)
	first, err := runtime.Dispatch(context.Background(), hookEvent{Kind: "take", SessionID: "s", CallID: "1"})
	s.Require().NoError(err)
	s.Equal(dispatchResult{Context: "first"}, first)
	second, err := runtime.Dispatch(context.Background(), hookEvent{Kind: "take", SessionID: "s", CallID: "2"})
	s.Require().NoError(err)
	s.Equal(dispatchResult{Context: "second"}, second)
}
func (s *runtimeSuite) TestCancellationAndShutdown() {
	entered := make(chan struct{})
	runtime := s.open(func(ctx context.Context, _ magusCall) (processOutput, error) {
		close(entered)
		<-ctx.Done()
		return processOutput{}, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() {
		_, err := runtime.Dispatch(ctx, hookEvent{Kind: "before", Tool: "bash", ArgsJSON: `{"command":"waiting"}`})
		finished <- err
	}()
	<-entered
	cancel()
	select {
	case err := <-finished:
		s.ErrorIs(err, context.Canceled)
	case <-time.After(time.Second):
		s.FailNow("dispatch did not cancel")
	}
	s.Require().NoError(runtime.Close())
	_, err := runtime.Dispatch(context.Background(), hookEvent{Kind: "take"})
	s.ErrorContains(err, "runtime closed")
}
func (s *runtimeSuite) TestInitializationFailsVisibly() {
	_, err := openRuntime(context.Background(), "this is not buzz", func(context.Context, magusCall) (processOutput, error) { return processOutput{}, errors.New("unused") })
	s.ErrorContains(err, "load plugin.buzz")
}
func (s *runtimeSuite) TestMissingNativeCapabilityFailsVisibly() {
	_, err := openRuntime(context.Background(), "", nil)
	s.ErrorContains(err, "missing native invocation")
}

// readsClosureSuite pins opencode_runtime_generate's declared reads to the
// wasm's package closure. A package the wasm imports but the target does not
// read leaves the cache key unmoved by its edits, so a stale wasm replays.
type readsClosureSuite struct {
	suite.Suite
	root string
}

func TestDeclaredReadsCoverTheClosure(t *testing.T) { suite.Run(t, new(readsClosureSuite)) }

func (s *readsClosureSuite) SetupSuite() {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	s.Require().NoError(err)
	s.Require().FileExists(filepath.Join(root, "magusfile.buzz"))
	s.root = root
}

func (s *readsClosureSuite) TestEveryPackageTheWasmImportsIsDeclared() {
	declared := s.declared()
	for _, dir := range s.firstParty() {
		s.Containsf(declared, dir+"/*.go", "the wasm imports %s, which opencode_runtime_generate does not read: add %q to its ctx.readsFiles in magusfile.buzz", dir, dir+"/*.go")
	}
}

func (s *readsClosureSuite) TestEveryDeclaredPackageIsInTheClosure() {
	closure := s.firstParty()
	for _, glob := range s.declared() {
		if dir, ok := strings.CutSuffix(glob, "/*.go"); ok {
			s.Containsf(closure, dir, "opencode_runtime_generate reads %q, which the wasm no longer imports: drop it from its ctx.readsFiles in magusfile.buzz", glob)
		}
	}
}

// The third-party packages resolve from the module cache, keyed by the go.sum
// lines, so those files stand in for their sources.
func (s *readsClosureSuite) TestModuleFilesAreDeclared() {
	declared := s.declared()
	for _, file := range []string{"go.mod", "go.sum", "libs/*/go.mod", "libs/*/go.sum"} {
		s.Containsf(declared, file, "opencode_runtime_generate does not read %q, which pins the wasm's modules: add it to its ctx.readsFiles in magusfile.buzz", file)
	}
}

// firstParty is each non-standard package dir in the wasm's closure that lies
// in this checkout, root-relative with forward slashes.
func (s *readsClosureSuite) firstParty() []string {
	cmd := exec.CommandContext(s.T().Context(), "go", "list", "-deps", "-f", "{{if not .Standard}}{{.Dir}}{{end}}", "./internal/interp/bindings/opencode/wasm")
	cmd.Dir = s.root
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm", "GOEXPERIMENT=jsonv2")
	out, err := cmd.Output()
	s.Require().NoError(err, "go list -deps of the wasm")
	var dirs []string
	for _, dir := range strings.Fields(string(out)) {
		rel, err := filepath.Rel(s.root, dir)
		if err == nil && filepath.IsLocal(rel) {
			dirs = append(dirs, filepath.ToSlash(rel))
		}
	}
	s.Require().NotEmpty(dirs, "go list named no package of this checkout")
	return dirs
}

// declared is the string list opencode_runtime_generate hands ctx.readsFiles.
func (s *readsClosureSuite) declared() []string {
	body, err := os.ReadFile(filepath.Join(s.root, "magusfile.buzz"))
	s.Require().NoError(err)
	_, target, ok := strings.Cut(string(body), "export fun opencode_runtime_generate(")
	s.Require().True(ok, "magusfile.buzz declares no opencode_runtime_generate")
	_, reads, ok := strings.Cut(target, "ctx.readsFiles([")
	s.Require().True(ok, "opencode_runtime_generate calls no ctx.readsFiles")
	reads, _, ok = strings.Cut(reads, "]);")
	s.Require().True(ok, "opencode_runtime_generate's ctx.readsFiles list is not closed")
	var globs []string
	for _, m := range quoted.FindAllStringSubmatch(reads, -1) {
		globs = append(globs, m[1])
	}
	return globs
}

var quoted = regexp.MustCompile(`"([^"]+)"`)

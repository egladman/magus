package provider

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/libs/testkit"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// retargetCalling is script with retarget replaced by body, which calls the mergequeue
// host module. It fails the test when script no longer holds the retarget it replaces,
// so a test can never pass against the unpatched script.
func retargetCalling(t *testing.T, body string) string {
	t.Helper()
	const retarget = `export fun retarget(req: QueueRetargetRequest) > Ack {
    return Ack{ ok = req.to == "main" };
}`
	if !strings.Contains(script, retarget) || !strings.Contains(script, `import "std";`) {
		t.Fatal("script no longer holds the retarget and the std import this test replaces")
	}
	return strings.NewReplacer(
		`import "std";`, "import \"std\";\nimport \"mergequeue\";",
		retarget, fmt.Sprintf(`export fun retarget(req: QueueRetargetRequest) > Ack !> any {
%s
}`, body),
	).Replace(script)
}

func TestHostRequestSendsHeadersAndReturnsStatusAndBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, fmt.Sprintf("%s %s %s", r.Method, r.Header.Get("Authorization"), string(body)))
	}))
	t.Cleanup(srv.Close)
	src := retargetCalling(t, fmt.Sprintf(`    final res = mergequeue\request("POST", url: "%s", body: "hi", headers: {"Authorization": "Bearer t"});
    return Ack{ ok = res["status"] == 201 and res["body"] == "POST Bearer t hi" };`, srv.URL))
	require.NoError(t, open(t, src).Retarget(context.Background(), change, "main"))
}

// A body past the bound would read as a shorter answer: fewer pull requests, fewer
// reviews. Before, it was cut there silently.
func TestHostRequestRefusesAResponseLargerThanItsBound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), maxBody+1))
	}))
	t.Cleanup(srv.Close)
	src := retargetCalling(t, fmt.Sprintf(`    final res = mergequeue\request("GET", url: "%s");
    return Ack{ ok = res["status"] == 200 };`, srv.URL))
	require.ErrorContains(t, open(t, src).Retarget(context.Background(), change, "main"), "response larger than 33554432 bytes")
}

// githubErrorSuite runs the GitHub provider against canned answers and
// reads each failure as the queue does.
type githubErrorSuite struct {
	suite.Suite
}

func TestGitHubErrors(t *testing.T) { suite.Run(t, new(githubErrorSuite)) }

type canned struct {
	key string
	answer
}

func on(key string, status int, body string) canned {
	return canned{key, answer{status, body}}
}

// remote serves the answers and returns the acme/widgets remote on that
// server, with the write token set.
func (s *githubErrorSuite) remote(served ...canned) string {
	answers := map[string]answer{}
	for _, c := range served {
		answers[c.key] = c.answer
	}
	remote := cannedGitHub(s.T(), answers)
	s.T().Setenv("MERGEQUEUE_TOKEN", "w")
	return remote
}

func (s *githubErrorSuite) open() *Script {
	p, err := Open(s.T().Context(), "github")
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = p.Close() })
	return p
}

var widgets = types.Change{ID: "7", Repo: "acme/widgets", Head: headA, Base: "main", Title: "add x", Method: types.MethodSquash}

func (s *githubErrorSuite) TestDescribeNeedsACredential() {
	s.T().Setenv("MERGEQUEUE_GITHUB_AUTH", "")
	s.T().Setenv("GITHUB_TOKEN", "")
	s.T().Setenv("MERGEQUEUE_TOKEN", "")
	_, err := s.open().Describe(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: "https://github.com/acme/widgets"})
	s.ErrorContains(err, "github: describe needs GITHUB_TOKEN or MERGEQUEUE_TOKEN, and neither is set")
}

func (s *githubErrorSuite) TestListChangesWithNoCredentialNamesTheGitHubCLIPrefix() {
	s.T().Setenv("MERGEQUEUE_GITHUB_AUTH", "")
	s.T().Setenv("GITHUB_TOKEN", "")
	s.T().Setenv("MERGEQUEUE_TOKEN", "")
	_, err := s.open().ListChanges(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: "https://github.com/acme/widgets"})
	s.ErrorContains(err, "github: list_changes needs GITHUB_TOKEN or MERGEQUEUE_TOKEN, and neither is set")
	s.ErrorContains(err, "run the same command prefixed with MERGEQUEUE_GITHUB_AUTH=gh")
}

func (s *githubErrorSuite) TestDescribeRefusesARemoteOfAnotherHost() {
	s.remote()
	_, err := s.open().Describe(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: "https://elsewhere.example/acme/widgets"})
	s.ErrorContains(err, "github: the remote 'https://elsewhere.example/acme/widgets' is not a ")
}

func (s *githubErrorSuite) TestDescribeNamesTheStatusOfAFailedRepositoryRead() {
	remote := s.remote(on("GET /repos/acme/widgets", http.StatusInternalServerError, "boom"))
	_, err := s.open().Describe(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: remote})
	s.ErrorContains(err, "github: describe acme/widgets: HTTP 500: boom")
}

func (s *githubErrorSuite) TestDescribeNamesThePermissionAForbiddenRulesReadLacks() {
	remote := s.remote(
		on("GET /repos/acme/widgets", 200, `{"allow_squash_merge": true}`),
		on("GET /repos/acme/widgets/rules/branches/main", http.StatusForbidden, "forbidden"),
	)
	_, err := s.open().Describe(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: remote})
	s.ErrorContains(err, "github: read the rules on main: HTTP 403: either it does not exist or the token lacks metadata read on acme/widgets: forbidden")
}

func (s *githubErrorSuite) TestDescribeFailsWhenNoMergeMethodIsAllowed() {
	remote := s.remote(
		on("GET /repos/acme/widgets", 200, `{"allow_merge_commit": true, "allow_squash_merge": false, "allow_rebase_merge": false}`),
		on("GET /repos/acme/widgets/rules/branches/main", 200, `[{"type": "pull_request", "parameters": {"allowed_merge_methods": ["squash"]}}]`),
	)
	_, err := s.open().Describe(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: remote})
	s.ErrorContains(err, "allow no merge method in common")
}

func (s *githubErrorSuite) TestDescribeFailsWhenTheTokenReadsNoMergeSettings() {
	remote := s.remote(
		on("GET /repos/acme/widgets", 200, `{"full_name": "acme/widgets"}`),
		on("GET /repos/acme/widgets/rules/branches/main", 200, `[]`),
	)
	_, err := s.open().Describe(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: remote})
	s.ErrorContains(err, "the token cannot read the repository's merge settings (they need push access)")
}

func (s *githubErrorSuite) TestDescribeRefusesAnAppThatIsNotASlugAndAnID() {
	answers := repositoryAnswers("User")
	served := make([]canned, 0, len(answers))
	for key, a := range answers {
		served = append(served, canned{key, a})
	}
	remote := s.remote(served...)
	_, err := s.open().Describe(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: remote, StatusContext: "merge-queue", App: ":2034567"})
	s.ErrorContains(err, "github: the app ':2034567' is not <slug> or <slug>:<App ID>")
}

func (s *githubErrorSuite) TestDescribeNamesABadAnswerOfTheBotRead() {
	answers := repositoryAnswers("User")
	answers["GET /users/q[bot]"] = answer{http.StatusInternalServerError, "down"}
	served := make([]canned, 0, len(answers))
	for key, a := range answers {
		served = append(served, canned{key, a})
	}
	remote := s.remote(served...)
	_, err := s.open().Describe(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: remote, StatusContext: "merge-queue", App: "q"})
	s.ErrorContains(err, "github: read the bot of the app q: HTTP 500: down")
}

func (s *githubErrorSuite) TestListChangesNamesTheStatusOfAFailedPullListing() {
	remote := s.remote(on("GET /repos/acme/widgets/pulls?state=open&sort=created&direction=asc&per_page=100&page=1", http.StatusInternalServerError, "down"))
	_, err := s.open().ListChanges(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: remote})
	s.ErrorContains(err, "github: list pull requests: HTTP 500: down")
}

func (s *githubErrorSuite) TestListChangesNamesAListingThatIsNotJSON() {
	remote := s.remote(on("GET /repos/acme/widgets/pulls?state=open&sort=created&direction=asc&per_page=100&page=1", 200, "not json"))
	_, err := s.open().ListChanges(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: remote})
	s.ErrorContains(err, "github: pages")
}

func (s *githubErrorSuite) TestListGreenNamesGraphQLsOwnErrors() {
	remote := s.remote(on("POST /graphql", 200, `{"errors": [{"message": "Resource limited"}]}`))
	_, err := s.open().ListGreen(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: remote}, "merge-queue")
	s.ErrorContains(err, "github: GraphQL: Resource limited")
}

func (s *githubErrorSuite) TestListGreenNamesTheStatusOfAFailedGraphQLCall() {
	remote := s.remote(on("POST /graphql", http.StatusBadGateway, "bad gateway"))
	_, err := s.open().ListGreen(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: remote}, "merge-queue")
	s.ErrorContains(err, "github: GraphQL: HTTP 502: bad gateway")
}

func (s *githubErrorSuite) TestApprovalAtNamesAPullRequestItCannotRead() {
	s.remote(on("GET /repos/acme/widgets/pulls/7", http.StatusNotFound, `{"message": "Not Found"}`))
	_, err := s.open().ApprovalAt(s.T().Context(), widgets, headA)
	s.ErrorContains(err, `github: read #7: HTTP 404: {"message": "Not Found"}`)
}

func (s *githubErrorSuite) TestApprovalAtNeedsAnOwnerAndNameRepository() {
	s.remote()
	c := widgets
	c.Repo = "widgets"
	_, err := s.open().ApprovalAt(s.T().Context(), c, headA)
	s.ErrorContains(err, "github: approval_at needs an owner/name repo, got 'widgets'")
}

func (s *githubErrorSuite) TestApprovalAtReadsTheReviewsOfAQueuedChange() {
	pull := fmt.Sprintf(`{"head": {"sha": "%s", "ref": "feat", "repo": {"full_name": "acme/widgets", "owner": {"login": "acme"}}},
		"base": {"ref": "main"}, "auto_merge": {"merge_method": "squash"}}`, headA)
	reviews := fmt.Sprintf(`{"data": {"repository": {"pullRequest": {"headRefOid": "%s", "reviewDecision": "APPROVED",
		"reviews": {"pageInfo": {"hasNextPage": false, "endCursor": ""}, "nodes": [
		{"databaseId": 1, "state": "APPROVED", "authorCanPushToRepository": true, "author": {"login": "ann"}, "commit": {"oid": "%s"}}]}}}}}`, headA, headA)
	s.remote(
		on("GET /repos/acme/widgets/pulls/7", 200, pull),
		on("GET /repos/acme/widgets/rules/branches/main", 200, `[{"type": "pull_request", "parameters": {"required_approving_review_count": 1}}]`),
		on("POST /graphql", 200, reviews),
		on("GET /repos/acme/widgets/pulls?state=open&head=acme%3afeat&per_page=100&page=1", 200, `[{"number": 7}]`),
	)
	got, err := s.open().ApprovalAt(s.T().Context(), widgets, headA)
	s.Require().NoError(err)
	s.Equal(types.Approval{Approved: true, Head: headA, Base: "main", Method: types.MethodSquash, Queued: true}, got)
}

func (s *githubErrorSuite) TestReviewsNeedsAnOwnerAndNameRepository() {
	s.remote()
	c := widgets
	c.Repo = "widgets"
	_, err := s.open().Reviews(s.T().Context(), c)
	s.ErrorContains(err, "github: reviews needs an owner/name repo, got 'widgets'")
}

// sequenced answers each request to /graphql with the next body.
func (s *githubErrorSuite) sequenced(bodies ...string) {
	next := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path != "/graphql" || next >= len(bodies) {
			s.T().Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		body := bodies[next]
		next++
		_, _ = io.WriteString(w, body)
	}))
	s.T().Cleanup(srv.Close)
	s.T().Setenv("GITHUB_API_URL", srv.URL)
	s.T().Setenv("GITHUB_TOKEN", "t")
	s.T().Setenv("MERGEQUEUE_TOKEN", "")
}

func (s *githubErrorSuite) TestReviewsRefusesPagesThatBelongToTwoHeads() {
	page := func(head string, more bool) string {
		return fmt.Sprintf(`{"data": {"repository": {"pullRequest": {"headRefOid": "%s", "reviewDecision": "APPROVED",
			"reviews": {"pageInfo": {"hasNextPage": %t, "endCursor": "c1"}, "nodes": []}}}}}`, head, more)
	}
	s.sequenced(page("aaa", true), page("bbb", false))
	_, err := s.open().Reviews(s.T().Context(), widgets)
	s.ErrorContains(err, "github: #7 moved from aaa to bbb while its reviews were read")
}

func (s *githubErrorSuite) TestRequiredChecksNamesAFailedRulesRead() {
	s.remote(on("GET /repos/acme/widgets/rules/branches/main", http.StatusInternalServerError, "down"))
	_, err := s.open().RequiredChecks(s.T().Context(), widgets, headA)
	s.ErrorContains(err, "github: read the rules on main: HTTP 500: down")
}

func (s *githubErrorSuite) TestRequiredChecksStatesEachCheckAtTheCommit() {
	s.remote(
		on("GET /repos/acme/widgets/rules/branches/main", 200, `[{"type": "required_status_checks", "ruleset_id": 9, "parameters": {"required_status_checks": [{"context": "ci gate"}, {"context": "lint"}]}}]`),
		on("GET /repos/acme/widgets/branches/main", 200, `{"protection": {}}`),
		on(fmt.Sprintf("GET /repos/acme/widgets/actions/runs?head_sha=%s&per_page=100", headA), 200, `{"workflow_runs": [{"id": 5, "workflow_id": 1}]}`),
		on("GET /repos/acme/widgets/actions/runs/5/jobs?per_page=100", 200, `{"jobs": [{"name": "ci gate", "status": "completed", "conclusion": "success"}]}`),
		on(fmt.Sprintf("GET /repos/acme/widgets/commits/%s/status?per_page=100", headA), 200, `{"statuses": []}`),
	)
	got, err := s.open().RequiredChecks(s.T().Context(), widgets, headA)
	s.Require().NoError(err)
	s.Equal([]types.Check{{Name: "ci gate", State: types.StateSuccess}, {Name: "lint", State: types.StatePending}}, got)
}

func (s *githubErrorSuite) TestPostStatusNeedsTheWriteCredential() {
	cannedGitHub(s.T(), map[string]answer{})
	err := s.open().PostStatus(s.T().Context(), widgets, headA, types.CommitStatus{Context: "merge-queue", State: types.StateSuccess})
	s.ErrorContains(err, "github: post_status writes, and needs MERGEQUEUE_TOKEN")
}

func (s *githubErrorSuite) TestPostStatusNamesAnUnexpectedStatus() {
	s.remote(on("POST /repos/acme/widgets/statuses/"+headA, http.StatusUnprocessableEntity, "nope"))
	err := s.open().PostStatus(s.T().Context(), widgets, headA, types.CommitStatus{Context: "merge-queue", State: types.StateSuccess})
	s.ErrorContains(err, "github: post_status: HTTP 422: nope")
}

func (s *githubErrorSuite) TestRetargetNamesAnUnexpectedStatus() {
	s.remote(on("PATCH /repos/acme/widgets/pulls/7", http.StatusUnprocessableEntity, "nope"))
	err := s.open().Retarget(s.T().Context(), widgets, "main")
	s.ErrorContains(err, "github: retarget: HTTP 422: nope")
}

func (s *githubErrorSuite) TestMergeChangeNeedsTheQueuesApp() {
	s.remote()
	_, err := s.open().MergeChange(s.T().Context(), widgets, types.MergeOptions{Commit: headA, Message: "* x"})
	s.ErrorContains(err, "github: merge_change merges only as the queue's own GitHub App, and names none")
}

func (s *githubErrorSuite) TestMergeChangeNeedsAMergeMethod() {
	s.remote(on("GET /repos/acme/widgets/pulls/7", 200, `{"auto_merge": null}`))
	c := widgets
	c.Method = ""
	_, err := s.open().MergeChange(s.T().Context(), c, types.MergeOptions{Commit: headA, Message: "* x", App: "q"})
	s.ErrorContains(err, "github: merge_change: the change carries no merge method")
}

func (s *githubErrorSuite) TestMergeChangeRefusesAStackWhoseMemberMoved() {
	s.remote(
		on("GET /repos/acme/widgets/pulls/7", 200, `{"auto_merge": null}`),
		on("GET /repos/acme/widgets/pulls/5", 200, fmt.Sprintf(`{"head": {"sha": "%s"}}`, headA)),
	)
	_, err := s.open().MergeChange(s.T().Context(), widgets, types.MergeOptions{Commit: headA, Message: "* x", App: "q",
		Through: []types.PinnedChange{{ID: "5", Commit: headE}}})
	s.ErrorContains(err, "not merged: #5 moved past the head it was validated at")
}

func (s *githubErrorSuite) TestDismissReviewNamesAnUnexpectedStatus() {
	s.remote(on("PUT /repos/acme/widgets/pulls/7/reviews/12/dismissals", http.StatusForbidden, "nope"))
	err := s.open().DismissReview(s.T().Context(), widgets, types.Review{ID: "12", Reviewer: "ann", Commit: headD}, "a.go changed")
	s.ErrorContains(err, "github: dismiss review 12: HTTP 403: nope")
}

func (s *githubErrorSuite) TestDismissReviewRefusesAReviewThatStandsAfterARefusal() {
	s.remote(
		on("PUT /repos/acme/widgets/pulls/7/reviews/12/dismissals", http.StatusUnprocessableEntity, "stale"),
		on("GET /repos/acme/widgets/pulls/7/reviews/12", 200, `{"id": 12, "state": "COMMENTED"}`),
	)
	err := s.open().DismissReview(s.T().Context(), widgets, types.Review{ID: "12", Reviewer: "ann", Commit: headD}, "a.go changed")
	s.ErrorContains(err, "github: dismiss review 12: GitHub refused it, and it is COMMENTED, not dismissed")
}

func (s *githubErrorSuite) TestDismissReviewAcceptsAReviewAlreadyDismissed() {
	s.remote(
		on("PUT /repos/acme/widgets/pulls/7/reviews/12/dismissals", http.StatusUnprocessableEntity, "stale"),
		on("GET /repos/acme/widgets/pulls/7/reviews/12", 200, `{"id": 12, "state": "DISMISSED"}`),
	)
	s.NoError(s.open().DismissReview(s.T().Context(), widgets, types.Review{ID: "12", Reviewer: "ann", Commit: headD}, "a.go changed"))
}

func (s *githubErrorSuite) TestLateMarkPreservesRenewedIntent() {
	s.remote(
		on("GET /repos/acme/widgets/pulls/7", 200, `{"state":"open","labels":[{"name":"merge-queue: squash"},{"name":"queue: queued"}]}`),
		on("GET /repos/acme/widgets/pulls/7", 200, `{"state":"open","auto_merge":{"merge_method":"merge"},"labels":[{"name":"queue: queued"}]}`),
	)
	p := s.open()
	s.NoError(p.Mark(s.T().Context(), widgets, types.MarkNone))
	s.NoError(p.Mark(s.T().Context(), widgets, types.MarkKickedBack))
}

func (s *githubErrorSuite) TestMarkNamesAnInvalidLabelGitHubRefuses() {
	s.remote(
		on("GET /repos/acme/widgets/pulls/7", 200, `{"labels": []}`),
		on("POST /repos/acme/widgets/labels", http.StatusUnprocessableEntity, `{"message": "Validation Failed", "errors": [{"code": "invalid", "field": "description"}]}`),
	)
	err := s.open().Mark(s.T().Context(), widgets, types.MarkQueued)
	s.ErrorContains(err, "github: create the label 'queue: queued': HTTP 422: Validation Failed (description invalid)")
}

func (s *githubErrorSuite) TestMarkAcceptsALabelTheRepositoryAlreadyHas() {
	s.remote(
		on("GET /repos/acme/widgets/pulls/7", 200, `{"labels": []}`),
		on("POST /repos/acme/widgets/labels", http.StatusUnprocessableEntity, `{"message": "Validation Failed", "errors": [{"code": "already_exists", "field": "name"}]}`),
		on("POST /repos/acme/widgets/issues/7/labels", 200, `[]`),
	)
	s.NoError(s.open().Mark(s.T().Context(), widgets, types.MarkQueued))
}

func (s *githubErrorSuite) TestMarkNamesALabelItCannotRemove() {
	s.remote(
		on("GET /repos/acme/widgets/pulls/7", 200, `{"labels": [{"name": "queue: kicked back"}]}`),
		on("DELETE /repos/acme/widgets/issues/7/labels/queue: kicked back", http.StatusInternalServerError, "down"),
	)
	err := s.open().Mark(s.T().Context(), widgets, types.MarkNone)
	s.ErrorContains(err, "github: remove the label 'queue: kicked back' from #7: HTTP 500: down")
}

func (s *githubErrorSuite) TestKickBackNamesAPullRequestItCannotRead() {
	s.remote(on("GET /repos/acme/widgets/pulls/7", http.StatusNotFound, `{"message": "Not Found"}`))
	err := s.open().KickBack(s.T().Context(), widgets, headA, types.Kick{Code: types.CodeKickConflict, Report: "report"})
	s.ErrorContains(err, `github: kick_back: read the pull request: HTTP 404: {"message": "Not Found"}`)
}

func (s *githubErrorSuite) TestListArtifactsNeedsTheArtifactsToken() {
	s.T().Setenv("MERGEQUEUE_ARTIFACTS_TOKEN", "")
	_, err := s.open().ListArtifacts(s.T().Context(), "acme/widgets/runs/7")
	s.ErrorContains(err, "github: list_artifacts reads with MERGEQUEUE_ARTIFACTS_TOKEN")
}

func (s *githubErrorSuite) TestListArtifactsRefusesASourceThatIsNotARun() {
	s.T().Setenv("MERGEQUEUE_ARTIFACTS_TOKEN", "a")
	_, err := s.open().ListArtifacts(s.T().Context(), "nonsense")
	s.ErrorContains(err, "github: a run is <owner>/<name>/runs/<id>, got 'nonsense'")
}

func (s *githubErrorSuite) TestListArtifactsRefusesARunOfAnotherRepository() {
	s.remote(on("GET /repos/acme/widgets/actions/runs/7", 200, `{"id": 7, "event": "push", "status": "completed", "repository": {"full_name": "acme/other"}}`))
	s.T().Setenv("MERGEQUEUE_ARTIFACTS_TOKEN", "a")
	_, err := s.open().ListArtifacts(s.T().Context(), "acme/widgets/runs/7")
	s.ErrorContains(err, "github: run 7 belongs to 'acme/other', not 'acme/widgets'")
}

// resultMark is the echo script with mark answering body, a Result.
func resultMark(body string) string {
	op := fmt.Sprintf("export fun mark(req: QueueMarkRequest) > result\\Result::<Ack> {\n    %s\n}\nfun spare(req: QueueMarkRequest) > Ack {", body)
	return fmt.Sprintf("import \"result\";\n%s", strings.Replace(script, "export fun mark(req: QueueMarkRequest) > Ack {", op, 1))
}

func (s *githubErrorSuite) TestAnOpThatReturnsAFailedResultIsTheCallsError() {
	p := open(s.T(), resultMark(`return result\Result::<Ack>{ error = result\Diagnostic{ code = "WS1", message = "refused" } };`))
	s.EqualError(p.Mark(s.T().Context(), widgets, types.MarkQueued), `provider "echo": mark: [WS1] refused`)
}

func (s *githubErrorSuite) TestAFailedResultWithoutACodeIsItsBareMessage() {
	p := open(s.T(), resultMark(`return result\fail::<Ack>("no way");`))
	s.EqualError(p.Mark(s.T().Context(), widgets, types.MarkQueued), `provider "echo": mark: no way`)
}

func (s *githubErrorSuite) TestAnOpThatReturnsASucceededResultAnswersItsValue() {
	p := open(s.T(), resultMark(`return result\ok::<Ack>(Ack{ ok = true });`))
	s.NoError(p.Mark(s.T().Context(), widgets, types.MarkQueued))
}

func (s *githubErrorSuite) TestAResultWithNeitherAValueNorAnErrorIsMalformed() {
	p := open(s.T(), resultMark(`return result\Result::<Ack>{};`))
	s.EqualError(p.Mark(s.T().Context(), widgets, types.MarkQueued), `provider "echo": mark: the Result carries neither a value nor an error`)
}

func (s *githubErrorSuite) TestAFailureCarryingNoMessageIsMalformed() {
	p := open(s.T(), resultMark(`return result\Result::<Ack>{ error = result\Diagnostic{ code = "WS1" } };`))
	s.EqualError(p.Mark(s.T().Context(), widgets, types.MarkQueued), `provider "echo": mark: error: a failed Result carries no message`)
}

// githubCLISuite drives the github provider's reads under MERGEQUEUE_GITHUB_AUTH=gh
// against a fake gh on PATH that records each call.
type githubCLISuite struct {
	suite.Suite
	p     *Script
	calls string
}

// ctx carries the secret resolver the command line roots every run in: proc\exec
// redacts what it captures, and refuses without one.
func (s *githubCLISuite) ctx() context.Context {
	return secrets.WithResolver(s.T().Context(), testkit.EnvResolver(s.T()))
}

func TestGitHubCLIAuth(t *testing.T) { suite.Run(t, new(githubCLISuite)) }

func (s *githubCLISuite) SetupTest() {
	t := s.T()
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("MERGEQUEUE_TOKEN", "")
	t.Setenv("MERGEQUEUE_GITHUB_AUTH", "gh")
	t.Setenv("GITHUB_API_URL", "")
	s.fakeGH("echo local-test-credential")
	p, err := Open(s.ctx(), "github")
	s.Require().NoError(err)
	s.p = p
	t.Cleanup(func() { _ = p.Close() })
}

func (s *githubCLISuite) fakeGH(body string) {
	dir := s.T().TempDir()
	s.calls = filepath.Join(dir, "calls")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %s\n%s\n", s.calls, body)
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700))
	s.T().Setenv("PATH", fmt.Sprintf("%s%c%s", dir, os.PathListSeparator, os.Getenv("PATH")))
}

func (s *githubCLISuite) ghCalls() []string {
	data, err := os.ReadFile(s.calls)
	if os.IsNotExist(err) {
		return nil
	}
	s.Require().NoError(err)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

type githubReadTransport func(*http.Request) (*http.Response, error)

func (f githubReadTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (s *githubCLISuite) checkRead(want string) {
	old := client
	s.T().Cleanup(func() { client = old })
	requests := 0
	client = &http.Client{Transport: githubReadTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		s.Equal("api.github.com", req.URL.Host)
		s.Equal("Bearer "+want, req.Header.Get("Authorization"))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]")), Header: make(http.Header)}, nil
	})}
	_, err := s.p.ListChanges(s.ctx(), types.ListQuery{Base: "main", RemoteURL: "https://github.com/acme/widgets"})
	s.Require().NoError(err)
	s.Positive(requests)
}

func (s *githubCLISuite) TestListingReadsTheCLICredentialOnce() {
	s.checkRead("local-test-credential")
	s.Equal([]string{"auth token --hostname github.com"}, s.ghCalls())
}

func (s *githubCLISuite) TestExplicitTokenWins() {
	s.T().Setenv("GITHUB_TOKEN", "explicit")
	s.checkRead("explicit")
	s.Empty(s.ghCalls())
}

func (s *githubCLISuite) TestWriteRequiresAppCredential() {
	err := s.p.PostStatus(s.ctx(), widgets, headA, types.CommitStatus{Context: "merge-queue", State: types.StateSuccess})
	s.ErrorContains(err, "post_status writes, and needs MERGEQUEUE_TOKEN")
	s.Empty(s.ghCalls())
}

func (s *githubCLISuite) TestAPIOverrideCannotReceiveCredential() {
	s.T().Setenv("GITHUB_API_URL", "https://elsewhere.example")
	_, err := s.p.ListChanges(s.ctx(), types.ListQuery{Base: "main", RemoteURL: "https://elsewhere.example/acme/widgets"})
	s.ErrorContains(err, "CLI authentication requires a read from https://api.github.com")
	s.Empty(s.ghCalls())
}

func (s *githubCLISuite) TestNoImplicitCLI() {
	s.T().Setenv("MERGEQUEUE_GITHUB_AUTH", "")
	_, err := s.p.ListChanges(s.ctx(), types.ListQuery{Base: "main", RemoteURL: "https://github.com/acme/widgets"})
	s.ErrorContains(err, "MERGEQUEUE_GITHUB_AUTH=gh")
	s.Empty(s.ghCalls())
}

// listWithoutCredential lists changes with every request failing the test, since none
// may go out without a credential, and returns the error the listing ends with.
func (s *githubCLISuite) listWithoutCredential() error {
	old := client
	s.T().Cleanup(func() { client = old })
	client = &http.Client{Transport: githubReadTransport(func(*http.Request) (*http.Response, error) {
		s.Fail("no request may go out without a credential")
		return nil, http.ErrHandlerTimeout
	})}
	_, err := s.p.ListChanges(s.ctx(), types.ListQuery{Base: "main", RemoteURL: "https://github.com/acme/widgets"})
	return err
}

func (s *githubCLISuite) TestLookupFailureStopsRequest() {
	s.fakeGH("echo 'no oauth token found for github.com' >&2; exit 1")
	err := s.listWithoutCredential()
	s.ErrorContains(err, "github: list_changes: cannot read the GitHub CLI credential for github.com: gh auth token exited 1: no oauth token found for github.com; run gh auth login")
}

func (s *githubCLISuite) TestEmptyTokenStopsRequest() {
	s.fakeGH("echo")
	err := s.listWithoutCredential()
	s.ErrorContains(err, "github: list_changes: cannot read the GitHub CLI credential for github.com: gh auth token printed no token; run gh auth login")
}

func (s *githubCLISuite) TestMissingCLIStopsRequest() {
	s.T().Setenv("PATH", s.T().TempDir())
	err := s.listWithoutCredential()
	s.ErrorContains(err, "github: list_changes: cannot read the GitHub CLI credential for github.com: gh is not on PATH; install the GitHub CLI, then run gh auth login")
}

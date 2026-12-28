package attention

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/egladman/magus/internal/handler"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/rpcerr"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/types"
)

// consoleHost stamps the disposing invocation as having come through the console.
//
// session.InvocationStart.Host names the client that drove an invocation, and the CLI
// leaves it empty because nothing on its run path knows the answer. This route DOES know
// its client, so it is recorded as a fact at the moment of the write, beside the
// credential the bearer guard verified. Neither says a person acted: any process of the
// account can read a console token, so the record names the door and the credential, and
// the OS user says whose account it was.
const consoleHost = "console"

// Handler serves /api/v1/attention: the blocks agents have raised in this repository
// and waiting on a person, plus the one write that closes one.
//
// GET answers {"requests":[...],"store":"<dir>"}, the same shape `magus session attention -o json`
// prints, so the console and the terminal cannot come to describe one queue differently. The
// requests are sessions.AttentionRequest values, which is what makes the two identical by
// construction rather than by review.
//
// POST {"id":"<id or prefix>","reason":"<text>"} disposes one, and is a HUMAN act. Nothing
// magus does closes a request: an event whose whole meaning is "blocked on a person" stops
// meaning that the moment the tool answers it (docs/design/judgment/manual-on-purpose.md). This
// route exists because the console IS the person's own client, alongside the CLI, not as an
// automation door. There is deliberately no dispose-all, no expiry and no filter that could
// clear the queue without reading it.
//
// Authorship rides the ROUTE and the verified credential, never the payload, the same rule
// diff.ReviewHandler states: a write that lands here is stamped [consoleHost] and the
// credential's name without trusting anything the caller sent.
type Handler struct {
	handler.Base
	root    string
	version string
	tel     dispositionRecorder
}

// dispositionRecorder is the slice of observability.Provider the attention route records into.
type dispositionRecorder interface {
	RecordAttentionDisposition(ctx context.Context, secs float64, sev string)
}

// NewHandler returns the /api/v1/attention handler for the repository at root.
//
// The store is resolved per request from root rather than once here: sessions.Dir is a hash
// and a path join, and resolving it live keeps the handler saying what the CLI would say from
// the same checkout even if the state directory moves under a long-lived server.
//
// tel may be nil; it records how long each closed request waited. Only the disposals that come
// through THIS route are measured (the CLI's `session attention answer` closes requests in a
// one-shot process with no collector), which is why the instrument is a wait-time distribution
// and not a queue depth that would read as the whole queue and be neither.
func NewHandler(root, version string, log *slog.Logger, tel dispositionRecorder) *Handler {
	h := &Handler{root: root, version: version, tel: tel}
	h.Base = handler.New(h.serve, log)
	return h
}

// attentionView mirrors cmd/magus's attentionListOutput field for field.
//
// Mirrored rather than shared because the CLI's copy lives in package main, which nothing can
// import. The REQUESTS are the same sessions.AttentionRequest type, so the rows (every field
// a reader acts on) cannot drift; only this two-field envelope is duplicated, and it is
// duplicated in the one direction that matters, with the CLI as the original.
type attentionView struct {
	Requests []sessions.AttentionRequest `json:"requests"`
	Store    string                      `json:"store"`
}

// disposeRequestBody is the wire shape of a disposal. Reason is optional and free text: the
// store keeps it as the note beside the disposition, and a person closing a request they
// understand should not be forced to narrate it.
type disposeRequestBody struct {
	ID     string `json:"id"`
	Reason string `json:"reason,omitempty"`
}

func (h *Handler) serve(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodOptions:
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet:
		h.list(w, r)
	case http.MethodPost:
		h.dispose(w, r)
	default:
		handler.RefuseMethod(w, r, http.MethodGet, http.MethodPost)
	}
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	dir, err := sessions.Dir(h.root)
	if err != nil {
		h.Fail(w, r, "attention", err)
		return
	}
	fold, err := session.ReadAll(r.Context(), dir)
	if err != nil {
		h.Fail(w, r, "attention", err)
		return
	}
	// A repository nobody has raised a block in serves "requests":[] rather than null: an
	// empty queue is the GOOD state and the console renders a list either way. AttentionQueue
	// already returns an empty slice rather than a nil one, so this needs no normalizing.
	handler.WriteJSON(w, r, attentionView{Requests: sessions.AttentionQueue(fold), Store: dir})
}

func (h *Handler) dispose(w http.ResponseWriter, r *http.Request) {
	handler.LimitRequestBody(w, r)
	var body disposeRequestBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		handler.Refuse(w, r, rpcerr.Invalid("the request body is not JSON of the form {\"id\": ..., \"reason\": ...}: "+err.Error()))
		return
	}
	dir, err := sessions.Dir(h.root)
	if err != nil {
		h.Fail(w, r, "attention", err)
		return
	}

	req, err := sessions.DisposeRequest(r.Context(), dir, body.ID, body.Reason, session.InvocationStart{
		Origin:    recorder.StampOrigin(r.Context(), jobtypes.Origin{Harness: consoleHost}),
		Workspace: h.root,
		Version:   h.version,
	})
	if err != nil {
		h.refuseDispose(w, r, err, body.ID)
		return
	}
	h.recordDisposition(r.Context(), req)
	if err := jobs.ReleaseRequestDisposed(r.Context(), h.root, req); err != nil {
		slog.WarnContext(r.Context(), "a disposed release request stays on its holder's row", "request", req.ID, "error", err)
	}
	// The disposed request as the store now reads it, matching what `session attention answer
	// -o json` prints. The caller re-reads the queue on its next poll; answering with the row
	// that closed lets it say WHICH one closed without waiting for that.
	handler.WriteJSON(w, r, req)
}

// recordDisposition records how long the closed request waited, from raised to disposed.
//
// The severity is re-read from the store rather than trusted: it was written by whichever
// build raised the request, and an attribute is a time series, so a value this build does not
// know becomes "unknown" instead of a new series. A row missing either timestamp is skipped:
// there is no duration to report, and zero would read as an instant answer.
func (h *Handler) recordDisposition(ctx context.Context, req sessions.AttentionRequest) {
	if h.tel == nil || req.OpenedMs <= 0 || req.DisposedMs < req.OpenedMs {
		return
	}
	sev := types.EventSeverity(req.Severity)
	if !sev.Valid() {
		sev = "unknown"
	}
	h.tel.RecordAttentionDisposition(ctx, float64(req.DisposedMs-req.OpenedMs)/1000, sev.String())
}

// refuseDispose maps a refusal from sessions.DisposeRequest onto the status a client can act
// on. Each one is a different thing to do next, which is why they are not one 400: an id that
// matches nothing is gone (404), an id that matches several needs more characters (400), and
// one that is already closed is a state the caller has to re-read rather than retry (409).
func (h *Handler) refuseDispose(w http.ResponseWriter, r *http.Request, err error, ref string) {
	var (
		ambiguous *sessions.AmbiguousRequestError
		disposed  *sessions.DisposedError
	)
	switch {
	case errors.Is(err, sessions.ErrNoRequest):
		handler.Refuse(w, r, rpcerr.NotFound("no attention request matches "+ref))
	case errors.As(err, &ambiguous):
		handler.Refuse(w, r, rpcerr.Invalid(ambiguous.Error()))
	case errors.As(err, &disposed):
		handler.Refuse(w, r, rpcerr.Conflict(disposed.Error()))
	default:
		h.Fail(w, r, "attention", err)
	}
}

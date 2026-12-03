package viewer

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	viewerv1 "github.com/egladman/magus/proto/gen/go/magus/viewer/v1alpha1"
	"github.com/egladman/magus/proto/gen/go/magus/viewer/v1alpha1/viewerv1alpha1connect"
)

// streamPollInterval is how often StreamEvents re-reads a journal for what was appended since its
// last read. It matches eventstream.Follower's default so this RPC and `magus events --follow`
// observe a running build at the same granularity.
const streamPollInterval = 250 * time.Millisecond

// Service implements viewerv1alpha1connect.ViewerServiceHandler over the same two stores the
// plain-JSON run-browser routes read.
type Service struct {
	outputs outputSource
	runs    runSource
	// runsDir holds one journal per invocation.
	runsDir string
	poll    time.Duration
	// sessionRoot is the workspace whose loaded session store GetSessionActivity reads, empty
	// when the caller wired none.
	sessionRoot string
}

// NewService builds the ViewerService Connect handler reading from the run and
// output stores and from the journals under runsDir.
func NewService(outputs outputSource, runs runSource, runsDir string, opts ...Option) *Service {
	s := &Service{outputs: outputs, runs: runs, runsDir: runsDir, poll: streamPollInterval}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

var _ viewerv1alpha1connect.ViewerServiceHandler = (*Service)(nil)

// resolveInvocation turns a GetInvocationRequest-style name into an invocation id. A name is
// either an invocation id already, or an output ref that names the run which produced it.
func (s *Service) resolveInvocation(name string) (string, error) {
	if strings.HasPrefix(name, "inv") {
		return name, nil
	}
	d, err := s.runs.DescriptorByRef(name)
	if err != nil {
		return "", connect.NewError(connect.CodeNotFound, err)
	}
	if d.Inv == "" {
		// A run stored before journalling: the output survives, the invocation around it does
		// not. Saying so beats returning an empty journal that reads as "this run did nothing".
		return "", connect.NewError(connect.CodeNotFound, fmt.Errorf("viewer: %s predates run journalling", name))
	}
	return d.Inv, nil
}

// GetInvocation returns one run's header.
func (s *Service) GetInvocation(ctx context.Context, req *connect.Request[viewerv1.GetInvocationRequest]) (*connect.Response[viewerv1.Invocation], error) {
	inv, err := s.resolveInvocation(req.Msg.GetName())
	if err != nil {
		return nil, err
	}
	header, err := journal.ReadInvocation(ctx, s.runsDir, inv)
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	return connect.NewResponse(invocationToProto(header)), nil
}

// GetJournal returns one run whole: header plus every event.
func (s *Service) GetJournal(ctx context.Context, req *connect.Request[viewerv1.GetJournalRequest]) (*connect.Response[viewerv1.Journal], error) {
	inv, err := s.resolveInvocation(req.Msg.GetName())
	if err != nil {
		return nil, err
	}
	header, err := journal.ReadInvocation(ctx, s.runsDir, inv)
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	records, err := collect(journal.Records(ctx, s.runsDir, inv))
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	return connect.NewResponse(journalToProto(header, records)), nil
}

// collect reads every record seq yields. A line that does not decode is left
// out; the viewer shows what the journal holds, and doctor reports the rest.
func collect(seq iter.Seq2[journal.Record, error]) ([]journal.Record, error) {
	var out []journal.Record
	for r, err := range seq {
		if errors.Is(err, lines.ErrUndecodable) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// ListEvents returns a page of one run's events, narrowed by the request filter. The store returns
// the journal whole, so the page token is an offset into it rather than a cursor it could resume
// from.
//
// The filter runs BEFORE the page is cut, so page_size counts MATCHING events. Cutting first would
// make a narrow filter over a long journal return an empty page while matches sat just past the
// boundary, and a caller cannot tell that from "no such events".
func (s *Service) ListEvents(ctx context.Context, req *connect.Request[viewerv1.ListEventsRequest]) (*connect.Response[viewerv1.ListEventsResponse], error) {
	inv, err := s.resolveInvocation(req.Msg.GetParent())
	if err != nil {
		return nil, err
	}
	events, err := collect(journal.Records(ctx, s.runsDir, inv))
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	events = ApplyEventQuery(events, req.Msg.GetFilter())

	from, to, next, err := page(len(events), req.Msg.GetPageToken(), int(req.Msg.GetPageSize()))
	if err != nil {
		return nil, err
	}

	out := &viewerv1.ListEventsResponse{NextPageToken: next}
	for _, e := range events[from:to] {
		out.Events = append(out.Events, eventToProto(e))
	}
	return connect.NewResponse(out), nil
}

// StreamEvents replays one run's stored events, then tails the journal for what the run appends
// next, until the run finishes or the caller goes away.
//
// It reads the journal rather than subscribing to a broadcaster because the server does not run
// the build: every `magus` invocation is its own process appending to <cacheDir>/runs/<inv>.jsonl,
// and that directory is the only place the server can observe a run from.
// recorder.Broadcaster, live.go's SSE route, is unreachable from here.
//
// The filter runs BEFORE each send, as ListEvents applies it before paging, so a narrow filter
// makes a quiet stream rather than a stream of dropped frames. filter.time.since doubles as the
// resume cursor: the replay skips events older than it. That boundary is inclusive, so a caller
// resuming from the last event it saw receives that event again, at-least-once, which is the
// honest guarantee when the cursor is a millisecond timestamp several events can share.
//
// A slow client cannot slow anything but itself: each stream owns its file offset and reads on the
// RPC's own goroutine, so it holds no lock and no buffer the run writes into. That is why there is
// nothing to drop here, unlike the SSE side, which shares a Broadcaster with the running process
// and skips a subscriber whose buffer is full.
func (s *Service) StreamEvents(ctx context.Context, req *connect.Request[viewerv1.StreamEventsRequest], stream *connect.ServerStream[viewerv1.StreamEventsResponse]) error {
	inv, err := s.resolveInvocation(req.Msg.GetParent())
	if err != nil {
		return err
	}
	filter := req.Msg.GetFilter()

	ticker := time.NewTicker(s.poll)
	defer ticker.Stop()
	var offset int64
	for {
		since, next, err := journal.RecordsSince(ctx, s.runsDir, inv, offset)
		if err != nil {
			// On the first read the run is unknown; later it means the journal aged out from under
			// the stream. Both leave the caller with no run to follow.
			return connect.NewError(connect.CodeNotFound, err)
		}
		offset = next
		events, err := collect(since)
		if err != nil {
			return connect.NewError(connect.CodeNotFound, err)
		}
		for _, e := range ApplyEventQuery(events, filter) {
			if err := stream.Send(&viewerv1.StreamEventsResponse{Event: eventToProto(e)}); err != nil {
				return err
			}
		}
		// Read the UNFILTERED batch for the terminal event: a filter that excludes it must not turn
		// a finished run into a stream that never ends.
		if slices.ContainsFunc(events, func(r journal.Record) bool { return r.Kind() == journal.KindFinished }) {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// ListOutputs returns the stored runs' descriptors, newest first.
func (s *Service) ListOutputs(_ context.Context, req *connect.Request[viewerv1.ListOutputsRequest]) (*connect.Response[viewerv1.ListOutputsResponse], error) {
	all, err := s.outputs.ListDescriptors()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	from, to, next, err := page(len(all), req.Msg.GetPageToken(), int(req.Msg.GetPageSize()))
	if err != nil {
		return nil, err
	}

	out := &viewerv1.ListOutputsResponse{NextPageToken: next}
	for _, d := range all[from:to] {
		out.Outputs = append(out.Outputs, &viewerv1.Output{
			Ref:        d.Ref,
			Project:    d.Project,
			Target:     d.Target,
			Invocation: d.Inv,
			Failed:     d.Failed,
			Error:      d.ErrMsg,
			CreateTime: tsFromMs(d.TimestampMs),
			Duration:   durFromMs(d.DurationMs),
		})
	}
	return connect.NewResponse(out), nil
}

// GetOutput returns one stored run's captured bytes verbatim.
func (s *Service) GetOutput(_ context.Context, req *connect.Request[viewerv1.GetOutputRequest]) (*connect.Response[viewerv1.GetOutputResponse], error) {
	body, _, err := s.outputs.ByRef(req.Msg.GetName())
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}
	return connect.NewResponse(&viewerv1.GetOutputResponse{Body: body}), nil
}

// ListInvocations returns the retained run journals, newest first.
func (s *Service) ListInvocations(ctx context.Context, req *connect.Request[viewerv1.ListInvocationsRequest]) (*connect.Response[viewerv1.ListInvocationsResponse], error) {
	// 0 is every journal kept. NOT cache.DefaultMaxRuns: that is the RETENTION bound, and
	// borrowing it would change what this returns the day somebody tunes how much history to keep.
	logs := s.runs.ListRunLogs(ctx, 0)
	from, to, next, err := page(len(logs), req.Msg.GetPageToken(), int(req.Msg.GetPageSize()))
	if err != nil {
		return nil, err
	}

	out := &viewerv1.ListInvocationsResponse{NextPageToken: next}
	for _, l := range logs[from:to] {
		// A RunLog carries no cwd (the header is read without opening the journal), so Command
		// holds the argv and the trigger only.
		out.Invocations = append(out.Invocations, &viewerv1.Invocation{
			Id: l.Inv,
			Command: &viewerv1.Command{
				Arguments: l.Arguments,
				Trigger:   triggerToProto(journal.Trigger(l.Trigger)),
			},
			StartTime:    tsFromMs(l.StartedMs),
			EndTime:      tsFromMs(l.FinishedMs),
			MagusVersion: l.MagusVersion,
			Status:       statusToProto(journal.Status(l.Status)),
			SizeBytes:    l.SizeBytes,
		})
	}
	return connect.NewResponse(out), nil
}

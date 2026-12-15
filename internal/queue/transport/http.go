package transport

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/egladman/magus/std"
)

// A truncated response can hide pending checks or reviews.
const maxBody = 32 << 20

var client = &http.Client{Timeout: 60 * time.Second}

// Module belongs to the queue session alone.
var Module = std.Module{
	Name: "mergequeue",
	Methods: []std.Method{{
		Name: "request",
		Args: []std.Arg{
			{Name: "method"},
			{Name: "url"},
			{Name: "body", Optional: true},
			{Name: "headers", Optional: true},
		},
		Returns: []std.Ret{{Object: `result\Result::<{str: any}>`}},
		Impl:    Request,
	}},
}

func Request(ctx context.Context, method, url, body string, headers map[string]string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("mergequeue.request: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mergequeue.request: %s %s: %w", req.Method, req.URL.Redacted(), err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("mergequeue.request: read %s: %w", req.URL.Redacted(), err)
	}
	if len(data) > maxBody {
		return nil, fmt.Errorf("mergequeue.request: %s %s: response larger than %d bytes", req.Method, req.URL.Redacted(), maxBody)
	}
	return map[string]any{"status": res.StatusCode, "body": string(data)}, nil
}

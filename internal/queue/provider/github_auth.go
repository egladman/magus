package provider

import (
	"context"
	"errors"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type githubReadKey struct{}

func withGitHubRead(ctx context.Context, token func(context.Context) (string, error)) context.Context {
	return context.WithValue(ctx, githubReadKey{}, sync.OnceValues(func() (string, error) {
		return token(ctx)
	}))
}

func githubCLIToken(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com")
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	token := strings.TrimSpace(string(out))
	if err != nil || token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("github: cannot read the GitHub CLI credential for github.com; check gh auth status --hostname github.com")
	}
	return token, nil
}

func sendRequest(req *http.Request) (*http.Response, error) {
	token, ok := req.Context().Value(githubReadKey{}).(func() (string, error))
	if !ok || req.Header.Get("Authorization") != "" {
		return client.Do(req)
	}

	if req.URL.Scheme != "https" || req.URL.Host != "api.github.com" || req.URL.User != nil ||
		(req.Method != http.MethodGet && !(req.Method == http.MethodPost && req.URL.Path == "/graphql")) {
		return nil, errors.New("github: CLI authentication requires a read from https://api.github.com")
	}
	value, err := token()
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+value)
	local := http.Client{
		Transport: client.Transport,
		Timeout:   client.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return local.Do(req)
}

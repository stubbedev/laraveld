package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// docsUserAgent mirrors laravel/boost's hosted-docs request so the API treats
// us identically.
const docsUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:140.0) Gecko/20100101 " +
	"Firefox/140.0 Laravel Boost"

// docs_search limits: the token budget the docs API is asked to fill (default
// and cap), and the most response we read back.
const (
	docsDefaultTokenLimit = 3000
	docsMaxTokenLimit     = 1_000_000
	docsMaxResponseBytes  = 4 << 20
)

var (
	errQueriesRequired  = errors.New("queries is required")
	errDocsSearchStatus = errors.New("docs search returned")
)

// docsPackage is one package of context for the docs API (name + major.x), like
// Boost's Roster.
type docsPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

func docsSearch(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (toolResult, error) {
	queries := docsQueries(args)
	if len(queries) == 0 {
		return toolResult{}, errQueriesRequired
	}

	body, err := json.Marshal(map[string]any{
		"queries":     queries,
		"packages":    docsPackages(ctx, req, args),
		"token_limit": argClampInt(args, "token_limit", docsDefaultTokenLimit, docsMaxTokenLimit),
		"format":      "markdown",
	})
	if err != nil {
		return toolResult{}, fmt.Errorf("encode docs search request: %w", err)
	}

	raw, err := fetchDocs(ctx, body)
	if err != nil {
		return toolResult{}, err
	}

	return textResult(raw), nil
}

// docsQueries collects `queries` plus a single `query`, dropping blanks and the
// match-everything "*".
func docsQueries(args map[string]any) []string {
	queries := argStrSlice(args, "queries")
	if q := argString(args, "query"); q != "" {
		queries = append(queries, q)
	}

	cleaned := queries[:0]
	for _, q := range queries {
		if q = strings.TrimSpace(q); q != "" && q != "*" {
			cleaned = append(cleaned, q)
		}
	}

	return cleaned
}

// docsPackages lists the project's composer packages as docs context,
// optionally narrowed to `packages`. Docs search works without a Laravel
// project, so any failure here just means no package context.
func docsPackages(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) []docsPackage {
	proj, err := resolveProject(ctx, req, liveEnv)
	if err != nil {
		return nil
	}

	lock, err := proj.ComposerLock()
	if err != nil {
		return nil
	}

	filter := map[string]bool{}
	for _, name := range argStrSlice(args, "packages") {
		filter[name] = true
	}

	var packages []docsPackage

	for _, lockPkg := range lock.All() {
		if len(filter) > 0 && !filter[lockPkg.Name] {
			continue
		}

		if major := majorX(lockPkg.Version); major != "" {
			packages = append(packages, docsPackage{Name: lockPkg.Name, Version: major})
		}
	}

	return packages
}

// fetchDocs posts one search to the docs API and returns its response body.
func fetchDocs(ctx context.Context, body []byte) (string, error) {
	env, err := toolEnvFromCtx(ctx)
	if err != nil {
		return "", err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, env.cfg.DocsURL+"/api/docs", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build docs search request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", docsUserAgent)

	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("docs search request failed: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, docsMaxResponseBytes))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w %s: %s", errDocsSearchStatus, resp.Status, strings.TrimSpace(string(raw)))
	}

	return string(raw), nil
}

// majorX turns a composer version ("v11.9.0", "8.2.1") into Boost's "11.x"
// form. Returns "" for non-numeric versions (dev-*, branch aliases).
func majorX(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")

	major, _, _ := strings.Cut(v, ".")
	if major == "" {
		return ""
	}

	for _, c := range major {
		if c < '0' || c > '9' {
			return ""
		}
	}

	return major + ".x"
}

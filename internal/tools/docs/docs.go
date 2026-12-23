// Package docs has the tool that searches the Laravel documentation.
package docs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// docsUserAgent mirrors laravel/boost's hosted-docs request so the API treats
// us identically.
const docsUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:140.0) Gecko/20100101 " +
	"Firefox/140.0 Laravel Boost"

// docs_search limits: the token budget the docs API is asked to fill (default), and the most response we read back.
const (
	docsDefaultTokenLimit = 3000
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

//nolint:lll // struct tags cannot be wrapped
type searchArgs struct {
	workspace.AppArgs
	mcptool.Paging

	Queries    []string `json:"queries,omitzero"     jsonschema:"One or more search queries."`
	Query      string   `json:"query,omitzero"       jsonschema:"A single query, in addition to queries."`
	Packages   []string `json:"packages,omitzero"    jsonschema:"Only these composer packages. Default: all."`
	TokenLimit int      `json:"token_limit,omitzero" jsonschema:"Most tokens to return."                      maximum:"1000000" minimum:"1"`
}

// searchRequest is the body of a search in the docs API.
type searchRequest struct {
	Queries    []string      `json:"queries"`
	Packages   []docsPackage `json:"packages"`
	TokenLimit int           `json:"token_limit"`
	Format     string        `json:"format"`
}

// Site is the docs API at BaseURL.
type Site struct{ BaseURL string }

const (
	baseURLEnv     = "LARAVELD_DOCS_URL"
	defaultBaseURL = "https://boost.laravel.com"
)

// SiteOf is the docs API the environment getenv reads selects.
func SiteOf(getenv func(string) string) Site {
	return Site{BaseURL: cmp.Or(getenv(baseURLEnv), defaultBaseURL)}
}

// Register adds the tool, which searches site, to set.
func Register(set *mcptool.Set, apps *workspace.Workspace, site Site) {
	mcptool.Add(set, mcptool.Spec{
		Name: "docs_search",
		Description: "Search version-specific Laravel-ecosystem documentation (boost.laravel.com). Sends the app's " +
			"installed packages + major versions so results match the project. Returns markdown.",
		Effect: mcptool.Reads,
		Reach:  mcptool.Internet,
	}, searchArgs{
		AppArgs: workspace.LiveApp(), Queries: nil, Query: "", Packages: nil, TokenLimit: docsDefaultTokenLimit,
		Paging: mcptool.FirstPage(),
	}, func(ctx context.Context, req *mcp.CallToolRequest, args searchArgs) (mcptool.Result, error) {
		queries := args.queries()
		if len(queries) == 0 {
			return mcptool.Result{}, errQueriesRequired
		}

		var packages []docsPackage

		// Docs search works outside a Laravel app, without package context.
		proj, err := apps.Project(ctx, req, args.Env)
		if err == nil {
			packages = docsPackages(proj, args.Packages)
		}

		found, err := site.search(ctx, searchRequest{
			Queries: queries, Packages: packages, TokenLimit: args.TokenLimit, Format: "markdown",
		})
		if err != nil {
			return mcptool.Result{}, err
		}

		return paged(found, args.Paging)
	})
}

// paged is text from the line paging asks for on.
func paged(text string, paging mcptool.Paging) (mcptool.Result, error) {
	first, err := mcptool.Resume(paging, uint64(0))
	if err != nil {
		return mcptool.Result{}, fmt.Errorf("resume the search results: %w", err)
	}

	lines := slices.Collect(strings.Lines(text))
	first = min(first, uint64(len(lines)))

	return mcptool.Paged(paging, mcptool.Page[string]{
		Rows: lines[first:], More: false,
		After:  func(shown uint64) any { return first + shown },
		Answer: func(rows []string) mcptool.Result { return mcptool.Text(strings.Join(rows, "")) },
	}), nil
}

// queries are the searches to run, without blanks and the match-everything
// "*".
func (a searchArgs) queries() []string {
	var cleaned []string

	for _, query := range append(slices.Clone(a.Queries), a.Query) {
		if query = strings.TrimSpace(query); query != "" && query != "*" {
			cleaned = append(cleaned, query)
		}
	}

	return cleaned
}

// docsPackages are the major versions of proj's composer packages, only those
// named in names when there are any. None without a readable composer.lock.
func docsPackages(proj *laravel.Project, names []string) []docsPackage {
	lock, err := proj.ComposerLock()
	if err != nil {
		return nil
	}

	var packages []docsPackage

	for _, lockPkg := range lock.All() {
		if len(names) > 0 && !slices.Contains(names, lockPkg.Name) {
			continue
		}

		if major := majorX(lockPkg.Version); major != "" {
			packages = append(packages, docsPackage{Name: lockPkg.Name, Version: major})
		}
	}

	return packages
}

// search posts request to the docs API and returns the text it answers with.
func (s Site) search(ctx context.Context, request searchRequest) (string, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return "", fmt.Errorf("encode docs search request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.BaseURL+"/api/docs", bytes.NewReader(body))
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

	raw, err := io.ReadAll(io.LimitReader(resp.Body, docsMaxResponseBytes))
	if err != nil {
		return "", fmt.Errorf("read the docs search response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf(
			"%w %s: %s",
			errDocsSearchStatus,
			resp.Status,
			strings.TrimSpace(string(raw)),
		)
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

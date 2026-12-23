package inspect

import (
	"context"
	"slices"
	"strings"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/mcptool"
	"github.com/stubbedev/laraveld/internal/workspace"
)

// modelSummary is the list-mode row: lightweight so a large app doesn't flood
// the context.
type modelSummary struct {
	Class     string `json:"class"`
	Table     string `json:"table"`
	Relations int    `json:"relations"`
}

// modelsResultKey is the list-mode result key holding the summaries.
const modelsResultKey = "models"

type modelsArgs struct {
	workspace.AppArgs
	mcptool.Rendering

	Model string `json:"model,omitzero" jsonschema:"Model name, or class substring. Omit to list all."`
}

func models(_ context.Context, proj *laravel.Project, args modelsArgs) (mcptool.Result, error) {
	found := proj.Models()
	if len(found) == 0 {
		return mcptool.Text("No Eloquent models found under app/, Modules/, or src/."), nil
	}

	slices.SortFunc(found, func(a, b laravel.Model) int { return strings.Compare(a.Class, b.Class) })

	// Detail mode: a name/class filter returns full info for matches.
	if query := args.Model; query != "" {
		matches := matchModels(found, query)
		if len(matches) == 0 {
			return mcptool.Text("No model matching " + query), nil
		}

		return mcptool.Data(matches), nil
	}

	out := summarizeModels(found)

	return mcptool.Data(map[string]any{
		"count":         len(out),
		modelsResultKey: out,
		keyNote:         "Pass `model` for a model's file, casts and relations. An empty table means Laravel's default name.",
	}), nil
}

// matchModels returns the models called query, or when there is none those
// whose class contains it. Case does not matter.
func matchModels(found []laravel.Model, query string) []laravel.Model {
	named := slices.DeleteFunc(slices.Clone(found), func(info laravel.Model) bool {
		return !strings.EqualFold(info.Name, query) && !strings.EqualFold(info.Class, query)
	})
	if len(named) > 0 {
		return named
	}

	part := strings.ToLower(query)

	return slices.DeleteFunc(slices.Clone(found), func(info laravel.Model) bool {
		return !strings.Contains(strings.ToLower(info.Class), part)
	})
}

func summarizeModels(found []laravel.Model) []modelSummary {
	out := make([]modelSummary, len(found))
	for i, info := range found {
		out[i] = modelSummary{Class: info.Class, Table: info.Table, Relations: len(info.Relations)}
	}

	return out
}

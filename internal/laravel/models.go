package laravel

import (
	"bytes"
	"io/fs"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/stubbedev/phpkit/ast"
	phplaravel "github.com/stubbedev/phpkit/laravel"
	"github.com/stubbedev/phpkit/phpfile"
	"github.com/stubbedev/phpkit/symbols"
)

const factorySuffix = "Factory"

func eloquentBaseClasses() []string {
	return []string{
		`Illuminate\Database\Eloquent\Model`,
		`Illuminate\Foundation\Auth\User`,
		`Illuminate\Database\Eloquent\Relations\Pivot`,
		`Illuminate\Database\Eloquent\Relations\MorphPivot`,
	}
}

func modelScanRoots() []string {
	return []string{laravelAppDir, "Modules", "src"}
}

func modelSkipDir(name string) bool {
	switch name {
	case laravelVendorDir, "node_modules", ".git", laravelStorageDir, "bootstrap", "tests":
		return true
	default:
		return false
	}
}

// Relation is one Eloquent relation method of a model.
type Relation struct {
	Method  string `json:"method"`
	Type    string `json:"type"`
	Related string `json:"related,omitempty"`
}

// Model is an Eloquent model found in the app's source.
type Model struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace,omitempty"`
	Class     string            `json:"class"`
	File      string            `json:"file"`
	Extends   string            `json:"extends,omitempty"`
	Table     string            `json:"table,omitempty"`
	Fillable  []string          `json:"fillable,omitempty"`
	Guarded   []string          `json:"guarded,omitempty"`
	Casts     map[string]string `json:"casts,omitempty"`
	Relations []Relation        `json:"relations,omitempty"`
	Factory   string            `json:"factory,omitempty"`
}

func (m Model) declaresEloquent() bool {
	return m.Table != "" || m.Fillable != nil || m.Guarded != nil || m.Casts != nil || len(m.Relations) > 0
}

type scannedClass struct {
	model   Model
	isModel bool
}

func (p *Project) factoryFor(name string) string {
	rel := filepath.Join(laravelDBDir, "factories", name+factorySuffix+PHPExt)
	if isFile(p.Path(rel)) {
		return rel
	}

	return ""
}

// Models walks the app's source roots (app/, Modules/, src/) and returns every
// class that is an Eloquent model, with its factory when one exists. A file
// that does not parse contributes none.
func (p *Project) Models() []Model {
	paths := p.modelSources()
	scans := make([][]scannedClass, len(paths))

	var (
		next    atomic.Int64
		workers sync.WaitGroup
	)

	for range min(runtime.GOMAXPROCS(0), len(paths)) {
		workers.Go(func() {
			for index := next.Add(1) - 1; index < int64(len(paths)); index = next.Add(1) - 1 {
				path := paths[index]

				found, err := loadCached(p.cache, path, func(src []byte) ([]scannedClass, error) {
					return p.scanModelFile(path, src)
				})
				if err == nil {
					scans[index] = found
				}
			}
		})
	}

	workers.Wait()

	return p.resolveModels(slices.Concat(scans...))
}

func (p *Project) modelSources() []string {
	var paths []string

	for _, root := range modelScanRoots() {
		_ = filepath.WalkDir(p.Path(root), func(path string, entry fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return fs.SkipDir
			case entry.IsDir() && modelSkipDir(entry.Name()):
				return fs.SkipDir
			case !entry.IsDir() && strings.HasSuffix(path, PHPExt):
				paths = append(paths, path)
			default:
			}

			return nil
		})
	}

	return paths
}

func (p *Project) resolveModels(classes []scannedClass) []Model {
	models := modelClassNames(classes)
	out := make([]Model, 0, len(classes))

	for _, class := range classes {
		if models[strings.ToLower(class.model.Class)] {
			model := class.model
			model.Factory = p.factoryFor(model.Name)
			out = append(out, model)
		}
	}

	return out
}

func modelClassNames(classes []scannedClass) map[string]bool {
	models := map[string]bool{}
	for _, base := range eloquentBaseClasses() {
		models[strings.ToLower(base)] = true
	}

	for changed := true; changed; {
		changed = false

		for _, class := range classes {
			name := strings.ToLower(class.model.Class)
			if !models[name] && (class.isModel || models[strings.ToLower(class.model.Extends)]) {
				models[name], changed = true, true
			}
		}
	}

	return models
}

func looksLikeModelSource(src []byte) bool {
	if !bytes.Contains(src, []byte("extends")) {
		return false
	}

	for _, marker := range [][]byte{
		[]byte("Model"), []byte("Authenticatable"), []byte("Pivot"), []byte("Auth\\User"),
		[]byte("$table"), []byte("$fillable"), []byte("$guarded"), []byte("$casts"),
	} {
		if bytes.Contains(src, marker) {
			return true
		}
	}

	return false
}

func (p *Project) scanModelFile(path string, src []byte) ([]scannedClass, error) {
	if !looksLikeModelSource(src) {
		return nil, nil
	}

	rel, err := filepath.Rel(p.root, path)
	if err != nil {
		rel = path
	}

	var classes []scannedClass

	err = parsePHP(path, src, func(file *phpfile.File) error {
		ast.Walk(file.Tree.Program().Node(), func(node ast.Node) bool {
			class, isClass := ast.As[ast.ClassDecl](node)
			if !isClass {
				return true
			}

			if scanned, named := scanClass(file, class, rel); named {
				classes = append(classes, scanned)
			}

			return false
		})

		return nil
	})

	return classes, err
}

func scanClass(file *phpfile.File, class ast.ClassDecl, rel string) (scannedClass, bool) {
	var none scannedClass

	decl, _ := symbols.ClassDeclOf(class.Node())

	name, named := file.Declared(decl)
	if !named || class.Extends().IsNil() {
		return none, false
	}

	written := class.Extends().Span().Text(file.Src)
	parent := strings.TrimPrefix(written, `\`)

	if resolved, ok := file.Names.Lookup(class.Extends().ID()); ok {
		parent = resolved.Name
	}

	read, _ := phplaravel.ModelOf(file, decl, projectPHP)
	model := newModel(name, parent, rel, read)

	return scannedClass{
		model:   model,
		isModel: model.declaresEloquent() || modelish(written) || modelish(parent),
	}, true
}

func newModel(class, parent, rel string, read phplaravel.Model) Model {
	namespace, short, qualified := strings.CutLast(class, `\`)
	if !qualified {
		namespace, short = "", class
	}

	relations := make([]Relation, 0, len(read.Relations))
	for _, relation := range read.Relations {
		relations = append(relations, Relation{
			Method: relation.Method, Type: relation.Kind.String(), Related: relation.Related,
		})
	}

	return Model{
		Name: strings.Clone(short), Namespace: strings.Clone(namespace), Class: strings.Clone(class), File: rel,
		Extends: strings.Clone(parent), Table: read.Table, Fillable: read.Fillable, Guarded: read.Guarded,
		Casts: mergedCasts(read.Casts, read.MethodCasts), Relations: relations, Factory: "",
	}
}

func mergedCasts(property map[string]string, method phplaravel.CastTable) map[string]string {
	if len(method.Casts) == 0 && len(method.Unread) == 0 {
		return property
	}

	if property == nil {
		return method.Casts
	}

	merged := maps.Clone(property)
	maps.Copy(merged, method.Casts)

	for _, unread := range method.Unread {
		delete(merged, unread.Attribute)
	}

	return merged
}

func modelish(extends string) bool {
	lower := strings.ToLower(extends)

	return strings.Contains(lower, "model") || strings.Contains(lower, "authenticatable") ||
		strings.Contains(lower, "pivot")
}

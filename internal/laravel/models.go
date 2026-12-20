package laravel

import (
	"bytes"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/stubbedev/phpkit/ast"
	"github.com/stubbedev/phpkit/phpfile"
	"github.com/stubbedev/phpkit/symbols"
	"github.com/stubbedev/phpkit/token"
)

const (
	modelTableProp    = "table"
	modelFillableProp = "fillable"
	modelGuardedProp  = "guarded"
	modelCastsProp    = "casts"
	modelCastsMethod  = "casts"
	factorySuffix     = "Factory"
)

func modelRelationType(method string) string {
	for _, relation := range [...]string{
		"hasOne", "hasMany", "belongsTo", "belongsToMany", "hasOneThrough", "hasManyThrough",
		"morphTo", "morphOne", "morphMany", "morphToMany", "morphedByMany",
	} {
		if strings.EqualFold(method, relation) {
			return relation
		}
	}

	return ""
}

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
	var classes []scannedClass

	for _, root := range modelScanRoots() {
		_ = filepath.WalkDir(p.Path(root), func(path string, entry fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return fs.SkipDir
			case entry.IsDir() && modelSkipDir(entry.Name()):
				return fs.SkipDir
			case entry.IsDir() || !strings.HasSuffix(path, PHPExt):
				return nil
			default:
			}

			found, err := loadCached(p.cache, path, func(src []byte) ([]scannedClass, error) {
				return p.scanModelFile(path, src)
			})
			if err == nil {
				classes = append(classes, found...)
			}

			return nil
		})
	}

	return p.resolveModels(classes)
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
		reader := modelReader{file: file, compiler: compiler{file: file, path: path}, root: p.root}

		ast.Walk(file.Tree.Program().Node(), func(node ast.Node) bool {
			class, isClass := ast.As[ast.ClassDecl](node)
			if !isClass {
				return true
			}

			if scanned, named := reader.class(class, rel); named {
				classes = append(classes, scanned)
			}

			return false
		})

		return nil
	})

	return classes, err
}

type modelReader struct {
	file     *phpfile.File
	compiler compiler
	root     string
}

func (r modelReader) class(class ast.ClassDecl, rel string) (scannedClass, bool) {
	var none scannedClass

	decl, _ := symbols.ClassDeclOf(class.Node())

	name, named := r.file.Declared(decl)
	if !named || class.Extends().IsNil() {
		return none, false
	}

	written := class.Extends().Span().Text(r.file.Src)
	parent := strings.TrimPrefix(written, `\`)

	if resolved, ok := r.file.Names.Lookup(class.Extends().ID()); ok {
		parent = resolved.Name
	}

	model := newModel(name, parent, rel)
	isModel := r.members(&model, class)

	return scannedClass{model: model, isModel: isModel || modelish(written) || modelish(parent)}, true
}

func (r modelReader) members(model *Model, class ast.ClassDecl) bool {
	isModel := false

	for _, member := range class.Members().All() {
		switch member.Kind() { //nolint:exhaustive // only properties and methods describe a model
		case ast.KindProperty:
			isModel = r.property(model, ast.Narrow[ast.Property](member)) || isModel
		case ast.KindMethod:
			isModel = r.method(model, ast.Narrow[ast.Method](member)) || isModel
		default:
		}
	}

	return isModel
}

func newModel(class, parent, rel string) Model {
	namespace, short, qualified := strings.CutLast(class, `\`)
	if !qualified {
		namespace, short = "", class
	}

	return Model{
		Name: strings.Clone(short), Namespace: strings.Clone(namespace), Class: strings.Clone(class), File: rel,
		Extends: strings.Clone(parent), Table: "", Fillable: nil, Guarded: nil, Casts: nil, Relations: nil, Factory: "",
	}
}

func modelish(extends string) bool {
	lower := strings.ToLower(extends)

	return strings.Contains(lower, "model") || strings.Contains(lower, "authenticatable") ||
		strings.Contains(lower, "pivot")
}

func (r modelReader) value(x ast.Expr) any {
	return r.compiler.expr(x).eval(newScope(r.root, nil))
}

func (r modelReader) property(model *Model, prop ast.Property) bool {
	matched := false

	for _, item := range prop.Items().All() {
		if item.Default().IsNil() {
			continue
		}

		switch r.file.Variable(item.Var()) {
		case modelTableProp:
			table, isText := r.value(item.Default()).(string)
			if !isText {
				continue
			}

			model.Table = table
		case modelFillableProp:
			model.Fillable = stringValues(r.value(item.Default()))
		case modelGuardedProp:
			model.Guarded = stringValues(r.value(item.Default()))
		case modelCastsProp:
			model.Casts = toStrMap(r.value(item.Default()))
		default:
			continue
		}

		matched = true
	}

	return matched
}

func (r modelReader) method(model *Model, method ast.Method) bool {
	if method.Body().IsNil() {
		return false
	}

	name := strings.Clone(method.Name().Span().Text(r.file.Src))

	for _, stmt := range method.Body().Stmts().All() {
		ret, isReturn := ast.As[ast.Return](stmt)
		if !isReturn || ret.Value().IsNil() {
			continue
		}

		if strings.EqualFold(name, modelCastsMethod) && ret.Value().Kind() == ast.KindArray {
			model.Casts = toStrMap(r.value(ret.Value()))

			return true
		}

		if call, isRelation := r.relationCall(ret.Value()); isRelation {
			relation := Relation{Method: name, Type: modelRelationType(r.file.Identifier(call.Name())), Related: ""}
			if args := call.Args().Args(); args.Len() > 0 {
				if related, isText := r.value(args.At(0).Value()).(string); isText {
					relation.Related = related
				}
			}

			model.Relations = append(model.Relations, relation)

			return true
		}
	}

	return false
}

func (r modelReader) relationCall(expr ast.Expr) (ast.MethodCall, bool) {
	for {
		call, isCall := ast.As[ast.MethodCall](expr)
		if !isCall {
			return ast.MethodCall{}, false
		}

		if r.file.IsThis(call.Object()) {
			return call, modelRelationType(r.file.Identifier(call.Name())) != ""
		}

		expr = call.Object()
	}
}

func toStrMap(value any) map[string]string {
	arr, isArr := value.(*phpArray)
	if !isArr {
		return nil
	}

	out := make(map[string]string, len(arr.entries))

	for _, entry := range arr.entries {
		if !entry.known {
			continue
		}

		text, isText := entry.value.(string)
		if !isText {
			continue
		}

		out[entry.key.String()] = strings.TrimSpace(strings.ReplaceAll(text, token.TextNewline, " "))
	}

	return out
}

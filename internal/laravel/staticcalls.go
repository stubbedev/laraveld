package laravel

import (
	"bytes"
	"errors"
	"io/fs"
	"strings"

	"github.com/stubbedev/phpkit/ast"
	"github.com/stubbedev/phpkit/composer"
	"github.com/stubbedev/phpkit/phpfile"
	"github.com/stubbedev/phpkit/token"
)

type staticCall struct {
	class  string
	method string
}

func (call staticCall) key() staticCall {
	return staticCall{class: strings.ToLower(call.class), method: strings.ToLower(call.method)}
}

type methodEffects struct {
	writes []configMerge
	calls  []staticCall
}

type classMethods struct {
	parents map[string]string
	methods map[staticCall]methodEffects
}

func (p *Project) staticCallWrites(autoload *composer.Autoload, calls []staticCall) ([]configMerge, error) {
	var writes []configMerge

	seen := map[staticCall]bool{}

	for len(calls) > 0 {
		call := calls[len(calls)-1]
		calls = calls[:len(calls)-1]

		if seen[call.key()] {
			continue
		}

		seen[call.key()] = true

		effects, err := p.staticMethodEffects(autoload, call)
		if err != nil {
			return nil, err
		}

		writes = append(writes, effects.writes...)
		calls = append(calls, effects.calls...)
	}

	return writes, nil
}

func (p *Project) staticMethodEffects(autoload *composer.Autoload, call staticCall) (methodEffects, error) {
	visited := map[string]bool{}

	for class := call.class; class != "" && !visited[strings.ToLower(class)]; {
		visited[strings.ToLower(class)] = true

		methods, found, err := p.classMethods(autoload, class)
		if err != nil || !found {
			return methodEffects{writes: nil, calls: nil}, err
		}

		key := staticCall{class: class, method: call.method}.key()
		if effects, declared := methods.methods[key]; declared {
			return effects, nil
		}

		class = methods.parents[key.class]
	}

	return methodEffects{writes: nil, calls: nil}, nil
}

func (p *Project) classMethods(autoload *composer.Autoload, class string) (*classMethods, bool, error) {
	for candidate := range autoload.Candidates(class) {
		methods, err := loadCached(p.cache, candidate, func(src []byte) (*classMethods, error) {
			return p.compileClassMethods(candidate, src)
		})
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, false, err
		}

		if _, declared := methods.parents[strings.ToLower(class)]; declared {
			return methods, true, nil
		}
	}

	return nil, false, nil
}

func (p *Project) compileClassMethods(path string, src []byte) (*classMethods, error) {
	methods := &classMethods{parents: map[string]string{}, methods: map[staticCall]methodEffects{}}
	if !mayWriteConfig(src) {
		return methods, nil
	}

	err := parsePHP(path, src, func(file *phpfile.File) error {
		reader := providerReader{project: p, file: file, path: path}

		ast.Walk(file.Tree.Program().Node(), func(node ast.Node) bool {
			class, isClass := ast.As[ast.ClassDecl](node)
			if isClass {
				reader.addClassMethods(methods, class)
			}

			return !isClass
		})

		return nil
	})

	return methods, err
}

func (r providerReader) addClassMethods(methods *classMethods, class ast.ClassDecl) {
	declared, named := r.declaredClass(class)
	if !named {
		return
	}

	methods.parents[strings.ToLower(declared.name)] = declared.parent

	for _, member := range class.Members().All() {
		method, isMethod := ast.As[ast.Method](member)
		if !isMethod || method.Body().IsNil() {
			continue
		}

		key := staticCall{class: declared.name, method: method.Name().Span().Text(r.file.Src)}.key()
		methods.methods[key] = methodEffects{
			writes: r.configWrites(method.Body().Node()),
			calls:  r.staticCalls(method.Body().Node(), declared),
		}
	}
}

type declaredClass struct {
	name   string
	parent string
}

func (r providerReader) declaredClass(class ast.ClassDecl) (declaredClass, bool) {
	declared := declaredClass{name: "", parent: ""}

	if extends := class.Extends(); !extends.IsNil() {
		if resolved, ok := r.file.Names.Lookup(extends.ID()); ok {
			declared.parent = resolved.Name
		}
	}

	self, named := r.file.Names.Lookup(class.Name().ID())
	declared.name = self.Name

	return declared, named
}

func (r providerReader) foreignStaticCalls(class ast.ClassDecl) []staticCall {
	return r.staticCalls(class.Node(), declaredClass{name: "", parent: ""})
}

func (r providerReader) staticCalls(within ast.Node, caller declaredClass) []staticCall {
	var calls []staticCall

	ast.Walk(within, func(node ast.Node) bool {
		call, isStatic := ast.As[ast.StaticCall](node)
		if !isStatic {
			return true
		}

		method := r.file.Identifier(call.Name())
		if class := r.staticCallClass(call, caller); class != "" && method != "" {
			calls = append(calls, staticCall{class: class, method: method})
		}

		return true
	})

	return calls
}

func (r providerReader) staticCallClass(call ast.StaticCall, caller declaredClass) string {
	switch strings.ToLower(call.Class().Span().Text(r.file.Src)) {
	case token.TextSelf, token.TextStatic:
		return caller.name
	case token.TextParent:
		return caller.parent
	default:
		return r.file.ClassName(call.Class())
	}
}

const setCall = "->" + configSetMethod + "("

func mayWriteConfig(src []byte) bool {
	return containsFold(src, configFunction+"(") || containsFold(src, configFunction) && containsFold(src, setCall)
}

func containsFold(src []byte, lowerNeedle string) bool {
	for at := range len(src) - len(lowerNeedle) + 1 {
		if src[at]|asciiCaseBit == lowerNeedle[0] && bytes.EqualFold(src[at:at+len(lowerNeedle)], []byte(lowerNeedle)) {
			return true
		}
	}

	return false
}

const asciiCaseBit = 0x20

//nolint:ireturn,exhaustive // the compiler turns phpkit nodes into phpExpr nodes, and models only some kinds
package laravel

import (
	"errors"
	"fmt"
	"math/big"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/stubbedev/phpkit/ast"
	"github.com/stubbedev/phpkit/lexer"
	"github.com/stubbedev/phpkit/phpfile"
	"github.com/stubbedev/phpkit/token"
)

var (
	errPHPSyntax        = errors.New("syntax error")
	errConfigNoReturn   = errors.New("has no return statement")
	errConfigNotAnArray = errors.New("does not return an array")
)

type evalScope struct {
	root   string
	env    *environment
	vars   map[string]any
	opaque bool
}

func newScope(root string, env *environment) *evalScope {
	return &evalScope{root: root, env: env, vars: map[string]any{}, opaque: false}
}

func (s *evalScope) variable(name string) any {
	if value, set := s.vars[name]; set {
		return value
	}

	if s.opaque {
		return unresolved{}
	}

	return nil
}

func (s *evalScope) taint() {
	clear(s.vars)
	s.opaque = true
}

type phpExpr interface {
	eval(scope *evalScope) any
}

type phpStmt struct {
	expr   phpExpr
	opaque bool
}

type phpScript struct {
	stmts     []phpStmt
	ret       phpExpr
	mayReturn bool
}

func (script *phpScript) run(scope *evalScope) (any, bool) {
	for _, stmt := range script.stmts {
		if stmt.opaque {
			scope.taint()

			continue
		}

		stmt.expr.eval(scope)
	}

	switch {
	case script.ret != nil:
		return script.ret.eval(scope), true
	case script.mayReturn:
		return unresolved{}, true
	default:
		return nil, false
	}
}

func parsePHP(path string, src []byte, use func(*phpfile.File) error) error {
	var useErr error

	err := phpfile.Inspect(path, string(src), func(file *phpfile.File) {
		if errs := file.Tree.Errors; len(errs) > 0 {
			useErr = fmt.Errorf("%s: %w at offset %d: %s", path, errPHPSyntax, errs[0].Start, errs[0].Message)

			return
		}

		useErr = use(file)
	})
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}

	return useErr
}

func compileScript(path string, src []byte) (*phpScript, error) {
	var script *phpScript

	err := parsePHP(path, src, func(file *phpfile.File) error {
		script = compiler{file: file, path: path}.script()

		return nil
	})

	return script, err
}

type compiler struct {
	file *phpfile.File
	path string
}

func (c compiler) script() *phpScript {
	script := &phpScript{stmts: nil, ret: nil, mayReturn: false}

	for stmt := range c.file.Tree.Program().TopLevel() {
		switch stmt.Kind() {
		case ast.KindReturn:
			script.ret = c.exprOrNull(ast.Narrow[ast.Return](stmt).Value())

			return script
		case ast.KindExprStmt:
			expr := ast.Narrow[ast.ExprStmt](stmt).Expr()
			if expr.Kind() == ast.KindAssign {
				script.stmts = append(script.stmts, phpStmt{expr: c.expr(expr), opaque: false})

				continue
			}

			script.stmts = append(script.stmts, phpStmt{expr: nil, opaque: true})
		case ast.KindUse, ast.KindDeclare, ast.KindNop, ast.KindNamespace, ast.KindInlineHTML,
			ast.KindFunctionDecl, ast.KindClassDecl, ast.KindInterfaceDecl, ast.KindTraitDecl, ast.KindEnumDecl:
		default:
			script.stmts = append(script.stmts, phpStmt{expr: nil, opaque: true})
			script.mayReturn = script.mayReturn || containsReturn(stmt.Node())
		}
	}

	return script
}

func containsReturn(node ast.Node) bool {
	found := false

	ast.Walk(node, func(n ast.Node) bool {
		switch n.Kind() {
		case ast.KindReturn:
			found = true
		case ast.KindClosure, ast.KindArrowFunction, ast.KindFunctionDecl, ast.KindClassDecl:
			return false
		default:
		}

		return !found
	})

	return found
}

func (c compiler) exprOrNull(x ast.Expr) phpExpr {
	if x.IsNil() {
		return litExpr{value: nil}
	}

	return c.expr(x)
}

//nolint:cyclop // one arm per expression kind the evaluator models
func (c compiler) expr(node ast.Expr) phpExpr {
	switch node.Kind() {
	case ast.KindLiteral:
		return c.literal(ast.Narrow[ast.Literal](node))
	case ast.KindInterpolatedString:
		return c.interpolated(ast.Narrow[ast.InterpolatedString](node))
	case ast.KindMagicConst:
		return c.magic(ast.Narrow[ast.MagicConst](node))
	case ast.KindConstFetch:
		return c.constant(ast.Narrow[ast.ConstFetch](node))
	case ast.KindClassConstFetch:
		return c.classConstant(ast.Narrow[ast.ClassConstFetch](node))
	case ast.KindArray:
		return c.array(ast.Narrow[ast.Array](node))
	case ast.KindVariable:
		return varExpr{name: strings.Clone(c.file.Variable(ast.Narrow[ast.Variable](node)))}
	case ast.KindArrayDimFetch:
		fetch := ast.Narrow[ast.ArrayDimFetch](node)
		if fetch.Dim().IsNil() {
			return unresolvedExpr{}
		}

		return dimExpr{array: c.expr(fetch.Array()), dim: c.expr(fetch.Dim())}
	case ast.KindAssign:
		return c.assign(ast.Narrow[ast.Assign](node))
	case ast.KindBinary:
		return c.binary(ast.Narrow[ast.Binary](node))
	case ast.KindUnary:
		return c.unary(ast.Narrow[ast.Unary](node))
	case ast.KindCast:
		return c.cast(ast.Narrow[ast.Cast](node))
	case ast.KindTernary:
		return c.ternary(ast.Narrow[ast.Ternary](node))
	case ast.KindCall:
		return c.call(ast.Narrow[ast.Call](node))
	case ast.KindStaticCall:
		return c.staticCall(ast.Narrow[ast.StaticCall](node))
	case ast.KindMatch:
		return c.match(ast.Narrow[ast.Match](node))
	default:
		return unresolvedExpr{}
	}
}

func (c compiler) literal(lit ast.Literal) phpExpr {
	text := strings.ReplaceAll(lit.Span().Text(c.file.Src), "_", "")

	switch lit.Token() {
	case token.ConstantString:
		value, ok := ast.StringValue(lit.Expr(), c.file.Src)
		if !ok {
			return unresolvedExpr{}
		}

		return litExpr{value: strings.Clone(value)}
	case token.IntegerLiteral:
		return litExpr{value: phpIntegerLiteral(text)}
	case token.FloatLiteral:
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return unresolvedExpr{}
		}

		return litExpr{value: value}
	default:
		return unresolvedExpr{}
	}
}

func phpIntegerLiteral(text string) any {
	num, err := strconv.ParseInt(text, 0, 64)
	if err == nil {
		return num
	}

	whole, _ := new(big.Int).SetString(text, 0)
	value, _ := new(big.Float).SetInt(whole).Float64()

	return value
}

func (c compiler) interpolated(str ast.InterpolatedString) phpExpr {
	if str.Token() != token.DoubleQuote {
		return unresolvedExpr{}
	}

	parts := make([]phpExpr, 0, str.Parts().Len())

	for _, part := range str.Parts().All() {
		if part.Kind() != ast.KindStringPart {
			parts = append(parts, c.expr(part))

			continue
		}

		text, ok := lexer.Unquote(`"` + part.Span().Text(c.file.Src) + `"`)
		if !ok {
			return unresolvedExpr{}
		}

		parts = append(parts, litExpr{value: text})
	}

	return concatExpr{parts: parts}
}

func (c compiler) magic(magic ast.MagicConst) phpExpr {
	switch magic.Token() {
	case token.DirConst:
		return litExpr{value: filepath.Dir(c.path)}
	case token.FileConst:
		return litExpr{value: c.path}
	case token.NamespaceConst:
		return litExpr{value: strings.Clone(c.file.Names.Namespace(magic.Span().Start))}
	default:
		return unresolvedExpr{}
	}
}

func (c compiler) constant(fetch ast.ConstFetch) phpExpr {
	name := strings.TrimPrefix(fetch.Name().Span().Text(c.file.Src), `\`)
	if resolved, ok := c.file.Names.Lookup(fetch.Name().ID()); ok {
		name = resolved.Effective()
	}

	switch strings.ToLower(name) {
	case phpLitTrue:
		return litExpr{value: true}
	case phpLitFalse:
		return litExpr{value: false}
	case phpLitNull:
		return litExpr{value: nil}
	default:
	}

	if value, known := phpConstant(name); known {
		return litExpr{value: value}
	}

	return unresolvedExpr{}
}

func (c compiler) classConstant(fetch ast.ClassConstFetch) phpExpr {
	if !c.file.Is(fetch.Name(), token.TextClass) {
		return unresolvedExpr{}
	}

	class := c.file.ClassName(fetch.Class())
	if class == "" || isRelativeClass(class) {
		return unresolvedExpr{}
	}

	return litExpr{value: strings.Clone(class)}
}

func isRelativeClass(class string) bool {
	return strings.EqualFold(class, token.TextSelf) || strings.EqualFold(class, token.TextStatic) ||
		strings.EqualFold(class, token.TextParent)
}

func (c compiler) array(arr ast.Array) phpExpr {
	items := make([]arrayItemExpr, 0, arr.Items().Len())

	for _, item := range arr.Items().All() {
		if item.IsNil() {
			continue
		}

		if item.ByRef() {
			return unresolvedExpr{}
		}

		compiled := arrayItemExpr{key: nil, value: c.expr(item.Value()), spread: item.Unpack()}
		if !item.Key().IsNil() {
			compiled.key = c.expr(item.Key())
		}

		items = append(items, compiled)
	}

	return arrayExpr{items: items}
}

func (c compiler) assign(assign ast.Assign) phpExpr {
	name, isVar := c.assignedVariable(assign.Target())
	if !isVar {
		return taintExpr{}
	}

	if assign.Op() != token.Equals || assign.ByRef() || assign.Target().Kind() != ast.KindVariable {
		return assignExpr{name: name, value: unresolvedExpr{}}
	}

	return assignExpr{name: name, value: c.expr(assign.Value())}
}

func (c compiler) assignedVariable(target ast.Expr) (string, bool) {
	switch target.Kind() {
	case ast.KindVariable:
		return strings.Clone(c.file.Variable(ast.Narrow[ast.Variable](target))), true
	case ast.KindArrayDimFetch:
		return c.assignedVariable(ast.Narrow[ast.ArrayDimFetch](target).Array())
	default:
		return "", false
	}
}

func (c compiler) binary(bin ast.Binary) phpExpr {
	left, right := c.expr(bin.Left()), c.expr(bin.Right())
	operator := bin.Op()

	if logic, isLogic := phpLogicOps[operator]; isLogic {
		return logicExpr{op: logic, left: left, right: right}
	}

	if eager, known := phpBinaryOps[operator]; known {
		return binaryExpr{op: eager, left: left, right: right}
	}

	switch operator {
	case token.Dot:
		return concatExpr{parts: []phpExpr{left, right}}
	case token.Coalesce:
		return coalesceExpr{left: left, right: right}
	default:
		return unresolvedExpr{}
	}
}

func (c compiler) unary(unary ast.Unary) phpExpr {
	operand := c.expr(unary.Operand())
	if unary.Op() == token.At {
		return operand
	}

	apply, known := phpUnaryOps[unary.Op()]
	if !known {
		return unresolvedExpr{}
	}

	return unaryExpr{op: apply, operand: operand}
}

func (c compiler) cast(cast ast.Cast) phpExpr {
	convert, known := phpCasts[cast.Token()]
	if !known {
		return unresolvedExpr{}
	}

	return unaryExpr{op: convert, operand: c.expr(cast.Operand())}
}

func (c compiler) ternary(tern ast.Ternary) phpExpr {
	compiled := ternaryExpr{cond: c.expr(tern.Cond()), then: nil, otherwise: c.expr(tern.Else())}
	if !tern.Then().IsNil() {
		compiled.then = c.expr(tern.Then())
	}

	return compiled
}

func (c compiler) args(list ast.ArgList) ([]phpExpr, bool) {
	args := make([]phpExpr, 0, list.Args().Len())

	for _, arg := range list.Args().All() {
		if !arg.Name().IsNil() || arg.Unpack() || arg.Placeholder() {
			return nil, false
		}

		args = append(args, c.expr(arg.Value()))
	}

	return args, !list.RestPlaceholder()
}

func (c compiler) call(call ast.Call) phpExpr {
	fetch, named := ast.As[ast.ConstFetch](call.Callee())
	if !named {
		return unresolvedExpr{}
	}

	args, plain := c.args(call.Args())
	if !plain {
		return unresolvedExpr{}
	}

	name := c.file.Function(fetch)
	if name == envFunction {
		return envExpr{args: args}
	}

	fn, known := phpFunctions()[name]
	if !known || !fn.accepts(len(args)) {
		return unresolvedExpr{}
	}

	return callExpr{fn: fn, args: args}
}

func (c compiler) staticCall(call ast.StaticCall) phpExpr {
	args, plain := c.args(call.Args())
	if !plain {
		return unresolvedExpr{}
	}

	method := strings.ToLower(c.file.ClassName(call.Class()) + staticCallSep + c.file.Identifier(call.Name()))

	fn, known := phpStaticMethods()[method]
	if !known || !fn.accepts(len(args)) {
		return unresolvedExpr{}
	}

	return callExpr{fn: fn, args: args}
}

func (c compiler) match(match ast.Match) phpExpr {
	arms := make([]matchArmExpr, 0, match.Arms().Len())

	for _, arm := range match.Arms().All() {
		conds := make([]phpExpr, 0, arm.Conds().Len())
		for _, cond := range arm.Conds().All() {
			conds = append(conds, c.expr(cond))
		}

		arms = append(arms, matchArmExpr{conds: conds, body: c.expr(arm.Body())})
	}

	return matchExpr{subject: c.expr(match.Subject()), arms: arms}
}

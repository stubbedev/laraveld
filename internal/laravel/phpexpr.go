package laravel

import (
	"strings"
)

type litExpr struct{ value any }

func (e litExpr) eval(*evalScope) any { return e.value }

type unresolvedExpr struct{}

func (unresolvedExpr) eval(*evalScope) any { return unresolved{} }

type taintExpr struct{}

func (taintExpr) eval(scope *evalScope) any {
	scope.taint()

	return unresolved{}
}

type varExpr struct{ name string }

func (e varExpr) eval(scope *evalScope) any { return scope.variable(e.name) }

type assignExpr struct {
	name  string
	value phpExpr
}

func (e assignExpr) eval(scope *evalScope) any {
	value := e.value.eval(scope)
	scope.vars[e.name] = value

	return value
}

type dimExpr struct {
	array phpExpr
	dim   phpExpr
}

func (e dimExpr) eval(scope *evalScope) any {
	switch container := e.array.eval(scope).(type) {
	case nil:
		return nil
	case *phpArray:
		key, isKey := keyOf(e.dim.eval(scope))
		if !isKey {
			return unresolved{}
		}

		value, _ := container.lookup(key)

		return value
	default:
		return unresolved{}
	}
}

type arrayItemExpr struct {
	key    phpExpr
	value  phpExpr
	spread bool
}

type arrayExpr struct{ items []arrayItemExpr }

func (e arrayExpr) eval(scope *evalScope) any {
	out := newList()

	for _, item := range e.items {
		value := item.value.eval(scope)

		switch {
		case item.spread:
			out.spread(value)
		case item.key != nil:
			out.setEvaluated(item.key.eval(scope), value)
		default:
			out.push(value)
		}
	}

	return out
}

func (arr *phpArray) setEvaluated(rawKey, value any) {
	if !isResolved(rawKey) {
		arr.pushUnknown(value)

		return
	}

	key, isKey := keyOf(rawKey)
	if !isKey {
		arr.partial = true

		return
	}

	arr.set(key, value)
}

func (arr *phpArray) spread(value any) {
	from, isArr := value.(*phpArray)
	if !isArr {
		arr.partial = true

		return
	}

	arr.partial = arr.partial || from.partial

	for _, entry := range from.entries {
		switch {
		case !entry.known || !arr.certain():
			arr.pushUnknown(entry.value)
		case entry.key.isInt:
			arr.push(entry.value)
		default:
			arr.set(entry.key, entry.value)
		}
	}
}

type concatExpr struct{ parts []phpExpr }

func (e concatExpr) eval(scope *evalScope) any {
	var out strings.Builder

	for _, part := range e.parts {
		value := part.eval(scope)
		if !isResolved(value) {
			return unresolved{}
		}

		out.WriteString(PHPString(value))
	}

	return out.String()
}

type coalesceExpr struct{ left, right phpExpr }

func (e coalesceExpr) eval(scope *evalScope) any {
	left := e.left.eval(scope)
	if left != nil {
		return left
	}

	return e.right.eval(scope)
}

type ternaryExpr struct {
	cond      phpExpr
	then      phpExpr
	otherwise phpExpr
}

func (e ternaryExpr) eval(scope *evalScope) any {
	cond := e.cond.eval(scope)
	then := func() any {
		if e.then == nil {
			return cond
		}

		return e.then.eval(scope)
	}

	truth, known := truthy(cond).(bool)
	if known && truth {
		return then()
	}

	if known {
		return e.otherwise.eval(scope)
	}

	whenTrue, whenFalse := then(), e.otherwise.eval(scope)
	if same, sure := identical(whenTrue, whenFalse).(bool); sure && same {
		return whenTrue
	}

	return unresolved{}
}

type matchArmExpr struct {
	conds []phpExpr
	body  phpExpr
}

type matchExpr struct {
	subject phpExpr
	arms    []matchArmExpr
}

func (e matchExpr) eval(scope *evalScope) any {
	subject := e.subject.eval(scope)

	var fallback phpExpr

	for _, arm := range e.arms {
		if len(arm.conds) == 0 {
			fallback = arm.body

			continue
		}

		for _, cond := range arm.conds {
			same, known := identical(subject, cond.eval(scope)).(bool)
			if !known {
				return unresolved{}
			}

			if same {
				return arm.body.eval(scope)
			}
		}
	}

	if fallback == nil {
		return unresolved{}
	}

	return fallback.eval(scope)
}

type envExpr struct{ args []phpExpr }

func (e envExpr) eval(scope *evalScope) any {
	if len(e.args) == 0 || scope.env == nil {
		return unresolved{}
	}

	key := e.args[0].eval(scope)
	if !isScalar(key) {
		return unresolved{}
	}

	if value, found := lookupEnv(*scope.env, PHPString(key)); found {
		return value
	}

	if len(e.args) > 1 {
		return e.args[1].eval(scope)
	}

	return nil
}

type callExpr struct {
	fn   phpFunction
	args []phpExpr
}

func (e callExpr) eval(scope *evalScope) any {
	args := make([]any, len(e.args))

	for i, arg := range e.args {
		args[i] = arg.eval(scope)
		if !isResolved(args[i]) {
			return unresolved{}
		}
	}

	return e.fn.call(scope, args)
}

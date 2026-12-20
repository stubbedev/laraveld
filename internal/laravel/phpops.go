package laravel

import (
	"math"
	"strings"

	"github.com/stubbedev/phpkit/token"
)

type logicOp int

const (
	logicAnd logicOp = iota
	logicOr
	logicXor
)

func (op logicOp) decidedBy(operand bool) bool {
	return (op == logicAnd && !operand) || (op == logicOr && operand)
}

type logicExpr struct {
	op          logicOp
	left, right phpExpr
}

func (e logicExpr) eval(scope *evalScope) any {
	left, leftKnown := truthy(e.left.eval(scope)).(bool)
	if leftKnown && e.op.decidedBy(left) {
		return left
	}

	right, rightKnown := truthy(e.right.eval(scope)).(bool)

	switch {
	case !rightKnown:
		return unresolved{}
	case e.op.decidedBy(right):
		return right
	case !leftKnown:
		return unresolved{}
	case e.op == logicXor:
		return left != right
	default:
		return left
	}
}

type binaryExpr struct {
	op          func(left, right any) any
	left, right phpExpr
}

func (e binaryExpr) eval(scope *evalScope) any { return e.op(e.left.eval(scope), e.right.eval(scope)) }

type unaryExpr struct {
	op      func(operand any) any
	operand phpExpr
}

func (e unaryExpr) eval(scope *evalScope) any { return e.op(e.operand.eval(scope)) }

//nolint:gochecknoglobals // the logical operators the evaluator models
var phpLogicOps = map[token.Kind]logicOp{
	token.BooleanAnd: logicAnd, token.And: logicAnd,
	token.BooleanOr: logicOr, token.Or: logicOr,
	token.Xor: logicXor,
}

//nolint:gochecknoglobals // the eagerly evaluated binary operators the evaluator models
var phpBinaryOps = map[token.Kind]func(left, right any) any{
	token.IsIdentical:      knownResult(identical, true),
	token.IsNotIdentical:   knownResult(identical, false),
	token.IsEqual:          knownResult(looseEqual, true),
	token.IsNotEqual:       knownResult(looseEqual, false),
	token.LessThan:         ordered(func(order int) bool { return order < 0 }),
	token.GreaterThan:      ordered(func(order int) bool { return order > 0 }),
	token.IsSmallerOrEqual: ordered(func(order int) bool { return order <= 0 }),
	token.IsGreaterOrEqual: ordered(func(order int) bool { return order >= 0 }),
	token.Plus:             phpAdd,
	token.Minus:            phpSubtract,
	token.Asterisk:         phpMultiply,
	token.Slash:            phpDivide,
	token.Percent: integerOp(func(left, right int64) any {
		if right == 0 {
			return unresolved{}
		}

		return left % right
	}),
	token.BitwiseOr:                         integerOp(func(left, right int64) any { return left | right }),
	token.AmpersandNotFollowedByVarOrVararg: integerOp(func(left, right int64) any { return left & right }),
	token.AmpersandFollowedByVarOrVararg:    integerOp(func(left, right int64) any { return left & right }),
	token.BitwiseXor:                        integerOp(func(left, right int64) any { return left ^ right }),
}

//nolint:gochecknoglobals // the unary operators the evaluator models
var phpUnaryOps = map[token.Kind]func(operand any) any{
	token.Bang: func(operand any) any {
		if truth, known := truthy(operand).(bool); known {
			return !truth
		}

		return unresolved{}
	},
	token.Minus: func(operand any) any { return phpMultiply(int64(-1), operand) },
	token.Plus: func(operand any) any {
		num, numeric := arithmeticOperand(operand)
		if !numeric {
			return unresolved{}
		}

		return num
	},
	token.Tilde: func(operand any) any {
		num, isInt := operand.(int64)
		if !isInt {
			return unresolved{}
		}

		return ^num
	},
}

//nolint:gochecknoglobals // the casts the evaluator models
var phpCasts = map[token.Kind]func(operand any) any{
	token.StringCast: scalarCast(PHPString),
	token.IntCast:    scalarCast(phpInt),
	token.FloatCast:  scalarCast(phpFloat),
	token.BoolCast:   truthy,
	token.ArrayCast: func(operand any) any {
		switch typed := operand.(type) {
		case unresolved:
			return unresolved{}
		case nil:
			return newList()
		case *phpArray:
			return typed
		default:
			return newList(typed)
		}
	},
}

func scalarCast[T any](convert func(any) T) func(any) any {
	return func(operand any) any {
		if !isScalar(operand) {
			return unresolved{}
		}

		return convert(operand)
	}
}

func knownResult(test func(left, right any) any, want bool) func(left, right any) any {
	return func(left, right any) any {
		result, known := test(left, right).(bool)
		if !known {
			return unresolved{}
		}

		return result == want
	}
}

func ordered(accept func(order int) bool) func(left, right any) any {
	return func(left, right any) any {
		order, known := looseCompare(left, right)
		if !known {
			return unresolved{}
		}

		return accept(order)
	}
}

func isScalar(value any) bool {
	switch value.(type) {
	case nil, bool, int64, float64, string:
		return true
	default:
		return false
	}
}

func arithmeticOperand(value any) (any, bool) {
	if !isScalar(value) {
		return nil, false
	}

	if text, isString := value.(string); isString &&
		leadingNumber.FindString(strings.TrimLeft(text, phpSpaceChars)) == "" {
		return nil, false
	}

	return phpNumber(value), true
}

func numeric(
	left, right any, intOp func(left, right int64) (int64, bool), floatOp func(left, right float64) float64,
) any {
	leftNum, leftNumeric := arithmeticOperand(left)
	rightNum, rightNumeric := arithmeticOperand(right)

	if !leftNumeric || !rightNumeric {
		return unresolved{}
	}

	leftInt, leftIsInt := leftNum.(int64)
	rightInt, rightIsInt := rightNum.(int64)

	if leftIsInt && rightIsInt {
		if result, exact := intOp(leftInt, rightInt); exact {
			return result
		}
	}

	return floatOp(phpFloat(leftNum), phpFloat(rightNum))
}

func integerOp(apply func(left, right int64) any) func(left, right any) any {
	return func(left, right any) any {
		_, leftIsString := left.(string)
		_, rightIsString := right.(string)

		leftNum, leftNumeric := arithmeticOperand(left)
		rightNum, rightNumeric := arithmeticOperand(right)

		if !leftNumeric || !rightNumeric || (leftIsString && rightIsString) {
			return unresolved{}
		}

		return apply(phpInt(leftNum), phpInt(rightNum))
	}
}

func phpAdd(left, right any) any { return numeric(left, right, addInt, addFloat) }

func phpSubtract(left, right any) any { return numeric(left, right, subtractInt, subtractFloat) }

func phpMultiply(left, right any) any { return numeric(left, right, multiplyInt, multiplyFloat) }

func phpDivide(left, right any) any {
	if divisor, isNumber := arithmeticOperand(right); isNumber && phpFloat(divisor) == 0 {
		return unresolved{}
	}

	return numeric(left, right, divideInt, divideFloat)
}

func addInt(left, right int64) (int64, bool) {
	sum := left + right

	return sum, (sum > left) == (right > 0)
}

func subtractInt(left, right int64) (int64, bool) {
	diff := left - right

	return diff, (diff < left) == (right > 0)
}

func multiplyInt(left, right int64) (int64, bool) {
	if left == 0 || right == 0 {
		return 0, true
	}

	product := left * right
	negatesMin := (left == -1 && right == math.MinInt64) || (right == -1 && left == math.MinInt64)

	return product, product/right == left && !negatesMin
}

func divideInt(left, right int64) (int64, bool) {
	if left == math.MinInt64 && right == -1 {
		return 0, false
	}

	return left / right, left%right == 0
}

func addFloat(left, right float64) float64 { return left + right }

func subtractFloat(left, right float64) float64 { return left - right }

func multiplyFloat(left, right float64) float64 { return left * right }

func divideFloat(left, right float64) float64 { return left / right }

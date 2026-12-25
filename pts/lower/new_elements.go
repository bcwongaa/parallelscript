package lower

import (
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/pts/ir"
)

// Which arrays may be copied into an array of another element type, elements and all: only
// those that make their elements too, since a write to a copy of an element that something
// else holds would be lost (D-246, H19c review 10).

// makesElements reports whether node, which makes a new array (isNewArray), also makes what
// a copy of its elements as values of type elem copies: `rows.map((r) => ({ id: r.id }))`,
// but not `rows.filter(…)`, whose elements rows still holds.
func (l *lowerer) makesElements(node *ast.Node, elem ir.Type) bool {
	node = skipParensAndSatisfies(node)
	makes := func(value *ast.Node) bool { return l.makesElements(value, elem) }
	switch node.Kind {
	case ast.KindArrayLiteralExpression:
		return !slices.ContainsFunc(node.AsArrayLiteralExpression().Elements.Nodes, func(element *ast.Node) bool {
			if element.Kind == ast.KindSpreadElement {
				return !makes(element.Expression())
			}
			return !l.makesValue(element, elem)
		})
	case ast.KindCallExpression:
		callee := ast.SkipParentheses(node.Expression())
		owner, method, _ := strings.Cut(l.libMemberName(callee), ".") // `rows?.map(…)` too
		isMethod := owner == "Array" || owner == "ReadonlyArray"
		switch arguments := node.Arguments(); {
		case isMethod && method == "map" && len(arguments) > 0:
			return l.mapsToMade(arguments[0], elem)
		case owner == "ArrayConstructor" && method == "from" && len(arguments) > 1:
			return l.mapsToMade(arguments[1], elem)
		case isMethod && sameElementsMethods[method] && !takesCallback(method, arguments) && l.checker.GetNonNullableType(l.typeAt(node)) == l.checker.GetNonNullableType(l.typeAt(callee.Expression())):
			return makes(callee.Expression())
		}
	case ast.KindIdentifier:
		if initializer := l.constMadeIn(node, nil); initializer != nil {
			return makes(initializer)
		}
	}
	operands := resultOperands(node)
	return len(operands) > 0 && !slices.ContainsFunc(operands, func(operand *ast.Node) bool {
		return !isNullishLiteral(operand) && !makes(operand)
	})
}

// takesCallback reports whether a call of a method of sameElementsMethods with arguments
// gives the elements to a function, which may keep them (`filter((c) => seen.add(c))`).
func takesCallback(method string, arguments []*ast.Node) bool {
	return method != "slice" && len(arguments) > 0
}

// mapsToMade is makesElements for an array of the values that mapper returns.
func (l *lowerer) mapsToMade(mapper *ast.Node, elem ir.Type) bool {
	mapper = ast.SkipParentheses(mapper)
	return ast.IsFunctionExpressionOrArrowFunction(mapper) && ast.GetFunctionFlags(mapper) == ast.FunctionFlagsNormal &&
		l.keepsReturnedValues(mapper, func(value *ast.Node) bool { return l.makesValue(value, elem) })
}

// makesValue reports whether node makes what a copy of its value as one of type to copies: a
// value that goes there as it is, or a literal whose parts are such values.
func (l *lowerer) makesValue(node *ast.Node, to ir.Type) bool {
	node = skipParensAndSatisfies(node)
	if t := l.irTypeOrNone(l.typeAt(node), node); t != nil && takenAsItIs(t, to) {
		return true
	}
	switch node.Kind {
	case ast.KindArrayLiteralExpression, ast.KindCallExpression:
		elem := elementOf(to)
		return elem != nil && l.makesElements(node, elem)
	case ast.KindObjectLiteralExpression:
		return !slices.ContainsFunc(node.AsObjectLiteralExpression().Properties.Nodes, func(property *ast.Node) bool {
			switch property.Kind {
			case ast.KindPropertyAssignment:
				return !l.makesProperty(property, property.Initializer(), to)
			case ast.KindShorthandPropertyAssignment:
				return !l.makesProperty(property, property.Name(), to)
			case ast.KindSpreadAssignment:
				return !l.spreadsAsItIs(property.Expression(), to)
			}
			return true // a method, whose `this` the copy would change, or an accessor
		})
	}
	operands := resultOperands(node)
	return len(operands) > 0 && !slices.ContainsFunc(operands, func(operand *ast.Node) bool { return !l.makesValue(operand, to) })
}

// makesProperty is makesValue for value, that of property in an object literal, as what each
// object type of to declares for it.
func (l *lowerer) makesProperty(property *ast.Node, value *ast.Node, to ir.Type) bool {
	return property.Name().Kind != ast.KindComputedPropertyName && !slices.ContainsFunc(membersOf(to), func(m ir.Type) bool {
		t := entryType(m, property.Name().Text())
		return t != nil && !l.makesValue(value, t)
	})
}

// spreadsAsItIs reports whether each property that node, an object spread into a literal,
// declares goes as it is where the object types of to declare it.
func (l *lowerer) spreadsAsItIs(node *ast.Node, to ir.Type) bool {
	from := l.irTypeOrNone(l.typeAt(node), node)
	return from != nil && !slices.ContainsFunc(membersOf(from), func(source ir.Type) bool {
		return !isNullish(source) && slices.ContainsFunc(membersOf(to), func(m ir.Type) bool { return !spreadsInto(source, m) })
	})
}

// spreadsInto reports whether each property that a source, the type of a spread object,
// declares goes as it is into an object of type to, where that declares it.
func spreadsInto(source, to ir.Type) bool {
	record, isRecord := to.(*ir.MapType)
	names, ok := objectProperties(to)
	if own, fromRecord := source.(*ir.MapType); fromRecord { // any key may be there
		return isRecord && takenAsItIs(own.Value, record.Value) ||
			ok && !slices.ContainsFunc(names, func(name string) bool { return !takenAsItIs(own.Value, propertyType(to, name)) })
	}
	if isRecord {
		names, ok = objectProperties(source)
	}
	return ok && isObject(source) && !slices.ContainsFunc(names, func(name string) bool {
		own := propertyType(source, name)
		return own != nil && !takenAsItIs(own, entryType(to, name))
	})
}

// entryType is the type that t, an object type or a Record, declares its property name as, or nil.
func entryType(t ir.Type, name string) ir.Type {
	if record, ok := t.(*ir.MapType); ok {
		return record.Value
	}
	return propertyType(t, name)
}

// membersOf is the members of t, a union, or t itself.
func membersOf(t ir.Type) []ir.Type {
	if u, ok := t.(*ir.Union); ok {
		return u.Members
	}
	return []ir.Type{t}
}

// elementOf is the element type of t, an array or a union that holds one; nil if it is neither.
func elementOf(t ir.Type) ir.Type {
	for _, m := range membersOf(t) {
		if array, ok := m.(*ir.Array); ok {
			return array.Elem
		}
	}
	return nil
}

// resultOperands is the operands of node, an operator or a conditional, whose values it may
// give; nil for other expressions. A `&&` gives its left only where that is no object.
func resultOperands(node *ast.Node) []*ast.Node {
	switch node.Kind {
	case ast.KindConditionalExpression:
		return []*ast.Node{node.AsConditionalExpression().WhenTrue, node.AsConditionalExpression().WhenFalse}
	case ast.KindBinaryExpression:
		switch binary := node.AsBinaryExpression(); binary.OperatorToken.Kind {
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			return []*ast.Node{binary.Left, binary.Right}
		case ast.KindAmpersandAmpersandToken, ast.KindCommaToken:
			return []*ast.Node{binary.Right}
		}
	}
	return nil
}

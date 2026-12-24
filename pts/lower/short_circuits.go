package lower

import (
	"fmt"
	"slices"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/pts/ir"
)

// The values of `a && b`, `a || b` and `a ?? b` (H19c, D-246). `a && b` is a where a is
// falsy, and a may be a falsy value tsc doesn't know of: a loose local's or a match
// group's undefined (D-090, D-133), or what a narrowed property holds since a call changed
// it (D-140). tsc's type for the whole leaves it out, so:
//   - where the value goes somewhere that takes it (takesFalsy), it goes there as it is, as
//     in JS, and the operator's result, and that of the operators around it, is a union
//     that holds it;
//   - a local with no undefined in its type that it is written to is a loose local, which
//     holds it (writesShortCircuit);
//   - where a boolean is required it is false, which is as falsy (missingAsFalse);
//   - anywhere else it throws the TypeError that using it as its type does.

// unionLogical lowers `x || y` and `x && y` where an operand is a union, or where the
// result is one: x is kept in a temporary, tested for truth, and the branch taken becomes
// the result's type (`name || "anonymous"` is a string: a truthy name isn't null).
func (l *lowerer) unionLogical(node *ast.Node, op ir.LogicalOp, x ir.Expr, y ir.Expr, right *ast.Node) ir.Expr {
	result := l.irType(l.typeAt(node), node)
	if result == nil {
		return nil
	}
	if n := l.numericType(node); n != nil && ir.IsNumeric(result) {
		result = n // an integer type stays one: `box.v || (0 as i32)`; `count || 1.5` is a number
	}
	if op == ir.And && y.Type() == ir.Void {
		y = &ir.Sequence{X: y, Y: &ir.UndefinedConst{}}
		if result == ir.Void {
			result = ir.Undefined
		}
	}
	return l.unionLogicalAs(node, op, x, y, result, right)
}

// unionLogicalAs is unionLogical with a result of the type tsc gives node, widened by the
// falsy values an operand may hold and node's place takes.
func (l *lowerer) unionLogicalAs(node *ast.Node, op ir.LogicalOp, x ir.Expr, y ir.Expr, result ir.Type, right *ast.Node) ir.Expr {
	if op == ir.And {
		result = l.withFalsyOf(result, x.Type(), node)
	}
	result = l.withFalsyOf(result, y.Type(), node)
	if y = l.convert(y, result, right); y == nil {
		return nil
	}
	if t := x.Type(); t == ir.Null || t == ir.Undefined {
		if op == ir.Or {
			return discard(x, y) // never truthy
		}
		return l.convert(x, result, node)
	}
	tmp := l.newLocal("value", x.Type())
	ref := &ir.LocalRef{Local: tmp}
	kept := l.keptOperand(op == ir.And, ref, result, node.AsBinaryExpression().Left)
	if kept == nil {
		return nil
	}
	then, otherwise := y, kept
	if op == ir.Or {
		then, otherwise = kept, y
	}
	return &ir.Bind{Local: tmp, Value: x, In: &ir.Conditional{Cond: truthOf(ref), Then: then, Else: otherwise}}
}

// withFalsyOf is result, the type of node's value, with the falsy values that operand, the
// type of a part of node whose value may be node's, holds and result leaves out, where
// node's place takes them.
func (l *lowerer) withFalsyOf(result ir.Type, operand ir.Type, node *ast.Node) ir.Type {
	var falsy []ir.Type
	switch u, ok := operand.(*ir.Union); {
	case result == ir.Value:
		return result
	case ok:
		falsy = slices.DeleteFunc(slices.Clone(u.Members), neverFalsy)
	case operand == ir.Value && l.takesFalsy(node, ir.Value):
		return ir.Value
	case operand == ir.Value: // a keyed element that tsc narrowed: what a typed place takes
		falsy = []ir.Type{ir.Undefined, ir.Null, ir.Bool, ir.Number, ir.String}
	}
	return l.withTaken(result, falsy, node)
}

// withTaken is result, the type of node's value, with those of falsy, types of falsy
// values, that it leaves out and node's place takes. A number converts to the number type
// that result holds (`count ?? 1.5` for an i32 count).
func (l *lowerer) withTaken(result ir.Type, falsy []ir.Type, node *ast.Node) ir.Type {
	holdsNumber := ir.IsNumeric(result) || numericMember(result) != nil
	return l.unionWith(result, slices.DeleteFunc(falsy, func(m ir.Type) bool {
		return holdsMember(result, m) || holdsNumber && ir.IsNumeric(m) || !l.takesFalsy(node, m)
	}))
}

// takesFalsy reports whether the place node's value goes to takes m, a falsy value that
// tsc's type for node leaves out: the value isn't used or only tested for truth; the place
// holds m (an optional property, a `T | undefined` result, `any`); an operator that takes
// any value reads it (an equality, a comparison, arithmetic, `typeof`, a template, `throw`, `?.`,
// the left of `||` and `??`); or it is the value of an operator, a conditional or a comma
// expression whose own place takes m.
func (l *lowerer) takesFalsy(node *ast.Node, m ir.Type) bool {
	if l.isDiscarded(node) || l.isTruthTested(node) {
		return true
	}
	node = valueConsumer(node)
	parent := node.Parent
	if parent == nil {
		return false
	}
	switch parent.Kind {
	case ast.KindBinaryExpression:
		binary := parent.AsBinaryExpression()
		switch operator := binary.OperatorToken.Kind; {
		case operator == ast.KindBarBarToken || operator == ast.KindQuestionQuestionToken:
			return binary.Left == node || l.takesFalsy(parent, m)
		case operator == ast.KindAmpersandAmpersandToken:
			return l.takesFalsy(parent, m)
		case operator == ast.KindEqualsToken:
			if binary.Right != node {
				return false
			}
			if m == ir.Undefined && l.isLooseIdentifier(binary.Left) || l.keepsFalsy(binary.Left, m) {
				return true
			}
		case !ast.IsAssignmentOperator(operator):
			return l.operatorTakesFalsy(parent, node)
		case operator == ast.KindPlusEqualsToken && l.hasTypeFlags(parent, checker.TypeFlagsStringLike):
			return binary.Right == node // `s += user && user.name` appends "undefined"
		case operator != ast.KindBarBarEqualsToken && operator != ast.KindQuestionQuestionEqualsToken && operator != ast.KindAmpersandAmpersandEqualsToken:
			return l.takesNaN(parent) // `n += 2` too, for the undefined n holds
		}
	case ast.KindVariableDeclaration:
		if name := parent.Name(); name.Kind == ast.KindIdentifier && parent.Initializer() == node {
			if m == ir.Undefined && l.isLooseIdentifier(name) || l.keepsFalsy(name, m) {
				return true
			}
			t := l.irTypeOrNone(l.typeAt(name), name) // also inferred: `const t = flag ? s && 4 : undefined`
			return t != nil && holdsMember(t, m)
		}
	case ast.KindPrefixUnaryExpression, ast.KindPostfixUnaryExpression:
		return l.numericType(parent) == nil || !ir.IsInteger(l.numericType(parent)) // `-n`, `n++`: NaN
	case ast.KindConditionalExpression:
		return l.takesFalsy(parent, m) // a conditional's branch: its condition is tested for truth
	case ast.KindAsExpression:
		t := l.irTypeOrNone(l.typeAt(parent), parent)
		return t != nil && holdsMember(t, m)
	case ast.KindTemplateSpan, ast.KindTypeOfExpression, ast.KindSwitchStatement, ast.KindCaseClause, ast.KindAwaitExpression, ast.KindThrowStatement:
		return true
	case ast.KindSpreadAssignment, ast.KindSpreadElement:
		return false // spread as its type, whatever the literal goes to
	case ast.KindReturnStatement, ast.KindArrowFunction:
		if l.function.Result == ir.Void {
			return true // evaluated for its effects
		}
		if l.function.Async {
			return l.promiseTakes(ast.GetContainingFunction(node), m)
		}
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression, ast.KindCallExpression:
		if parent.Expression() == node {
			return parent.QuestionDotToken() != nil && isNullish(m) // a kept 0 would be read as the object
		}
	}
	if isPlaceValue(node) {
		if t := l.placeType(node); t != nil {
			return holdsMember(t, m)
		}
		if parent.Kind == ast.KindArrayLiteralExpression || parent.Kind == ast.KindPropertyAssignment {
			return false // a literal made as its own type, whatever it goes to
		}
	}
	return l.takesEveryValue(node)
}

// promiseTakes reports whether the promise that fn, an async function, returns may resolve
// to m: its type, or that of its context where it leaves its result to tsc to infer, holds m
// (`const f: () => Promise<string | undefined> = async () => user && user.name`).
func (l *lowerer) promiseTakes(fn *ast.Node, m ir.Type) bool {
	result := l.resultOfContext(fn)
	if result == nil {
		result = l.instantiate(l.checker.GetReturnTypeOfSignature(l.checker.GetSignatureFromDeclaration(fn)))
	}
	for _, t := range result.Distributed() { // `Promise<string | undefined> | string` too
		if t.ObjectFlags()&checker.ObjectFlagsReference == 0 {
			continue
		}
		if arguments := l.checker.GetTypeArguments(t); len(arguments) == 1 {
			resolved := l.irTypeOrNone(arguments[0], fn)
			return resolved != nil && holdsMember(resolved, m)
		}
	}
	return false
}

// resultOfContext is the result that the context of fn, a function expression or an object
// literal's method without a result type, declares; nil if none does.
func (l *lowerer) resultOfContext(fn *ast.Node) *checker.Type {
	if fn.Type() != nil {
		return nil
	}
	var contextual *checker.Type
	switch {
	case fn.Kind == ast.KindArrowFunction || fn.Kind == ast.KindFunctionExpression:
		contextual = l.contextualType(fn)
	case fn.Kind == ast.KindMethodDeclaration && fn.Parent.Kind == ast.KindObjectLiteralExpression:
		if literal := l.contextualType(fn.Parent); literal != nil {
			if method := l.checker.GetPropertyOfType(l.checker.GetNonNullableType(literal), fn.Symbol().Name); method != nil {
				contextual = l.typeOfSymbol(method)
			}
		}
	}
	if contextual == nil {
		return nil
	}
	signatures := l.checker.GetSignaturesOfType(l.functionMember(contextual), checker.SignatureKindCall)
	if len(signatures) != 1 || len(signatures[0].TypeParameters()) > 0 {
		return nil
	}
	return l.instantiate(l.checker.GetReturnTypeOfSignature(signatures[0]))
}

// functionMember is the one member of contextual, a function's contextual type, that has a
// call signature (`((i: number) => string) | string`, an optional parameter's), or
// contextual itself.
func (l *lowerer) functionMember(contextual *checker.Type) *checker.Type {
	var found *checker.Type
	for _, t := range contextual.Distributed() {
		if len(l.checker.GetSignaturesOfType(t, checker.SignatureKindCall)) == 0 {
			continue
		}
		if found != nil {
			return contextual
		}
		found = t
	}
	if found == nil {
		return contextual
	}
	return found
}

// operatorTakesFalsy reports whether operator, a binary expression that isn't an
// assignment, a logical operator or a comma, takes any falsy value as its operand, giving
// what JS gives: an equality or a comparison, arithmetic on numbers (undefined is NaN), a
// `+` that makes a string of whatever it is, and what `instanceof` tests.
func (l *lowerer) operatorTakesFalsy(operator *ast.Node, operand *ast.Node) bool {
	binary := operator.AsBinaryExpression()
	switch kind := binary.OperatorToken.Kind; kind {
	case ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken, ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken:
		return true
	case ast.KindInstanceOfKeyword:
		return binary.Left == operand
	case ast.KindInKeyword:
		return false
	case ast.KindPlusToken:
		if l.hasTypeFlags(operator, checker.TypeFlagsStringLike) {
			other := binary.Right
			if other == operand {
				other = binary.Left
			}
			return l.mayBeMissing(other) || l.concatenatesWithUndefined(other)
		}
	}
	return l.takesNaN(operator)
}

// takesNaN reports whether operator, on numbers, takes the NaN that undefined converts to:
// an integer type has none.
func (l *lowerer) takesNaN(operator *ast.Node) bool {
	n, sized := l.info.OperandType(operator)
	return !sized || !ir.IsInteger(numericTypes[n])
}

// keptOperand converts x, the value of node, the left operand that a short-circuit operator
// keeps, to target. With falsy (`&&`, `&&=`) x is falsy, and otherwise (`||`, `??` and their
// assignments) it isn't null or undefined. What x may still hold that target doesn't is
// checked. An object an instanceof narrowing holds isn't copied (copiesInstanceofDynamicValue).
func (l *lowerer) keptOperand(falsy bool, x ir.Expr, target ir.Type, node *ast.Node) ir.Expr {
	switch {
	case target == ir.Value:
		return box(x)
	case x.Type() == target:
		return x
	case !isDynamic(x.Type()) || l.copiesInstanceofDynamicValue(x, target, node):
		return l.convert(x, target, node)
	case falsy:
		return l.keptFalsy(x, target, node)
	}
	if u, ok := x.Type().(*ir.Union); ok {
		others := slices.DeleteFunc(slices.Clone(u.Members), func(m ir.Type) bool { return isNullish(m) || holdsMember(target, m) })
		if len(others) == 0 {
			return fromUnion(x, target)
		}
		if !l.mayCopyKept(x, others, target, node) {
			return nil
		}
	}
	if isUnion(x.Type()) || !l.isDynamicSource(node) {
		return l.checkedProgramConversion(x, target, node)
	}
	return l.checkedConversion(x, target, node)
}

// mayCopyKept reports whether the arrays, tuples and maps among members, the types of x that
// target doesn't hold, may convert to target by a copy (D-094: a new array, or an argument
// only read), and reports the first that may not. x is the value of node, the left of a
// `||` or `??`; a member tsc narrowed out doesn't count.
func (l *lowerer) mayCopyKept(x ir.Expr, members []ir.Type, target ir.Type, node *ast.Node) bool {
	whole := valueConsumer(node).Parent
	place := operatorPlace(whole) // `f(maybe || [])`, an argument that f only reads; `(maybe || []).length`
	copied := (l.isNewArray(node) || l.isReadOnlyArgument(place) || isArrayRead(place) && !l.changesWhileIterated(node, place)) && !l.copiesInstanceElements(target, node)
	narrowed := l.irTypeOrNone(l.checker.GetNonNullableType(l.typeAt(node)), node)
	return !slices.ContainsFunc(members, func(m ir.Type) bool {
		if narrowed == nil || !holdsMember(narrowed, m) || !isArray(m) && !isTuple(m) && !isMap(m) || !isMap(m) && copied {
			return false
		}
		return l.convert(fromUnion(x, m), target, whole) == nil
	})
}

// operatorPlace walks up from node, through the operators, conditionals and assertions whose
// value may be node's, to the node whose parent is the place that value goes to.
func operatorPlace(node *ast.Node) *ast.Node {
	for {
		node = valueConsumer(node)
		switch parent := node.Parent; parent.Kind {
		case ast.KindAsExpression, ast.KindNonNullExpression:
		case ast.KindBinaryExpression:
			switch parent.AsBinaryExpression().OperatorToken.Kind {
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken, ast.KindAmpersandAmpersandToken:
			default:
				return node
			}
		case ast.KindConditionalExpression:
			if parent.AsConditionalExpression().Condition == node {
				return node
			}
		default:
			return node
		}
		node = node.Parent
	}
}

// changesWhileIterated reports whether place is what a `for…of` iterates and the loop's body
// may change array, the variable or property whose value it is: the loop sees the changes
// (`for (const n of queue ?? []) queue.push(…)`), which it wouldn't in a copy.
func (l *lowerer) changesWhileIterated(array *ast.Node, place *ast.Node) bool {
	if place.Parent.Kind != ast.KindForOfStatement {
		return false
	}
	var name *ast.Symbol
	switch array = skipParensAndSatisfies(array); array.Kind {
	case ast.KindIdentifier, ast.KindPropertyAccessExpression:
		name = l.target(array)
	}
	if name == nil {
		return false
	}
	var changes func(node *ast.Node) bool
	changes = func(node *ast.Node) bool {
		if (node.Kind == ast.KindIdentifier || node.Kind == ast.KindPropertyAccessExpression) && l.target(node) == name && !isArrayRead(node) {
			return true
		}
		return node.ForEachChild(changes)
	}
	return changes(place.Parent.Statement())
}

// keptFalsy is keptOperand for x, a union or a dynamic value known to be falsy.
func (l *lowerer) keptFalsy(x ir.Expr, target ir.Type, node *ast.Node) ir.Expr {
	if neverFalsy(target) {
		return throwTypeMismatch(target)
	}
	if u, ok := x.Type().(*ir.Union); ok {
		missing := slices.DeleteFunc(slices.Clone(u.Members), func(m ir.Type) bool { return neverFalsy(m) || holdsMember(target, m) })
		switch {
		case len(missing) == 0:
			return fromUnion(x, target)
		case holdsMember(target, ir.Bool) && !slices.ContainsFunc(missing, func(m ir.Type) bool { return !isNullish(m) }):
			return missingAsFalse(x, target, missing)
		case len(missing) == 1 && missing[0] == ir.Undefined:
			return &ir.FromUnion{X: x, To: target, Defined: true}
		}
	}
	if isCheckable(target) {
		return l.checkedConversion(x, target, node)
	}
	u, ok := target.(*ir.Union)
	if !ok {
		return throwTypeMismatch(target)
	}
	var checked ir.Expr
	switch falsy := slices.DeleteFunc(slices.Clone(u.Members), neverFalsy); len(falsy) {
	case 0:
		return throwTypeMismatch(target)
	case 1:
		checked = l.checkedConversion(x, falsy[0], node)
	default:
		checked = l.checkedConversion(x, l.unionOf(falsy), node)
	}
	if checked == nil {
		return nil
	}
	return &ir.ToUnion{X: checked, To: u}
}

// missingAsFalse is x, a union, as target, boolean or a union that holds it, with false for
// each of missing, null or undefined, that x may be and target doesn't hold: as falsy as
// what JS has there (`return user && user.admin` in a function whose result is a boolean).
func missingAsFalse(x ir.Expr, target ir.Type, missing []ir.Type) ir.Expr {
	if target == ir.Bool {
		return &ir.FromUnion{X: x, To: ir.Bool} // true, or false for anything else
	}
	test := &ir.IsNullish{X: x}
	if len(missing) == 1 {
		test.Only = missing[0]
	}
	return &ir.Conditional{Cond: test, Then: falseAs(target), Else: fromUnion(x, target)}
}

// falseAs is false as t, boolean or a union that holds it.
func falseAs(t ir.Type) ir.Expr {
	no := &ir.BoolConst{Value: false}
	if u, ok := t.(*ir.Union); ok {
		return &ir.ToUnion{X: no, To: u}
	}
	return no
}

// writesShortCircuit reports whether value, written to a variable, may be an undefined
// that a `&&` kept from its left though tsc types it without (`const ok = user &&
// user.admin`), and else the variables whose looseness would make it so.
func (l *lowerer) writesShortCircuit(value *ast.Node) (bool, []*ast.Symbol) {
	value = ast.SkipParentheses(value)
	either := func(a, b *ast.Node) (bool, []*ast.Symbol) {
		missing, sources := l.writesShortCircuit(a)
		otherMissing, others := l.writesShortCircuit(b)
		return missing || otherMissing, append(sources, others...)
	}
	switch value.Kind {
	case ast.KindIdentifier:
		if symbol := l.target(value); symbol != nil && symbol.ValueDeclaration != nil && l.isWrittenShortCircuit(symbol, map[*ast.Symbol]bool{}) {
			return false, []*ast.Symbol{symbol} // `const m = n` after `const n = user && user.name`
		}
	case ast.KindConditionalExpression:
		conditional := value.AsConditionalExpression()
		return either(conditional.WhenTrue, conditional.WhenFalse)
	case ast.KindSatisfiesExpression:
		return l.writesShortCircuit(value.Expression())
	case ast.KindBinaryExpression:
		binary := value.AsBinaryExpression()
		switch binary.OperatorToken.Kind {
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken, ast.KindCommaToken:
			return l.writesShortCircuit(binary.Right) // the left's undefined is never the result
		case ast.KindAmpersandAmpersandToken:
			missing, sources := either(binary.Left, binary.Right)
			switch left := ast.SkipParentheses(binary.Left); {
			case l.isMatchElement(left):
				missing = true
			case left.Kind == ast.KindIdentifier:
				if symbol := l.target(left); symbol != nil && symbol.ValueDeclaration != nil {
					sources = append(sources, symbol)
				}
			}
			return missing, sources
		}
	}
	return false, nil
}

// instanceSymbol is a variable of an instance of generic code.
type instanceSymbol struct {
	instance *substitution
	symbol   *ast.Symbol
}

// keptFalsyTypes are the types of the falsy values that symbol, a variable of a generic
// instance, may hold though its type there leaves them out: tsc takes a T to be never falsy
// in `const s = v && show(v)` for a `v: T | undefined`, though a T that is a number may be 0.
// The variable's type holds them too (bindingType), and its reads check them (narrowed).
func (l *lowerer) keptFalsyTypes(symbol *ast.Symbol) []ir.Type {
	if l.subst == nil || len(l.subst.parameters) == 0 || symbol == nil || symbol.ValueDeclaration == nil || symbol.ValueDeclaration.Kind != ast.KindVariableDeclaration {
		return nil
	}
	key := instanceSymbol{l.subst, symbol}
	if kept, ok := l.keptBySymbol[key]; ok {
		return kept
	}
	l.keptBySymbol[key] = nil // for a variable written through itself
	declared := l.irTypeOrNone(l.typeOfSymbol(symbol), symbol.ValueDeclaration)
	var kept []ir.Type
	var collect func(value *ast.Node)
	collect = func(value *ast.Node) {
		value = skipParensAndSatisfies(value)
		switch value.Kind {
		case ast.KindIdentifier:
			kept = append(kept, l.keptFalsyTypes(l.target(value))...)
		case ast.KindConditionalExpression:
			collect(value.AsConditionalExpression().WhenTrue)
			collect(value.AsConditionalExpression().WhenFalse)
		case ast.KindBinaryExpression:
			switch binary := value.AsBinaryExpression(); binary.OperatorToken.Kind {
			case ast.KindAmpersandAmpersandToken:
				if left, ok := l.irTypeOrNone(l.typeAt(binary.Left), binary.Left).(*ir.Union); ok {
					kept = append(kept, slices.DeleteFunc(slices.Clone(left.Members), func(m ir.Type) bool { return neverFalsy(m) || isNullish(m) })...)
				}
				collect(binary.Left)
				collect(binary.Right)
			case ast.KindQuestionQuestionToken: // `(v && show(v)) ?? "none"` is v's 0
				collect(binary.Left)
				collect(binary.Right)
			case ast.KindBarBarToken, ast.KindCommaToken:
				collect(binary.Right)
			}
		}
	}
	if declared != nil && declared != ir.Value {
		for _, value := range l.writtenValues(symbol) {
			collect(value)
		}
	}
	kept = slices.DeleteFunc(kept, func(m ir.Type) bool { return holdsMember(declared, m) })
	l.keptBySymbol[key] = kept
	return kept
}

// keepsFalsy reports whether name names a variable that holds m, a falsy value its type
// leaves out (keptFalsyTypes).
func (l *lowerer) keepsFalsy(name *ast.Node, m ir.Type) bool {
	name = ast.SkipParentheses(name)
	return name.Kind == ast.KindIdentifier && slices.Contains(l.keptFalsyTypes(l.readSymbol(name)), m)
}

// isWrittenShortCircuit reports whether a `&&` is written to symbol, a variable, directly or
// through other variables; seen are those already looked at.
func (l *lowerer) isWrittenShortCircuit(symbol *ast.Symbol, seen map[*ast.Symbol]bool) bool {
	if seen[symbol] || symbol.ValueDeclaration == nil || symbol.ValueDeclaration.Kind != ast.KindVariableDeclaration {
		return false
	}
	seen[symbol] = true
	var mayKeep func(value *ast.Node) bool
	mayKeep = func(value *ast.Node) bool {
		value = skipParensAndSatisfies(value)
		switch value.Kind {
		case ast.KindIdentifier:
			copied := l.target(value)
			return copied != nil && l.isWrittenShortCircuit(copied, seen)
		case ast.KindConditionalExpression:
			conditional := value.AsConditionalExpression()
			return mayKeep(conditional.WhenTrue) || mayKeep(conditional.WhenFalse)
		case ast.KindBinaryExpression:
			binary := value.AsBinaryExpression()
			switch binary.OperatorToken.Kind {
			case ast.KindAmpersandAmpersandToken:
				return true
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken, ast.KindCommaToken:
				return mayKeep(binary.Right)
			}
		}
		return false
	}
	return slices.ContainsFunc(l.writtenValues(symbol), mayKeep)
}

// returnsMissing reports whether fn, a function expression whose type leaves it to tsc to
// infer its result, may return an undefined the inferred type leaves out (missingSources)
// to a context that takes any result (`users.filter((id) => { const u = byId[id]; return u
// && u.age; })`, whose predicate returns unknown).
func (l *lowerer) returnsMissing(fn *ast.Node) bool {
	if fn.Type() != nil || ast.GetFunctionFlags(fn) != ast.FunctionFlagsNormal {
		return false
	}
	contextual := l.contextualType(fn)
	if contextual == nil {
		return false
	}
	signatures := l.checker.GetSignaturesOfType(l.checker.GetNonNullableType(contextual), checker.SignatureKindCall)
	if len(signatures) != 1 || l.checker.GetReturnTypeOfSignature(signatures[0]).Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) == 0 {
		return false
	}
	mayBeMissing := func(value *ast.Node) bool {
		missing, sources := l.missingSources(value)
		return missing || slices.ContainsFunc(sources, l.isLoose) || l.mayBeShortCircuited(value) || mayBeChain(value)
	}
	if fn.Body().Kind != ast.KindBlock {
		return mayBeMissing(fn.Body())
	}
	return ast.ForEachReturnStatement(fn.Body(), func(statement *ast.Node) bool {
		return statement.Expression() != nil && mayBeMissing(statement.Expression())
	})
}

// mayBeChain reports whether node's value may be that of an optional chain in it, whose
// undefined tsc's type may lack (`return u?.admin && u.age` for a loose u).
func mayBeChain(node *ast.Node) bool {
	node = skipParensAndSatisfies(node)
	switch node.Kind {
	case ast.KindConditionalExpression:
		conditional := node.AsConditionalExpression()
		return mayBeChain(conditional.WhenTrue) || mayBeChain(conditional.WhenFalse)
	case ast.KindBinaryExpression:
		switch binary := node.AsBinaryExpression(); binary.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken:
			return mayBeChain(binary.Left) || mayBeChain(binary.Right)
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken, ast.KindCommaToken:
			return mayBeChain(binary.Right)
		}
	}
	return ast.IsOptionalChain(node)
}

// mayBeShortCircuited reports whether node may be an undefined a `&&` in it kept
// (writesShortCircuit).
func (l *lowerer) mayBeShortCircuited(node *ast.Node) bool {
	missing, sources := l.writesShortCircuit(node)
	return missing || slices.ContainsFunc(sources, l.isLoose)
}

// holdsShortCircuit reports whether symbol, a loose local, is one because of an undefined
// that a `&&` kept: its reads take undefined wherever the `&&` itself would.
func (l *lowerer) holdsShortCircuit(symbol *ast.Symbol) bool {
	return symbol.ValueDeclaration.Kind == ast.KindVariableDeclaration && slices.ContainsFunc(l.writtenValues(symbol), l.mayBeShortCircuited)
}

// valueConsumer walks up parentheses, `satisfies` and comma right operands to the node whose
// parent consumes node's value (`(a, node)` passes node's value to its parent).
func valueConsumer(node *ast.Node) *ast.Node {
	for node.Parent != nil {
		switch node.Parent.Kind {
		case ast.KindParenthesizedExpression, ast.KindSatisfiesExpression:
			node = node.Parent
		case ast.KindBinaryExpression:
			if binary := node.Parent.AsBinaryExpression(); binary.OperatorToken.Kind == ast.KindCommaToken && binary.Right == node {
				node = node.Parent
				continue
			}
			return node
		default:
			return node
		}
	}
	return node
}

// isShortCircuitLeft reports whether node is the left operand of `??`, `||` or `&&`.
func isShortCircuitLeft(node *ast.Node) bool {
	node = valueConsumer(node)
	if node.Parent == nil || node.Parent.Kind != ast.KindBinaryExpression {
		return false
	}
	binary := node.Parent.AsBinaryExpression()
	if binary.Left != node {
		return false
	}
	switch binary.OperatorToken.Kind {
	case ast.KindQuestionQuestionToken, ast.KindBarBarToken, ast.KindAmpersandAmpersandToken:
		return true
	}
	return false
}

// isBooleanCall reports whether call is `Boolean(arg)` (the global Boolean conversion).
func (l *lowerer) isBooleanCall(call, arg *ast.Node) bool {
	if call.Kind != ast.KindCallExpression {
		return false
	}
	c := call.AsCallExpression()
	callee := ast.SkipParentheses(c.Expression)
	return callee.Kind == ast.KindIdentifier && l.isConversionFunction(callee) && callee.Text() == "Boolean" &&
		!l.hasSpreadArgument(c) && len(c.Arguments.Nodes) > 0 && c.Arguments.Nodes[0] == arg
}

// isTruthTested reports whether only the truthiness (ToBoolean) of node is used.
func (l *lowerer) isTruthTested(node *ast.Node) bool {
	child, parent := node, node.Parent
	for parent != nil {
		switch parent.Kind {
		case ast.KindParenthesizedExpression, ast.KindSatisfiesExpression:
			child, parent = parent, parent.Parent
			continue
		case ast.KindBinaryExpression:
			b := parent.AsBinaryExpression()
			switch b.OperatorToken.Kind {
			case ast.KindCommaToken:
				if b.Right != child {
					return false
				}
				child, parent = parent, parent.Parent
				continue
			case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken:
				if b.Left == child && l.isDiscarded(parent) {
					return true // `a && b();`
				}
				child, parent = parent, parent.Parent
				continue
			case ast.KindQuestionQuestionToken:
				if b.Right != child {
					return false
				}
				child, parent = parent, parent.Parent
				continue
			}
			return false
		case ast.KindConditionalExpression:
			cond := parent.AsConditionalExpression()
			if cond.Condition == child {
				return true
			}
			child, parent = parent, parent.Parent
			continue
		case ast.KindIfStatement, ast.KindWhileStatement, ast.KindDoStatement:
			return parent.Expression() == child
		case ast.KindForStatement:
			return parent.AsForStatement().Condition == child
		case ast.KindPrefixUnaryExpression:
			u := parent.AsPrefixUnaryExpression()
			return u.Operator == ast.KindExclamationToken && u.Operand == child
		case ast.KindCallExpression:
			return l.isBooleanCall(parent, child)
		default:
			return false
		}
	}
	return false
}

// holdsMember reports whether target holds values of member m as they are (without
// runtime conversion or copying).
func holdsMember(target, m ir.Type) bool {
	if target == ir.Value || target == m {
		return true
	}
	if u, ok := target.(*ir.Union); ok {
		if u.Has(m) {
			return true
		}
		for _, tm := range u.Members {
			if memberProvides(tm, m) && !leavesOut(m, tm, u) {
				return true
			}
		}
		return false
	}
	return memberProvides(target, m)
}

// memberProvides reports whether a single non-union target type holds values of member m
// as they are: identical, a class and its subclass, or an interface that m structurally
// provides.
func memberProvides(target, m ir.Type) bool {
	if target == m {
		return true
	}
	switch to := target.(type) {
	case *ir.Class:
		from, ok := m.(*ir.Class)
		return ok && !to.Shape && isSubclassOf(from, to)
	case *ir.Interface:
		return isObject(m) && !isArray(m) && unprovided(m, to) == ""
	}
	return false
}

// unionWith adds every type in extra that is not already in base into a single union.
func (l *lowerer) unionWith(base ir.Type, extra []ir.Type) ir.Type {
	if base == ir.Value || len(extra) == 0 {
		return base
	}
	var members []ir.Type
	if u, ok := base.(*ir.Union); ok {
		members = slices.Clone(u.Members)
	} else {
		members = []ir.Type{base}
	}
	for _, m := range extra {
		if m == ir.Value {
			return ir.Value
		}
		if !slices.Contains(members, m) {
			members = append(members, m)
		}
	}
	if len(members) == 1 {
		return members[0]
	}
	return l.unionOf(members)
}

// throwTypeMismatch is an expression of type target that throws a TypeError at run time
// without requiring a dynamic-conversion descriptor for target (used on unreachable
// falsy branches of `&&`/`&&=` whose target type is never falsy).
func throwTypeMismatch(target ir.Type) ir.Expr {
	throw := &ir.CallBuiltin{
		Builtin: ir.ThrowError,
		Args:    []ir.Expr{&ir.StringConst{Value: "TypeError"}, &ir.StringConst{Value: fmt.Sprintf("Expected %s", typeForDiagnostic(target))}},
	}
	return &ir.Sequence{X: throw, Y: &ir.LeftOut{T: target}}
}

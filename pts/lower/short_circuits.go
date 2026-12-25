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
	result := l.operatorType(l.typeAt(node), node)
	if result == nil {
		return nil
	}
	if op == ir.And && y.Type() == ir.Void {
		y = &ir.Sequence{X: y, Y: &ir.UndefinedConst{}}
		if result == ir.Void {
			result = ir.Undefined
		}
	}
	return l.unionLogicalAs(node, op, x, y, result, right)
}

// operatorType is the IR type of t, a type of the value of node, an operator or a conditional
// (nil if it has none, reported). A number has the type the semantic pass gave node: an
// integer type stays one (`box.v || (0 as i32)`), and `count ?? 1.5` is a number for an i32
// count.
func (l *lowerer) operatorType(t *checker.Type, node *ast.Node) ir.Type {
	result := l.irType(t, node)
	if n := l.numericType(node); n != nil && ir.IsNumeric(result) {
		return n
	}
	return result
}

// requiredOperatorType is the IR type of required, the type tsc gives node, a `??` or `||` of
// values of types x and y, with the falsy values that node's place takes (nil if it has none,
// reported): what a value that may also be an undefined that tsc doesn't know of is checked
// to be.
func (l *lowerer) requiredOperatorType(required *checker.Type, x ir.Type, y ir.Type, node *ast.Node) ir.Type {
	t := l.operatorType(required, node)
	if t == nil {
		return nil
	}
	return l.withFalsyOperands(t, x, y, node)
}

// unionLogicalAs is unionLogical with a result of the type tsc gives node, widened by the
// falsy values an operand may hold and node's place takes.
func (l *lowerer) unionLogicalAs(node *ast.Node, op ir.LogicalOp, x ir.Expr, y ir.Expr, result ir.Type, right *ast.Node) ir.Expr {
	result = l.withFalsyOperands(result, x.Type(), y.Type(), node)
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

// withFalsyOperands is t, a type of the value of node, a short-circuit operator on values of
// types x and y, with the falsy values that either may give, t leaves out and node's place
// takes. The value may be any falsy one that x holds for `&&`, and a 0, "" or false that a
// `&&` in x kept for `??`.
func (l *lowerer) withFalsyOperands(t ir.Type, x ir.Type, y ir.Type, node *ast.Node) ir.Type {
	switch node.AsBinaryExpression().OperatorToken.Kind {
	case ast.KindAmpersandAmpersandToken:
		t = l.withFalsyOf(t, x, node)
	case ast.KindQuestionQuestionToken:
		if u, ok := x.(*ir.Union); ok {
			t = l.withTaken(t, slices.DeleteFunc(slices.Clone(u.Members), func(m ir.Type) bool { return isNullish(m) || neverFalsy(m) }), node)
		}
	}
	return l.withFalsyOf(t, y, node)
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
	case l.inInstance() && !neverFalsy(operand):
		falsy = []ir.Type{operand} // a T that tsc takes to be never falsy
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
	return l.placeHolds(node, m)
}

// placeHolds reports whether the type of the place node's value goes to holds m.
func (l *lowerer) placeHolds(node *ast.Node, m ir.Type) bool {
	if isPlaceValue(node) {
		if t := l.placeType(node); t != nil {
			return holdsMember(t, m)
		}
		if node.Parent.Kind == ast.KindArrayLiteralExpression || node.Parent.Kind == ast.KindPropertyAssignment {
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
	case falsy && l.inInstance() && !isDynamic(x.Type()) && !neverFalsy(x.Type()) && !holdsMember(target, x.Type()) && !(ir.IsNumeric(x.Type()) && ir.IsNumeric(target)):
		return l.keptFalsy(box(x), target, node) // a T's 0 where target takes none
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
// only read, whose elements go as they are or are new too), and reports the first that may
// not. x is the value of node, the left of a `||` or `??`; a member tsc narrowed out doesn't
// count.
func (l *lowerer) mayCopyKept(x ir.Expr, members []ir.Type, target ir.Type, node *ast.Node) bool {
	whole := valueConsumer(node).Parent // `f(maybe || [])`, an argument that f only reads
	argument := l.isReadOnlyArgument(valueConsumer(whole))
	isNew := l.isNewArray(node)
	mayCopy := func(m ir.Type) bool {
		return !isMap(m) && (isNew || argument && !copiesHeldElements(whole, m, target)) && !l.copiesInstanceElements(target, node)
	}
	narrowed := l.irTypeOrNone(l.checker.GetNonNullableType(l.typeAt(node)), node)
	return !slices.ContainsFunc(members, func(m ir.Type) bool {
		if narrowed == nil || !holdsMember(narrowed, m) || !isArray(m) && !isTuple(m) && !isMap(m) {
			return false
		}
		if isNew && copiesElementsOf(m, target) && !l.makesElements(node, elementOf(target)) {
			l.reportKeptCopy(m, target, whole)
			return true
		}
		return !mayCopy(m) && l.convert(fromUnion(x, m), target, whole) == nil
	})
}

// copiesHeldElements reports whether node is a `||` or `??` whose value is an array of type
// from, and a copy of it into target copies its elements too, so that what a function writes
// to one through its parameter would be lost (`fill(rows ?? others)` with `row.push(…)`).
func copiesHeldElements(node *ast.Node, from ir.Type, target ir.Type) bool {
	return isFallback(skipParensAndSatisfies(node)) && copiesElementsOf(from, target)
}

// copiesElementsOf reports whether an array of type from that converts to target, an array
// type or a union that holds some (`more ?? undefined`), has its elements copied.
func copiesElementsOf(from ir.Type, target ir.Type) bool {
	arrays := 0
	for _, m := range membersOf(target) {
		if array, ok := m.(*ir.Array); ok {
			if takesElements(from, array) {
				return false
			}
			arrays++
		}
	}
	return arrays > 0
}

// keepsOtherArray reports whether node is a `||` or `??` one of whose operands may be an
// array of another type than node's (a Sub[] for `subs ?? bases`), other than a new one, and
// whose place takes the array itself (takesArrayItself). A copy of that array wouldn't show
// what changes in it meanwhile (D-094), so the value is a dynamic value that tsc narrowed
// (isNarrowedDynamic), whose members are found at run time. Where the place reads its
// elements as elements of one type, each array's must go there as they are: the writes to
// one that converts by a copy (a `Sub[]` in a `Base[][]`) would be lost.
func (l *lowerer) keepsOtherArray(node *ast.Node) bool {
	node = skipParensAndSatisfies(node)
	if !isFallback(node) || !l.takesArrayItself(node) {
		return false
	}
	outermost := skipParensAndSatisfies(outermostFallback(node)) // `cs ?? bs ?? as` for `cs ?? bs`, whose elements are read as as's
	whole, own := l.fallbackArray(outermost), l.fallbackArray(node)
	if whole == nil || own == nil {
		return false
	}
	converts := l.readsElements(outermost)
	return !anyFallbackOperand(outermost, func(operand *ast.Node) bool {
		return converts && !l.takesElementsOf(operand, whole) && !(l.isNewArray(operand) && l.makesElements(operand, whole.Elem))
	}) && anyFallbackOperand(node, func(operand *ast.Node) bool {
		return !l.isNewArray(operand) && l.fallbackArray(operand) != own
	})
}

// takesElementsOf reports whether the elements of the array that operand's value may be go
// into whole as they are.
func (l *lowerer) takesElementsOf(operand *ast.Node, whole *ir.Array) bool {
	array := l.fallbackArray(operand)
	return array != nil && takesElements(array, whole)
}

// fallbackArray is the type of the array that the value of node, a `||` or `??` or an operand
// of one, may be, or nil if it may be something else than an array, null or undefined; a
// falsy value too for the left of a `||`, which replaces it (`(on && subs) || bases`).
func (l *lowerer) fallbackArray(node *ast.Node) *ir.Array {
	t := l.checker.GetNonNullableType(l.typeAt(node))
	if value := valueConsumer(node); isFallback(value.Parent) && value.Parent.AsBinaryExpression().OperatorToken.Kind == ast.KindBarBarToken && value.Parent.AsBinaryExpression().Left == value {
		t = l.checker.PtsTruthyType(t)
	}
	if !l.checker.IsArrayType(t) {
		return nil
	}
	array, _ := l.irTypeOrNone(t, node).(*ir.Array)
	return array
}

// anyFallbackOperand reports whether is holds for one of the operands of node, a `||` or
// `??`, and of those that are its operands (`a ?? b ?? c`).
func anyFallbackOperand(node *ast.Node, is func(operand *ast.Node) bool) bool {
	for _, operand := range []*ast.Node{node.AsBinaryExpression().Left, node.AsBinaryExpression().Right} {
		operand = skipParensAndSatisfies(operand)
		if isFallback(operand) && anyFallbackOperand(operand, is) || !isFallback(operand) && is(operand) {
			return true
		}
	}
	return false
}

// isFallback reports whether node is a `||` or `??` expression.
func isFallback(node *ast.Node) bool {
	return ast.IsBinaryExpression(node) && (node.AsBinaryExpression().OperatorToken.Kind == ast.KindBarBarToken || node.AsBinaryExpression().OperatorToken.Kind == ast.KindQuestionQuestionToken)
}

// takesArrayItself reports whether the place of node's value, or of the `||` and `??` around
// it, takes an array of any type: a place for any value (`console.log(subs ?? bases)`), or
// one that only reads it there: a loop, a spread, an array pattern, an element, its length,
// a method (isArrayRead), or a library function (readsArgument).
func (l *lowerer) takesArrayItself(node *ast.Node) bool {
	node = outermostFallback(node)
	switch parent := node.Parent; {
	case isArrayRead(node):
		return parent.Kind != ast.KindPropertyAccessExpression || parent.Parent.Kind != ast.KindCallExpression || parent.Parent.Expression() != parent || l.isDynamicArrayRead(parent)
	case isDestructuringSource(node):
		return parent.Kind == ast.KindVariableDeclaration && parent.Name().Kind == ast.KindArrayBindingPattern
	case (parent.Kind == ast.KindCallExpression || parent.Kind == ast.KindNewExpression) && l.readsArgument(parent, node):
		return true
	}
	switch node.Parent.Kind {
	case ast.KindTemplateSpan, ast.KindTypeOfExpression:
		return true
	case ast.KindBinaryExpression:
		switch node.Parent.AsBinaryExpression().OperatorToken.Kind {
		case ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken, ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken:
			return true
		case ast.KindEqualsToken:
		default:
			return l.isTruthTested(node) // `&&` gives a value of its own type
		}
	case ast.KindConditionalExpression:
		return l.isTruthTested(node) // so does `?:`
	}
	return l.isTruthTested(node) || l.placeHolds(node, ir.Value)
}

// outermostFallback is node with the parentheses, `satisfies`, `||` and `??` around it.
func outermostFallback(node *ast.Node) *ast.Node {
	for node.Parent.Kind == ast.KindParenthesizedExpression || node.Parent.Kind == ast.KindSatisfiesExpression || isFallback(node.Parent) {
		node = node.Parent
	}
	return node
}

// readsElements reports whether the place of node's value, or of the `||` and `??` around it,
// which takes an array of any type (takesArrayItself), reads its elements as the elements of
// one type: not its length, whether it is truthy, or a place for any value.
func (l *lowerer) readsElements(node *ast.Node) bool {
	node = outermostFallback(node)
	parent := node.Parent
	return isArrayRead(node) && !(parent.Kind == ast.KindPropertyAccessExpression && parent.Name().Text() == "length") || isDestructuringSource(node) ||
		(parent.Kind == ast.KindCallExpression || parent.Kind == ast.KindNewExpression) && l.readsArgument(parent, node)
}

// readsArgument reports whether call, a call or a `new`, is one of a library function that
// only reads its first argument, an array, which node is.
func (l *lowerer) readsArgument(call *ast.Node, node *ast.Node) bool {
	if arguments := call.Arguments(); len(arguments) == 0 || arguments[0] != node {
		return false
	}
	if call.Kind == ast.KindNewExpression {
		collection, ok := l.libCollection(l.typeAt(call))
		return ok && collection == "Set"
	}
	switch l.libMemberName(ast.SkipParentheses(call.Expression())) {
	case "ArrayConstructor.from", "ObjectConstructor.keys", "ObjectConstructor.values", "ObjectConstructor.entries":
		return true
	}
	return false
}

// isDynamicArrayRead reports whether the call of callee, a method that doesn't change its
// array, does on the array as a dynamic value what it does on one of its type: `with` and
// `toSpliced` put values of the wider type in an array of the narrower one, and a callback
// that takes the array too gets a copy, so it may only read it.
func (l *lowerer) isDynamicArrayRead(callee *ast.Node) bool {
	array := 2 // `(item, index, array) => …`
	switch callee.Name().Text() {
	case "with", "toSpliced":
		return false
	case "reduce", "reduceRight":
		array = 3
	}
	return !slices.ContainsFunc(callee.Parent.Arguments(), func(argument *ast.Node) bool {
		if fn := ast.SkipParentheses(argument); ast.IsFunctionExpressionOrArrowFunction(fn) {
			parameters := fn.Parameters()
			return len(parameters) > array && (parameters[array].Name().Kind != ast.KindIdentifier || !l.onlyReads(fn, l.checker.GetSymbolAtLocation(parameters[array].Name()))) ||
				slices.ContainsFunc(parameters, func(p *ast.Node) bool { return p.AsParameterDeclaration().DotDotDotToken != nil })
		}
		return slices.ContainsFunc(l.checker.GetSignaturesOfType(l.typeAt(argument), checker.SignatureKindCall), func(signature *checker.Signature) bool {
			return len(signature.Parameters()) > array || signature.HasRestParameter()
		})
	})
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

// inInstance reports whether the code being lowered is an instance of generic code.
func (l *lowerer) inInstance() bool {
	return l.subst != nil && len(l.subst.parameters) > 0
}

// instanceSymbol is a variable of an instance of generic code.
type instanceSymbol struct {
	instance *substitution
	symbol   *ast.Symbol
}

// keptFalsyTypes are the types of the falsy values that symbol, a variable of a generic
// instance, may hold though its type there leaves them out: tsc takes a T to be never falsy
// in `const s = v && show(v)` for a `v: T | undefined`, though a T that is a number may be 0
// and one that holds null may be null.
// The variable's type holds them too (bindingType), and its reads check them (narrowed).
func (l *lowerer) keptFalsyTypes(symbol *ast.Symbol) []ir.Type {
	if !l.inInstance() || symbol == nil || symbol.ValueDeclaration == nil || symbol.ValueDeclaration.Kind != ast.KindVariableDeclaration {
		return nil
	}
	key := instanceSymbol{l.subst, symbol}
	kept, ok := l.keptBySymbol[key]
	if !ok {
		kept = l.keptFalsyTypesOf(symbol, false, map[falsySource]bool{})
		l.keptBySymbol[key] = kept
	}
	return kept
}

// falsySource is a variable that another may get a falsy value from, through a `??` that
// replaces null and undefined if notNullish.
type falsySource struct {
	symbol     *ast.Symbol
	notNullish bool
}

// keptFalsyTypesOf is keptFalsyTypes of symbol, those other than null and undefined if
// notNullish. seen are the variables whose types are being found or have been: each gives
// its types once, also where variables are written through each other.
func (l *lowerer) keptFalsyTypesOf(symbol *ast.Symbol, notNullish bool, seen map[falsySource]bool) []ir.Type {
	source := falsySource{symbol, notNullish}
	if seen[source] || symbol == nil || symbol.ValueDeclaration == nil || symbol.ValueDeclaration.Kind != ast.KindVariableDeclaration {
		return nil
	}
	seen[source] = true
	declared := l.irTypeOrNone(l.typeOfSymbol(symbol), symbol.ValueDeclaration)
	if declared == nil || declared == ir.Value {
		return nil
	}
	var keptBy func(value *ast.Node, notNullish bool) []ir.Type
	keptBy = func(value *ast.Node, notNullish bool) []ir.Type {
		value = skipParensAndSatisfies(value)
		switch value.Kind {
		case ast.KindIdentifier:
			return l.keptFalsyTypesOf(l.target(value), notNullish, seen)
		case ast.KindConditionalExpression:
			return append(keptBy(value.AsConditionalExpression().WhenTrue, notNullish), keptBy(value.AsConditionalExpression().WhenFalse, notNullish)...)
		case ast.KindBinaryExpression:
			binary := value.AsBinaryExpression()
			switch binary.OperatorToken.Kind {
			case ast.KindAmpersandAmpersandToken:
				left := l.irTypeOrNone(l.typeAt(binary.Left), binary.Left)
				falsy := []ir.Type{left}
				if u, ok := left.(*ir.Union); ok {
					falsy = slices.Clone(u.Members)
				}
				falsy = slices.DeleteFunc(falsy, func(m ir.Type) bool {
					return m == nil || m == ir.Value || neverFalsy(m) || notNullish && isNullish(m)
				})
				return slices.Concat(falsy, keptBy(binary.Left, notNullish), keptBy(binary.Right, notNullish))
			case ast.KindQuestionQuestionToken: // `(v && show(v)) ?? "none"` is v's 0, not its null
				return append(keptBy(binary.Left, true), keptBy(binary.Right, notNullish)...)
			case ast.KindBarBarToken, ast.KindCommaToken:
				return keptBy(binary.Right, notNullish)
			}
		}
		return nil
	}
	var kept []ir.Type
	for _, value := range l.writtenValues(symbol) {
		kept = append(kept, keptBy(value, notNullish)...)
	}
	return slices.DeleteFunc(kept, func(m ir.Type) bool { return holdsMember(declared, m) })
}

// keptRead is x, what a variable that may hold a falsy value of the types kept holds
// (keptFalsyTypes), as the read node of it, which tsc types narrow, uses it: with the falsy
// values node's place takes, as the `&&` it was written from would give, and else checked.
func (l *lowerer) keptRead(x ir.Expr, kept []ir.Type, narrow ir.Type, node *ast.Node) ir.Expr {
	isLoose := l.isLoose(l.readSymbol(node))
	if isLoose {
		kept = append(slices.Clone(kept), ir.Undefined)
	}
	t := l.withTaken(narrow, slices.Clone(kept), node)
	if t == x.Type() {
		return x
	}
	read := &ir.FromUnion{X: box(x), To: t}
	if isLoose && holdsMember(t, ir.Bool) && !holdsMember(t, ir.Undefined) {
		return &ir.Conditional{Cond: &ir.IsNullish{X: x, Only: ir.Undefined}, Then: falseAs(t), Else: read}
	}
	return read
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
// to a context that takes it: any result (`users.filter((id) => { const u = byId[id]; return
// u && u.age; })`, whose predicate returns unknown), or undefined (`run(f?: (i: number) =>
// string | undefined)`, whose type is a union that gives fn no shape).
func (l *lowerer) returnsMissing(fn *ast.Node) bool {
	if ast.GetFunctionFlags(fn) != ast.FunctionFlagsNormal {
		return false
	}
	if result := l.resultOfContext(fn); result == nil || result.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) == 0 && !mayHoldUndefined(result) {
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

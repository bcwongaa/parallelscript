package lower

import (
	"fmt"
	"slices"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/scanner"
	"github.com/microsoft/typescript-go/pts/ir"
)

// The array methods and functions of M3.5c2 (D-085): the copying methods (toSorted,
// toReversed, toSpliced, with), `new Array(n)`, Array.of, Array.from({ length }), and
// keys, values and entries where they are iterated.

// copyingMethods are the array methods that return a changed copy.
var copyingMethods = map[string]bool{"toSorted": true, "toReversed": true, "toSpliced": true, "with": true}

// tupleCopyingMethodCall lowers t.toSorted(…), t.toReversed(), t.toSpliced(…) and
// t.with(…) for a tuple t. The receiver expression is evaluated first, then the
// arguments, and only then are the elements copied: an argument may assign a slot
// (`t.with(0, (t[1] = 9, 5))`, and the same for toSpliced and toSorted's comparator).
// toSorted's comparator function runs after that copy, as it does for an array.
func (l *lowerer) tupleCopyingMethodCall(call *ast.CallExpression, name string, tuple ir.Expr, callee *ast.Node) ir.Expr {
	shape, ok := tuple.Type().(*ir.Class)
	if !ok || !shape.Tuple {
		return nil
	}
	held := l.newLocal("tuple", shape)
	snapshot := l.tupleArray(&ir.LocalRef{Local: held}, l.typeAt(callee.Expression()), callee.Expression())
	if snapshot == nil {
		return nil
	}
	var inner ir.Expr
	switch name {
	case "toSorted":
		if len(call.Arguments.Nodes) == 0 {
			inner = l.copyingMethodCall(call, name, snapshot)
		} else {
			inner = l.tupleToSorted(snapshot, call.Arguments.Nodes[0])
		}
	case "toReversed":
		inner = l.copyingMethodCall(call, name, snapshot)
	case "toSpliced":
		inner = published(l.tupleToSpliced(snapshot, call.Arguments.Nodes))
	case "with":
		inner = l.tupleWith(snapshot, call)
	default:
		return nil
	}
	if inner == nil {
		return nil
	}
	return &ir.Bind{Local: held, Value: tuple, In: inner}
}

// tupleToSorted lowers t.toSorted(compare) once compare is known. compare is evaluated
// before the snapshot, then the snapshot is sorted. An undefined compare is the default
// order, as sortWithExpr does for an array.
func (l *lowerer) tupleToSorted(snapshot ir.Expr, arg *ast.Node) ir.Expr {
	array, ok := snapshot.Type().(*ir.Array)
	if !ok {
		return nil
	}
	compare := l.expression(arg)
	if compare == nil {
		return nil
	}
	local := l.newLocal("compare", compare.Type())
	sorted := l.sortWithExpr(snapshot, &ir.LocalRef{Local: local}, arg, l.arraySortSteps(array, false))
	if sorted == nil {
		return nil
	}
	return published(&ir.Bind{Local: local, Value: compare, In: sorted})
}

// tupleWith lowers t.with(index, value). The arguments are bound before the snapshot,
// which ArrayWith then copies.
func (l *lowerer) tupleWith(snapshot ir.Expr, call *ast.CallExpression) ir.Expr {
	array, ok := snapshot.Type().(*ir.Array)
	if !ok {
		return nil
	}
	operands := l.arrayOperands(call.Arguments.Nodes, []arrayParam{{ir.Number, nil}, elementParam}, array)
	if operands == nil {
		return nil
	}
	refs := make([]ir.Expr, len(operands))
	binds := make([]*ir.Bind, len(operands))
	for i, operand := range operands {
		if operand == nil {
			return nil
		}
		local := l.newLocal("operand", operand.Type())
		refs[i] = &ir.LocalRef{Local: local}
		binds[i] = &ir.Bind{Local: local, Value: operand}
	}
	var inner ir.Expr = &ir.ArrayCall{Op: ir.ArrayWith, Args: append([]ir.Expr{snapshot}, refs...)}
	for i := len(binds) - 1; i >= 0; i-- {
		binds[i].In = inner
		inner = binds[i]
	}
	return inner
}

// tupleToSpliced lowers t.toSpliced(…). Non-constant operands are bound, then the tuple
// is snapshotted, then splice runs on that fresh array (it is already the copy).
func (l *lowerer) tupleToSpliced(snapshot ir.Expr, args []*ast.Node) ir.Expr {
	array, ok := snapshot.Type().(*ir.Array)
	if !ok {
		return nil
	}
	copy := l.newLocal("copy", array)
	splice, ok := l.splice(&ir.LocalRef{Local: copy}, args).(*ir.ArrayCall)
	if !ok || splice == nil {
		return nil
	}
	var held []*ir.Bind
	for i, operand := range splice.Args[1:] {
		switch operand.(type) {
		case *ir.NumberConst, *ir.IntConst, *ir.StringConst, *ir.BoolConst, *ir.NullConst, *ir.UndefinedConst:
			continue
		}
		local := l.newLocal("operand", operand.Type())
		held = append(held, &ir.Bind{Local: local, Value: operand})
		splice.Args[i+1] = &ir.LocalRef{Local: local}
	}
	result := ir.Expr(&ir.Bind{
		Local: copy,
		Value: snapshot,
		In:    &ir.Sequence{X: splice, Y: &ir.LocalRef{Local: copy}},
	})
	for i := len(held) - 1; i >= 0; i-- {
		held[i].In = result
		result = held[i]
	}
	return result
}

// copyingMethodCall lowers a.toSorted(compare?), a.toReversed(), a.toSpliced(…) and
// a.with(i, v): the method that changes an array in place, on a copy.
func (l *lowerer) copyingMethodCall(call *ast.CallExpression, name string, array ir.Expr) ir.Expr {
	args := call.Arguments.Nodes
	arrayType := array.Type().(*ir.Array)
	copied := &ir.ArrayCall{Op: ir.ArrayCopy, Args: []ir.Expr{array}}
	switch name {
	case "toSorted":
		if len(args) > 0 {
			return published(l.sortWith(array, args[0], l.arraySortSteps(arrayType, true)))
		}
		return &ir.Published{X: &ir.ArrayCall{Op: ir.ArraySort, Args: []ir.Expr{copied}}}
	case "toReversed":
		return &ir.Published{X: &ir.ArrayCall{Op: ir.ArrayReverse, Args: []ir.Expr{copied}}}
	case "toSpliced":
		return published(l.toSpliced(array, args))
	}
	operands := l.arrayOperands(args, []arrayParam{{ir.Number, nil}, elementParam}, arrayType) // with(index, value)
	if operands == nil {
		return nil
	}
	return &ir.ArrayCall{Op: ir.ArrayWith, Args: append([]ir.Expr{array}, operands...)}
}

// published is the copy x, an expression a copying method's lowering made, published once
// changed (D-226); nil if the lowering failed (reported).
func published(x ir.Expr) ir.Expr {
	if x == nil {
		return nil
	}
	return &ir.Published{X: x}
}

// toSpliced lowers a.toSpliced(…): splice on a copy of a, made after the arguments are
// evaluated, as JS's method copies (each argument held in a local meanwhile).
func (l *lowerer) toSpliced(array ir.Expr, args []*ast.Node) ir.Expr {
	arrayType := array.Type().(*ir.Array)
	receiver, copy := l.newLocal("array", arrayType), l.newLocal("copy", arrayType)
	splice, ok := l.splice(&ir.LocalRef{Local: copy}, args).(*ir.ArrayCall)
	if !ok || splice == nil {
		return nil
	}
	var held []*ir.Bind // the operands that aren't constants, in order
	for i, operand := range splice.Args[1:] {
		switch operand.(type) {
		case *ir.NumberConst, *ir.IntConst, *ir.StringConst, *ir.BoolConst, *ir.NullConst, *ir.UndefinedConst:
			continue
		}
		local := l.newLocal("operand", operand.Type())
		held = append(held, &ir.Bind{Local: local, Value: operand})
		splice.Args[i+1] = &ir.LocalRef{Local: local}
	}
	result := ir.Expr(&ir.Bind{
		Local: copy,
		Value: &ir.ArrayCall{Op: ir.ArrayCopy, Args: []ir.Expr{&ir.LocalRef{Local: receiver}}},
		In:    &ir.Sequence{X: splice, Y: &ir.LocalRef{Local: copy}},
	})
	for i := len(held) - 1; i >= 0; i-- {
		held[i].In = result
		result = held[i]
	}
	return &ir.Bind{Local: receiver, Value: array, In: result}
}

// isArrayConstructor reports whether a callee is the global Array.
func (l *lowerer) isArrayConstructor(callee *ast.Node) bool {
	return callee.Kind == ast.KindIdentifier && callee.Text() == "Array" && l.isDeclaredInDefaultLib(l.target(callee))
}

// arrayConstructor lowers `new Array(…)` and `Array(…)` (node, with its arguments): one
// numeric argument is a length (holes, or zeros of a primitive element type, D-085), any
// other arguments are the elements. Without type arguments the array takes the type its
// context gives it, where tsc says any[].
func (l *lowerer) arrayConstructor(node *ast.Node, arguments []*ast.Node) ir.Expr {
	t := l.irType(l.instantiateMade(l.checker.GetTypeAtLocation(node)), node) // `Array<T>(n)` in erased code makes an any[], as `new Array<T>(n)` does
	if contextual := l.contextualType(node); contextual != nil && node.TypeArgumentList() == nil {
		if ct, ok := l.irType(contextual, node).(*ir.Array); ok && ct != nil {
			t = ct
		}
	}
	array, ok := t.(*ir.Array)
	if !ok {
		if t != nil {
			l.notSupportedYet(node, fmt.Sprintf("`new Array` of type %s is", t))
		}
		return nil
	}
	if slices.ContainsFunc(arguments, isSpreadElement) {
		return l.spreadArray(arguments, array)
	}
	if len(arguments) == 1 && l.isNumberLike(arguments[0]) {
		length := l.expression(arguments[0])
		if length == nil {
			return nil
		}
		return &ir.NewArray{Array: array, Length: toNumber(length)}
	}
	elems := l.arrayValues(arguments, array, false)
	if elems == nil {
		return nil
	}
	return &ir.NewArray{Array: array, Elems: elems}
}

// arrayOfCall lowers Array.of(…): an array of the arguments, spread arrays' elements in place.
func (l *lowerer) arrayOfCall(call *ast.CallExpression) ir.Expr {
	if l.isInstanceofContainer(call.AsNode()) { // `Array.of(...c.matrix)`, whose rows stay the instance's (C285)
		if array := l.spreadArray(call.Arguments.Nodes, ir.ValueArray); array != nil {
			return box(array)
		}
		return nil
	}
	array, ok := l.irType(l.typeAt(call.AsNode()), call.AsNode()).(*ir.Array)
	if !ok {
		l.notSupportedYet(call.AsNode(), "this `Array.of` is")
		return nil
	}
	return l.spreadArray(call.Arguments.Nodes, array)
}

// lengthObject returns the expression of n in `{ length: n }` (or `{ length }`), the
// array-like object Array.from makes arrays of n elements from, or nil.
func lengthObject(node *ast.Node) *ast.Node {
	node = ast.SkipParentheses(node)
	if node.Kind != ast.KindObjectLiteralExpression {
		return nil
	}
	properties := node.AsObjectLiteralExpression().Properties.Nodes
	if len(properties) != 1 || properties[0].Name() == nil || properties[0].Name().Text() != "length" {
		return nil
	}
	switch property := properties[0]; property.Kind {
	case ast.KindPropertyAssignment:
		return property.Initializer()
	case ast.KindShorthandPropertyAssignment:
		return property.Name()
	}
	return nil
}

// arrayFromLength lowers Array.from({ length: n }, mapper?): the mapper's results for
// (undefined, i) for each i below n, or n undefineds.
func (l *lowerer) arrayFromLength(call *ast.CallExpression, lengthNode *ast.Node) ir.Expr {
	length := l.expression(lengthNode)
	if length == nil {
		return nil
	}
	if length = l.toNumberOrReport(length, lengthNode); length == nil {
		return nil
	}
	count := &ir.CallBuiltin{Builtin: ir.MathFloor, Args: []ir.Expr{length}} // ToLength, for the lengths a loop can count to
	if len(call.Arguments.Nodes) == 1 {
		undefineds := &ir.NewArray{Array: ir.ValueArray, Length: &ir.CallBuiltin{Builtin: ir.MathMax, Args: []ir.Expr{count, &ir.NumberConst{Value: 0}}}}
		return &ir.ArrayCall{Op: ir.ArrayFill, Args: []ir.Expr{undefineds, box(&ir.UndefinedConst{}), fromStart, toEnd}}
	}
	mapper := l.expression(call.Arguments.Nodes[1])
	if mapper == nil {
		return nil
	}
	ft, ok := mapper.Type().(*ir.FuncType)
	if !ok {
		l.notSupportedYet(call.Arguments.Nodes[1], fmt.Sprintf("a mapping function of type %s is", mapper.Type()))
		return nil
	}
	helper := l.lengthMapHelper(ft, call.Expression)
	if helper == nil {
		return nil
	}
	return &ir.Call{Func: helper, Args: []ir.Expr{count, mapper}}
}

// lengthMapHelper returns the helper of Array.from({ length }, mapper) for a mapper of
// type ft: `result = []; for (i = 0; i < count; i++) result.push(mapper(undefined, i))`.
func (l *lowerer) lengthMapHelper(ft *ir.FuncType, node *ast.Node) *ir.Func {
	key := helperKey{method: "Array.from length", callback: ft}
	if helper, ok := l.helpers[key]; ok {
		return helper
	}
	if ft.Result == ir.Void {
		l.notSupportedYet(node, "`Array.from` with a mapping function that returns nothing is")
		l.helpers[key] = nil
		return nil
	}
	h := &helperBuilder{l: l, key: key, node: node}
	resultType := l.arrayOf(ft.Result)
	h.fn = &ir.Func{Name: "Array.from", Module: l.function.Module, Pos: l.pos(node), Result: resultType, Builds: true}
	l.inFunction(h.fn, func() {
		count, index, result := l.newLocal("count", ir.Number), l.newLocal("index", ir.Number), l.newLocal("result", resultType)
		h.callback = l.newLocal("mapper", ft)
		h.fn.Params = []*ir.Local{count, h.callback}
		i := &ir.LocalRef{Local: index}
		mapped := h.callWith([]ir.Expr{box(&ir.UndefinedConst{}), i})
		h.fn.Body = &ir.Block{At: h.fn.Pos, Stmts: []ir.Stmt{
			h.declare(result, &ir.NewArray{Array: resultType}),
			h.declare(index, &ir.NumberConst{Value: 0}),
			&ir.Loop{
				At:     h.fn.Pos,
				Label:  &ir.Label{},
				Cond:   &ir.Binary{Op: ir.Lt, X: i, Y: &ir.LocalRef{Local: count}},
				Update: &ir.Assign{Local: index, Value: &ir.Binary{Op: ir.Add, X: i, Y: &ir.NumberConst{Value: 1}}},
				Body:   &ir.Block{At: h.fn.Pos, Stmts: []ir.Stmt{h.stmt(h.push(result, mapped))}},
			},
			h.ret(&ir.LocalRef{Local: result}),
		}}
	})
	if h.failed {
		l.helpers[key] = nil
		return nil
	}
	l.helpers[key] = h.fn
	return h.fn
}

// arrayIteration lowers `a.keys()`, `a.values()` and `a.entries()` of an array where
// they are iterated (`for…of`, spread, Array.from), as arrays: the indices, a itself, and
// [index, element] pairs. ok is false if node is none of these; iterators as values come
// with M4.1.
func (l *lowerer) arrayIteration(node *ast.Node) (x ir.Expr, ok bool) {
	if !l.isArrayIteration(node) {
		return nil, false
	}
	callee := ast.SkipParentheses(ast.SkipParentheses(node).AsCallExpression().Expression)
	array := l.arrayObject(callee)
	if array == nil {
		return nil, true
	}
	name := callee.Name().Text()
	if name == "values" {
		return array, true
	}
	if isUnion(array.Type()) { // `(xs ?? ys).entries()`, whose types tsc doesn't reduce to one
		l.notSupportedYet(node, fmt.Sprintf("iterating `.%s()` of %s is", name, array.Type()))
		return nil, true
	}
	if name == "keys" {
		return &ir.ArrayCall{Op: ir.ArrayKeys, Args: []ir.Expr{array}}, true
	}
	return &ir.Call{Func: l.entriesHelper(array.Type().(*ir.Array), node), Args: []ir.Expr{array}}, true
}

// isArrayIteration reports whether node is `a.keys()`, `a.values()` or `a.entries()` of an array.
func (l *lowerer) isArrayIteration(node *ast.Node) bool {
	node = ast.SkipParentheses(node)
	if node.Kind != ast.KindCallExpression || len(node.Arguments()) > 0 {
		return false
	}
	callee := ast.SkipParentheses(node.AsCallExpression().Expression)
	switch l.libMemberName(callee) {
	case "Array.keys", "Array.values", "Array.entries", "ReadonlyArray.keys", "ReadonlyArray.values", "ReadonlyArray.entries":
		return !l.isNarrowedDynamic(callee.Expression()) // a dynamic value's are its runtime iterator's (D-179)
	}
	return false
}

// arrayIterator lowers `a.keys()`, `a.values()` or `a.entries()` used as a value: an
// iterator over the array the iteration is (D-110).
func (l *lowerer) arrayIterator(call *ast.CallExpression) ir.Expr {
	items, _ := l.arrayIteration(call.AsNode())
	if items == nil {
		return nil
	}
	return &ir.CallBuiltin{Builtin: ir.IteratorOpen, Args: []ir.Expr{box(items), &ir.StringConst{Value: scanner.GetTextOfNode(call.AsNode())}}}
}

// entriesHelper returns the helper that makes the [index, element] pairs of an array of type at.
func (l *lowerer) entriesHelper(at *ir.Array, node *ast.Node) *ir.Func {
	key := helperKey{method: "Array.entries", array: at}
	if helper, ok := l.helpers[key]; ok {
		return helper
	}
	pair := l.tupleOf([]ir.Type{ir.Number, at.Elem})
	resultType := l.arrayOf(pair)
	h := &helperBuilder{l: l, key: key, node: node}
	h.fn = &ir.Func{Name: "Array.entries", Module: l.function.Module, Pos: l.pos(node), Result: resultType, Builds: true}
	l.inFunction(h.fn, func() {
		h.array = l.newLocal("array", at)
		h.fn.Params = []*ir.Local{h.array}
		result := l.newLocal("result", resultType)
		h.fn.Body = &ir.Block{At: h.fn.Pos, Stmts: h.loop(false, []ir.Stmt{h.declare(result, &ir.NewArray{Array: resultType})}, func(element, index ir.Expr) []ir.Stmt {
			return []ir.Stmt{h.stmt(h.push(result, &ir.NewObject{Shape: pair, Values: []ir.Expr{index, element}}))}
		}, h.ret(&ir.LocalRef{Local: result}))}
	})
	l.helpers[key] = h.fn
	return h.fn
}

// iterable lowers an expression that is iterated: `a.keys()`, `a.values()` and
// `a.entries()` as arrays (arrayIteration), anything else as usual.
func (l *lowerer) iterable(node *ast.Node) ir.Expr {
	if x, ok := l.arrayIteration(node); ok {
		return x
	}
	if x, ok := l.typedArrayIteration(node); ok {
		return x
	}
	x := l.expression(node)
	if x != nil && l.isTypedArray(x.Type()) {
		return l.callExtern("pts_typed_array_to_array", ir.NumberArray, x) // its elements, as a number[] (D-125)
	}
	return x
}

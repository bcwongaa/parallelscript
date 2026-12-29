package lower

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/jsnum"
	"github.com/microsoft/typescript-go/pts/check"
	"github.com/microsoft/typescript-go/pts/ir"
)

// unionType maps a union of checker types to the IR union of its members' IR types
// (D-062), or to the one IR type they all map to (`1 | 2` is a number); it reports why
// it can't (at node) and returns nil.
func (l *lowerer) unionType(t *checker.Type, node *ast.Node) ir.Type {
	if l.recursiveUnions[t] {
		return ir.Value
	}
	l.unionsInProgress[t]++
	defer func() {
		if l.unionsInProgress[t]--; l.unionsInProgress[t] == 0 {
			delete(l.unionsInProgress, t)
		}
	}()
	var members []ir.Type
	for _, constituent := range t.Types() {
		member := l.irType(constituent, node)
		if member == nil {
			return nil
		}
		if !slices.Contains(members, member) {
			members = append(members, member)
		}
	}
	if l.recursiveUnions[t] {
		return ir.Value // a recursive union (`type Json = … | Json[]`) holds dynamic values (D-089)
	}
	if slices.Contains(members, ir.Type(ir.Value)) {
		return ir.Value // a dynamic value (`unknown`) holds every member's values
	}
	if len(members) == 1 {
		return members[0]
	}
	if numeric := slices.DeleteFunc(slices.Clone(members), func(m ir.Type) bool { return !ir.IsNumeric(m) }); len(numeric) > 1 {
		l.notSupportedYet(node, fmt.Sprintf("unions of several numeric types (%s) are", l.checker.TypeToString(t)))
		return nil
	}
	return l.unionOf(members)
}

// holdsMembersOf reports whether the values of node's type are all of members of u, its
// members that no value has aside (`NIL: List<never>` as a `List<number>`).
func (l *lowerer) holdsMembersOf(node *ast.Node, u *ir.Union) bool {
	t := l.typeAt(node)
	if t.Flags()&checker.TypeFlagsUnion == 0 {
		return false
	}
	return !slices.ContainsFunc(t.Types(), func(member *checker.Type) bool {
		return !l.isUninhabited(member) && !u.Has(l.irType(member, node))
	})
}

// isUninhabited reports whether no value has the object type t: one with a required
// property of type never (the cons member of a `List<never>`, `{ head: never; … }`).
func (l *lowerer) isUninhabited(t *checker.Type) bool {
	if t.Flags()&checker.TypeFlagsObject == 0 || l.isArrayType(t) || checker.IsTupleType(t) {
		return false
	}
	return slices.ContainsFunc(l.checker.GetPropertiesOfType(t), func(property *ast.Symbol) bool {
		return property.Flags&ast.SymbolFlagsOptional == 0 && l.checker.GetTypeOfSymbol(property).Flags()&checker.TypeFlagsNever != 0
	})
}

// recurring is the IR type of an array or hash-map object type met again while mapping
// it inside a union, which makes the unions being mapped recursive: their values are
// dynamic (D-089). ok is false outside unions.
func (l *lowerer) recurring() (t ir.Type, ok bool) {
	for u := range l.unionsInProgress {
		if !l.recursiveUnions[u] {
			uu := u
			l.recursiveUnions[uu] = true
			l.onQuietUndo(func() { delete(l.recursiveUnions, uu) })
		}
	}
	return ir.Value, len(l.unionsInProgress) > 0
}

func isUnion(t ir.Type) bool {
	_, ok := t.(*ir.Union)
	return ok
}

// unionOf is the one union of members, which must be at least two types other than unions.
func (l *lowerer) unionOf(members []ir.Type) *ir.Union {
	for _, u := range l.unions {
		if len(u.Members) == len(members) && !slices.ContainsFunc(members, func(m ir.Type) bool { return !u.Has(m) }) {
			return u
		}
	}
	sorted := slices.Clone(members)
	slices.SortStableFunc(sorted, func(a, b ir.Type) int { return strings.Compare(a.String(), b.String()) })
	u := &ir.Union{Members: sorted}
	l.unions = append(l.unions, u)
	l.onQuietUndo(func() { l.unions = l.unions[:len(l.unions)-1] })
	return u
}

// isNarrowing reports whether to, the type of a value of union type from, is narrower:
// one of from's members or a subclass of one (`p instanceof King` for `p: Piece | null`),
// or a union of such types.
func isNarrowing(from *ir.Union, to ir.Type) bool {
	if u, ok := to.(*ir.Union); ok {
		return u != from && !slices.ContainsFunc(u.Members, func(m ir.Type) bool { return !isNarrowedMember(from, m) })
	}
	return isNarrowedMember(from, to)
}

// isNarrowedMember reports whether t is a member of from or a subclass of a class member.
func isNarrowedMember(from *ir.Union, t ir.Type) bool {
	if from.Has(t) {
		return true
	}
	class, ok := t.(*ir.Class)
	return ok && !class.Shape && slices.ContainsFunc(from.Members, func(m ir.Type) bool {
		ancestor, ok := m.(*ir.Class)
		return ok && !ancestor.Shape && class.IsSubclassOf(ancestor)
	})
}

// narrowed is x, the lowered reference node (a variable, property or element), as the
// type the checker narrowed it to there (`x` after `x !== null`), if x is a union and
// that type is narrower (D-062); otherwise x.
func (l *lowerer) narrowed(node *ast.Node, x ir.Expr) ir.Expr {
	if x == nil {
		return nil
	}
	if x.Type() == ir.Value {
		return l.narrowedValue(node, x)
	}
	if l.isUninferredInstanceof(node) {
		return box(x) // a C of any type arguments, found at run time (H10)
	}
	if class := l.instanceofClass(node); class != nil && x.Type() != class {
		return downcast(x, class) // the C its declared type implies, also from a union (`Cache<K, V> | undefined`) (H10)
	}
	if l.narrowsReadToNoValue(node) {
		if l.readsAsItsDeclaredType(node) {
			return x
		}
		// A second test narrowed it to a type no value of its declared type has (never,
		// `Sub1 & Sub2`), as tsc sees it, though a call tsc doesn't follow changed it since
		// the first, or it is a loose local's undefined, or an enum's other number; or code
		// that can't run, where it isn't evaluated first in a trap (a loop's update, a case
		// label, past `?.`): what it holds, as a dynamic value, converted with a check where
		// it is used (C220).
		return box(x)
	}
	if l.subst != nil && len(l.subst.parameters) > 0 && l.isDeadRead(node) && !l.takesAnyValueAsIs(node) {
		return box(x) // code that can't run for the instance, where it isn't evaluated first in a trap (a loop's update, a case label, past `?.`)
	}
	t := l.typeAt(node)
	if t.Flags()&checker.TypeFlagsNever != 0 {
		if l.mayBeStale(node) || node.Kind == ast.KindIdentifier && l.isLoose(l.readSymbol(node)) || l.isWidenedRef(node) {
			return box(x) // never for the instance's type arguments (`T & number` for a string T), as above
		}
		return x // code that can't run for the instance (isDeadRead), where any value goes as it is
	}
	union, ok := x.Type().(*ir.Union)
	if !ok {
		return x
	}
	narrow := l.irType(t, node)
	if narrow == ir.Value {
		return box(x) // narrowed to a type only dynamic values hold (`E & Error` after `e instanceof Error`, D-095)
	}
	if narrow != nil && isNarrowing(union, narrow) && (l.mayHaveChanged(node) || l.isPredicateNarrowed(node)) && l.testsAnyValue(node) {
		// A test of what it holds (`typeof o.v`, `o.v instanceof P2`, `o.v === 5`), which a
		// narrowing kept across a call that changed it or a lying type predicate mustn't
		// decide: what it holds, as a dynamic value (C230). On the left of `??`, `||` or
		// `&&`, keep the union itself so short-circuit lowering knows its members without
		// dynamic-data conversion.
		if isShortCircuitLeft(node) {
			return x
		}
		return box(x)
	}
	if (l.isWidenedExpr(x) || l.isWidenedRef(node) || l.isWidenedAssignment(node)) && narrow != nil && isNarrowing(union, narrow) {
		if l.testsAnyValue(node) {
			if isShortCircuitLeft(node) {
				l.recordWidened(x, narrow)
				return x
			}
			return box(x)
		}
		if flowsIntoNullishOrFallback(node) {
			if outerCtx := l.orContextualType(node); outerCtx != nil {
				if outerCtx == ir.Value {
					l.recordWidened(x, narrow)
					return x
				}
				accepted := outerCtx
				var extra []ir.Type
				if holdsMember(union, ir.Null) && !holdsMember(accepted, ir.Null) {
					extra = append(extra, ir.Null)
				}
				if holdsMember(union, ir.Undefined) && !holdsMember(accepted, ir.Undefined) {
					extra = append(extra, ir.Undefined)
				}
				if flowsIntoOrFallback(node) {
					for _, m := range union.Members {
						if !holdsMember(accepted, m) && l.isDefinitelyFalsyNodeMember(node, m) {
							extra = append(extra, m)
						}
					}
				}
				accepted = l.unionWith(accepted, extra)
				if targetHoldsType(accepted, union) {
					l.recordWidened(x, narrow)
					return x
				}
				if accepted != ir.Void && accepted != narrow && targetHoldsType(accepted, narrow) {
					res := &ir.FromUnion{X: box(x), To: accepted, AsIs: true}
					l.recordWidened(res, narrow)
					return res
				}
			}
		}
		if ctx := l.directContextualType(valueConsumer(node)); ctx != nil {
			if ctx == ir.Value || targetHoldsType(ctx, union) {
				l.recordWidened(x, narrow)
				return x
			}
			if ctx != ir.Void && ctx != narrow && targetHoldsType(ctx, narrow) {
				res := &ir.FromUnion{X: box(x), To: ctx, AsIs: true}
				l.recordWidened(res, narrow)
				return res
			}
		} else if c := valueConsumer(node); c.Parent != nil && c.Parent.Kind == ast.KindNonNullExpression {
			if nonNullU := l.withoutNullish(union); nonNullU != nil {
				if outerCtx := l.orContextualType(c.Parent); outerCtx != nil && (outerCtx == ir.Value || targetHoldsType(outerCtx, nonNullU)) {
					l.recordWidened(x, narrow)
					return x
				}
			}
		}
	}
	if narrow != nil && isNarrowing(union, narrow) {
		if node.Kind == ast.KindIdentifier && l.isLoose(l.readSymbol(node)) {
			if l.goesWhereUndefinedGoes(node) {
				return l.looseValue(x, narrow, node) // the value of a place undefined goes to (an optional property, `unknown`, an argument)
			}
			if l.isTestedOperand(node) {
				return x // tested for undefined: the union it holds
			}
			return l.looseRead(x, narrow, node) // it may be undefined, which tsc doesn't know (D-090)
		}
		return l.narrowedUnionRead(x, narrow, node)
	}
	if narrow != nil && narrow != union && !holdsAsItIs(narrow, union) && node.Kind == ast.KindIdentifier && l.isLoose(l.readSymbol(node)) {
		// A loose local narrowed to a type its union doesn't hold. In an instance (`T & Sq`
		// for a Ci T, code its undefined keeps from being dead, D-195): what it holds,
		// converted with a check where it is used. Elsewhere (a type predicate's class of an
		// interface): its own type once undefined is tested for, which its use converts as
		// it would the local's (D-067's check).
		if l.subst != nil && len(l.subst.parameters) > 0 {
			return box(x)
		}
		return &ir.FromUnion{X: x, To: l.withoutUndefined(union), Defined: true}
	}
	return x
}

// narrowedUnionRead is x, a value of a union read at node, as narrow, the member or smaller
// union tsc narrowed it to there.
func (l *lowerer) narrowedUnionRead(x ir.Expr, narrow ir.Type, node *ast.Node) ir.Expr {
	widened := l.isWidenedExpr(x) || l.isWidenedRef(node) || l.isWidenedAssignment(node)
	if !isCheckedClass(narrow) && (l.mayHaveChanged(node) || widened && narrow != ir.Void || l.isPredicateNarrowed(node) && narrow != ir.Void && (!cannotHoldArrayOrTuple(x.Type()) && cannotHoldArrayOrTuple(narrow) || dropsMapMember(x.Type(), narrow))) {
		// Its value is checked as a dynamic value is (D-089, D-140): a tuple's or an object
		// type's too, whose narrowed read isn't (H11b review round 1). A widened local/property
		// or a union narrowed to a non-container type by a user type predicate or assertion
		// function is checked as-is so a lying guard or widened fallback throws TypeError rather
		// than emitting an unchecked C cast or smuggling a kept container (SPEC §3.4).
		read := &ir.FromUnion{X: box(x), To: narrow, AsIs: widened || !l.mayHaveChanged(node)}
		if l.mayHaveChanged(node) && !cannotHoldArrayOrTuple(x.Type()) && l.fixedTuplePrimitiveSlotType(node) == nil {
			l.staleNarrowings[read] = true
		}
		return read
	}
	return &ir.FromUnion{X: x, To: narrow}
}

// checkFixedTupleBranch verifies a fixed pre-rest primitive tuple slot (`t[0]`, `t?.[0]`)
// before it enters a typed union/type that can hold arrays or tuples, so runtime mutations
// like `t.shift()` throw TypeError rather than smuggling a kept array past D-094, without
// affecting raw valueExpression consumers (`console.log`, `typeof`, `Boolean`, etc.).
func (l *lowerer) checkFixedTupleBranch(expr ir.Expr, branch *ast.Node, target ir.Type, acceptsUndefined bool) ir.Expr {
	if expr == nil || target == nil || target == ir.Value || cannotHoldArrayOrTuple(expr.Type()) || cannotHoldArrayOrTuple(target) {
		return expr
	}
	slot := l.fixedTuplePrimitiveSlotType(rightValue(branch))
	if slot == nil {
		return expr
	}
	want := l.withUndefined(slot)
	if !targetHoldsType(target, want) {
		if !targetHoldsType(target, slot) {
			return expr
		}
		if !acceptsUndefined {
			want = slot
		}
	}
	return l.checkedConversion(box(expr), want, branch)
}

// fixedTuplePrimitiveSlotType reports the primitive/nullish IR type of node when node is
// an element access at a constant index strictly before any rest/variadic element of a
// tuple whose declared slot type is primitive or nullish; nil otherwise.
func (l *lowerer) fixedTuplePrimitiveSlotType(node *ast.Node) ir.Type {
	if node == nil || node.Kind != ast.KindElementAccessExpression {
		return nil
	}
	access := node.AsElementAccessExpression()
	index := ast.SkipParentheses(access.ArgumentExpression)
	objType := l.checker.GetNonNullableType(l.typeAt(access.Expression))
	if !checker.IsTupleType(objType) {
		return nil
	}
	flags := objType.TargetTupleType().ElementFlags()
	args := l.checker.GetTypeArguments(objType)
	var idx int
	if index.Kind == ast.KindNumericLiteral {
		n, err := strconv.Atoi(index.Text())
		if err != nil || n < 0 {
			return nil
		}
		idx = n
	} else if indexType := l.typeAt(index); indexType != nil && indexType.Flags()&checker.TypeFlagsNumberLiteral != 0 {
		v := float64(indexType.AsLiteralType().Value().(jsnum.Number))
		if v < 0 || math.Trunc(v) != v || v >= float64(len(flags)) {
			return nil
		}
		idx = int(v)
	} else {
		return nil
	}
	if idx >= len(flags) || idx >= len(args) {
		return nil
	}
	for i := 0; i <= idx; i++ {
		if flags[i]&checker.ElementFlagsVariable != 0 {
			return nil
		}
	}
	slotType := args[idx]
	if l.subst != nil {
		slotType = l.instantiate(slotType)
	}
	slotIR := l.irTypeOrNone(slotType, node)
	if slotIR != nil && slotIR != ir.Void && isPrimitiveOrNullishIR(slotIR) {
		return slotIR
	}
	return nil
}

// isCheckedClass reports whether t is a class, not a shape or a tuple: a union's value
// narrowed to it is checked to be an instance of it (D-067).
func isCheckedClass(t ir.Type) bool {
	class, ok := t.(*ir.Class)
	return ok && !class.Shape
}

// valueConsumer walks up parentheses, satisfies assertions, and comma right operands to
// the node whose parent consumes node's value (`(a, node)` passes node's value to its parent).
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

// rightValue walks down parentheses, satisfies assertions, and comma expressions to the
// expression whose value node produces.
func rightValue(node *ast.Node) *ast.Node {
	for {
		node = ast.SkipParentheses(node)
		if node.Kind == ast.KindSatisfiesExpression {
			node = node.Expression()
			continue
		}
		if node.Kind == ast.KindBinaryExpression && node.AsBinaryExpression().OperatorToken.Kind == ast.KindCommaToken {
			node = node.AsBinaryExpression().Right
			continue
		}
		return node
	}
}

// testsAnyValue reports whether node is an operand of a test that takes any value:
// `typeof`'s, an equality's (`===`, `!==`, `==`, `!=`), instanceof's left, a switch's, or
// the argument a type predicate narrows (`isCi(o.v)`, D-197).
func (l *lowerer) testsAnyValue(node *ast.Node) bool {
	node = valueConsumer(node)
	if node.Parent == nil {
		return false
	}
	switch parent := node.Parent; parent.Kind {
	case ast.KindTypeOfExpression, ast.KindSwitchStatement:
		return true
	case ast.KindCallExpression:
		return l.isPredicateArgument(parent, node)
	case ast.KindBinaryExpression:
		switch binary := parent.AsBinaryExpression(); binary.OperatorToken.Kind {
		case ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken, ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken:
			return true
		case ast.KindInstanceOfKeyword, ast.KindQuestionQuestionToken, ast.KindBarBarToken, ast.KindAmpersandAmpersandToken:
			return binary.Left == node
		}
	}
	return false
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

// mayLowerAsDynamicLeft reports whether left, on the left of `&&` or `||`, may lower to
// a union or ir.Value even though tsc narrowed it to a non-union type: a stale-narrowed
// property, keyed element or outer variable, a hoisted dynamic expression, or a nested
// short-circuit expression whose own left may widen (e.g. `(m[2] && "hi") || "fb"`).
func (l *lowerer) mayLowerAsDynamicLeft(left *ast.Node) bool {
	if k, ok := l.kept[left]; ok && isDynamic(k.Type()) {
		return true
	}
	inner := rightValue(left)
	if k, ok := l.kept[inner]; ok && isDynamic(k.Type()) {
		return true
	}
	if l.isWidenedRef(inner) {
		return true
	}
	if inner.Kind == ast.KindNonNullExpression {
		return l.mayLowerAsDynamicLeft(inner.Expression())
	}
	if inner.Kind == ast.KindBinaryExpression {
		b := inner.AsBinaryExpression()
		switch b.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			return l.isLooseIdentifier(b.Left) || l.isMatchElement(ast.SkipParentheses(b.Left)) || l.mayLowerAsDynamicLeft(b.Left) || l.mayLowerAsDynamicRight(b.Right)
		case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
			return l.isWidenedRef(b.Left) || l.mayLowerAsDynamicRight(b.Right)
		}
	}
	if inner.Kind == ast.KindConditionalExpression {
		cond := inner.AsConditionalExpression()
		return l.mayLowerAsDynamicRight(cond.WhenTrue) || l.mayLowerAsDynamicRight(cond.WhenFalse)
	}
	if l.isKeyedElement(inner) && l.isNarrowedProperty(inner) {
		return true
	}
	if !l.mayHaveChanged(inner) && !l.isPredicateNarrowed(inner) {
		return false
	}
	declared, narrowed := l.readTypes(inner)
	if declared == nil || declared == narrowed {
		return false
	}
	if l.subst != nil {
		declared = l.instantiate(declared)
	}
	return isUnion(l.irTypeOrNone(declared, inner))
}

// mayLowerAsDynamicRight reports whether right, on the right of `&&` or `||` or as a
// conditional branch, may widen to a dynamic type for an enclosing context (e.g.
// `String(n && (numLoose && 4))`).
func (l *lowerer) mayLowerAsDynamicRight(right *ast.Node) bool {
	if k, ok := l.kept[right]; ok && isDynamic(k.Type()) {
		return true
	}
	inner := rightValue(right)
	if k, ok := l.kept[inner]; ok && isDynamic(k.Type()) {
		return true
	}
	if l.isWidenedRef(inner) {
		return true
	}
	if inner.Kind == ast.KindNonNullExpression {
		return l.mayLowerAsDynamicRight(inner.Expression())
	}
	switch inner.Kind {
	case ast.KindBinaryExpression:
		b := inner.AsBinaryExpression()
		switch b.OperatorToken.Kind {
		case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			return l.isLooseIdentifier(b.Left) || l.isMatchElement(ast.SkipParentheses(b.Left)) || l.mayLowerAsDynamicLeft(b.Left) || l.mayLowerAsDynamicRight(b.Right)
		case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
			return l.isWidenedRef(b.Left) || l.mayLowerAsDynamicRight(b.Right)
		}
	case ast.KindConditionalExpression:
		cond := inner.AsConditionalExpression()
		return l.mayLowerAsDynamicRight(cond.WhenTrue) || l.mayLowerAsDynamicRight(cond.WhenFalse)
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
// provides (matching isUpcastOfMembers).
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
					return true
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

// directContextualType is the IR type directly expected by consumer's immediate parent
// place, climbing through enclosing short-circuits and conditionals that propagate
// context-widened falsy members.
func (l *lowerer) directContextualType(consumer *ast.Node) ir.Type {
	return l.directContextualTypeFor(consumer, consumer)
}

func satisfiesParent(node *ast.Node) *ast.Node {
	cur := node
	for cur != nil && cur.Parent != nil {
		if cur.Parent.Kind == ast.KindParenthesizedExpression {
			cur = cur.Parent
			continue
		}
		if cur.Parent.Kind == ast.KindSatisfiesExpression && cur.Parent.Expression() == cur {
			return cur.Parent
		}
		return nil
	}
	return nil
}

type literalPathStep struct {
	kind         int // 0: array/tuple elem, 1: array spread, 2: object property, 3: function/method return/yield, 4: Promise.resolve unwrap, 5: opaque yield* iterable (returns nil under satisfies)
	elemIdx      int
	propName     string
	literal      *ast.Node
	isAsync      bool
	isGen        bool
	isYield      bool
	isCalleeCall bool
}

// propertyKeyName returns the static property name of a PropertyAssignment, if known.
func (l *lowerer) propertyKeyName(prop *ast.Node) (string, bool) {
	name := prop.Name()
	if name == nil {
		return "", false
	}
	switch name.Kind {
	case ast.KindComputedPropertyName:
		return l.constantName(name)
	default:
		if sym := l.checker.GetSymbolAtLocation(name); sym != nil {
			return sym.Name, true
		}
		return name.Text(), true
	}
}

// arrayElementContextualType extracts the contextual checker type for element `elem`
// inside array/tuple literal `arrLit` given `arrLit`'s contextual checker type `contextual`.
func (l *lowerer) arrayElementContextualType(contextual *checker.Type, arrLit, elem *ast.Node) *checker.Type {
	if contextual == nil {
		return nil
	}
	if elem.Kind == ast.KindSpreadElement {
		if l.checker.IsArrayType(contextual) {
			return contextual
		}
		return nil
	}
	if checker.IsTupleType(contextual) {
		idx := -1
		for i, el := range arrLit.AsArrayLiteralExpression().Elements.Nodes {
			if el.Kind == ast.KindSpreadElement {
				break
			}
			if el == elem {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil
		}
		flags := contextual.TargetTupleType().ElementFlags()
		args := l.checker.GetTypeArguments(contextual)
		if idx < len(flags) && idx < len(args) && flags[idx]&checker.ElementFlagsVariable == 0 {
			return args[idx]
		}
		return nil
	}
	if l.checker.IsArrayType(contextual) {
		return l.checker.GetElementTypeOfArrayType(contextual)
	}
	return nil
}

// literalContextualType returns the checker contextual type for an array or object literal
// node without letting a `satisfies` target widen literals past the `satisfies`
// expression's own inferred type (or its outer consumer's type). Outside `satisfies`,
// it returns l.contextualType(node) unchanged.
func (l *lowerer) literalContextualType(node *ast.Node) *checker.Type {
	contextual, _ := l.literalContextualTypeEx(node)
	return contextual
}

// literalContextualTypeEx is literalContextualType, also returning elemOnly when node is
// an array literal directly yielded by `yield* [...]` under `satisfies` (where the
// inferred element type is known from the enclosing generator's yielded type).
func (l *lowerer) literalContextualTypeEx(node *ast.Node) (contextual *checker.Type, elemOnly *checker.Type) {
	if node == nil || isDestructuringSource(node) {
		return l.contextualType(node), nil
	}
	var steps []literalPathStep
	var outerSat *ast.Node
	var satStepCount int
	cur := node
	for cur != nil && cur.Parent != nil {
		parent := cur.Parent
		switch parent.Kind {
		case ast.KindParenthesizedExpression, ast.KindNonNullExpression:
			cur = parent
			continue
		case ast.KindAwaitExpression:
			if parent.Expression() != cur {
				goto doneWalk
			}
			cur = parent
			continue
		case ast.KindSatisfiesExpression:
			if parent.Expression() != cur {
				goto doneWalk
			}
			outerSat = parent
			satStepCount = len(steps)
			cur = parent
			continue
		case ast.KindSpreadElement:
			if parent.Parent != nil && parent.Parent.Kind == ast.KindArrayLiteralExpression {
				steps = append(steps, literalPathStep{kind: 1, literal: parent.Parent})
				cur = parent.Parent
				continue
			}
			goto doneWalk
		case ast.KindArrayLiteralExpression:
			idx := -1
			for i, el := range parent.AsArrayLiteralExpression().Elements.Nodes {
				if el.Kind == ast.KindSpreadElement {
					idx = -1
					break
				}
				if el == cur {
					idx = i
					break
				}
			}
			steps = append(steps, literalPathStep{kind: 0, elemIdx: idx, literal: parent})
			cur = parent
			continue
		case ast.KindPropertyAssignment:
			if parent.Initializer() != cur || parent.Parent == nil || parent.Parent.Kind != ast.KindObjectLiteralExpression {
				goto doneWalk
			}
			propName, ok := l.propertyKeyName(parent)
			if !ok {
				goto doneWalk
			}
			steps = append(steps, literalPathStep{kind: 2, propName: propName, literal: parent.Parent})
			cur = parent.Parent
			continue
		case ast.KindCallExpression:
			call := parent.AsCallExpression()
			if call.Expression == cur && len(steps) > 0 && steps[len(steps)-1].kind == 3 && !steps[len(steps)-1].isCalleeCall {
				// IIFE: `(() => ...)()` / `(async () => ...)()` / `(function () { ... })()`
				steps[len(steps)-1].isCalleeCall = true
				cur = parent
				continue
			}
			if len(call.Arguments.Nodes) == 1 && call.Arguments.Nodes[0] == cur {
				callee := ast.SkipParentheses(call.Expression)
				if callee.Kind == ast.KindPropertyAccessExpression {
					switch l.libMemberName(callee) {
					case "PromiseConstructor.resolve":
						if l.isPromiseType(l.typeAt(parent)) {
							steps = append(steps, literalPathStep{kind: 4})
							cur = parent
							continue
						}
					case "PromiseConstructor.all":
						if l.isPromiseType(l.typeAt(parent)) {
							steps = append(steps, literalPathStep{kind: 6})
							cur = parent
							continue
						}
					}
					if l.isObjectStatic(callee, "freeze") {
						cur = parent
						continue
					}
				}
			}
			goto doneWalk
		case ast.KindArrowFunction:
			if parent.Body() != cur || parent.Type() != nil {
				goto doneWalk
			}
			steps = append(steps, literalPathStep{
				kind:    3,
				isAsync: ast.HasSyntacticModifier(parent, ast.ModifierFlagsAsync),
			})
			cur = parent
			continue
		case ast.KindReturnStatement, ast.KindYieldExpression:
			isYield := parent.Kind == ast.KindYieldExpression
			isYieldStar := false
			if isYield {
				y := parent.AsYieldExpression()
				if y.Expression != cur {
					goto doneWalk
				}
				isYieldStar = y.AsteriskToken != nil
			} else if parent.Expression() != cur {
				goto doneWalk
			}
			fn := ast.GetContainingFunction(parent)
			if fn == nil || fn.Type() != nil {
				goto doneWalk
			}
			if isYieldStar {
				// Stepping into `yield* [elem]` and stepping into the generator's yielded element
				// cancel out when `steps` ends with an array element step (kind 0). When the
				// target literal IS the `yield* [...]` array itself (or a spread inside it),
				// record kind 5 so it returns nil under satisfies rather than falling back to
				// the wide satisfies contextual type.
				if len(steps) > 0 && steps[len(steps)-1].kind == 0 {
					steps = steps[:len(steps)-1]
				} else {
					steps = append(steps, literalPathStep{kind: 5})
				}
			}
			switch fn.Kind {
			case ast.KindArrowFunction:
				if isYield {
					goto doneWalk
				}
				steps = append(steps, literalPathStep{
					kind:    3,
					isAsync: ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync),
				})
				cur = fn
				continue
			case ast.KindFunctionExpression:
				isGen := fn.AsFunctionExpression().AsteriskToken != nil
				if isYield && !isGen {
					goto doneWalk
				}
				steps = append(steps, literalPathStep{
					kind:    3,
					isAsync: ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync),
					isGen:   isGen,
					isYield: isYield,
				})
				cur = fn
				continue
			case ast.KindMethodDeclaration:
				if fn.Parent == nil || fn.Parent.Kind != ast.KindObjectLiteralExpression {
					goto doneWalk
				}
				isGen := fn.AsMethodDeclaration().AsteriskToken != nil
				if isYield && !isGen {
					goto doneWalk
				}
				propName, ok := l.propertyKeyName(fn)
				if !ok {
					goto doneWalk
				}
				steps = append(steps,
					literalPathStep{
						kind:    3,
						isAsync: ast.HasSyntacticModifier(fn, ast.ModifierFlagsAsync),
						isGen:   isGen,
						isYield: isYield,
					},
					literalPathStep{kind: 2, propName: propName, literal: fn.Parent},
				)
				cur = fn.Parent
				continue
			case ast.KindGetAccessor:
				if isYield || fn.Parent == nil || fn.Parent.Kind != ast.KindObjectLiteralExpression {
					goto doneWalk
				}
				propName, ok := l.propertyKeyName(fn)
				if !ok {
					goto doneWalk
				}
				steps = append(steps, literalPathStep{kind: 2, propName: propName, literal: fn.Parent})
				cur = fn.Parent
				continue
			default:
				goto doneWalk
			}
		case ast.KindConditionalExpression:
			cond := parent.AsConditionalExpression()
			if cond.WhenTrue != cur && cond.WhenFalse != cur {
				goto doneWalk
			}
			cur = parent
			continue
		case ast.KindBinaryExpression:
			b := parent.AsBinaryExpression()
			switch b.OperatorToken.Kind {
			case ast.KindCommaToken, ast.KindAmpersandAmpersandToken:
				if b.Right != cur {
					goto doneWalk
				}
				cur = parent
				continue
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				cur = parent
				continue
			}
			goto doneWalk
		default:
			goto doneWalk
		}
	}
doneWalk:
	if outerSat == nil {
		return l.contextualType(node), nil
	}
	root := l.contextualType(outerSat)
	if root != nil && root.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
		root = nil
	}
	if root == nil {
		root = l.inferredResult(outerSat)
	}
	if root == nil {
		root = l.typeAt(outerSat)
	}
	if root == nil {
		return nil, nil
	}
	t := root
	for i := satStepCount - 1; i >= 0 && t != nil; i-- {
		step := steps[i]
		nonNull := l.checker.GetNonNullableType(t)
		if nonNull == nil {
			t = nil
			break
		}
		switch step.kind {
		case 0, 1: // array/tuple element or spread
			var seqType *checker.Type
			if nonNull.Flags()&checker.TypeFlagsUnion != 0 {
				var found *checker.Type
				ambiguous := false
				for _, m := range nonNull.Types() {
					if checker.IsTupleType(m) || l.checker.IsArrayType(m) {
						if found != nil {
							ambiguous = true
							break
						}
						found = m
					}
				}
				if !ambiguous {
					seqType = found
				}
			} else if checker.IsTupleType(nonNull) || l.checker.IsArrayType(nonNull) {
				seqType = nonNull
			}
			if seqType == nil {
				t = nil
				break
			}
			if step.kind == 1 {
				t = seqType
			} else if checker.IsTupleType(seqType) {
				flags := seqType.TargetTupleType().ElementFlags()
				args := l.checker.GetTypeArguments(seqType)
				if step.elemIdx >= 0 && step.elemIdx < len(flags) && step.elemIdx < len(args) && flags[step.elemIdx]&checker.ElementFlagsVariable == 0 {
					t = args[step.elemIdx]
				} else {
					t = nil
				}
			} else {
				t = l.checker.GetElementTypeOfArrayType(seqType)
			}
		case 2: // object property
			var propType *checker.Type
			resolveObj := func(obj *checker.Type) *checker.Type {
				if l.isObjectType(obj) {
					if prop := l.checker.GetPropertyOfType(obj, step.propName); prop != nil {
						return l.typeOfSymbol(prop)
					}
				}
				if l.hasIndexSignatures(obj) {
					if infos := l.checker.GetIndexInfosOfType(obj); len(infos) > 0 {
						return infos[0].ValueType()
					}
				}
				return nil
			}
			if nonNull.Flags()&checker.TypeFlagsUnion != 0 {
				var matching []*checker.Type
				ownLit := l.typeAt(step.literal)
				for _, m := range nonNull.Types() {
					if ownLit != nil && l.fitsLiteral(ownLit, m) && l.checker.IsTypeAssignableTo(ownLit, m) {
						if pt := resolveObj(m); pt != nil {
							matching = append(matching, pt)
						}
					}
				}
				if len(matching) == 0 {
					for _, m := range nonNull.Types() {
						if pt := resolveObj(m); pt != nil {
							matching = append(matching, pt)
						}
					}
				}
				if len(matching) == 1 {
					propType = matching[0]
				} else if len(matching) > 1 {
					propType = l.checker.GetUnionType(matching)
				}
			} else {
				propType = resolveObj(nonNull)
			}
			t = propType
		case 3: // function/method return or generator yield (or direct IIFE return)
			extractRet := func(fnType *checker.Type) *checker.Type {
				var ret *checker.Type
				if step.isCalleeCall {
					ret = fnType
				} else {
					sigs := l.checker.GetSignaturesOfType(fnType, checker.SignatureKindCall)
					if len(sigs) != 1 {
						return nil
					}
					ret = l.returnTypeOf(sigs[0])
				}
				if ret == nil {
					return nil
				}
				if step.isGen {
					yielded, returned, _ := l.iterationTypes(ret)
					if step.isYield {
						return yielded
					}
					return returned
				}
				if step.isAsync {
					if l.isPromiseType(ret) {
						if args := l.checker.GetTypeArguments(ret); len(args) > 0 {
							return args[0]
						}
					}
				}
				return ret
			}
			if nonNull.Flags()&checker.TypeFlagsUnion != 0 {
				var rets []*checker.Type
				for _, m := range nonNull.Types() {
					if r := extractRet(m); r != nil {
						rets = append(rets, r)
					}
				}
				if len(rets) == 1 {
					t = rets[0]
				} else if len(rets) > 1 {
					t = l.checker.GetUnionType(rets)
				} else {
					t = nil
				}
			} else {
				t = extractRet(nonNull)
			}
		case 4, 6: // Promise.resolve(...) (4) / Promise.all(...) (6) unwrap
			// Promise.all's direct argument holds PromiseLike<T> | T elements, never plain T.
			if step.kind == 6 && (i == 0 || (i == 1 && steps[0].kind == 0 && l.mayHoldThenable(l.typeAt(node)))) {
				return nil, nil
			}
			unwrapPromise := func(p *checker.Type) *checker.Type {
				if l.isPromiseType(p) {
					if args := l.checker.GetTypeArguments(p); len(args) > 0 {
						return args[0]
					}
				}
				return p
			}
			if nonNull.Flags()&checker.TypeFlagsUnion != 0 {
				var inners []*checker.Type
				for _, m := range nonNull.Types() {
					if in := unwrapPromise(m); in != nil {
						inners = append(inners, in)
					}
				}
				if len(inners) == 1 {
					t = inners[0]
				} else if len(inners) > 1 {
					t = l.checker.GetUnionType(inners)
				} else {
					t = nil
				}
			} else {
				t = unwrapPromise(nonNull)
			}
		case 5: // direct `yield* [...]` array literal under satisfies: return element type directly
			if i == 0 {
				return nil, l.instantiate(t)
			}
			t = nil
		}
	}
	if t == nil {
		return nil, nil
	}
	if node.Kind == ast.KindArrayLiteralExpression || node.Kind == ast.KindObjectLiteralExpression {
		return l.instantiateMade(t), nil
	}
	return l.instantiate(t), nil
}

// mayHoldPromise reports whether checker type t may hold a Promise or PromiseLike value.
func (l *lowerer) mayHoldPromise(t *checker.Type) bool {
	if t == nil {
		return false
	}
	if t.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
		return true
	}
	if t.Flags()&checker.TypeFlagsUnion != 0 {
		for _, member := range t.Types() {
			if l.mayHoldPromise(member) {
				return true
			}
		}
		return false
	}
	return l.isPromiseType(t)
}

// contextualIRType maps a checker contextual type to an IR type for short-circuit
// widening. When contextual is a union containing Promise/PromiseLike members (such as
// `T | PromiseLike<T>` from Promise resolve/then) alongside non-promise members, and
// valueNode itself cannot be a promise, strip the promise members so PromiseLike's
// dynamic representation (ir.Value) does not collapse a typed target T to any.
func (l *lowerer) contextualIRType(contextual *checker.Type, ctxNode, valueNode *ast.Node) ir.Type {
	if contextual == nil {
		return nil
	}
	if valueNode == nil {
		valueNode = ctxNode
	}
	if contextual.Flags()&checker.TypeFlagsUnion != 0 && !l.mayHoldPromise(l.typeAt(valueNode)) {
		var nonPromise []*checker.Type
		hasPromise := false
		for _, member := range contextual.Types() {
			if l.isPromiseType(member) {
				hasPromise = true
				continue
			}
			nonPromise = append(nonPromise, member)
		}
		if hasPromise && len(nonPromise) > 0 {
			contextual = l.checker.GetUnionType(nonPromise)
		}
	}
	return l.irTypeOrNone(contextual, ctxNode)
}

// mayCopyContainerElement reports whether converting an element of type srcElem to
// dstElem via pts_value_convert could silently copy a kept array, tuple, map, set, or
// record — directly or inside nested arrays, shapes, interfaces, or records (D-094).
func mayCopyContainerElement(srcElem, dstElem ir.Type) bool {
	return mayCopyContainerElementSeen(srcElem, dstElem, map[ir.Type]bool{})
}

func typeHoldsContainer(t ir.Type, seen map[ir.Type]bool) bool {
	if t == nil || t == ir.Value {
		return t == ir.Value
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch v := t.(type) {
	case *ir.Array, *ir.MapType:
		return true
	case *ir.Class:
		if v.Tuple {
			return true
		}
		if v.Shape {
			for _, f := range v.Fields {
				if typeHoldsContainer(f.Type, seen) {
					return true
				}
			}
		}
	case *ir.Interface:
		for _, f := range v.Fields {
			if typeHoldsContainer(f.Type, seen) {
				return true
			}
		}
	case *ir.Union:
		for _, m := range v.Members {
			if typeHoldsContainer(m, seen) {
				return true
			}
		}
	}
	return false
}

func mayCopyContainerElementSeen(srcElem, dstElem ir.Type, seen map[ir.Type]bool) bool {
	if srcElem == nil || dstElem == nil || srcElem == dstElem || dstElem == ir.Value {
		return false
	}
	if seen[dstElem] {
		return false
	}
	if !typeHoldsContainer(dstElem, map[ir.Type]bool{}) {
		return false
	}
	if srcElem == ir.Value {
		return true
	}
	seen[dstElem] = true
	var members []ir.Type
	if u, ok := srcElem.(*ir.Union); ok {
		members = u.Members
	} else {
		members = []ir.Type{srcElem}
	}
	for _, m := range members {
		if m == ir.Null || m == ir.Undefined || holdsMember(dstElem, m) {
			continue
		}
		if typeHoldsContainer(m, map[ir.Type]bool{}) {
			return true
		}
	}
	return false
}

func (l *lowerer) directContextualTypeFor(consumer, valueNode *ast.Node) ir.Type {
	parent := consumer.Parent
	if parent == nil {
		return nil
	}
	switch parent.Kind {
	case ast.KindVariableDeclaration:
		if parent.Initializer() != consumer {
			return nil
		}
		if parent.Type() == nil && parent.Name().Kind == ast.KindIdentifier {
			if sym := l.checker.GetSymbolAtLocation(parent.Name()); sym != nil {
				if loc := l.locals[sym]; loc != nil && l.widenedLocals[loc] {
					return loc.Type
				}
				if base := l.irTypeOrNone(l.typeOfSymbol(sym), parent.Name()); base != nil {
					if wide := l.widenedBindingType(sym, parent.Name(), base); wide != nil {
						return wide
					}
				}
			}
		}
	case ast.KindParameter:
		if parent.Initializer() != consumer {
			return nil
		}
	case ast.KindBindingElement:
		if parent.Initializer() != consumer {
			return nil
		}
		if sym := parent.Symbol(); sym != nil {
			return l.contextualIRType(l.typeOfSymbol(sym), consumer, valueNode)
		}
	case ast.KindReturnStatement, ast.KindArrowFunction:
		if l.function != nil && (l.function.Generator || l.function.Async || l.function.AsyncGenerator) {
			if parent.Kind == ast.KindArrowFunction && parent.Body() != consumer {
				return nil
			}
			return l.stateMachineReturnType(consumer)
		}
		if parent.Kind == ast.KindArrowFunction && parent.Body() != consumer {
			return nil
		}
		if l.function != nil && l.function.Result == ir.Value {
			if fnNode := l.funcNodes[l.function]; fnNode != nil {
				if sig := l.checker.GetSignatureFromDeclaration(fnNode); sig != nil {
					if ret := l.returnTypeOf(sig); ret != nil {
						return l.contextualIRType(ret, consumer, valueNode)
					}
				}
			}
		}
		return l.function.Result
	case ast.KindYieldExpression:
		if parent.AsYieldExpression().AsteriskToken != nil {
			return nil
		}
		if l.function != nil && l.function.AsyncGenerator && l.mayHoldThenable(l.typeAt(valueNode)) {
			return nil
		}
		yielded, _, _ := l.iterationTypes(l.generatorType())
		return l.irTypeOrNone(yielded, consumer)
	case ast.KindPropertyDeclaration:
		if parent.Initializer() != consumer {
			return nil
		}
		return l.contextualIRType(l.typeOfSymbol(parent.Symbol()), consumer, valueNode)
	case ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment:
		if shorthandDefaultTarget(consumer) == nil {
			if t := l.destructuringElementTargetType(parent.Parent, parent); t != nil {
				return t
			}
			return l.literalFieldType(parent)
		}
	case ast.KindArrayLiteralExpression:
		if t := l.destructuringElementTargetType(parent, consumer); t != nil {
			return t
		}
		if outer := l.directContextualTypeFor(valueConsumer(parent), valueNode); outer != nil {
			if arr, ok := outer.(*ir.Array); ok {
				if consumer.Kind == ast.KindSpreadElement {
					return arr
				}
				return arr.Elem
			}
			if tup, ok := outer.(*ir.Class); ok && tup.Tuple && consumer.Kind != ast.KindSpreadElement {
				for i, el := range parent.AsArrayLiteralExpression().Elements.Nodes {
					if el.Kind == ast.KindSpreadElement {
						break
					}
					if el == consumer && i < len(tup.Fields) {
						return tup.Fields[i].Type
					}
				}
			}
		}
		contextual, elemOnly := l.literalContextualTypeEx(parent)
		if elemOnly != nil && consumer.Kind != ast.KindSpreadElement {
			return l.contextualIRType(elemOnly, consumer, valueNode)
		}
		if contextual == nil || !checker.IsTupleType(contextual) && !l.checker.IsArrayType(contextual) {
			return nil
		}
		if elemCtx := l.arrayElementContextualType(contextual, parent, consumer); elemCtx != nil {
			return l.contextualIRType(elemCtx, consumer, valueNode)
		}
		return nil
	case ast.KindAsExpression:
		if parent.Expression() != consumer {
			return nil
		}
		return l.contextualIRType(l.typeAt(parent), parent, valueNode)
	case ast.KindNonNullExpression:
		if parent.Expression() != consumer {
			return nil
		}
		outer := l.directContextualTypeFor(valueConsumer(parent), valueNode)
		if outer == nil && (flowsIntoNullishOrFallback(parent) || flowsIntoOrFallback(parent)) {
			outer = l.orContextualType(parent)
		}
		if outer == nil || outer == ir.Value {
			return outer
		}
		var extra []ir.Type
		exprT := l.unNarrowedCheckerType(consumer)
		if exprT == nil {
			exprT = l.typeAt(consumer)
		}
		if exprT != nil {
			hasFlag := func(flag checker.TypeFlags) bool {
				if exprT.Flags()&flag != 0 {
					return true
				}
				if exprT.Flags()&checker.TypeFlagsUnion != 0 {
					for _, m := range exprT.Types() {
						if m.Flags()&flag != 0 {
							return true
						}
					}
				}
				return false
			}
			if hasFlag(checker.TypeFlagsNull) && !holdsMember(outer, ir.Null) {
				extra = append(extra, ir.Null)
			}
			if hasFlag(checker.TypeFlagsUndefined) && !holdsMember(outer, ir.Undefined) {
				extra = append(extra, ir.Undefined)
			}
			if flowsIntoOrFallback(parent) {
				for _, cand := range []ir.Type{ir.String, ir.Number, ir.Bool} {
					if !holdsMember(outer, cand) && l.isDefinitelyFalsyNodeMember(consumer, cand) {
						extra = append(extra, cand)
					}
				}
			}
		}
		return l.unionWith(outer, extra)
	case ast.KindCallExpression, ast.KindNewExpression:
		contextual := l.literalContextualType(consumer)
		if contextual == nil {
			return nil
		}
		if contextual.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
			return ir.Value
		}
		if !l.callsProgramFunction(parent) && !l.goesToTypeArgument(parent, consumer) {
			return nil
		}
		return l.contextualIRType(contextual, consumer, valueNode)
	case ast.KindConditionalExpression:
		cond := parent.AsConditionalExpression()
		if cond.WhenTrue != consumer && cond.WhenFalse != consumer {
			return nil
		}
		if t := l.directContextualTypeFor(valueConsumer(parent), valueNode); t != nil {
			return t
		}
		return l.contextualIRType(l.typeAt(parent), parent, valueNode)
	case ast.KindBinaryExpression:
		b := parent.AsBinaryExpression()
		switch b.OperatorToken.Kind {
		case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
			if b.Right != consumer {
				return nil
			}
			if contextual := l.contextualType(consumer); contextual != nil {
				return l.contextualIRType(contextual, consumer, valueNode)
			}
			if declared, _ := l.readTypes(b.Left); declared != nil {
				if l.subst != nil {
					declared = l.instantiate(declared)
				}
				return l.contextualIRType(declared, b.Left, valueNode)
			}
			return nil
		case ast.KindAmpersandAmpersandToken:
			return l.directContextualTypeFor(valueConsumer(parent), valueNode)
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			if b.Right != consumer {
				return nil
			}
			return l.directContextualTypeFor(valueConsumer(parent), valueNode)
		default:
			return nil
		}
	default:
		return nil
	}
	contextual := l.contextualType(consumer)
	if contextual == nil {
		return nil
	}
	return l.contextualIRType(contextual, consumer, valueNode)
}

// acceptsAllFalsy reports whether node's context accepts any falsy value as it is: left of
// `??` or `||`, direct `any`/`unknown` contextual place (`String(...)`, `console.log(...)`,
// `unknown`), template span, `typeof`, equality, `switch`, or inside a conditional branch
// or short-circuit whose own context accepts all falsy values.
func (l *lowerer) acceptsAllFalsy(node *ast.Node) bool {
	consumer := valueConsumer(node)
	if consumer.Parent == nil {
		return false
	}
	if l.directContextualType(consumer) == ir.Value {
		return true
	}
	switch parent := consumer.Parent; parent.Kind {
	case ast.KindTemplateSpan, ast.KindTypeOfExpression, ast.KindSwitchStatement:
		return true
	case ast.KindConditionalExpression:
		cond := parent.AsConditionalExpression()
		return (cond.WhenTrue == consumer || cond.WhenFalse == consumer) && l.acceptsAllFalsy(parent)
	case ast.KindBinaryExpression:
		b := parent.AsBinaryExpression()
		switch b.OperatorToken.Kind {
		case ast.KindEqualsEqualsEqualsToken, ast.KindExclamationEqualsEqualsToken, ast.KindEqualsEqualsToken, ast.KindExclamationEqualsToken:
			return true
		case ast.KindQuestionQuestionToken, ast.KindBarBarToken:
			return b.Left == consumer || b.Right == consumer && l.acceptsAllFalsy(parent)
		case ast.KindAmpersandAmpersandToken:
			return l.acceptsAllFalsy(parent)
		}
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

// shortCircuitAndResult returns the IR result type of `left && right` (node) when x has
// type xType and tsc's result type is base. When x may hold falsy values outside base (a
// loose local's or match element's undefined, or a stale-narrowed reference's falsy
// members), widen base only by the falsy members that node's context accepts, keeping a
// typed union (never unnecessary ir.Value). Elsewhere keep base so keepShortCircuitValue
// throws checked TypeError instead of smuggling undefined or null.
func (l *lowerer) shortCircuitAndResult(node *ast.Node, xType, base ir.Type) ir.Type {
	if base == ir.Value {
		return base
	}
	if !isDynamic(xType) {
		if neverFalsy(xType) || holdsMember(base, xType) || xType == ir.Void {
			return base
		}
		if l.acceptsAllFalsy(node) {
			return l.unionWith(base, []ir.Type{xType})
		}
		if ctxIR := l.directContextualType(valueConsumer(node)); ctxIR != nil && holdsMember(ctxIR, xType) {
			return l.unionWith(base, []ir.Type{xType})
		}
		return base
	}
	if u, ok := xType.(*ir.Union); ok {
		var missing []ir.Type
		for _, m := range u.Members {
			if !neverFalsy(m) && !holdsMember(base, m) {
				missing = append(missing, m)
			}
		}
		if len(missing) == 0 {
			return base
		}
		if l.acceptsAllFalsy(node) {
			return l.unionWith(base, missing)
		}
		ctxIR := l.directContextualType(valueConsumer(node))
		if ctxIR == nil {
			return base
		}
		var accepted []ir.Type
		for _, m := range missing {
			if holdsMember(ctxIR, m) {
				accepted = append(accepted, m)
			}
		}
		if len(accepted) == 0 {
			return base
		}
		return l.unionWith(base, accepted)
	}
	// xType == ir.Value (e.g. a narrowed keyed element or any): widen to ir.Value only when
	// the context accepts every value; for a typed contextual union, widen only by its
	// falsy members not already in base.
	if l.acceptsAllFalsy(node) {
		return ir.Value
	}
	if ctxU, ok := l.directContextualType(valueConsumer(node)).(*ir.Union); ok {
		var accepted []ir.Type
		for _, m := range ctxU.Members {
			if !neverFalsy(m) && !holdsMember(base, m) {
				accepted = append(accepted, m)
			}
		}
		if len(accepted) > 0 {
			return l.unionWith(base, accepted)
		}
	}
	return base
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

// isPrimitiveOrNullishIR reports whether t can only hold primitive, null, undefined, or
// void values at run time (never an array, tuple, object, or dynamic ir.Value).
func isPrimitiveOrNullishIR(t ir.Type) bool {
	if t == nil {
		return false
	}
	if u, ok := t.(*ir.Union); ok {
		for _, m := range u.Members {
			if !isPrimitiveOrNullishIR(m) {
				return false
			}
		}
		return len(u.Members) > 0
	}
	return ir.IsNumeric(t) || t == ir.Bool || t == ir.String || t == ir.Null || t == ir.Undefined || t == ir.Void
}

// cannotHoldArrayOrTuple reports whether a value of IR type t can never be an array or
// tuple at run time (primitives, null/undefined/void, non-tuple classes/shapes, non-empty
// interfaces, functions, maps/sets/records, and unions solely of those; empty interfaces
// and ir.Value stay false).
func cannotHoldArrayOrTuple(t ir.Type) bool {
	if t == nil {
		return false
	}
	switch t := t.(type) {
	case *ir.Union:
		for _, m := range t.Members {
			if !cannotHoldArrayOrTuple(m) {
				return false
			}
		}
		return len(t.Members) > 0
	case *ir.Class:
		return !t.Tuple
	case *ir.Interface:
		return len(t.Fields) > 0 || len(t.Methods) > 0
	case *ir.FuncType, *ir.MapType:
		return true
	}
	return isPrimitiveOrNullishIR(t)
}

// exprMentionsLocal reports whether expr references local anywhere inside it.
func exprMentionsLocal(local *ir.Local, expr ir.Expr) bool {
	if expr == nil {
		return false
	}
	switch e := expr.(type) {
	case *ir.LocalRef:
		return e.Local == local
	case *ir.Assign:
		return e.Local == local || exprMentionsLocal(local, e.Value)
	case *ir.Unary:
		return exprMentionsLocal(local, e.X)
	case *ir.Binary:
		return exprMentionsLocal(local, e.X) || exprMentionsLocal(local, e.Y)
	case *ir.Logical:
		return exprMentionsLocal(local, e.X) || exprMentionsLocal(local, e.Y)
	case *ir.Conditional:
		return exprMentionsLocal(local, e.Cond) || exprMentionsLocal(local, e.Then) || exprMentionsLocal(local, e.Else)
	case *ir.Sequence:
		return exprMentionsLocal(local, e.X) || exprMentionsLocal(local, e.Y)
	case *ir.Bind:
		return exprMentionsLocal(local, e.Value) || (e.Local != local && exprMentionsLocal(local, e.In))
	case *ir.ToUnion:
		return exprMentionsLocal(local, e.X)
	case *ir.FromUnion:
		return exprMentionsLocal(local, e.X)
	case *ir.Published:
		return exprMentionsLocal(local, e.X)
	case *ir.Truthy:
		return exprMentionsLocal(local, e.X)
	case *ir.IsNullish:
		return exprMentionsLocal(local, e.X)
	case *ir.Convert:
		return exprMentionsLocal(local, e.X)
	case *ir.ClassCast:
		return exprMentionsLocal(local, e.X)
	case *ir.InstanceOf:
		return exprMentionsLocal(local, e.X)
	case *ir.HasField:
		return exprMentionsLocal(local, e.X)
	case *ir.IsAbsent:
		return exprMentionsLocal(local, e.X)
	case *ir.HasKey:
		return exprMentionsLocal(local, e.X)
	case *ir.ToString:
		return exprMentionsLocal(local, e.X)
	case *ir.Box:
		return exprMentionsLocal(local, e.X)
	case *ir.RestArgs:
		return exprMentionsLocal(local, e.X)
	case *ir.SpreadArg:
		return exprMentionsLocal(local, e.X)
	case *ir.FieldRef:
		return exprMentionsLocal(local, e.X)
	case *ir.SetField:
		return exprMentionsLocal(local, e.X) || exprMentionsLocal(local, e.Value)
	case *ir.FamilyField:
		return exprMentionsLocal(local, e.X)
	case *ir.FamilySetField:
		return exprMentionsLocal(local, e.X) || exprMentionsLocal(local, e.Value)
	case *ir.FamilyCall:
		if exprMentionsLocal(local, e.X) {
			return true
		}
		for _, a := range e.Args {
			if exprMentionsLocal(local, a) {
				return true
			}
		}
		return false
	case *ir.New:
		if e.Ready == local {
			return true
		}
		for _, a := range e.Args {
			if exprMentionsLocal(local, a) {
				return true
			}
		}
		return false
	case *ir.NewObject:
		if exprMentionsLocal(local, e.OrderOf) {
			return true
		}
		for _, v := range e.Values {
			if exprMentionsLocal(local, v) {
				return true
			}
		}
		return false
	case *ir.NewArray:
		if exprMentionsLocal(local, e.Length) {
			return true
		}
		for _, elem := range e.Elems {
			if exprMentionsLocal(local, elem) {
				return true
			}
		}
		return false
	case *ir.NewMap:
		return exprMentionsLocal(local, e.From)
	case *ir.ArrayCall:
		for _, a := range e.Args {
			if exprMentionsLocal(local, a) {
				return true
			}
		}
		return false
	case *ir.MapCall:
		for _, a := range e.Args {
			if exprMentionsLocal(local, a) {
				return true
			}
		}
		return false
	case *ir.Call:
		if exprMentionsLocal(local, e.Closure) {
			return true
		}
		for _, a := range e.Args {
			if exprMentionsLocal(local, a) {
				return true
			}
		}
		return false
	case *ir.CallBuiltin:
		for _, a := range e.Args {
			if exprMentionsLocal(local, a) {
				return true
			}
		}
		return false
	case *ir.CallValue:
		if exprMentionsLocal(local, e.Callee) {
			return true
		}
		for _, a := range e.Args {
			if exprMentionsLocal(local, a) {
				return true
			}
		}
		return false
	case *ir.VirtualCall:
		for _, a := range e.Args {
			if exprMentionsLocal(local, a) {
				return true
			}
		}
		return false
	case *ir.InterfaceCall:
		for _, a := range e.Args {
			if exprMentionsLocal(local, a) {
				return true
			}
		}
		return false
	case *ir.InstanceCall:
		if exprMentionsLocal(local, e.X) || exprMentionsLocal(local, e.ByKey) || exprMentionsLocal(local, e.This) || exprMentionsLocal(local, e.Otherwise) {
			return true
		}
		for _, a := range e.Args {
			if exprMentionsLocal(local, a) {
				return true
			}
		}
		return false
	case *ir.MakeClosure:
		return e.Func != nil && slices.Contains(e.Func.Captures, local)
	}
	return false
}

// localDoesNotEscape reports whether local (a compiler-introduced ir.Bind temp) never
// escapes into a variable, field, container, or function call inside expr.
func localDoesNotEscape(local *ir.Local, expr ir.Expr) bool {
	if expr == nil {
		return true
	}
	switch e := expr.(type) {
	case *ir.LocalRef:
		return true
	case *ir.ToUnion:
		return localDoesNotEscape(local, e.X)
	case *ir.FromUnion:
		return localDoesNotEscape(local, e.X)
	case *ir.Box:
		return localDoesNotEscape(local, e.X)
	case *ir.Published:
		return localDoesNotEscape(local, e.X)
	case *ir.Truthy:
		return localDoesNotEscape(local, e.X)
	case *ir.IsNullish:
		return localDoesNotEscape(local, e.X)
	case *ir.Unary:
		return localDoesNotEscape(local, e.X)
	case *ir.Convert:
		return localDoesNotEscape(local, e.X)
	case *ir.ClassCast:
		return localDoesNotEscape(local, e.X)
	case *ir.InstanceOf:
		return localDoesNotEscape(local, e.X)
	case *ir.HasField:
		return localDoesNotEscape(local, e.X)
	case *ir.IsAbsent:
		return localDoesNotEscape(local, e.X)
	case *ir.HasKey:
		return localDoesNotEscape(local, e.X)
	case *ir.ToString:
		return localDoesNotEscape(local, e.X)
	case *ir.Binary:
		return localDoesNotEscape(local, e.X) && localDoesNotEscape(local, e.Y)
	case *ir.Conditional:
		return localDoesNotEscape(local, e.Cond) && localDoesNotEscape(local, e.Then) && localDoesNotEscape(local, e.Else)
	case *ir.Logical:
		return localDoesNotEscape(local, e.X) && localDoesNotEscape(local, e.Y)
	case *ir.Sequence:
		return localDoesNotEscape(local, e.X) && localDoesNotEscape(local, e.Y)
	case *ir.Bind:
		if exprMentionsLocal(local, e.Value) {
			if !localDoesNotEscape(local, e.Value) || !localDoesNotEscape(e.Local, e.In) {
				return false
			}
		}
		if e.Local == local {
			return true
		}
		return localDoesNotEscape(local, e.In)
	case *ir.ArrayCall:
		switch e.Op {
		case ir.ArrayLength, ir.ArraySetLength, ir.ArrayReverse, ir.ArraySort, ir.ArraySortWith, ir.ArrayFill,
			ir.ArraySplice, ir.ArrayCopy, ir.ArraySlice, ir.ArrayHas, ir.ArrayIndexOf,
			ir.ArrayLastIndexOf, ir.ArrayIncludes, ir.ArrayJoin, ir.ArrayKeys, ir.ArrayWith:
			if len(e.Args) > 0 && !localDoesNotEscape(local, e.Args[0]) {
				return false
			}
			for _, a := range e.Args[1:] {
				if exprMentionsLocal(local, a) {
					return false
				}
			}
			return true
		}
	}
	return !exprMentionsLocal(local, expr)
}

// constFreshAt reports whether decl, a non-exported const VariableDeclaration, is used
// exactly once in its source file and no loop, function, or class boundary can execute
// that use more than once for the same declaration (enforcing D-094).
func (l *lowerer) constFreshAt(decl *ast.Node) bool {
	if decl == nil || decl.Kind != ast.KindVariableDeclaration || decl.Initializer() == nil {
		return false
	}
	if decl.Parent.Flags&ast.NodeFlagsConst == 0 || ast.HasSyntacticModifier(decl.Parent.Parent, ast.ModifierFlagsExport) {
		return false
	}
	symbol := l.checker.GetSymbolAtLocation(decl.Name())
	if symbol == nil {
		return false
	}
	uses := 0
	var useIdent *ast.Node
	name := decl.Name().Text()
	var visit func(n *ast.Node) bool
	visit = func(n *ast.Node) bool {
		if ast.IsTypeNode(n) {
			return false
		}
		if n.Kind == ast.KindIdentifier && n != decl.Name() && n.Text() == name && l.valueSymbolAt(n) == symbol {
			uses++
			useIdent = n
		}
		return uses > 1 || n.ForEachChild(visit)
	}
	ast.GetSourceFileOfNode(decl).AsNode().ForEachChild(visit)
	if uses != 1 || useIdent == nil {
		return false
	}
	for scope, child := useIdent.Parent, useIdent; scope != nil; scope, child = scope.Parent, scope {
		if repeats(scope, child) {
			return false
		}
		if scope.Pos() <= decl.Pos() && decl.End() <= scope.End() {
			return true
		}
		if ast.IsFunctionLike(scope) || ast.IsClassLike(scope) {
			return false
		}
	}
	return false
}

// isNewNullableArrayIR reports whether the lowered IR expression x can only evaluate to
// freshly created arrays/tuples (never an aliased/kept container) or primitive/nullish
// values at run time. Because it inspects the lowered IR directly, it never trusts stale
// TypeScript narrowings, unsafe casts, or variadic-tuple element types.
func (l *lowerer) isNewNullableArrayIR(x ir.Expr, bindVals map[*ir.Local]ir.Expr, seen map[*ir.Local]bool) bool {
	if x == nil {
		return false
	}
	switch e := x.(type) {
	case *ir.FromUnion:
		// Checked unboxing to a non-container type (or an unboxed non-stale narrowing to a
		// primitive/nullish type or from a non-container union) can never produce an array
		// or tuple, except stale-narrowed reads of container unions (marked by
		// narrowedUnionRead so D-094 rejects them consistently).
		if e.To != ir.Void && !l.staleNarrowings[e] {
			if e.X.Type() == ir.Value {
				if cannotHoldArrayOrTuple(e.To) {
					return true
				}
			} else if cannotHoldArrayOrTuple(e.X.Type()) || isPrimitiveOrNullishIR(e.To) {
				return true
			}
		}
		return l.isNewNullableArrayIR(e.X, bindVals, seen)
	case *ir.ToUnion:
		return l.isNewNullableArrayIR(e.X, bindVals, seen)
	case *ir.Box:
		return l.isNewNullableArrayIR(e.X, bindVals, seen)
	case *ir.Published:
		return l.isNewNullableArrayIR(e.X, bindVals, seen)
	case *ir.Sequence:
		return l.isNewNullableArrayIR(e.Y, bindVals, seen)
	case *ir.Bind:
		if cannotHoldArrayOrTuple(e.Type()) {
			return true
		}
		next := make(map[*ir.Local]ir.Expr, len(bindVals)+1)
		maps.Copy(next, bindVals)
		if localDoesNotEscape(e.Local, e.In) {
			next[e.Local] = e.Value
		}
		return l.isNewNullableArrayIR(e.In, next, seen)
	case *ir.Conditional:
		if b, ok := e.Cond.(*ir.BoolConst); ok {
			if b.Value {
				return l.isNewNullableArrayIR(e.Then, bindVals, seen)
			}
			return l.isNewNullableArrayIR(e.Else, bindVals, seen)
		}
		thenVals, elseVals := bindVals, bindVals
		if truthy, ok := e.Cond.(*ir.Truthy); ok {
			if ref, ok := truthy.X.(*ir.LocalRef); ok {
				if _, bound := bindVals[ref.Local]; bound {
					elseVals = make(map[*ir.Local]ir.Expr, len(bindVals))
					maps.Copy(elseVals, bindVals)
					elseVals[ref.Local] = &ir.BoolConst{Value: false}
				}
			}
		} else if nullish, ok := e.Cond.(*ir.IsNullish); ok {
			if ref, ok := nullish.X.(*ir.LocalRef); ok {
				if _, bound := bindVals[ref.Local]; bound {
					thenVals = make(map[*ir.Local]ir.Expr, len(bindVals))
					maps.Copy(thenVals, bindVals)
					thenVals[ref.Local] = &ir.NullConst{}
				}
			}
		}
		return l.isNewNullableArrayIR(e.Then, thenVals, seen) &&
			l.isNewNullableArrayIR(e.Else, elseVals, seen)
	case *ir.Logical:
		if e.Op == ir.And {
			return l.isNewNullableArrayIR(e.Y, bindVals, seen)
		}
		return l.isNewNullableArrayIR(e.X, bindVals, seen) &&
			l.isNewNullableArrayIR(e.Y, bindVals, seen)
	case *ir.NewArray:
		return true
	case *ir.NewObject:
		return e.Shape != nil && e.Shape.Tuple
	case *ir.ArrayCall:
		switch e.Op {
		case ir.ArraySlice, ir.ArraySplice, ir.ArrayConcat, ir.ArrayFlat,
			ir.ArrayCopy, ir.ArrayWith, ir.ArrayKeys, ir.ArraySpread:
			return true
		case ir.ArraySort, ir.ArraySortWith, ir.ArrayReverse, ir.ArrayFill:
			if len(e.Args) > 0 {
				return l.isNewNullableArrayIR(e.Args[0], bindVals, seen)
			}
			return false
		case ir.ArrayElement, ir.ArrayPop, ir.ArrayShift, ir.ArrayAt:
			if len(e.Args) > 0 {
				if arr, ok := e.Args[0].Type().(*ir.Array); ok && cannotHoldArrayOrTuple(arr.Elem) {
					return true
				}
			}
			return false
		}
	case *ir.MapCall:
		if e.Op == ir.MapGet && e.Map != nil && cannotHoldArrayOrTuple(e.Map.Value) {
			return true
		}
	case *ir.CallBuiltin:
		switch e.Builtin {
		case ir.StringSplit, ir.ArrayFromString, ir.ValueKeys, ir.ValueKeyArray, ir.ValueToArray,
			ir.ValueValues, ir.ValueEntries, ir.IterationRest,
			ir.StringElement, ir.StringAt, ir.StringCodePointAt, ir.JSONStringify:
			return true
		}
	case *ir.Call:
		if e.Func != nil {
			if e.Func.Builds && isArray(e.Func.Result) {
				return true
			}
			if l.nonContainerFns[e.Func] {
				return true
			}
			switch e.Func.Extern {
			case "pts_typed_array_at", "pts_typed_array_element", "pts_typed_array_to_array",
				"pts_regexp_exec", "pts_string_match", "pts_string_split_value":
				return true
			}
		}
	case *ir.LocalRef:
		if cannotHoldArrayOrTuple(e.Local.Type) {
			return true
		}
		if seen[e.Local] {
			return false
		}
		if val, ok := bindVals[e.Local]; ok {
			nextSeen := make(map[*ir.Local]bool, len(seen)+1)
			maps.Copy(nextSeen, seen)
			nextSeen[e.Local] = true
			return l.isNewNullableArrayIR(val, bindVals, nextSeen)
		}
		if l.hoistedFresh[e.Local] {
			return true
		}
		if decl := l.constDecls[e.Local]; decl != nil && l.constFreshAt(decl) {
			nextSeen := make(map[*ir.Local]bool, len(seen)+1)
			maps.Copy(nextSeen, seen)
			nextSeen[e.Local] = true
			return l.isNewNullableArrayIR(l.constInits[e.Local], nil, nextSeen)
		}
		return false
	}
	return cannotHoldArrayOrTuple(x.Type())
}

// narrowedIncludes reports whether tsc's narrowed non-nullish IR type includes member m.
func narrowedIncludes(narrowed, m ir.Type) bool {
	if narrowed == nil {
		return false
	}
	if u, ok := narrowed.(*ir.Union); ok {
		return u.Has(m)
	}
	return narrowed == m
}

// rejectsKeptContainerCopy enforces D-094 when a non-nullish union member m in `||` or
// `??` is a mutable container converting to a different container type in target: copying
// a kept array, map, set or tuple would lose subsequent mutations, while raw aliasing is
// unsound (e.g. pushing Base into Sub[]). Fresh arrays and read-only call arguments are
// allowed to copy as in convert().
func (l *lowerer) rejectsKeptContainerCopy(m, target ir.Type, wholeNode *ast.Node, leftIR ir.Expr, allowDynamicArray bool) bool {
	var targets []ir.Type
	if tu, ok := target.(*ir.Union); ok {
		targets = tu.Members
	} else {
		targets = []ir.Type{target}
	}
	consumer := valueConsumer(wholeNode)
	for _, tm := range targets {
		if m == tm {
			continue
		}
		switch {
		case isArray(m) && !isDynamicArray(m) && isArray(tm):
			if allowDynamicArray && isDynamicArray(tm) {
				continue
			}
			if (l.isNewNullableArrayIR(leftIR, nil, nil) || l.isReadOnlyArgument(consumer)) && !l.copiesInstanceElements(tm, wholeNode) {
				continue
			}
			l.reportKeptCopy(m, tm, wholeNode)
			return true
		case isMap(m) && isMap(tm):
			mm, tmMap := m.(*ir.MapType), tm.(*ir.MapType)
			if mm.Record == tmMap.Record && (mm.Value == nil) == (tmMap.Value == nil) {
				l.notSupportedYet(wholeNode, fmt.Sprintf("converting %s to %s is", m, tm))
				return true
			}
		case isTuple(m) && (isTuple(tm) || isArray(tm)):
			if isArray(tm) && (l.isNewNullableArrayIR(leftIR, nil, nil) || l.isReadOnlyArgument(consumer)) && !l.copiesInstanceElements(tm, wholeNode) {
				continue
			}
			l.notSupportedYet(wholeNode, fmt.Sprintf("using a `%s` as a `%s` is", m, tm))
			return true
		}
	}
	return false
}

// keepShortCircuitValue converts x, the kept operand of a short-circuit operator (`&&`,
// `||`, `??`, `&&=`, `||=`, `??=`), to target. leftIR is the lowered IR expression of
// leftNode before binding into a temp (used for D-094 freshness proofs). When falsy is
// true (`&&`/`&&=`), x is known to be falsy; otherwise (`||`/`??`), x is known to be
// non-nullish. Every member x can still hold must be checked against target rather than
// cast unchecked.
func (l *lowerer) keepShortCircuitValue(x, leftIR ir.Expr, target ir.Type, falsy bool, wholeNode, leftNode *ast.Node) ir.Expr {
	if target == ir.Value {
		return box(x)
	}
	if x.Type() == target {
		return x
	}
	if falsy {
		if neverFalsy(target) {
			return throwTypeMismatch(target)
		}
		if u, ok := x.Type().(*ir.Union); ok {
			var missing []ir.Type
			for _, m := range u.Members {
				if !neverFalsy(m) && !holdsMember(target, m) {
					missing = append(missing, m)
				}
			}
			if len(missing) == 0 {
				return fromUnion(x, target)
			}
			if len(missing) == 1 && missing[0] == ir.Undefined {
				return &ir.FromUnion{X: x, To: target, Defined: true}
			}
		} else if x.Type() != ir.Value {
			return l.convert(x, target, leftNode)
		}
		if tu, ok := target.(*ir.Union); ok {
			var falsyMembers []ir.Type
			for _, m := range tu.Members {
				if !neverFalsy(m) {
					falsyMembers = append(falsyMembers, m)
				}
			}
			switch len(falsyMembers) {
			case 0:
				return throwTypeMismatch(target)
			case 1:
				checked := l.checkedConversion(x, falsyMembers[0], wholeNode)
				if checked == nil {
					return nil
				}
				return &ir.ToUnion{X: checked, To: tu}
			default:
				checked := l.checkedConversion(x, l.unionOf(falsyMembers), wholeNode)
				if checked == nil {
					return nil
				}
				return &ir.ToUnion{X: checked, To: tu}
			}
		}
		if isCheckable(target) {
			return l.checkedConversion(x, target, wholeNode)
		}
		return throwTypeMismatch(target)
	}
	if u, ok := x.Type().(*ir.Union); ok {
		narrowed := l.irTypeOrNone(l.checker.GetNonNullableType(l.typeAt(leftNode)), leftNode)
		allHeld := true
		unnarrowedArrayCopy := false
		unnarrowedMapCopy := false
		for _, m := range u.Members {
			if m != ir.Null && m != ir.Undefined && !holdsMember(target, m) {
				allHeld = false
				if narrowedIncludes(narrowed, m) {
					if l.rejectsKeptContainerCopy(m, target, wholeNode, leftIR, false) {
						return nil
					}
				} else if _, isMap := m.(*ir.MapType); isMap {
					unnarrowedMapCopy = true
				} else if !cannotHoldArrayOrTuple(m) {
					unnarrowedArrayCopy = true
				}
			}
		}
		if allHeld {
			return fromUnion(x, target)
		}
		checked := l.checkedProgramConversion(x, target, wholeNode)
		if fu, ok := checked.(*ir.FromUnion); ok {
			if unnarrowedMapCopy ||
				unnarrowedArrayCopy && !l.isNewNullableArrayIR(leftIR, nil, nil) && !l.isReadOnlyArgument(valueConsumer(wholeNode)) {
				fu.AsIs = true
			} else {
				l.allowedCopies[fu] = true
			}
		}
		return checked
	}
	if x.Type() == ir.Value {
		if !l.isDynamicSource(leftNode) {
			narrowed := l.irTypeOrNone(l.checker.GetNonNullableType(l.typeAt(leftNode)), leftNode)
			needsCopy := false
			if narrowed != nil {
				var members []ir.Type
				if nu, ok := narrowed.(*ir.Union); ok {
					members = nu.Members
				} else {
					members = []ir.Type{narrowed}
				}
				for _, m := range members {
					if m != ir.Null && m != ir.Undefined && !holdsMember(target, m) {
						if l.rejectsKeptContainerCopy(m, target, wholeNode, leftIR, true) {
							return nil
						}
						if hasRecordType(target) && isObject(m) || isArray(m) && !isDynamicArray(m) || isTuple(m) {
							needsCopy = true
						}
					}
				}
			}
			if needsCopy && (mayHoldMap(target) || !cannotHoldArrayOrTuple(target)) &&
				narrowed != nil && narrowed != ir.Void && narrowed != ir.Value {
				// Verify x matches target or tsc's narrowed type as-is before copying into target,
				// so a stale Map/Set/Record or typed array throws TypeError instead of silently
				// copying into another member of target alongside an any[] or Record copy.
				var narrowedMembers []ir.Type
				if nu, ok := narrowed.(*ir.Union); ok {
					narrowedMembers = nu.Members
				} else {
					narrowedMembers = []ir.Type{narrowed}
				}
				allowed := l.unionWith(target, narrowedMembers)
				verified := l.checkedProgramConversion(x, allowed, wholeNode)
				if verified == nil {
					return nil
				}
				if fu, ok := verified.(*ir.FromUnion); ok {
					fu.AsIs = true
				}
				x = box(verified)
			}
			checked := l.checkedProgramConversion(x, target, wholeNode)
			if fu, ok := checked.(*ir.FromUnion); ok {
				dynOrigin := l.isDynamicOrigin(leftNode)
				dynMayCopy := dynOrigin && (narrowed == ir.Value ||
					mayHoldMap(target) && narrowed != nil && mayHoldMap(narrowed) ||
					!cannotHoldArrayOrTuple(target) && narrowed != nil && narrowed != ir.Void && !cannotHoldArrayOrTuple(narrowed))
				if !needsCopy && !dynMayCopy && (mayHoldMap(target) ||
					!cannotHoldArrayOrTuple(target) && !l.isNewNullableArrayIR(leftIR, nil, nil) && !l.isReadOnlyArgument(valueConsumer(wholeNode))) {
					fu.AsIs = true
				} else {
					l.allowedCopies[fu] = true
				}
			}
			return checked
		}
		return l.checkedConversion(x, target, wholeNode)
	}
	return l.convert(x, target, leftNode)
}

// isDynamicOrigin reports whether node reads a value whose un-narrowed declared or
// container element type is any or unknown (or a storedDynamic value such as a member of
// an instanceof-narrowed generic class), where runtime values may legitimately be dynamic
// JSON or erased arrays, maps, or records that require checked copying into a typed target
// (D-192, H10a R4-F1) rather than as-is conversion. Composite expressions (`?:`, `||`, `??`,
// union containers, tuples) return true only when every branch/member that can hold a
// container is itself dynamic-origin, so a typed kept container is never silently copied.
func (l *lowerer) isDynamicOrigin(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = rightValue(node)
	if node == nil {
		return false
	}
	if node.Kind == ast.KindNonNullExpression {
		return l.isDynamicOrigin(node.Expression())
	}
	if l.isDynamicSource(node) || l.storedDynamic(node) {
		return true
	}
	isAnyOrUnknown := func(t *checker.Type) bool {
		if t == nil {
			return false
		}
		if l.subst != nil {
			t = l.instantiate(t)
		}
		return t.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0
	}
	var cannotHoldContainerIR func(t ir.Type) bool
	cannotHoldContainerIR = func(t ir.Type) bool {
		if t == nil {
			return false
		}
		switch t := t.(type) {
		case *ir.Union:
			for _, m := range t.Members {
				if !cannotHoldContainerIR(m) {
					return false
				}
			}
			return len(t.Members) > 0
		case *ir.Class:
			return !t.Tuple
		case *ir.Interface:
			return len(t.Fields) > 0 || len(t.Methods) > 0
		case *ir.FuncType:
			return true
		}
		return isPrimitiveOrNullishIR(t)
	}
	var cannotHoldContainerType func(t *checker.Type) bool
	cannotHoldContainerType = func(t *checker.Type) bool {
		if t == nil {
			return false
		}
		if l.subst != nil {
			t = l.instantiate(t)
		}
		if t.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown|checker.TypeFlagsNonPrimitive) != 0 {
			return false
		}
		if t.Flags()&checker.TypeFlagsUnion != 0 {
			for _, m := range t.Types() {
				if !cannotHoldContainerType(m) {
					return false
				}
			}
			return len(t.Types()) > 0
		}
		if t.Flags()&(checker.TypeFlagsStringLike|checker.TypeFlagsNumberLike|checker.TypeFlagsBooleanLike|
			checker.TypeFlagsBigIntLike|checker.TypeFlagsESSymbolLike|checker.TypeFlagsNull|
			checker.TypeFlagsUndefined|checker.TypeFlagsVoid|checker.TypeFlagsNever) != 0 {
			return true
		}
		if l.checker.IsArrayType(t) || checker.IsTupleType(t) {
			return false
		}
		if _, isColl := l.libCollection(t); isColl {
			return false
		}
		if len(l.checker.GetIndexInfosOfType(t)) > 0 {
			return false
		}
		return cannotHoldContainerIR(l.irTypeOrNone(t, node))
	}
	if declared, _ := l.readTypes(node); declared != nil {
		return isAnyOrUnknown(declared)
	}
	// memberResult reports (isDyn, safeNonContainer) for a container type whose elements
	// are read directly or via a collection lookup.
	type originCheck func(t *checker.Type) (isDyn bool, safeNonContainer bool)
	combineUnion := func(t *checker.Type, check originCheck) (bool, bool) {
		hasDyn := false
		allNonContainer := true
		for _, m := range t.Types() {
			d, nc := check(m)
			if d {
				hasDyn = true
				allNonContainer = false
			} else if !nc {
				return false, false
			}
		}
		return hasDyn, allNonContainer
	}
	checkTupleElems := func(t *checker.Type) (bool, bool) {
		hasDyn := false
		allNonContainer := true
		for _, elem := range l.checker.GetTypeArguments(t) {
			if isAnyOrUnknown(elem) {
				hasDyn = true
				allNonContainer = false
			} else if !cannotHoldContainerType(elem) {
				return false, false
			}
		}
		return hasDyn, allNonContainer
	}
	var checkElem originCheck
	checkElem = func(t *checker.Type) (bool, bool) {
		if t == nil {
			return false, false
		}
		if t.Flags()&checker.TypeFlagsUnion != 0 {
			return combineUnion(t, checkElem)
		}
		if l.checker.IsArrayType(t) {
			elem := l.checker.GetElementTypeOfArrayType(t)
			return isAnyOrUnknown(elem), cannotHoldContainerType(elem)
		}
		if checker.IsTupleType(t) {
			return checkTupleElems(t)
		}
		infos := l.checker.GetIndexInfosOfType(t)
		if len(infos) == 0 {
			return false, false
		}
		hasDyn := false
		allNonContainer := true
		for _, info := range infos {
			vt := info.ValueType()
			if isAnyOrUnknown(vt) {
				hasDyn = true
				allNonContainer = false
			} else if !cannotHoldContainerType(vt) {
				return false, false
			}
		}
		return hasDyn, allNonContainer
	}
	var checkIndex originCheck
	checkIndex = func(t *checker.Type) (bool, bool) {
		if t == nil {
			return false, false
		}
		if t.Flags()&checker.TypeFlagsUnion != 0 {
			return combineUnion(t, checkIndex)
		}
		infos := l.checker.GetIndexInfosOfType(t)
		if len(infos) == 0 {
			return false, false
		}
		hasDyn := false
		allNonContainer := true
		for _, info := range infos {
			vt := info.ValueType()
			if isAnyOrUnknown(vt) {
				hasDyn = true
				allNonContainer = false
			} else if !cannotHoldContainerType(vt) {
				return false, false
			}
		}
		return hasDyn, allNonContainer
	}
	var nodeCannotHoldContainer func(n *ast.Node) bool
	nodeCannotHoldContainer = func(n *ast.Node) bool {
		if n == nil {
			return false
		}
		n = rightValue(n)
		if n == nil {
			return false
		}
		switch n.Kind {
		case ast.KindNullKeyword, ast.KindTrueKeyword, ast.KindFalseKeyword,
			ast.KindNumericLiteral, ast.KindStringLiteral, ast.KindNoSubstitutionTemplateLiteral,
			ast.KindTemplateExpression, ast.KindBigIntLiteral:
			return true
		case ast.KindNonNullExpression:
			return nodeCannotHoldContainer(n.Expression())
		case ast.KindConditionalExpression:
			c := n.AsConditionalExpression()
			return nodeCannotHoldContainer(c.WhenTrue) && nodeCannotHoldContainer(c.WhenFalse)
		case ast.KindBinaryExpression:
			b := n.AsBinaryExpression()
			switch b.OperatorToken.Kind {
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				return nodeCannotHoldContainer(b.Left) && nodeCannotHoldContainer(b.Right)
			case ast.KindAmpersandAmpersandToken:
				return nodeCannotHoldContainer(b.Right)
			}
		}
		if declared, _ := l.readTypes(n); declared != nil {
			return cannotHoldContainerType(declared)
		}
		switch n.Kind {
		case ast.KindElementAccessExpression:
			if sym := l.propertySymbol(n); sym != nil {
				return cannotHoldContainerType(l.typeOfSymbol(sym))
			}
			_, nc := checkElem(l.checker.GetNonNullableType(l.typeAt(n.Expression())))
			return nc
		case ast.KindPropertyAccessExpression:
			if sym := l.propertySymbol(n); sym != nil {
				return cannotHoldContainerType(l.typeOfSymbol(sym))
			}
			objT := l.checker.GetNonNullableType(l.typeAt(n.Expression()))
			if objT != nil {
				if sym := l.checker.GetPropertyOfType(objT, n.Name().Text()); sym != nil {
					return cannotHoldContainerType(l.typeOfSymbol(sym))
				}
			}
			_, nc := checkIndex(objT)
			return nc
		}
		return cannotHoldContainerType(l.typeAt(n))
	}
	switch node.Kind {
	case ast.KindElementAccessExpression:
		if ast.IsOptionalChain(node) {
			key := node.AsElementAccessExpression().ArgumentExpression
			if ast.IsStringOrNumericLiteralLike(key) {
				if sym := l.checker.GetSymbolAtLocation(key); sym != nil && sym.Flags&ast.SymbolFlagsProperty != 0 {
					return isAnyOrUnknown(l.checker.GetTypeOfSymbol(sym))
				}
			}
		}
		dyn, _ := checkElem(l.checker.GetNonNullableType(l.typeAt(node.Expression())))
		return dyn
	case ast.KindPropertyAccessExpression:
		if ast.IsOptionalChain(node) {
			if sym := l.checker.GetSymbolAtLocation(node.Name()); sym != nil && sym.Flags&(ast.SymbolFlagsProperty|ast.SymbolFlagsGetAccessor) != 0 {
				return isAnyOrUnknown(l.checker.GetTypeOfSymbol(sym))
			}
		}
		dyn, _ := checkIndex(l.checker.GetNonNullableType(l.typeAt(node.Expression())))
		return dyn
	case ast.KindCallExpression:
		call := node.AsCallExpression()
		callee := ast.SkipParentheses(call.Expression)
		if callee.Kind == ast.KindPropertyAccessExpression {
			recvType := l.checker.GetNonNullableType(l.typeAt(callee.Expression()))
			method := callee.Name().Text()
			var checkRecv originCheck
			checkRecv = func(t *checker.Type) (bool, bool) {
				if t == nil {
					return false, false
				}
				if t.Flags()&checker.TypeFlagsUnion != 0 {
					return combineUnion(t, checkRecv)
				}
				if method == "find" || method == "findLast" || method == "pop" || method == "shift" || method == "at" {
					if l.checker.IsArrayType(t) {
						elem := l.checker.GetElementTypeOfArrayType(t)
						return isAnyOrUnknown(elem), cannotHoldContainerType(elem)
					}
					if checker.IsTupleType(t) {
						return checkTupleElems(t)
					}
				}
				if kind, ok := l.libCollection(t); ok && (kind == "Map" || kind == "ReadonlyMap") && method == "get" {
					if args := l.checker.GetTypeArguments(t); len(args) >= 2 {
						return isAnyOrUnknown(args[1]), cannotHoldContainerType(args[1])
					}
				}
				return false, false
			}
			dyn, _ := checkRecv(recvType)
			return dyn
		}
	case ast.KindConditionalExpression:
		cond := node.AsConditionalExpression()
		tDyn := l.isDynamicOrigin(cond.WhenTrue)
		fDyn := l.isDynamicOrigin(cond.WhenFalse)
		return (tDyn || fDyn) && (tDyn || nodeCannotHoldContainer(cond.WhenTrue)) && (fDyn || nodeCannotHoldContainer(cond.WhenFalse))
	case ast.KindBinaryExpression:
		b := node.AsBinaryExpression()
		switch b.OperatorToken.Kind {
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			lDyn := l.isDynamicOrigin(b.Left)
			rDyn := l.isDynamicOrigin(b.Right)
			return (lDyn || rDyn) && (lDyn || nodeCannotHoldContainer(b.Left)) && (rDyn || nodeCannotHoldContainer(b.Right))
		case ast.KindAmpersandAmpersandToken:
			// `&&` only keeps Left when falsy; containers are never falsy, so only Right can yield a container.
			return l.isDynamicOrigin(b.Right)
		case ast.KindEqualsToken, ast.KindBarBarEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
			return l.isDynamicOrigin(b.Left)
		}
	}
	return false
}

func dropsMapMember(from, to ir.Type) bool {
	u, ok := from.(*ir.Union)
	if !ok {
		return false
	}
	for _, m := range u.Members {
		if _, isMap := m.(*ir.MapType); isMap && !holdsMember(to, m) {
			return true
		}
	}
	return false
}

// stateMachineReturnType returns the unwrapped IR return value type T of the enclosing
// async (Promise<T>), generator (Generator<Y, T, N>), or async-generator
// (AsyncGenerator<Y, T, N>) function, without collapsing T | PromiseLike<T> to ir.Value.
func (l *lowerer) stateMachineReturnType(node *ast.Node) ir.Type {
	if contextual := l.contextualType(node); contextual != nil && contextual.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
		return ir.Value
	}
	fnNode := l.funcNodes[l.function]
	if fnNode == nil {
		return nil
	}
	sig := l.checker.GetSignatureFromDeclaration(fnNode)
	if sig == nil {
		return nil
	}
	ret := l.returnTypeOf(sig)
	var returned *checker.Type
	switch {
	case l.function.AsyncGenerator:
		if l.isAsyncIteratorType(ret) {
			if args := l.checker.GetTypeArguments(ret); len(args) >= 2 {
				returned = args[1]
			}
		}
	case l.function.Async:
		if l.isPromiseType(ret) {
			if args := l.checker.GetTypeArguments(ret); len(args) >= 1 {
				returned = args[0]
			}
		}
	case l.function.Generator:
		_, returned, _ = l.iterationTypes(ret)
	}
	if returned == nil {
		return nil
	}
	if returned.Flags()&checker.TypeFlagsVoid != 0 {
		return ir.Undefined
	}
	return l.irTypeOrNone(returned, node)
}

func mayHoldMap(t ir.Type) bool {
	if _, ok := t.(*ir.MapType); ok {
		return true
	}
	if u, ok := t.(*ir.Union); ok {
		for _, m := range u.Members {
			if _, ok := m.(*ir.MapType); ok {
				return true
			}
		}
	}
	return false
}

func hasRecordType(t ir.Type) bool {
	if m, ok := t.(*ir.MapType); ok && m.Record {
		return true
	}
	if u, ok := t.(*ir.Union); ok {
		for _, mem := range u.Members {
			if m, ok := mem.(*ir.MapType); ok && m.Record {
				return true
			}
		}
	}
	return false
}

// isPredicateArgument reports whether argument is the argument of call that the called
// signature's type predicate narrows (`v` of `isCi(v): v is Ci`, `assertNum(v)`).
func (l *lowerer) isPredicateArgument(call, argument *ast.Node) bool {
	index := slices.Index(call.Arguments(), argument)
	if index < 0 {
		return false
	}
	signature := l.checker.GetResolvedSignature(call)
	return signature != nil && l.checker.PtsTypePredicateParameterIndex(signature) == index
}

// mayHaveChanged reports whether node, a reference tsc narrowed, may have changed since,
// through a call or suspension that tsc doesn't follow: a property, a variable another
// function assigns, or a variable assigned in its own scope and read in another function
// (which can run in between while this one awaits or yields).
func (l *lowerer) mayHaveChanged(node *ast.Node) bool {
	if node.Kind != ast.KindIdentifier {
		return true
	}
	symbol := l.readSymbol(node)
	return l.assignedOutside[symbol] ||
		symbol != nil && symbol.ValueDeclaration != nil && l.assignedAnywhere[symbol] && functionOf(symbol.ValueDeclaration) != functionOf(node)
}

// readSymbol is the variable an identifier reads: the shorthand property `{ x }`'s value
// symbol, which isn't the symbol at its name (the property's).
func (l *lowerer) readSymbol(node *ast.Node) *ast.Symbol {
	if node.Parent != nil && node.Parent.Kind == ast.KindShorthandPropertyAssignment && node.Parent.Name() == node {
		return l.followAliases(l.checker.GetShorthandAssignmentValueSymbol(node.Parent))
	}
	return l.target(node)
}

// toUnion converts value, of a member of u or a union of some of them, to u; nil if it
// is neither (reported at node).
func (l *lowerer) toUnion(value ir.Expr, u *ir.Union, node *ast.Node) ir.Expr {
	switch from := value.Type().(type) {
	case *ir.Union:
		if !slices.ContainsFunc(from.Members, func(m ir.Type) bool { return !u.Has(m) }) || l.holdsMembersOf(node, u) {
			return &ir.ToUnion{X: value, To: u}
		}
		if isResultUnion(u) && !slices.ContainsFunc(from.Members, func(m ir.Type) bool { return !isObjectOfProgram(m) }) {
			return asResult(value, u) // `IteratorResult<T, undefined>` where an `IteratorResult<T>` goes
		}
		if adapted, ok := l.headersInitValue(value, u, node); ok {
			return adapted // an object of strings, or undefined or one, copied into HeadersInit's record (H16)
		}
	default:
		if u.Has(from) {
			return &ir.ToUnion{X: value, To: u}
		}
		if class, ok := from.(*ir.Class); ok && !class.Shape && node != nil {
			// `e instanceof A ? e : new B()` where an `A | B` goes: e as the subclass the
			// checker narrowed it to (checked), as the member that subclass is or extends.
			if narrow, ok := l.irType(l.typeAt(node), node).(*ir.Class); ok && narrow != class && narrow.IsSubclassOf(class) {
				for _, m := range u.Members {
					if member, ok := m.(*ir.Class); ok && !member.Shape && narrow.IsSubclassOf(member) {
						return &ir.ToUnion{X: upcast(downcast(value, narrow), member), To: u}
					}
				}
			}
		}
		if isResultUnion(u) && isObjectOfProgram(from) {
			return asResult(value, u)
		}
		if adapted, ok := l.headersInitValue(value, u, node); ok {
			return adapted // an object of strings copied into HeadersInit's record, not into its Headers (H16)
		}
		if member := l.memberFor(from, u); member != nil {
			if leavesOut(from, member, u) && l.prepareCheckedUnion(u, node) {
				// An object holding dynamic values in a property that member leaves out and
				// another member declares (`{ tag: "some", value: anyArray }` where `{ tag:
				// "none" }` is all it provides as it is): tsc may narrow it to the other member,
				// so it converts as dynamic data does, copied into that member (C187, D-192).
				return &ir.FromUnion{X: box(value), To: u}
			}
			if converted := l.convert(value, member, node); converted != nil {
				return &ir.ToUnion{X: converted, To: u}
			}
			return nil
		}
		if firstArr := firstArrayMember(u); firstArr != nil {
			if converted, ok := convertEmptyArrayLiteral(value, firstArr); ok {
				return &ir.ToUnion{X: converted, To: u}
			}
		}
	}
	l.notSupportedYet(node, fmt.Sprintf("converting %s to %s is", typeForDiagnostic(value.Type()), typeForDiagnostic(u))) // a shape as its fields, not its objectN name (H16)
	return nil
}

// asResult converts value, an object of the program's of another layout than D-109's
// result shapes (an object literal with getters or more properties, a class's instance),
// to an iterator result's type t, a Result shape or a union of them, as it is: reads of a
// result's done and value find them by name on such an object (ir.Class.Result, H03b), so
// no getter runs before it is read.
func asResult(value ir.Expr, t ir.Type) ir.Expr {
	if u, ok := t.(*ir.Union); ok {
		return &ir.ToUnion{X: value, To: u}
	}
	return &ir.ClassCast{X: value, To: t}
}

// isResultUnion reports whether every member of u is a shape of iterator results.
func isResultUnion(u *ir.Union) bool {
	return !slices.ContainsFunc(u.Members, func(m ir.Type) bool {
		class, ok := m.(*ir.Class)
		return !ok || !class.Result
	})
}

// isObjectOfProgram reports whether values of t are objects with descriptors the program
// makes, whose properties can be found by name: instances of classes and shapes, and what
// interfaces refer to.
func isObjectOfProgram(t ir.Type) bool {
	switch t.(type) {
	case *ir.Class, *ir.Interface:
		return true
	}
	return false
}

// memberFor is the member of u that a value of type t converts to: the one numeric
// member for a number, the one function type for a function, or the one member that
// is an object type for an object; nil if there isn't exactly one. Among several array
// members an array goes to the one holding its elements as they are, and a tuple of
// another layout than u's tuples to the array member holding its elements (D-180).
func (l *lowerer) memberFor(t ir.Type, u *ir.Union) ir.Type {
	if tuple, ok := t.(*ir.Class); ok && tuple.Tuple {
		if array := tupleArray(tuple, u); array != nil {
			return array // a tuple of another layout than u's tuples, which no cast makes one of them
		}
	}
	var fits func(ir.Type) bool
	switch {
	case ir.IsNumeric(t):
		fits = ir.IsNumeric
	case isFunction(t):
		fits = isFunction
	case isObject(t) && !isArray(t):
		fits = func(m ir.Type) bool { return isObject(m) && !isArray(m) }
	case isArray(t):
		fits = isArray
	default:
		return nil
	}
	var found ir.Type
	for _, m := range u.Members {
		if fits(m) {
			if found != nil && isArray(t) {
				return holdingArray(t.(*ir.Array), u)
			}
			if found != nil {
				return providedMember(t, u) // several object members: the one t provides as it is
			}
			found = m
		}
	}
	return found
}

// tupleArray is the array member of u whose elements hold every element of tuple as it is,
// or nil if that is not one: a new [number, string] where a `number | string | (number |
// string)[]` goes is a (number | string)[] (D-180).
func tupleArray(tuple *ir.Class, u *ir.Union) ir.Type {
	var found ir.Type
	for _, m := range u.Members {
		member, ok := m.(*ir.Array)
		if !ok || slices.ContainsFunc(tuple.Fields, func(f *ir.Field) bool { return !holdsAsItIs(member.Elem, f.Type) }) {
			continue
		}
		if found != nil {
			return nil
		}
		found = member
	}
	return found
}

// holdsAsItIs reports whether a place of type place holds a value of type t without
// converting it beyond ToUnion: t itself, a member of the union place, or a union of its
// members (a (number | string)[]'s elements where a (number | string | number[])[]'s go).
func holdsAsItIs(place, t ir.Type) bool {
	union, ok := place.(*ir.Union)
	if place == t || !ok {
		return place == t
	}
	if members, ok := t.(*ir.Union); ok {
		return !slices.ContainsFunc(members.Members, func(m ir.Type) bool { return !union.Has(m) })
	}
	return union.Has(t)
}

// holdingArray is the array member of u whose elements hold array's as they are (its
// element type, or a union of it), or nil if that is not one: a number[][] where a
// `number | number[] | (number | number[])[]` goes is a (number | number[])[] (D-180).
func holdingArray(array *ir.Array, u *ir.Union) ir.Type {
	var found ir.Type
	for _, m := range u.Members {
		member, ok := m.(*ir.Array)
		if !ok {
			continue
		}
		if holdsAsItIs(member.Elem, array.Elem) {
			if found != nil {
				return nil
			}
			found = member
		}
	}
	return found
}

// providedMember is the interface member of u whose members values of type t provide as
// they are (`unprovided`): the one with the most properties, or nil if that is not one.
func providedMember(t ir.Type, u *ir.Union) ir.Type {
	var found *ir.Interface
	ambiguous := false
	for _, m := range u.Members {
		iface, ok := m.(*ir.Interface)
		switch {
		case !ok || unprovided(t, iface) != "":
		case found == nil || len(iface.Fields) > len(found.Fields):
			found, ambiguous = iface, false // `{ type: "num", n: 1 }` for `{ type: "num"; n: number } | { type: "end" }` is the first (D-089)
		case len(iface.Fields) == len(found.Fields) && !sameFields(iface, found):
			ambiguous = true // members with the same fields (`{ kind: "add"; … } | { kind: "mul"; … }`) are alike at run time
		}
	}
	if found == nil || ambiguous {
		return nil
	}
	return found
}

// leavesOut reports whether member, the member of u that an object of the object type or
// shape t is one of, leaves out a property of t that holds dynamic values inside it (an
// `any[]`, a `{ n: any }`) and that another object type among u's members declares. A
// property of another typed type (a `Dog[]` where the other member says `Animal[]`, a
// function of fewer parameters) or of `any` itself, and an instance of a class t names, is
// left as it is, as before: a copy would lose its class and identity, and typed reads of it
// as the other member verify it, a dynamic value converted as it is (D-192).
func leavesOut(t, member ir.Type, u *ir.Union) bool {
	if class, ok := t.(*ir.Class); ok && (!class.Shape || class.Tuple) {
		return false
	}
	for _, m := range u.Members {
		other, ok := m.(*ir.Interface)
		if !ok || m == member {
			continue
		}
		for _, field := range other.Fields {
			if property := propertyType(t, field.Name); property != nil && property != ir.Value && propertyType(member, field.Name) == nil && holdsDynamicValues(property, map[ir.Type]bool{}) {
				return true
			}
		}
	}
	return false
}

// propertyType is the type an object type, a class or a shape declares its property name
// as (a getter's result), or nil.
func propertyType(t ir.Type, name string) ir.Type {
	switch t := t.(type) {
	case *ir.Interface:
		if field := t.Field(name); field != nil {
			return field.Type
		}
	case *ir.Class:
		if field := t.Field(name); field != nil {
			return field.Type
		}
		if getter := t.Method(name, ir.Getter); getter != nil {
			return getter.Func.Result
		}
	}
	return nil
}

// holdsDynamicValues reports whether values of t may hold dynamic values: t is the dynamic
// type, or an array, map, object type, shape or union holding it.
func holdsDynamicValues(t ir.Type, seen map[ir.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	holds := func(f *ir.Field) bool { return holdsDynamicValues(f.Type, seen) }
	switch t := t.(type) {
	case *ir.Primitive:
		return t == ir.Value
	case *ir.Array:
		return holdsDynamicValues(t.Elem, seen)
	case *ir.MapType:
		return holdsDynamicValues(t.Key, seen) || (t.Value != nil && holdsDynamicValues(t.Value, seen))
	case *ir.Interface:
		return slices.ContainsFunc(t.Fields, holds)
	case *ir.Class:
		return t.Shape && slices.ContainsFunc(t.Fields, holds)
	case *ir.Union:
		return slices.ContainsFunc(t.Members, func(m ir.Type) bool { return holdsDynamicValues(m, seen) })
	}
	return false
}

// sameFields reports whether two interfaces have the same fields, of the same types.
func sameFields(a, b *ir.Interface) bool {
	if len(a.Fields) != len(b.Fields) {
		return false
	}
	for i, field := range a.Fields {
		if other := b.Fields[i]; other.Name != field.Name || other.Type != field.Type || other.Optional != field.Optional {
			return false
		}
	}
	return true
}

// fromUnion is x, a value of a union, as type t, which the checker says it holds: a
// member, a union of some of its members, or (where a test excluded the others, as
// `x || y` does) any type sharing the representation.
func fromUnion(x ir.Expr, t ir.Type) ir.Expr {
	if x.Type() == t {
		return x
	}
	return &ir.FromUnion{X: x, To: t}
}

// isNullishTest recognises `x === null`, `x === undefined`, `x == null` and the like
// (either way round, negated with !== and !=), and returns x's node and which values
// match: null, undefined or (for == and !=, nil) both.
func isNullishTest(expr *ast.BinaryExpression) (operand *ast.Node, matches ir.Type, ok bool) {
	loose := expr.OperatorToken.Kind == ast.KindEqualsEqualsToken || expr.OperatorToken.Kind == ast.KindExclamationEqualsToken
	for _, pair := range [][2]*ast.Node{{expr.Left, expr.Right}, {expr.Right, expr.Left}} {
		other := ast.SkipParentheses(pair[1])
		switch {
		case loose && (other.Kind == ast.KindNullKeyword || isUndefined(other)):
			return pair[0], nil, true
		case other.Kind == ast.KindNullKeyword:
			return pair[0], ir.Null, true
		case isUndefined(other):
			return pair[0], ir.Undefined, true
		}
	}
	return nil, nil, false
}

// nullishTest lowers a test of operand against null or undefined (isNullishTest): of a
// union or dynamic value at run time, and otherwise by its type, which tsc narrowed.
func (l *lowerer) nullishTest(op ir.BinaryOp, operand *ast.Node, matches ir.Type) ir.Expr {
	x := l.valueExpression(operand) // a missing key or index is undefined
	if x == nil {
		return nil
	}
	var test ir.Expr
	switch t := x.Type(); {
	case isUnion(t) || t == ir.Value:
		test = &ir.IsNullish{X: x, Only: matches}
	case (isObject(t) || isFunction(t) || isMap(t)) && matches != ir.Null:
		test = &ir.Unary{Op: ir.Not, X: &ir.Truthy{X: x}} // undefined only while a class's field is unset (D-141)
	default:
		nullish := t == ir.Null || t == ir.Undefined
		test = discard(x, &ir.BoolConst{Value: nullish && (matches == nil || matches == t)})
	}
	if op == ir.Ne {
		test = &ir.Unary{Op: ir.Not, X: test}
	}
	return test
}

// unionEquality lowers x === y (or !==) where either is a union: both are compared as
// dynamic values, with JS's rules.
func unionEquality(op ir.BinaryOp, x ir.Expr, y ir.Expr) ir.Expr {
	var test ir.Expr = &ir.CallBuiltin{Builtin: ir.ValueStrictEquals, Args: []ir.Expr{box(x), box(y)}}
	if op == ir.Ne {
		test = &ir.Unary{Op: ir.Not, X: test}
	}
	return test
}

// looseEquality lowers x == y (or !=) where either is a union: both are compared as
// dynamic values, with JS's conversions (D-067).
func looseEquality(op ir.BinaryOp, x ir.Expr, y ir.Expr) ir.Expr {
	var test ir.Expr = &ir.CallBuiltin{Builtin: ir.ValueLooseEquals, Args: []ir.Expr{box(x), box(y)}}
	if op == ir.Ne {
		test = &ir.Unary{Op: ir.Not, X: test}
	}
	return test
}

// nullishCoalescing lowers `x ?? y`: x unless it is null or undefined, else y, which is
// evaluated only then. The result has the type tsc gives the expression.
func (l *lowerer) nullishCoalescing(node *ast.Node) ir.Expr {
	expr := node.AsBinaryExpression()
	var x ir.Expr
	if left := ast.SkipParentheses(expr.Left); l.isArrayElement(left) || l.isTypedArrayElement(left) || l.isStringElement(left) || ast.IsAccessExpression(left) && l.isNarrowedDynamic(left.Expression()) {
		x = l.valueExpression(left) // `digits[i] ?? 0`: undefined past the end, as in JS (D-089, D-179)
	} else {
		x = l.expression(expr.Left)
	}
	if x == nil {
		return nil
	}
	right := func() ir.Expr {
		if trap := l.deadOperand(expr.Right); trap != nil {
			return trap // an instance's type arguments make it dead (D-195)
		}
		return l.expression(expr.Right)
	}
	switch t := x.Type(); {
	case t == ir.Null || t == ir.Undefined || t == ir.Void:
		y := right()
		if y == nil {
			return nil
		}
		return discard(x, y)
	case isObject(t) || isFunction(t) || isMap(t):
		return l.unsetFieldFallback(x, expr.Right)
	case !isDynamic(t):
		return x // never null or undefined, so y is never evaluated
	}
	if l.isDiscarded(node) {
		y := right()
		if y == nil {
			return nil
		}
		return &ir.Conditional{Cond: &ir.IsNullish{X: x}, Then: discard(y, &ir.UndefinedConst{}), Else: &ir.UndefinedConst{}}
	}
	t := l.typeAt(node)
	if l.untypedCollectionContext(rightValue(expr.Right)) != nil {
		t = l.checker.GetNonNullableType(l.typeAt(expr.Left)) // `m.get(k) ?? new Map()` is a Map<any, any> to tsc
	}
	required := t
	t = l.nullishFallbackType(node, expr.Left, expr.Right, required)
	result := l.irType(t, node)
	if x.Type() == ir.Value && result != nil && l.isInstanceOwnFunction(node) { // also `fn | undefined` (R11-F1)
		result = ir.Value // `c.maybe ?? c.list[1]`: the instance's own functions, as they are (R10-F2)
	}
	y := right()
	if result == nil || y == nil {
		return nil
	}
	result = l.shortCircuitAndResult(node, y.Type(), result)
	result, widenedLeft := l.widenFromChild(node, expr.Left, x.Type(), result, true)
	result, widenedRight := l.widenFromChild(node, expr.Right, y.Type(), result, false)
	widened := widenedLeft || widenedRight
	skipNarrow := (widened || l.hasWidenedValue(expr.Left) || l.hasWidenedValue(expr.Right)) && l.orContextAccepts(node, result)
	if t != required && !l.takesUndefined(node) && !skipNarrow {
		if requiredType := l.irTypeOrNone(required, node); l.freshRightArrayConvertsTo(y, expr.Right, required, requiredType) {
			if converted, ok := convertEmptyArrayLiteral(y, requiredType.(*ir.Array)); ok {
				y = converted
			} else if y = l.dynamicConversion(box(y), requiredType, expr.Right); y == nil {
				return nil
			}
		}
	}
	if y = l.convert(y, result, expr.Right); y == nil {
		return nil
	}
	asIs := false
	if l.copiesInstanceofDynamicValue(x, result, expr.Left) {
		if l.narrowedByInstanceof(ast.SkipParentheses(expr.Left)) {
			l.reportInstanceofCopy(result, expr.Left) // `c.items ?? []` (D-218, R3-F2)
			return nil
		}
		asIs = true // `b.items ?? []` for a Box<any> place's b (H10b)
	}
	tmp := l.newLocal("value", x.Type())
	ref := &ir.LocalRef{Local: tmp}
	var value ir.Expr
	if asIs {
		if value = l.asIsConversion(ref, result, expr.Left); value == nil {
			return nil
		}
	} else if value = l.keepShortCircuitValue(ref, x, result, false, node, expr.Left); value == nil {
		return nil
	}
	coalesced := &ir.Bind{Local: tmp, Value: x, In: &ir.Conditional{Cond: &ir.IsNullish{X: ref}, Then: y, Else: value}}
	if t != required && !l.takesUndefined(node) && !skipNarrow {
		if requiredType := l.irType(required, node); requiredType != nil && requiredType != result {
			if isUnion(coalesced.Type()) || !l.isDynamicSource(expr.Left) {
				return l.checkedProgramConversion(coalesced, requiredType, node)
			}
			return l.checkedConversion(coalesced, requiredType, node)
		}
	}
	l.recordWidened(coalesced, l.irTypeOrNone(required, node))
	return coalesced
}

func (l *lowerer) isNeverArrayType(t *checker.Type) bool {
	if t == nil || !l.checker.IsArrayType(t) {
		return false
	}
	elem := l.checker.GetElementTypeOfArrayType(t)
	return elem != nil && elem.Flags()&checker.TypeFlagsNever != 0
}

func (l *lowerer) containsNeverArrayType(t *checker.Type) bool {
	if t == nil {
		return false
	}
	if t.Flags()&checker.TypeFlagsUnion != 0 {
		return slices.ContainsFunc(t.Types(), l.isNeverArrayType)
	}
	return l.isNeverArrayType(t)
}

func firstArrayMember(u *ir.Union) *ir.Array {
	for _, m := range u.Members {
		if arr, ok := m.(*ir.Array); ok {
			return arr
		}
	}
	return nil
}

// convertEmptyArrayLiteral replaces an empty array literal (including through Sequence/Bind/Conditional
// wrappers such as `(side(), [])` or `flag ? [] : []`) with an empty array of type target.
func convertEmptyArrayLiteral(value ir.Expr, target *ir.Array) (ir.Expr, bool) {
	switch x := value.(type) {
	case *ir.NewArray:
		if len(x.Elems) == 0 && x.Length == nil {
			return &ir.NewArray{Array: target}, true
		}
	case *ir.Sequence:
		if y, ok := convertEmptyArrayLiteral(x.Y, target); ok {
			return &ir.Sequence{X: x.X, Y: y}, true
		}
	case *ir.Bind:
		if in, ok := convertEmptyArrayLiteral(x.In, target); ok {
			return &ir.Bind{Local: x.Local, Value: x.Value, In: in}, true
		}
	case *ir.Conditional:
		if th, ok := convertEmptyArrayLiteral(x.Then, target); ok {
			if el, ok := convertEmptyArrayLiteral(x.Else, target); ok {
				return &ir.Conditional{Cond: x.Cond, Then: th, Else: el}, true
			}
		}
	}
	return nil, false
}

func isEmptyArrayLiteralNode(node *ast.Node) bool {
	if node == nil {
		return false
	}
	inner := rightValue(node)
	if inner.Kind == ast.KindConditionalExpression {
		cond := inner.AsConditionalExpression()
		return isEmptyArrayLiteralNode(cond.WhenTrue) && isEmptyArrayLiteralNode(cond.WhenFalse)
	}
	return inner.Kind == ast.KindArrayLiteralExpression && len(inner.AsArrayLiteralExpression().Elements.Nodes) == 0
}

// emptyArrayFits reports whether an empty array (`never[]`) converts directly to target
// without introducing a `value[]` union member.
func (l *lowerer) emptyArrayFits(target ir.Type, isLiteral bool) bool {
	if isArray(target) {
		return true
	}
	if u, ok := target.(*ir.Union); ok {
		if l.memberFor(ir.ValueArray, u) != nil {
			return true
		}
		return isLiteral && firstArrayMember(u) != nil
	}
	return false
}

// nullishFallbackType returns the checker type for `left ?? right` before narrowing back
// to required. When tsc considers left never nullish (!mayHoldNullish), tsc types `left ??
// right` as left alone even though an out-of-bounds element or missing record entry may be
// undefined at run time (`sorted[1]?.amount ?? "none"`), so right's type is added — except
// when right is an untyped `new Map()`/`new Set()` or a `never[]` empty array that converts
// directly into required without introducing a `value[]` union member. When left may hold
// nullish and right contains a non-literal `never[]` that does not fit directly into a
// multi-array union, right's type is likewise included so the intermediate union narrows
// back via checkedProgramConversion.
func (l *lowerer) nullishFallbackType(node, left, right *ast.Node, required *checker.Type) *checker.Type {
	rightType := l.typeAt(right)
	if mayHoldNullish(l.typeAt(left)) {
		if l.containsNeverArrayType(rightType) {
			if reqIR := l.irTypeOrNone(required, node); reqIR != nil && !l.emptyArrayFits(reqIR, isEmptyArrayLiteralNode(right)) {
				return l.checker.GetUnionType([]*checker.Type{required, rightType})
			}
		}
		return required
	}
	if l.untypedCollectionContext(rightValue(right)) != nil {
		return required
	}
	if l.isNeverArrayType(rightType) {
		if reqIR := l.irTypeOrNone(required, node); reqIR != nil && l.emptyArrayFits(reqIR, isEmptyArrayLiteralNode(right)) {
			return required
		}
	}
	return l.checker.GetUnionType([]*checker.Type{required, rightType})
}

// isFreshFallbackArray reports whether node produces a fresh outer array on every path
// (including through conditional branches and comma expressions). Used only by
// freshRightArrayConvertsTo where reqArr.Elem is already verified to hold no containers,
// so kept inner containers can never be silently deep-copied (D-094).
func (l *lowerer) isFreshFallbackArray(node *ast.Node) bool {
	if node == nil {
		return false
	}
	node = ast.SkipParentheses(node)
	switch node.Kind {
	case ast.KindConditionalExpression:
		cond := node.AsConditionalExpression()
		return l.isFreshFallbackArray(cond.WhenTrue) && l.isFreshFallbackArray(cond.WhenFalse)
	case ast.KindBinaryExpression:
		if b := node.AsBinaryExpression(); b.OperatorToken.Kind == ast.KindCommaToken {
			return l.isFreshFallbackArray(b.Right)
		}
		return false
	case ast.KindAsExpression, ast.KindSatisfiesExpression, ast.KindNonNullExpression:
		return l.isFreshFallbackArray(node.Expression())
	}
	return l.isNewArray(node)
}

// freshRightArrayConvertsTo reports whether a fresh fallback array y in a widened
// non-nullish `left ?? right` that is immediately narrowed back to requiredType can convert
// directly to requiredType without silently copying nested kept containers (D-094).
func (l *lowerer) freshRightArrayConvertsTo(y ir.Expr, rightNode *ast.Node, required *checker.Type, requiredType ir.Type) bool {
	if y == nil || requiredType == nil || y.Type() == requiredType {
		return false
	}
	reqArr, ok := requiredType.(*ir.Array)
	if !ok || !isArray(y.Type()) {
		return false
	}
	if !l.isFreshFallbackArray(rightNode) || l.copiesInstanceElements(requiredType, rightNode) {
		return false
	}
	if !l.checker.IsTypeAssignableTo(l.typeAt(rightNode), required) {
		return false
	}
	return !typeHoldsContainer(reqArr.Elem, map[ir.Type]bool{})
}

// unionLogical lowers `x || y` and `x && y` where x is a union, or where the result is
// one: x is kept in a temporary, tested for truth, and the branch taken becomes the
// result's type (`name || "anonymous"` is a string: a truthy name isn't null).
func (l *lowerer) unionLogical(node *ast.Node, op ir.LogicalOp, x ir.Expr, y ir.Expr, right *ast.Node) ir.Expr {
	result := l.irType(l.typeAt(node), node)
	if result == nil {
		return nil
	}
	if result == ir.Number {
		if n := l.numericType(node); n != nil {
			result = n // preserve integer types such as i32 in `box.v || (0 as i32)`
		}
	}
	baseResult := result
	if op == ir.And {
		if y.Type() == ir.Void {
			y = &ir.Sequence{X: y, Y: &ir.UndefinedConst{}}
			if result == ir.Void {
				result = ir.Undefined
			}
		}
		result = l.shortCircuitAndResult(node, x.Type(), result)
		result, _ = l.widenFromChild(node, right, y.Type(), result, false)
	}
	if op == ir.Or {
		result, _ = l.widenFromChild(node, node.AsBinaryExpression().Left, x.Type(), result, true)
		result, _ = l.widenFromChild(node, right, y.Type(), result, false)
		result = l.widenOrResult(node, result, y.Type())
	}
	result = l.shortCircuitAndResult(node, y.Type(), result)
	res := l.unionLogicalResult(node, op, x, y, result, right)
	l.recordWidened(res, baseResult)
	return res
}

// hasWidenedValue reports whether node is a `||`/`??` subtree, widened local/property
// reference, or expression wrapping one (parens/satisfies/comma, `!`, `&&` right,
// conditional branch, or assignment) whose IR type may have widened past tsc's simplified
// type via orContextualType.
func (l *lowerer) hasWidenedValue(node *ast.Node) bool {
	if node == nil {
		return false
	}
	inner := rightValue(node)
	if l.isWidenedRef(inner) {
		return true
	}
	switch inner.Kind {
	case ast.KindNonNullExpression:
		return l.hasWidenedValue(inner.Expression())
	case ast.KindBinaryExpression:
		b := inner.AsBinaryExpression()
		switch b.OperatorToken.Kind {
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			return true
		case ast.KindAmpersandAmpersandToken:
			return l.hasWidenedValue(b.Right) || l.hasWidenedValue(b.Left) || l.mayLowerAsDynamicLeft(b.Left) || l.isLooseIdentifier(b.Left) || l.isMatchElement(ast.SkipParentheses(b.Left))
		case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
			return l.hasWidenedValue(b.Right) || l.isWidenedRef(b.Left)
		}
	case ast.KindConditionalExpression:
		cond := inner.AsConditionalExpression()
		return l.hasWidenedValue(cond.WhenTrue) || l.hasWidenedValue(cond.WhenFalse)
	}
	return false
}

// flowsIntoNullishOrFallback reports whether node's value flows directly (through right
// operands of `||`/`??`/`&&`/`,` or branches of `?:`) into the left operand of an enclosing
// `??` or `||`, which consumes null and undefined.
func flowsIntoNullishOrFallback(node *ast.Node) bool {
	consumer := valueConsumer(node)
	for consumer.Parent != nil {
		switch parent := consumer.Parent; parent.Kind {
		case ast.KindBinaryExpression:
			b := parent.AsBinaryExpression()
			switch b.OperatorToken.Kind {
			case ast.KindQuestionQuestionToken, ast.KindBarBarToken:
				if b.Left == consumer {
					return true
				}
				consumer = valueConsumer(parent)
				continue
			case ast.KindAmpersandAmpersandToken, ast.KindCommaToken:
				if b.Right == consumer {
					consumer = valueConsumer(parent)
					continue
				}
			}
		case ast.KindConditionalExpression:
			cond := parent.AsConditionalExpression()
			if cond.WhenTrue == consumer || cond.WhenFalse == consumer {
				consumer = valueConsumer(parent)
				continue
			}
		case ast.KindNonNullExpression:
			if parent.Expression() == consumer {
				consumer = valueConsumer(parent)
				continue
			}
		}
		return false
	}
	return false
}

// flowsIntoNonNull reports whether node's value flows directly (through right operands
// of `||`/`??`/`&&`/`,` or branches of `?:`) into an enclosing non-null assertion `!`,
// which consumes and checks null and undefined.
func flowsIntoNonNull(node *ast.Node) bool {
	consumer := valueConsumer(node)
	for consumer.Parent != nil {
		switch parent := consumer.Parent; parent.Kind {
		case ast.KindNonNullExpression:
			if parent.Expression() == consumer {
				return true
			}
		case ast.KindBinaryExpression:
			b := parent.AsBinaryExpression()
			switch b.OperatorToken.Kind {
			case ast.KindQuestionQuestionToken, ast.KindBarBarToken, ast.KindAmpersandAmpersandToken, ast.KindCommaToken:
				if b.Right == consumer {
					consumer = valueConsumer(parent)
					continue
				}
			}
		case ast.KindConditionalExpression:
			cond := parent.AsConditionalExpression()
			if cond.WhenTrue == consumer || cond.WhenFalse == consumer {
				consumer = valueConsumer(parent)
				continue
			}
		}
		return false
	}
	return false
}

// orContextAccepts reports whether node's enclosing context (orContextualType) accepts
// every value of type t without narrowing back to tsc's simplified type.
func (l *lowerer) orContextAccepts(node *ast.Node, t ir.Type) bool {
	ctx := l.orContextualType(node)
	if ctx == nil {
		return false
	}
	if ctx == ir.Value {
		return true
	}
	accepted := ctx
	if flowsIntoNullishOrFallback(node) || flowsIntoNonNull(node) {
		var extra []ir.Type
		if holdsMember(t, ir.Null) && !holdsMember(accepted, ir.Null) {
			extra = append(extra, ir.Null)
		}
		if holdsMember(t, ir.Undefined) && !holdsMember(accepted, ir.Undefined) {
			extra = append(extra, ir.Undefined)
		}
		if flowsIntoOrFallback(node) {
			if u, ok := t.(*ir.Union); ok {
				for _, m := range u.Members {
					if !holdsMember(accepted, m) && l.isDefinitelyFalsyNodeMember(node, m) {
						extra = append(extra, m)
					}
				}
			} else if !holdsMember(accepted, t) && l.isDefinitelyFalsyNodeMember(node, t) {
				extra = append(extra, t)
			}
		}
		accepted = l.unionWith(accepted, extra)
	}
	return targetHoldsType(accepted, t)
}

// flowsIntoOrFallback reports whether node's value flows directly (through right operands
// of `||`/`??`/`&&`/`,`, non-null `!`, or branches of `?:`) into the left operand of an
// enclosing `||`, which consumes all falsy values.
func flowsIntoOrFallback(node *ast.Node) bool {
	consumer := valueConsumer(node)
	for consumer.Parent != nil {
		switch parent := consumer.Parent; parent.Kind {
		case ast.KindBinaryExpression:
			b := parent.AsBinaryExpression()
			switch b.OperatorToken.Kind {
			case ast.KindBarBarToken:
				if b.Left == consumer {
					return true
				}
				consumer = valueConsumer(parent)
				continue
			case ast.KindQuestionQuestionToken, ast.KindAmpersandAmpersandToken, ast.KindCommaToken:
				if b.Right == consumer {
					consumer = valueConsumer(parent)
					continue
				}
			}
		case ast.KindConditionalExpression:
			cond := parent.AsConditionalExpression()
			if cond.WhenTrue == consumer || cond.WhenFalse == consumer {
				consumer = valueConsumer(parent)
				continue
			}
		case ast.KindNonNullExpression:
			if parent.Expression() == consumer {
				consumer = valueConsumer(parent)
				continue
			}
		}
		return false
	}
	return false
}

// unNarrowedCheckerType returns node's un-narrowed checker type (resolving declared types
// of narrowed references through `!`, `?:`, short-circuits, and assignments) so that
// definitely-falsy literal union members (e.g. `""`, `0`, `false`) remain visible even
// where tsc narrowed a reference away from them.
func (l *lowerer) unNarrowedCheckerType(node *ast.Node) *checker.Type {
	if node == nil {
		return nil
	}
	inner := rightValue(node)
	if inner == nil {
		return nil
	}
	if declared, _ := l.readTypes(inner); declared != nil {
		if l.subst != nil {
			declared = l.instantiate(declared)
		}
		return declared
	}
	switch inner.Kind {
	case ast.KindNonNullExpression:
		if sub := l.unNarrowedCheckerType(inner.Expression()); sub != nil {
			return l.checker.GetNonNullableType(sub)
		}
	case ast.KindConditionalExpression:
		cond := inner.AsConditionalExpression()
		t1 := l.unNarrowedCheckerType(cond.WhenTrue)
		t2 := l.unNarrowedCheckerType(cond.WhenFalse)
		if t1 != nil && t2 != nil {
			return l.checker.GetUnionType([]*checker.Type{t1, t2})
		}
	case ast.KindBinaryExpression:
		b := inner.AsBinaryExpression()
		switch b.OperatorToken.Kind {
		case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
			if t := l.unNarrowedCheckerType(b.Left); t != nil {
				return t
			}
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken, ast.KindAmpersandAmpersandToken:
			t1 := l.unNarrowedCheckerType(b.Left)
			t2 := l.unNarrowedCheckerType(b.Right)
			if t1 != nil && t2 != nil {
				return l.checker.GetUnionType([]*checker.Type{t1, t2})
			}
		}
	}
	return l.typeAt(inner)
}

// destructuringElementTargetType returns the declared IR type of the binding or assignment
// target that directly receives child from destructuring literal (aligned with
// isDestructuringSource), or nil if literal is not a direct destructuring RHS literal.
func (l *lowerer) destructuringElementTargetType(literal, child *ast.Node) ir.Type {
	if literal == nil || child == nil || !isDestructuringSource(literal) {
		return nil
	}
	type step struct {
		isIndex bool
		index   int
		key     string
	}
	stepOf := func(lit, part *ast.Node) (step, bool) {
		switch lit.Kind {
		case ast.KindArrayLiteralExpression:
			for i, el := range lit.AsArrayLiteralExpression().Elements.Nodes {
				if el.Kind == ast.KindSpreadElement {
					return step{}, false
				}
				if el == part {
					return step{isIndex: true, index: i}, true
				}
			}
		case ast.KindObjectLiteralExpression:
			var name *ast.Node
			switch part.Kind {
			case ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment:
				name = part.Name()
			}
			if name != nil && (ast.IsIdentifier(name) || ast.IsStringOrNumericLiteralLike(name)) {
				return step{key: name.Text()}, true
			}
		}
		return step{}, false
	}
	s0, ok := stepOf(literal, child)
	if !ok {
		return nil
	}
	path := []step{s0}
	cur := literal
	for cur.Parent != nil {
		parent := cur.Parent
		switch parent.Kind {
		case ast.KindParenthesizedExpression:
			cur = parent
			continue
		case ast.KindArrayLiteralExpression:
			st, ok := stepOf(parent, cur)
			if !ok {
				return nil
			}
			path = append(path, st)
			cur = parent
			continue
		case ast.KindPropertyAssignment:
			if parent.Initializer() != cur || parent.Parent == nil || parent.Parent.Kind != ast.KindObjectLiteralExpression {
				return nil
			}
			st, ok := stepOf(parent.Parent, parent)
			if !ok {
				return nil
			}
			path = append(path, st)
			cur = parent.Parent
			continue
		case ast.KindVariableDeclaration:
			if parent.Initializer() != cur || parent.Name().Kind == ast.KindIdentifier {
				return nil
			}
			pat := parent.Name()
			for i := len(path) - 1; i >= 0; i-- {
				st := path[i]
				if st.isIndex {
					if pat.Kind != ast.KindArrayBindingPattern {
						return nil
					}
					elems := pat.AsBindingPattern().Elements.Nodes
					if st.index >= len(elems) {
						return nil
					}
					for k := 0; k <= st.index; k++ {
						if elems[k].Kind == ast.KindBindingElement && elems[k].AsBindingElement().DotDotDotToken != nil {
							return nil
						}
					}
					el := elems[st.index]
					if el.Kind == ast.KindOmittedExpression || el.Name() == nil {
						return nil
					}
					pat = el.Name()
				} else {
					if pat.Kind != ast.KindObjectBindingPattern {
						return nil
					}
					var found *ast.Node
					for _, el := range pat.AsBindingPattern().Elements.Nodes {
						if el.Name() == nil {
							continue
						}
						be := el.AsBindingElement()
						if be.DotDotDotToken != nil {
							continue
						}
						k := ""
						if be.PropertyName != nil {
							if ast.IsIdentifier(be.PropertyName) || ast.IsStringOrNumericLiteralLike(be.PropertyName) {
								k = be.PropertyName.Text()
							}
						} else if el.Name().Kind == ast.KindIdentifier {
							k = el.Name().Text()
						}
						if k == st.key {
							found = el.Name()
							break
						}
					}
					if found == nil {
						return nil
					}
					pat = found
				}
			}
			if pat.Kind == ast.KindIdentifier {
				if sym := l.checker.GetSymbolAtLocation(pat); sym != nil {
					return l.irTypeOrNone(l.typeOfSymbol(sym), pat)
				}
			}
			return nil
		case ast.KindBinaryExpression:
			b := parent.AsBinaryExpression()
			left := ast.SkipParentheses(b.Left)
			if b.OperatorToken.Kind != ast.KindEqualsToken || b.Right != cur || (left.Kind != ast.KindArrayLiteralExpression && left.Kind != ast.KindObjectLiteralExpression) {
				return nil
			}
			target := left
			for i := len(path) - 1; i >= 0; i-- {
				st := path[i]
				target = ast.SkipParentheses(target)
				if st.isIndex {
					if target.Kind != ast.KindArrayLiteralExpression {
						return nil
					}
					elems := target.AsArrayLiteralExpression().Elements.Nodes
					if st.index >= len(elems) {
						return nil
					}
					for k := 0; k <= st.index; k++ {
						if elems[k].Kind == ast.KindSpreadElement {
							return nil
						}
					}
					el := elems[st.index]
					if el.Kind == ast.KindOmittedExpression {
						return nil
					}
					if ast.IsBinaryExpression(el) && el.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
						el = el.AsBinaryExpression().Left
					}
					target = el
				} else {
					if target.Kind != ast.KindObjectLiteralExpression {
						return nil
					}
					var found *ast.Node
					for _, prop := range target.AsObjectLiteralExpression().Properties.Nodes {
						switch prop.Kind {
						case ast.KindShorthandPropertyAssignment:
							if prop.Name().Text() == st.key {
								if i == 0 {
									if sym := l.followAliases(l.checker.GetShorthandAssignmentValueSymbol(prop)); sym != nil {
										return l.irTypeOrNone(l.typeOfSymbol(sym), prop.Name())
									}
									return nil
								}
								return nil
							}
						case ast.KindPropertyAssignment:
							if name := prop.Name(); (ast.IsIdentifier(name) || ast.IsStringOrNumericLiteralLike(name)) && name.Text() == st.key {
								tNode := ast.SkipParentheses(prop.Initializer())
								if ast.IsBinaryExpression(tNode) && tNode.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
									tNode = tNode.AsBinaryExpression().Left
								}
								found = tNode
							}
						}
						if found != nil {
							break
						}
					}
					if found == nil {
						return nil
					}
					target = found
				}
			}
			target = ast.SkipParentheses(target)
			if t := l.assignTargetType(target); t != nil {
				return t
			}
			return nil
		default:
			return nil
		}
	}
	return nil
}

// assignTargetType returns the declared IR type of an assignment target (`r`, `o.p`,
// `o["p"]`, `t[0]`, `arr[i]`, `rec[k]`), including write-only targets where readTypes
// returns nil.
func (l *lowerer) assignTargetType(node *ast.Node) ir.Type {
	if node == nil {
		return nil
	}
	inner := ast.SkipParentheses(node)
	switch inner.Kind {
	case ast.KindIdentifier:
		if sym := l.readSymbol(inner); sym != nil {
			return l.irTypeOrNone(l.typeOfSymbol(sym), inner)
		}
	case ast.KindPropertyAccessExpression:
		if sym := l.checker.GetSymbolAtLocation(inner.Name()); sym != nil {
			return l.irTypeOrNone(l.typeOfSymbol(sym), inner)
		}
	case ast.KindElementAccessExpression:
		key := inner.AsElementAccessExpression().ArgumentExpression
		if ast.IsStringOrNumericLiteralLike(key) {
			if sym := l.checker.GetSymbolAtLocation(key); sym != nil && sym.Flags&ast.SymbolFlagsProperty != 0 {
				return l.irTypeOrNone(l.typeOfSymbol(sym), inner)
			}
		}
		objT := l.checker.GetNonNullableType(l.typeAt(inner.Expression()))
		if objT != nil {
			if l.checker.IsArrayType(objT) {
				if t := l.irTypeOrNone(l.checker.GetElementTypeOfArrayType(objT), inner); t != nil {
					return t
				}
			}
			for _, info := range l.checker.GetIndexInfosOfType(objT) {
				if t := l.irTypeOrNone(info.ValueType(), inner); t != nil {
					return t
				}
			}
		}
	}
	if declared, _ := l.readTypes(inner); declared != nil {
		if l.subst != nil {
			declared = l.instantiate(declared)
		}
		return l.irTypeOrNone(declared, inner)
	}
	return l.irTypeOrNone(l.typeAt(inner), inner)
}

// isDefinitelyFalsyNodeMember reports whether node can produce IR type m and every
// value of type m that node can produce is falsy. For `L && R`, any primitive from L
// alone is guaranteed falsy (since L only short-circuits when falsy).
func (l *lowerer) isDefinitelyFalsyNodeMember(node *ast.Node, m ir.Type) bool {
	if m == ir.Null || m == ir.Undefined {
		return true
	}
	if node == nil {
		return false
	}
	inner := rightValue(node)
	if inner == nil {
		return false
	}
	if declared, _ := l.readTypes(inner); declared != nil {
		if l.subst != nil {
			declared = l.instantiate(declared)
		}
		return l.isDefinitelyFalsyMember(declared, m)
	}
	switch inner.Kind {
	case ast.KindNonNullExpression:
		return l.isDefinitelyFalsyNodeMember(inner.Expression(), m)
	case ast.KindConditionalExpression:
		cond := inner.AsConditionalExpression()
		t1 := l.unNarrowedCheckerType(cond.WhenTrue)
		t2 := l.unNarrowedCheckerType(cond.WhenFalse)
		has1 := checkerTypeHasIR(t1, m)
		has2 := checkerTypeHasIR(t2, m)
		if !has1 && !has2 {
			return false
		}
		if has1 && !l.isDefinitelyFalsyNodeMember(cond.WhenTrue, m) {
			return false
		}
		if has2 && !l.isDefinitelyFalsyNodeMember(cond.WhenFalse, m) {
			return false
		}
		return true
	case ast.KindBinaryExpression:
		b := inner.AsBinaryExpression()
		switch b.OperatorToken.Kind {
		case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
			return l.isDefinitelyFalsyNodeMember(b.Left, m)
		case ast.KindAmpersandAmpersandToken:
			tL := l.unNarrowedCheckerType(b.Left)
			tR := l.unNarrowedCheckerType(b.Right)
			hasL := checkerTypeHasFalsyIR(tL, m)
			hasR := checkerTypeHasIR(tR, m)
			if !hasL && !hasR {
				return false
			}
			if hasR && !l.isDefinitelyFalsyNodeMember(b.Right, m) {
				return false
			}
			return true
		case ast.KindBarBarToken:
			tL := l.unNarrowedCheckerType(b.Left)
			tR := l.unNarrowedCheckerType(b.Right)
			if checkerTypeHasTruthyIR(tL, m) {
				return false
			}
			return checkerTypeHasIR(tR, m) && l.isDefinitelyFalsyNodeMember(b.Right, m)
		case ast.KindQuestionQuestionToken:
			tL := l.unNarrowedCheckerType(b.Left)
			tR := l.unNarrowedCheckerType(b.Right)
			hasL := checkerTypeHasIR(tL, m)
			hasR := checkerTypeHasIR(tR, m)
			if !hasL && !hasR {
				return false
			}
			if hasL && !l.isDefinitelyFalsyNodeMember(b.Left, m) {
				return false
			}
			if hasR && !l.isDefinitelyFalsyNodeMember(b.Right, m) {
				return false
			}
			return true
		}
	}
	return l.isDefinitelyFalsyMember(l.typeAt(inner), m)
}

func checkerTypeMembers(t *checker.Type) []*checker.Type {
	if t == nil {
		return nil
	}
	if t.Flags()&checker.TypeFlagsUnion != 0 {
		return t.Types()
	}
	return []*checker.Type{t}
}

func checkerTypeHasIR(t *checker.Type, m ir.Type) bool {
	for _, ct := range checkerTypeMembers(t) {
		switch {
		case m == ir.Bool:
			if ct.Flags()&(checker.TypeFlagsBoolean|checker.TypeFlagsBooleanLiteral) != 0 {
				return true
			}
		case m == ir.String:
			if ct.Flags()&(checker.TypeFlagsString|checker.TypeFlagsStringLiteral) != 0 {
				return true
			}
		case ir.IsNumeric(m):
			if ct.Flags()&(checker.TypeFlagsNumber|checker.TypeFlagsNumberLiteral) != 0 {
				return true
			}
		}
	}
	return false
}

func checkerTypeHasFalsyIR(t *checker.Type, m ir.Type) bool {
	for _, ct := range checkerTypeMembers(t) {
		switch {
		case m == ir.Bool:
			if ct.Flags()&checker.TypeFlagsBoolean != 0 || (ct.Flags()&checker.TypeFlagsBooleanLiteral != 0 && !ct.AsLiteralType().Value().(bool)) {
				return true
			}
		case m == ir.String:
			if ct.Flags()&checker.TypeFlagsString != 0 || (ct.Flags()&checker.TypeFlagsStringLiteral != 0 && ct.AsLiteralType().Value().(string) == "") {
				return true
			}
		case ir.IsNumeric(m):
			if ct.Flags()&checker.TypeFlagsNumber != 0 {
				return true
			}
			if ct.Flags()&checker.TypeFlagsNumberLiteral != 0 {
				if v := float64(ct.AsLiteralType().Value().(jsnum.Number)); v == 0 || math.IsNaN(v) {
					return true
				}
			}
		}
	}
	return false
}

func checkerTypeHasTruthyIR(t *checker.Type, m ir.Type) bool {
	for _, ct := range checkerTypeMembers(t) {
		if ct.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
			return true
		}
		switch {
		case m == ir.Bool:
			if ct.Flags()&checker.TypeFlagsBoolean != 0 || (ct.Flags()&checker.TypeFlagsBooleanLiteral != 0 && ct.AsLiteralType().Value().(bool)) {
				return true
			}
		case m == ir.String:
			if ct.Flags()&checker.TypeFlagsString != 0 || (ct.Flags()&checker.TypeFlagsStringLiteral != 0 && ct.AsLiteralType().Value().(string) != "") {
				return true
			}
		case ir.IsNumeric(m):
			if ct.Flags()&checker.TypeFlagsNumber != 0 {
				return true
			}
			if ct.Flags()&checker.TypeFlagsNumberLiteral != 0 {
				if v := float64(ct.AsLiteralType().Value().(jsnum.Number)); v != 0 && !math.IsNaN(v) {
					return true
				}
			}
		}
	}
	return false
}

// isDefinitelyFalsyMember reports whether checker type t contains at least one member of
// IR type m and every such member is falsy (e.g. `false` for ir.Bool, `""` for ir.String,
// `0`/`NaN` for ir.Number).
func (l *lowerer) isDefinitelyFalsyMember(t *checker.Type, m ir.Type) bool {
	if m == ir.Null || m == ir.Undefined {
		return true
	}
	if t == nil {
		return false
	}
	var members []*checker.Type
	if t.Flags()&checker.TypeFlagsUnion != 0 {
		members = t.Types()
	} else {
		members = []*checker.Type{t}
	}
	found := false
	switch {
	case m == ir.Bool:
		for _, ct := range members {
			if ct.Flags()&checker.TypeFlagsBoolean != 0 {
				return false
			}
			if ct.Flags()&checker.TypeFlagsBooleanLiteral != 0 {
				if ct.AsLiteralType().Value().(bool) {
					return false
				}
				found = true
			}
		}
		return found
	case m == ir.String:
		for _, ct := range members {
			if ct.Flags()&checker.TypeFlagsString != 0 {
				return false
			}
			if ct.Flags()&checker.TypeFlagsStringLiteral != 0 {
				if ct.AsLiteralType().Value().(string) != "" {
					return false
				}
				found = true
			}
		}
		return found
	case ir.IsNumeric(m):
		for _, ct := range members {
			if ct.Flags()&checker.TypeFlagsNumber != 0 {
				return false
			}
			if ct.Flags()&checker.TypeFlagsNumberLiteral != 0 {
				if v := float64(ct.AsLiteralType().Value().(jsnum.Number)); v != 0 && !math.IsNaN(v) {
					return false
				}
				found = true
			}
		}
		return found
	}
	return false
}

func (l *lowerer) isWidenedLocal(node *ast.Node) bool {
	if node == nil || node.Kind != ast.KindIdentifier {
		return false
	}
	sym := l.readSymbol(node)
	return sym != nil && (l.widenedSymbols[sym] || l.widenedLocals[l.locals[sym]])
}

// isWidenedRef reports whether AST node reads a local, parameter, property, or tuple slot
// that was initialized or assigned a widened short-circuit value exceeding tsc's narrowed type.
func (l *lowerer) isWidenedRef(node *ast.Node) bool {
	if node == nil {
		return false
	}
	inner := ast.SkipParentheses(node)
	switch inner.Kind {
	case ast.KindIdentifier:
		return l.isWidenedLocal(inner)
	case ast.KindPropertyAccessExpression:
		return l.isWidenedPropNode(inner)
	case ast.KindElementAccessExpression:
		if l.isWidenedTupleSlot(inner) || l.isWidenedPropNode(inner) {
			return true
		}
		if len(l.widenedFields) > 0 {
			access := inner.AsElementAccessExpression()
			if index := ast.SkipParentheses(access.ArgumentExpression); index.Kind == ast.KindNumericLiteral {
				if shape := l.tupleShapeOf(access.Expression); shape != nil {
					if field := shape.Field(index.Text()); field != nil && l.widenedFields[field] {
						return true
					}
				}
			}
		}
	}
	return false
}

// isWidenedAssignment reports whether node is an assignment (`=`, `??=`, `||=`, `&&=`)
// whose value may have widened past tsc's simplified type (including array/record stores).
func (l *lowerer) isWidenedAssignment(node *ast.Node) bool {
	if node == nil {
		return false
	}
	inner := ast.SkipParentheses(node)
	if inner.Kind != ast.KindBinaryExpression {
		return false
	}
	b := inner.AsBinaryExpression()
	switch b.OperatorToken.Kind {
	case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
		return l.hasWidenedValue(b.Right) || l.isWidenedRef(b.Left)
	}
	return false
}

// isWidenedExpr reports whether IR expression x reads, stores, or wraps a widened union
// expression, local, field, or accessor property (direct or virtual).
func (l *lowerer) isWidenedExpr(x ir.Expr) bool {
	if x != nil && l.widenedIR[x] {
		return true
	}
	switch e := x.(type) {
	case *ir.LocalRef:
		return l.widenedLocals[e.Local]
	case *ir.FieldRef:
		return l.widenedFields[e.Field]
	case *ir.Assign:
		return l.widenedLocals[e.Local] || l.isWidenedExpr(e.Value)
	case *ir.SetField:
		return l.widenedFields[e.Field] || l.isWidenedExpr(e.Value)
	case *ir.Call:
		return l.widenedGetters[e.Func]
	case *ir.VirtualCall:
		return e.Method != nil && l.widenedGetters[e.Method.Func]
	case *ir.Bind:
		return l.isWidenedExpr(e.In)
	case *ir.Sequence:
		return l.isWidenedExpr(e.Y)
	case *ir.ToUnion:
		return l.isWidenedExpr(e.X)
	case *ir.Box:
		return l.isWidenedExpr(e.X)
	case *ir.Published:
		return l.isWidenedExpr(e.X)
	case *ir.ClassCast:
		return l.isWidenedExpr(e.X)
	case *ir.FromUnion:
		return l.isWidenedExpr(e.X)
	case *ir.Conditional:
		return l.isWidenedExpr(e.Then) || l.isWidenedExpr(e.Else)
	case *ir.Logical:
		return l.isWidenedExpr(e.X) || l.isWidenedExpr(e.Y)
	}
	return false
}

func (l *lowerer) isWidenedPlace(target place, left *ast.Node) bool {
	if target.local != nil && l.widenedLocals[target.local] {
		return true
	}
	if target.field != nil && l.widenedFields[target.field] {
		return true
	}
	if target.accessors.getter != nil && l.widenedGetters[target.accessors.getter.Func] {
		return true
	}
	return l.isWidenedRef(left)
}

// markIfWidened marks a union-typed local when its initializer or assigned RHS actually
// widened past tsc's simplified type (e.g. `const r: A | B | null = (u || new B()) ?? null`),
// so later reads into union-accepting or test contexts do not enforce tsc's stale narrowing.
// Ordinary conditionals adopting the destination's contextual union are not marked.
func (l *lowerer) markIfWidened(local *ir.Local, rhs *ast.Node, val ir.Expr) {
	if local == nil || val == nil || !isUnion(local.Type) || !isDynamic(val.Type()) {
		return
	}
	if !l.isWidenedExpr(val) && !l.isWidenedRef(rightValue(rhs)) {
		return
	}
	if tsType := l.irTypeOrNone(l.typeAt(rhs), rhs); tsType != nil && !targetHoldsType(tsType, val.Type()) {
		l.widenedLocals[local] = true
	}
}

// markPlaceWidened marks a union-typed assignment place (local, field, property, or tuple slot)
// when its assigned RHS actually widened past tsc's simplified type for that RHS.
func (l *lowerer) markPlaceWidened(target place, left, rhs *ast.Node, val ir.Expr) {
	if val == nil || !isUnion(target.valueType()) || !isDynamic(val.Type()) {
		return
	}
	if !l.isWidenedExpr(val) && !l.isWidenedRef(rightValue(rhs)) {
		return
	}
	tsType := l.irTypeOrNone(l.typeAt(rhs), rhs)
	if tsType == nil || targetHoldsType(tsType, val.Type()) {
		return
	}
	if target.local != nil {
		l.widenedLocals[target.local] = true
	}
	if target.field != nil {
		l.widenedFields[target.field] = true
	}
	if target.accessors.getter != nil {
		l.widenedGetters[target.accessors.getter.Func] = true
	}
	if target.stored != nil {
		l.widenedLocals[target.stored] = true
	}
	if left != nil {
		l.markPropAndAncestors(left)
		l.markTupleSlotWidened(left)
	}
}

// symbolMayBeWidened reports whether symbol's declaration is a union-typed variable whose
// initializer or assignment may widen past tsc's simplified type (usable before module statements lower).
func (l *lowerer) symbolMayBeWidened(sym *ast.Symbol, seen map[*ast.Symbol]bool) bool {
	if sym == nil || seen[sym] {
		return false
	}
	if l.widenedSymbols[sym] {
		return true
	}
	if loc := l.locals[sym]; loc != nil && l.widenedLocals[loc] {
		return true
	}
	decl := sym.ValueDeclaration
	if decl == nil || (decl.Kind != ast.KindVariableDeclaration && decl.Kind != ast.KindBindingElement) || decl.Initializer() == nil {
		return false
	}
	seen[sym] = true
	init := rightValue(decl.Initializer())
	if decl.Kind == ast.KindVariableDeclaration && decl.Type() != nil || decl.Kind == ast.KindBindingElement {
		symIR := l.irTypeOrNone(l.typeOfSymbol(sym), decl.Name())
		u, ok := symIR.(*ir.Union)
		if !ok {
			return false
		}
		if initTS := l.irTypeOrNone(l.typeAt(decl.Initializer()), decl.Initializer()); initTS != nil && isNarrowing(u, initTS) {
			return l.exprMayBeWidened(init, seen)
		}
		return false
	}
	return l.exprMayBeWidened(init, seen)
}

func (l *lowerer) exprMayBeWidened(node *ast.Node, seen map[*ast.Symbol]bool) bool {
	if node == nil {
		return false
	}
	inner := rightValue(node)
	switch inner.Kind {
	case ast.KindIdentifier:
		return l.symbolMayBeWidened(l.target(inner), seen)
	case ast.KindPropertyAccessExpression:
		return l.isWidenedPropNode(inner)
	case ast.KindElementAccessExpression:
		return l.isWidenedTupleSlot(inner) || l.isWidenedPropNode(inner)
	case ast.KindNonNullExpression:
		return l.exprMayBeWidened(inner.Expression(), seen)
	case ast.KindBinaryExpression:
		b := inner.AsBinaryExpression()
		switch b.OperatorToken.Kind {
		case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
			return true
		case ast.KindAmpersandAmpersandToken:
			return l.exprMayBeWidened(b.Right, seen) || l.exprMayBeWidened(b.Left, seen) || l.mayLowerAsDynamicLeft(b.Left) || l.isLooseIdentifier(b.Left) || l.isMatchElement(ast.SkipParentheses(b.Left))
		case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
			return l.exprMayBeWidened(b.Right, seen) || l.exprMayBeWidened(b.Left, seen)
		}
	case ast.KindConditionalExpression:
		cond := inner.AsConditionalExpression()
		return l.exprMayBeWidened(cond.WhenTrue, seen) || l.exprMayBeWidened(cond.WhenFalse, seen)
	}
	return false
}

// placeUnionType returns the declared union IR type of an assignment target (`arr[0]`,
// `rec["k"]`, property, tuple element, or variable), or nil if it is not a union.
func (l *lowerer) placeUnionType(node *ast.Node) *ir.Union {
	if u, ok := l.assignTargetType(node).(*ir.Union); ok {
		return u
	}
	return nil
}

// widenedRefUnion returns the union IR type of node if node is a widened reference or an
// expression wrapping one (`!`, `=`, `&&`, `??`, `||`, `?:`), or nil otherwise.
func (l *lowerer) widenedRefUnion(node *ast.Node) *ir.Union {
	return l.widenedRefUnionSeen(node, map[*ast.Symbol]bool{})
}

func (l *lowerer) widenedRefUnionSeen(node *ast.Node, seen map[*ast.Symbol]bool) *ir.Union {
	if node == nil {
		return nil
	}
	inner := rightValue(node)
	combineUnion := func(u *ir.Union, other ir.Type, stripNullish bool) *ir.Union {
		if other == nil {
			return nil
		}
		var members []ir.Type
		add := func(m ir.Type) {
			if m != nil && !slices.Contains(members, m) {
				members = append(members, m)
			}
		}
		for _, m := range u.Members {
			if stripNullish && (m == ir.Null || m == ir.Undefined) {
				continue
			}
			add(m)
		}
		if ou, ok := other.(*ir.Union); ok {
			for _, m := range ou.Members {
				add(m)
			}
		} else {
			add(other)
		}
		if len(members) < 2 {
			return nil
		}
		return l.unionOf(members)
	}
	switch inner.Kind {
	case ast.KindIdentifier:
		sym := l.target(inner)
		if sym == nil || seen[sym] || !l.symbolMayBeWidened(sym, map[*ast.Symbol]bool{}) {
			return nil
		}
		seen[sym] = true
		defer delete(seen, sym)
		if loc := l.locals[sym]; loc != nil {
			if u, ok := loc.Type.(*ir.Union); ok {
				return u
			}
		}
		if u, ok := l.irTypeOrNone(l.typeOfSymbol(sym), inner).(*ir.Union); ok {
			return u
		}
		if decl := sym.ValueDeclaration; decl != nil && decl.Kind == ast.KindVariableDeclaration && decl.Type() == nil && decl.Initializer() != nil {
			return l.widenedRefUnionSeen(decl.Initializer(), seen)
		}
	case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		if l.isWidenedTupleSlot(inner) || l.isWidenedPropNode(inner) {
			if declared, _ := l.readTypes(inner); declared != nil {
				if l.subst != nil {
					declared = l.instantiate(declared)
				}
				if u, ok := l.irTypeOrNone(declared, inner).(*ir.Union); ok {
					return u
				}
			}
			if sym := l.propertySymbol(inner); sym != nil {
				t := l.typeOfSymbol(sym)
				if u, ok := l.irTypeOrNone(t, inner).(*ir.Union); ok {
					return u
				}
			}
		}
	case ast.KindNonNullExpression:
		if u := l.widenedRefUnionSeen(inner.Expression(), seen); u != nil {
			if nonNull, ok := l.withoutNullish(u).(*ir.Union); ok {
				return nonNull
			}
		}
	case ast.KindBinaryExpression:
		b := inner.AsBinaryExpression()
		switch b.OperatorToken.Kind {
		case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
			if u := l.widenedRefUnionSeen(b.Left, seen); u != nil {
				return u
			}
			if l.exprMayBeWidened(b.Right, map[*ast.Symbol]bool{}) {
				if u := l.placeUnionType(b.Left); u != nil {
					return u
				}
			}
		case ast.KindQuestionQuestionToken, ast.KindBarBarToken:
			uL := l.widenedRefUnionSeen(b.Left, seen)
			uR := l.widenedRefUnionSeen(b.Right, seen)
			if uL != nil && uR != nil {
				return combineUnion(uL, uR, true)
			}
			if uL != nil {
				innerType := l.typeAt(inner)
				rightType := l.typeAt(b.Right)
				if innerType != nil && rightType != nil && l.checker.IsTypeAssignableTo(rightType, innerType) {
					return combineUnion(uL, l.irTypeOrNone(innerType, inner), true)
				}
				if isEmptyArrayLiteralNode(b.Right) && firstArrayMember(uL) != nil {
					if u, ok := l.withoutNullish(uL).(*ir.Union); ok {
						return u
					}
					return nil
				}
				return combineUnion(uL, l.irTypeOrNone(rightType, b.Right), true)
			}
			if uR != nil {
				return combineUnion(uR, l.irTypeOrNone(l.typeAt(inner), inner), false)
			}
		case ast.KindAmpersandAmpersandToken:
			uL := l.widenedRefUnionSeen(b.Left, seen)
			uR := l.widenedRefUnionSeen(b.Right, seen)
			var members []ir.Type
			if uL != nil {
				for _, m := range uL.Members {
					if !neverFalsy(m) {
						members = append(members, m)
					}
				}
			}
			if uR != nil {
				members = append(members, uR.Members...)
			} else if len(members) > 0 {
				if rt := l.irTypeOrNone(l.typeAt(b.Right), b.Right); rt != nil {
					if ru, ok := rt.(*ir.Union); ok {
						members = append(members, ru.Members...)
					} else {
						members = append(members, rt)
					}
				}
			}
			if len(members) > 0 {
				if base := l.irTypeOrNone(l.typeAt(inner), inner); base != nil {
					if bu, ok := base.(*ir.Union); ok {
						members = append(members, bu.Members...)
					} else {
						members = append(members, base)
					}
				}
				var uniq []ir.Type
				for _, m := range members {
					if m != nil && !slices.Contains(uniq, m) {
						uniq = append(uniq, m)
					}
				}
				if len(uniq) >= 2 {
					return l.unionOf(uniq)
				}
			}
		}
	case ast.KindConditionalExpression:
		cond := inner.AsConditionalExpression()
		baseIR := l.irTypeOrNone(l.typeAt(inner), inner)
		stripNullish := baseIR != nil && !holdsMember(baseIR, ir.Null) && !holdsMember(baseIR, ir.Undefined)
		uT := l.widenedRefUnionSeen(cond.WhenTrue, seen)
		uF := l.widenedRefUnionSeen(cond.WhenFalse, seen)
		if uT != nil && uF != nil {
			if stripNullish {
				if fNonNull := l.withoutNullish(uF); fNonNull != nil {
					return combineUnion(uT, fNonNull, true)
				}
			}
			return combineUnion(uT, uF, stripNullish)
		}
		innerType := l.typeAt(inner)
		if uT != nil {
			otherType := l.typeAt(cond.WhenFalse)
			if innerType != nil && otherType != nil && l.checker.IsTypeAssignableTo(otherType, innerType) {
				return combineUnion(uT, baseIR, stripNullish)
			}
			return combineUnion(uT, l.irTypeOrNone(otherType, cond.WhenFalse), stripNullish)
		}
		if uF != nil {
			otherType := l.typeAt(cond.WhenTrue)
			if innerType != nil && otherType != nil && l.checker.IsTypeAssignableTo(otherType, innerType) {
				return combineUnion(uF, baseIR, stripNullish)
			}
			return combineUnion(uF, l.irTypeOrNone(otherType, cond.WhenTrue), stripNullish)
		}
	}
	return nil
}

// widenedBindingType returns the widened union type for an unannotated variable declared
// from a widened ref (e.g. `const c2 = r`, `const cBang = r!`, `const cEq = (r2 = ...)`,
// `const cAnd = flag && r`, `const q1 = r ?? new A(1)`, `const q = r !== null ? r : new A(1)`),
// or nil when baseType should be kept.
func (l *lowerer) widenedBindingType(symbol *ast.Symbol, node *ast.Node, baseType ir.Type) ir.Type {
	if symbol == nil || node == nil || node.Parent == nil || node.Parent.Kind != ast.KindVariableDeclaration {
		return nil
	}
	decl := node.Parent
	if decl.Name() != node || decl.Type() != nil || decl.Initializer() == nil {
		return nil
	}
	init := rightValue(decl.Initializer())
	if u := l.widenedRefUnion(init); u != nil && isNarrowing(u, baseType) {
		return u
	}
	return nil
}

// isWidenedBinding reports whether a newly created binding local (of IR type t) should
// start marked in widenedLocals (either pre-scanned in widenedSymbols, widened past tsc's
// inferred type by widenedBindingType, or initialized from a widened expression).
func (l *lowerer) isWidenedBinding(symbol *ast.Symbol, node *ast.Node, t ir.Type) bool {
	u, ok := t.(*ir.Union)
	if !ok || symbol == nil {
		return false
	}
	if l.widenedSymbols[symbol] {
		return true
	}
	if base := l.irTypeOrNone(l.typeOfSymbol(symbol), node); base != nil {
		if l.isLoose(symbol) {
			base = l.withUndefined(base)
		}
		if isNarrowing(u, base) {
			return true
		}
	}
	return l.symbolMayBeWidened(symbol, map[*ast.Symbol]bool{})
}

// widenFromChild widens base (tsc's IR type for node) when child is a `||`/`??` subtree
// or widened local/property reference whose lowered IR type childType widened beyond base
// toward node's enclosing context. Only members of childType that the enclosing context
// accepts are admitted (ignoring nullish members on the left of `??` or `||` when
// stripNullish is true, and definitely-falsy members on the left of `||`).
func (l *lowerer) widenFromChild(node, child *ast.Node, childType, base ir.Type, stripNullish bool) (ir.Type, bool) {
	if base == ir.Value || !l.hasWidenedValue(child) {
		return base, false
	}
	isOrLeft := stripNullish && node != nil && node.Kind == ast.KindBinaryExpression && node.AsBinaryExpression().OperatorToken.Kind == ast.KindBarBarToken
	ignoreMember := func(m ir.Type, ignoreNullish bool) bool {
		if !ignoreNullish {
			return false
		}
		if m == ir.Null || m == ir.Undefined {
			return true
		}
		return isOrLeft && l.isDefinitelyFalsyNodeMember(child, m)
	}
	fitsTarget := func(target, t ir.Type, ignoreNullish bool) bool {
		if target == ir.Value {
			return true
		}
		if t == ir.Value {
			return false
		}
		if u, ok := t.(*ir.Union); ok {
			for _, m := range u.Members {
				if ignoreMember(m, ignoreNullish) {
					continue
				}
				if !holdsMember(target, m) {
					return false
				}
			}
			return true
		}
		if ignoreMember(t, ignoreNullish) {
			return true
		}
		return holdsMember(target, t)
	}
	ctx := l.orContextualType(node)
	if ctx == nil {
		return base, false
	}
	if fitsTarget(base, childType, stripNullish) {
		return base, false
	}
	if ctx == ir.Value {
		return ir.Value, true
	}
	target := ctx
	var extra []ir.Type
	leftOfFallback := flowsIntoNullishOrFallback(node) || flowsIntoNonNull(node)
	leftOfOr := flowsIntoOrFallback(node)
	if (holdsMember(base, ir.Null) || leftOfFallback && holdsMember(childType, ir.Null)) && !holdsMember(target, ir.Null) {
		extra = append(extra, ir.Null)
	}
	if (holdsMember(base, ir.Undefined) || leftOfFallback && holdsMember(childType, ir.Undefined)) && !holdsMember(target, ir.Undefined) {
		extra = append(extra, ir.Undefined)
	}
	if leftOfOr {
		if bu, ok := base.(*ir.Union); ok {
			for _, m := range bu.Members {
				if !neverFalsy(m) && !holdsMember(target, m) {
					extra = append(extra, m)
				}
			}
		} else if !neverFalsy(base) && !holdsMember(target, base) {
			extra = append(extra, base)
		}
	}
	target = l.unionWith(target, extra)
	if target != base && fitsTarget(target, childType, stripNullish) && targetHoldsType(target, base) {
		return target, true
	}
	return base, false
}

// widenOrResult widens result in `left || right` when tsc simplified the whole expression
// to a never-falsy narrowed left type that differs from rightType, mirroring sameType's
// commonClass / asContextualInterface / objectUnion and honoring enclosing union or
// any/unknown contexts.
func (l *lowerer) widenOrResult(node *ast.Node, result, rightType ir.Type) ir.Type {
	if result == rightType {
		return result
	}
	if isObject(result) && isObject(rightType) {
		if widened := l.commonOrContextualObject(node, result, rightType); widened != nil {
			return widened
		}
	}
	ctx := l.orContextualType(node)
	if ctx == ir.Value {
		return ir.Value
	}
	if ctxU, ok := ctx.(*ir.Union); ok && targetHoldsType(ctxU, result) && targetHoldsType(ctxU, rightType) {
		return ctxU
	}
	return result
}

// orContextualType returns the IR type expected by node's enclosing place for `||`
// widening, climbing through enclosing `||`, `??`, `&&` (right), and conditional branches.
func (l *lowerer) orContextualType(node *ast.Node) ir.Type {
	consumer := valueConsumer(node)
	for consumer.Parent != nil {
		switch parent := consumer.Parent; parent.Kind {
		case ast.KindBinaryExpression:
			b := parent.AsBinaryExpression()
			switch b.OperatorToken.Kind {
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				consumer = valueConsumer(parent)
				continue
			case ast.KindAmpersandAmpersandToken, ast.KindCommaToken:
				if b.Right == consumer {
					consumer = valueConsumer(parent)
					continue
				}
			}
		case ast.KindNonNullExpression:
			consumer = valueConsumer(parent)
			continue
		case ast.KindConditionalExpression:
			cond := parent.AsConditionalExpression()
			if cond.WhenTrue == consumer || cond.WhenFalse == consumer {
				consumer = valueConsumer(parent)
				continue
			}
		}
		break
	}
	if t := l.directContextualTypeFor(consumer, node); t != nil {
		return t
	}
	if contextual := l.contextualType(consumer); contextual != nil {
		return l.contextualIRType(contextual, consumer, node)
	}
	return nil
}

// commonObjectFromChecker extracts an interface or union of object types from contextual
// (stripping nullish and PromiseLike members) that holds both object types a and b.
func (l *lowerer) commonObjectFromChecker(node *ast.Node, contextual *checker.Type, a, b ir.Type) ir.Type {
	if contextual == nil {
		return nil
	}
	if l.isObjectType(contextual) {
		if iface := l.interfaceOf(contextual, node); iface != nil && unprovided(a, iface) == "" && unprovided(b, iface) == "" {
			return iface
		}
		return nil
	}
	if contextual.Flags()&checker.TypeFlagsUnion == 0 {
		return nil
	}
	var objMembers []*checker.Type
	for _, member := range contextual.Types() {
		if l.isPromiseType(member) || member.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined) != 0 {
			continue
		}
		if l.isObjectType(member) {
			if iface := l.interfaceOf(member, node); iface != nil && unprovided(a, iface) == "" && unprovided(b, iface) == "" {
				return iface
			}
			objMembers = append(objMembers, member)
		} else if _, isIterRes := l.iteratorResultValue(member); isIterRes {
			objMembers = append(objMembers, member)
		}
	}
	if len(objMembers) > 1 {
		if u, ok := l.irTypeOrNone(l.checker.GetUnionType(objMembers), node).(*ir.Union); ok && targetHoldsType(u, a) && targetHoldsType(u, b) {
			return u
		}
	}
	return nil
}

// commonOrContextualObject widens two distinct object types a and b in `u || rhs` to a
// common base class or contextual interface/object union, mirroring sameType's commonClass,
// asContextualInterface, and objectUnion when tsc simplifies `u || rhs` to a never-falsy
// narrowed left type.
func (l *lowerer) commonOrContextualObject(node *ast.Node, a, b ir.Type) ir.Type {
	if iface, ok := a.(*ir.Interface); ok && unprovided(b, iface) == "" {
		return iface
	}
	if iface, ok := b.(*ir.Interface); ok && unprovided(a, iface) == "" {
		return iface
	}
	var common *ir.Class
	if ac, ok1 := a.(*ir.Class); ok1 {
		if bc, ok2 := b.(*ir.Class); ok2 {
			for ancestor := ac; ancestor != nil; ancestor = ancestor.Parent {
				if bc.IsSubclassOf(ancestor) {
					common = ancestor
					break
				}
			}
		}
	}
	ctx := l.orContextualType(node)
	if common != nil && (ctx == nil || targetHoldsType(ctx, common)) {
		return common
	}
	if widened := l.commonObjectFromChecker(node, l.contextualType(node), a, b); widened != nil {
		return widened
	}
	if ctxIface, ok := ctx.(*ir.Interface); ok && unprovided(a, ctxIface) == "" && unprovided(b, ctxIface) == "" {
		return ctxIface
	}
	if ctxU, ok := ctx.(*ir.Union); ok {
		var objMembers []ir.Type
		for _, m := range ctxU.Members {
			if iface, ok := m.(*ir.Interface); ok && unprovided(a, iface) == "" && unprovided(b, iface) == "" {
				return iface
			}
			if isObject(m) {
				objMembers = append(objMembers, m)
			}
		}
		if len(objMembers) > 1 {
			if objU := l.unionOf(objMembers); targetHoldsType(objU, a) && targetHoldsType(objU, b) {
				return objU
			}
		}
		if targetHoldsType(ctxU, a) && targetHoldsType(ctxU, b) {
			return ctxU
		}
	}
	if common != nil {
		return common
	}
	return nil
}

func (l *lowerer) unionLogicalResult(node *ast.Node, op ir.LogicalOp, x ir.Expr, y ir.Expr, result ir.Type, right *ast.Node) ir.Expr {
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
	kept := l.keepShortCircuitValue(ref, x, result, op == ir.And, node, node.AsBinaryExpression().Left)
	if kept == nil {
		return nil
	}
	then, otherwise := y, kept
	if op == ir.Or {
		then, otherwise = kept, y
	}
	return &ir.Bind{Local: tmp, Value: x, In: &ir.Conditional{Cond: truthOf(ref), Then: then, Else: otherwise}}
}

// truthOf is JS's ToBoolean of x, a local's value or a constant.
func truthOf(x ir.Expr) ir.Expr {
	switch t := x.Type(); {
	case t == ir.Bool:
		return x
	case t == ir.Null || t == ir.Undefined || t == ir.Void:
		return discard(x, &ir.BoolConst{Value: false})
	case ir.IsNumeric(t) || t == ir.String || t == ir.Value || isUnion(t), isObject(t) || isFunction(t) || isMap(t):
		return &ir.Truthy{X: x} // an object is true but for a class's field the constructor hasn't set yet (D-141)
	}
	return &ir.BoolConst{Value: true}
}

// involvesUnion reports whether `left || right` or `left && right` (node) has a union
// operand or result, as tsc types them.
func (l *lowerer) involvesUnion(node *ast.Node, left *ast.Node, right *ast.Node) bool {
	if l.hasTypeFlags(left, checker.TypeFlagsNull|checker.TypeFlagsUndefined) {
		return true
	}
	return isUnionValue(l.typeAt(node)) || isUnionValue(l.typeAt(left)) || isUnionValue(l.typeAt(right))
}

// isUnionValue reports whether the IR type of values of checker type t is a union (D-062):
// t is a union other than a boolean, one of strings or one of numbers.
func isUnionValue(t *checker.Type) bool {
	if t.Flags()&checker.TypeFlagsUnion == 0 || t.Flags()&checker.TypeFlagsBooleanLike != 0 || allOf(t.Types(), checker.TypeFlagsStringLike) {
		return false
	}
	_, numeric := check.NumericOf(t)
	return !numeric
}

// isMemberOfAll reports whether the property access node reads a member that a union
// receiver's types share as one declaration (an enum's members, a namespace's), which
// lowers as for any receiver; reading a property of the members of a union is M3.1c's.
func (l *lowerer) isMemberOfAll(node *ast.Node) bool {
	symbol := l.checker.GetSymbolAtLocation(node.AsPropertyAccessExpression().Name())
	return symbol != nil && symbol.Flags&(ast.SymbolFlagsEnumMember|ast.SymbolFlagsAlias) != 0
}

// asUnion lowers `x as U` for a union U (of type t) that x's type is a member of, or a
// union of some of its members: an upcast, which is free (docs/SPEC.md §3.5).
func (l *lowerer) asUnion(node *ast.Node, t *checker.Type) ir.Expr {
	u, ok := l.irType(t, node).(*ir.Union)
	x := l.expression(node.Expression())
	if !ok || x == nil {
		return nil
	}
	if isResultUnion(u) && isObjectOfProgram(x.Type()) {
		return asResult(x, u) // a class's instance as an iterator result
	}
	if fits := x.Type() == u || u.Has(x.Type()) || isUnion(x.Type()) && !isNarrowing(x.Type().(*ir.Union), u); !fits {
		l.notSupportedYet(node, fmt.Sprintf("`as` from %s to %s (a downcast) is", x.Type(), u))
		return nil
	}
	return l.convert(x, u, node)
}

// contextTakesUndefined reports whether the context of an expression expects a union that
// includes undefined, which an element read out of range gives there, as anywhere a value
// of any type can go (D-015, D-067).
func (l *lowerer) contextTakesUndefined(node *ast.Node) bool {
	if fallback := fallbackOf(node); fallback != nil {
		// tsc types y in `x ?? y` and `x || y` by x where nothing types the whole, but
		// the result never holds x's undefined, so y's context is the whole's.
		return l.contextTakesUndefined(fallback)
	}
	contextual := l.contextualType(node)
	if contextual == nil || contextual.Flags()&checker.TypeFlagsUnion == 0 || !isUnionValue(contextual) {
		return false
	}
	return slices.ContainsFunc(contextual.Types(), func(t *checker.Type) bool { return t.Flags()&checker.TypeFlagsUndefined != 0 })
}

// fallbackOf is the `x ?? y` or `x || y` whose right operand y is node, or nil.
func fallbackOf(node *ast.Node) *ast.Node {
	for node.Parent.Kind == ast.KindParenthesizedExpression {
		node = node.Parent
	}
	if node.Parent.Kind != ast.KindBinaryExpression {
		return nil
	}
	binary := node.Parent.AsBinaryExpression()
	if operator := binary.OperatorToken.Kind; binary.Right != node || operator != ast.KindQuestionQuestionToken && operator != ast.KindBarBarToken {
		return nil
	}
	return node.Parent
}

// withUndefined is t | undefined.
func (l *lowerer) withUndefined(t ir.Type) ir.Type {
	if u, ok := t.(*ir.Union); ok {
		if u.Has(ir.Undefined) {
			return u
		}
		return l.unionOf(append(slices.Clone(u.Members), ir.Undefined))
	}
	if t == ir.Undefined || t == ir.Value {
		return t
	}
	return l.unionOf([]ir.Type{t, ir.Undefined})
}

// withoutUndefined is u without undefined: its one other member, or a smaller union.
func (l *lowerer) withoutUndefined(u *ir.Union) ir.Type {
	members := slices.DeleteFunc(slices.Clone(u.Members), func(m ir.Type) bool { return m == ir.Undefined })
	if len(members) == 1 {
		return members[0]
	}
	return l.unionOf(members)
}

// nullishAssignment builds `x ??= value` for the place target (read once): x unless it
// is null or undefined, else x = value, which is evaluated only then.
func (l *lowerer) nullishAssignment(target place, leftNode, valueNode *ast.Node) ir.Expr {
	current, t := target.read(), target.valueType()
	if isObject(t) || isFunction(t) || isMap(t) { // never null or undefined but for an unset class field (D-141)
		value := l.expression(valueNode)
		if value == nil {
			return nil
		}
		if value = l.convert(value, t, valueNode); value == nil {
			return nil
		}
		return &ir.Conditional{Cond: &ir.Truthy{X: current}, Then: current, Else: target.store(value, false)}
	}
	if !isDynamic(t) && t != ir.Null && t != ir.Undefined {
		return current // never null or undefined
	}
	value := l.expression(valueNode)
	if value == nil {
		return nil
	}
	l.markPlaceWidened(target, leftNode, valueNode, value)
	if value = l.convert(value, t, valueNode); value == nil {
		return nil
	}
	if t == ir.Null || t == ir.Undefined {
		return target.store(value, false)
	}
	return &ir.Conditional{Cond: &ir.IsNullish{X: current}, Then: target.store(value, false), Else: current}
}

// assignedValue is x, the value of `target ??= value`, `||=`, `&&=` or `=` (node), as the
// type assignedValueType gives it, with a check, as a narrowed property and a dynamic
// place's read are (D-089, D-140): `&&=` gives whatever falsy value the place holds, and
// a variable or field without a value holds undefined outside its type (D-141). A value
// nothing uses (`x &&= v;`) is left as it is.
func (l *lowerer) assignedValue(target place, x ir.Expr, node *ast.Node) ir.Expr {
	if x == nil || l.isDiscarded(node) || l.hasTypeFlags(node, checker.TypeFlagsNever) {
		return x
	}
	var p ir.Type // the place's type
	switch u, ok := x.Type().(*ir.Union); {
	case target.dynamic && x.Type() == ir.Value:
		if l.hasTypeFlags(node, checker.TypeFlagsAny|checker.TypeFlagsUnknown) {
			return x
		}
		p = l.irType(l.typeAt(node.AsBinaryExpression().Left), node)
	case ok:
		p = u
	default:
		return l.narrowed(node, x)
	}
	if p == nil {
		return nil
	}
	t := l.assignedValueType(p, node)
	switch t {
	case nil:
		return nil
	case x.Type():
		return x
	}
	if b := node.AsBinaryExpression(); isUnion(x.Type()) && (l.isWidenedPlace(target, b.Left) || l.hasWidenedValue(b.Right)) {
		if ctx := l.directContextualType(valueConsumer(node)); ctx != nil {
			if ctx == ir.Value || targetHoldsType(ctx, x.Type()) {
				l.recordWidened(x, t)
				return x
			}
			if ctx != ir.Void && ctx != t && targetHoldsType(ctx, t) {
				res := &ir.FromUnion{X: box(x), To: ctx, AsIs: true}
				l.recordWidened(res, t)
				return res
			}
		} else if flowsIntoNullishOrFallback(node) {
			if outerCtx := l.orContextualType(node); outerCtx != nil {
				if outerCtx == ir.Value {
					l.recordWidened(x, t)
					return x
				}
				accepted := outerCtx
				var extra []ir.Type
				if holdsMember(x.Type(), ir.Null) && !holdsMember(accepted, ir.Null) {
					extra = append(extra, ir.Null)
				}
				if holdsMember(x.Type(), ir.Undefined) && !holdsMember(accepted, ir.Undefined) {
					extra = append(extra, ir.Undefined)
				}
				if flowsIntoOrFallback(node) {
					if xu, ok := x.Type().(*ir.Union); ok {
						for _, m := range xu.Members {
							if !holdsMember(accepted, m) && l.isDefinitelyFalsyNodeMember(node, m) {
								extra = append(extra, m)
							}
						}
					}
				}
				accepted = l.unionWith(accepted, extra)
				if targetHoldsType(accepted, x.Type()) {
					l.recordWidened(x, t)
					return x
				}
				if accepted != ir.Void && accepted != t && targetHoldsType(accepted, t) {
					res := &ir.FromUnion{X: box(x), To: accepted, AsIs: true}
					l.recordWidened(res, t)
					return res
				}
			}
		}
		if !isCheckedClass(t) && t != ir.Void {
			return &ir.FromUnion{X: box(x), To: t, AsIs: true}
		}
	}
	return l.checkedConversion(x, t, node)
}

// assignedValueType is the type of the value of node, `x ??= value`, `||=`, `&&=` or `=`,
// for a place of type p: tsc's type of node where that is p or narrows it; otherwise p
// without null and undefined where node can't give them (`(cache ??= new Map())` is a
// `Map<any, any>` to tsc, but its value is the place's or was stored there, and `[]` a
// `never[]`); otherwise p.
func (l *lowerer) assignedValueType(p ir.Type, node *ast.Node) ir.Type {
	t := l.irType(l.typeAt(node), node)
	u, ok := p.(*ir.Union)
	switch {
	case t == nil || t == p || ok && isNarrowing(u, t):
		return t
	case ok && l.storesNonNullish(node):
		if rest := l.withoutNullish(u); rest != nil {
			return rest
		}
	}
	return p
}

// isDiscarded reports whether nothing uses node's value: it is an expression statement,
// void's operand, a for loop's initializer or update, a comma's left operand, the right
// operand of a discarded comma/&&/||/??, a branch of a discarded conditional, or the body/
// return expression of a void-returning function.
func (l *lowerer) isDiscarded(node *ast.Node) bool {
	child, parent := node, node.Parent
	for parent != nil {
		switch parent.Kind {
		case ast.KindParenthesizedExpression, ast.KindSatisfiesExpression:
			child, parent = parent, parent.Parent
			continue
		case ast.KindExpressionStatement, ast.KindVoidExpression:
			return true
		case ast.KindForStatement:
			f := parent.AsForStatement()
			return f.Initializer == child || f.Incrementor == child
		case ast.KindBinaryExpression:
			b := parent.AsBinaryExpression()
			switch b.OperatorToken.Kind {
			case ast.KindCommaToken:
				if b.Left == child {
					return true
				}
				child, parent = parent, parent.Parent
				continue
			case ast.KindAmpersandAmpersandToken, ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				if b.Right == child {
					child, parent = parent, parent.Parent
					continue
				}
				return false
			}
			return false
		case ast.KindConditionalExpression:
			cond := parent.AsConditionalExpression()
			if cond.WhenTrue == child || cond.WhenFalse == child {
				child, parent = parent, parent.Parent
				continue
			}
			return false
		case ast.KindArrowFunction:
			return parent.Body() == child && l.function != nil && l.function.Result == ir.Void
		case ast.KindReturnStatement:
			return parent.Expression() == child && l.function != nil && l.function.Result == ir.Void
		default:
			return false
		}
	}
	return false
}

// storesNonNullish reports whether node, `x ??= value`, `x ||= value` or `x = value`,
// gives x or value, and value can't be null or undefined, so its value is never null or
// undefined either.
func (l *lowerer) storesNonNullish(node *ast.Node) bool {
	expr := node.AsBinaryExpression()
	switch expr.OperatorToken.Kind {
	case ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindEqualsToken:
		return !mayBeNullish(l.typeAt(expr.Right))
	}
	return false
}

// mayBeNullish reports whether a value of type t may be null or undefined.
func mayBeNullish(t *checker.Type) bool {
	isNull := func(t *checker.Type) bool { return t.Flags()&checker.TypeFlagsNull != 0 }
	return mayHoldUndefined(t) || isNull(t) || t.Flags()&checker.TypeFlagsUnion != 0 && slices.ContainsFunc(t.Types(), isNull)
}

// withoutNullish is the union u without null and undefined: its one other member, a
// smaller union, or nil if it has no other members.
func (l *lowerer) withoutNullish(u *ir.Union) ir.Type {
	members := slices.DeleteFunc(slices.Clone(u.Members), func(m ir.Type) bool { return m == ir.Null || m == ir.Undefined })
	switch len(members) {
	case 0:
		return nil
	case 1:
		return members[0]
	}
	return l.unionOf(members)
}

// unsetFieldFallback lowers `x ?? y` for x of an object type, which is never null or
// undefined but for a class's field the constructor hasn't set (D-141): for a field of a
// local's object (`this.cache ?? new Map()`), y stands in for it while it is unset, if y
// has its type. Otherwise y is never evaluated, as before.
func (l *lowerer) unsetFieldFallback(x ir.Expr, right *ast.Node) ir.Expr {
	field, ok := x.(*ir.FieldRef)
	if !ok || !isPure(field.X) || !l.checker.IsTypeAssignableTo(l.typeAt(right), l.typeAt(right.Parent.AsBinaryExpression().Left)) {
		return x
	}
	y := l.deadOperand(right) // an instance's type arguments make it dead (D-195)
	if y == nil {
		y = l.expression(right)
	}
	if y == nil {
		return nil
	}
	if y = l.convert(y, x.Type(), right); y == nil {
		return nil
	}
	return &ir.Conditional{Cond: &ir.Truthy{X: x}, Then: &ir.FieldRef{X: field.X, Field: field.Field}, Else: y}
}

// takesUnion reports whether a parameter of type param takes values of the union u as
// they are.
func (l *lowerer) takesUnion(param ir.Type, u *ir.Union) bool {
	p, ok := param.(*ir.Union)
	return ok && !slices.ContainsFunc(u.Members, func(m ir.Type) bool { return !p.Has(m) })
}

// maybePassed is the argument and Given flag (D-055) for an optional parameter of type
// param of x, a value of a union that includes undefined or a dynamic value: undefined
// means the argument is left out, as in JS. x is read twice, so it must be pure
// (inTemporaries puts a computed one in a temporary).
func (l *lowerer) maybePassed(x ir.Expr, param ir.Type, node *ast.Node) []ir.Expr {
	present := x
	if u, ok := x.Type().(*ir.Union); ok {
		present = fromUnion(x, l.withoutUndefined(u))
	}
	value := l.convert(present, param, node)
	if value == nil {
		return nil
	}
	missing := &ir.IsNullish{X: x, Only: ir.Undefined}
	// The flag is a given, not a boolean, so that calls that convert their arguments to the
	// parameters' types (an instance's erased copy, C248) take it as it is.
	flag := &ir.Conditional{Cond: missing, Then: &ir.GivenConst{Value: false}, Else: &ir.GivenConst{Value: true}}
	return []ir.Expr{&ir.Conditional{Cond: missing, Then: &ir.LeftOut{T: param}, Else: value}, flag}
}

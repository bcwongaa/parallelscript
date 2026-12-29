package lower

import (
	"maps"
	"math"
	"slices"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/jsnum"
	"github.com/microsoft/typescript-go/pts/ir"
)

// tupleSlotKey identifies a constant-index slot on a specific tuple variable symbol.
type tupleSlotKey struct {
	sym *ast.Symbol
	idx string
}

// tsc keeps a variable narrowed across calls, so a closure that assigns it can change it
// behind a narrowed read (`if (typeof v === "string") { reset(); v.length }`). The lowering
// checks narrowed reads of such variables (D-140), as it checks narrowed properties.

// collectOutsideAssignments records the variables and parameters that a function other than
// the one declaring them assigns: their narrowed reads are checked. It also records every
// variable and parameter assigned at all, which a suspended function's reads need (D-145).
func (l *lowerer) collectOutsideAssignments(files []*ast.SourceFile) {
	l.assignedOutside = map[*ast.Symbol]bool{}
	l.assignedAnywhere = map[*ast.Symbol]bool{}
	l.predicateNarrowed = map[*ast.Symbol]bool{}
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		for _, target := range assignmentTargets(node) {
			l.markAssignedOutside(target, functionOf(node))
		}
		if node.Kind == ast.KindCallExpression {
			l.markPredicateCall(node.AsCallExpression())
		}
		node.ForEachChild(visit)
		return false
	}
	for _, file := range files {
		file.AsNode().ForEachChild(visit)
	}
}

// markPredicateCall records any variable passed to a user-defined type predicate (`x is T`),
// assertion function (`asserts x is T`), or boolean assertion (`asserts cond`), excluding
// Array.isArray, so narrowedUnionRead checks that a lying predicate cannot smuggle a kept
// container past D-094.
func (l *lowerer) markPredicateCall(call *ast.CallExpression) {
	sig := l.checker.GetResolvedSignature(call.AsNode())
	if sig == nil {
		return
	}
	idx := l.checker.PtsTypePredicateParameterIndex(sig)
	if idx < 0 {
		idx = l.checker.PtsTypePredicateParameterIndex(l.checker.PtsWithoutCallChain(sig))
	}
	if idx < 0 || idx >= len(call.Arguments.Nodes) {
		return
	}
	if l.isGlobalMember(ast.SkipParentheses(call.Expression), "Array", "isArray") {
		return
	}
	arg := rightValue(call.Arguments.Nodes[idx])
	if arg == nil {
		return
	}
	seen := map[*ast.Symbol]bool{}
	var markIdents ast.Visitor
	markIdents = func(node *ast.Node) bool {
		if node == nil || ast.IsTypeNode(node) || ast.IsFunctionLike(node) || ast.IsClassLike(node) {
			return false
		}
		if node.Kind == ast.KindPropertyAccessExpression {
			markIdents(node.AsPropertyAccessExpression().Expression)
			return false
		}
		if node.Kind == ast.KindIdentifier {
			if sym := l.readSymbol(node); sym != nil && !seen[sym] {
				seen[sym] = true
				l.predicateNarrowed[sym] = true
				if decl := sym.ValueDeclaration; decl != nil && decl.Kind == ast.KindVariableDeclaration &&
					decl.Initializer() != nil && ast.GetCombinedNodeFlags(decl)&ast.NodeFlagsConst != 0 {
					markIdents(decl.Initializer())
				}
			}
			return false
		}
		node.ForEachChild(markIdents)
		return false
	}
	markIdents(arg)
}

func (l *lowerer) isPredicateNarrowed(node *ast.Node) bool {
	return node != nil && node.Kind == ast.KindIdentifier && l.predicateNarrowed[l.readSymbol(node)]
}

// assignmentTargets are the targets node assigns: an assignment's left side, an
// increment's operand, or a for…of or for…in loop's target that isn't a declaration.
func assignmentTargets(node *ast.Node) []*ast.Node {
	switch node.Kind {
	case ast.KindBinaryExpression:
		if expr := node.AsBinaryExpression(); ast.IsAssignmentOperator(expr.OperatorToken.Kind) {
			return []*ast.Node{expr.Left}
		}
	case ast.KindPrefixUnaryExpression:
		if expr := node.AsPrefixUnaryExpression(); expr.Operator == ast.KindPlusPlusToken || expr.Operator == ast.KindMinusMinusToken {
			return []*ast.Node{expr.Operand}
		}
	case ast.KindPostfixUnaryExpression:
		return []*ast.Node{node.AsPostfixUnaryExpression().Operand}
	case ast.KindForOfStatement, ast.KindForInStatement:
		if initializer := node.Initializer(); initializer.Kind != ast.KindVariableDeclarationList {
			return []*ast.Node{initializer}
		}
	}
	return nil
}

// markAssignedOutside marks each variable a target (a name, or a pattern of names) assigns
// if it is declared outside fn, the function the assignment is in.
func (l *lowerer) markAssignedOutside(target *ast.Node, fn *ast.Node) {
	target = ast.SkipParentheses(target)
	switch target.Kind {
	case ast.KindIdentifier:
		l.markIfOutside(l.checker.GetSymbolAtLocation(target), fn)
	case ast.KindShorthandPropertyAssignment:
		l.markIfOutside(l.checker.GetShorthandAssignmentValueSymbol(target), fn)
	case ast.KindPropertyAssignment:
		l.markAssignedOutside(target.Initializer(), fn)
	case ast.KindSpreadElement, ast.KindSpreadAssignment,
		ast.KindAsExpression, ast.KindTypeAssertionExpression, ast.KindNonNullExpression, ast.KindSatisfiesExpression:
		l.markAssignedOutside(target.Expression(), fn)
	case ast.KindArrayLiteralExpression:
		for _, element := range target.AsArrayLiteralExpression().Elements.Nodes {
			l.markAssignedOutside(element, fn)
		}
	case ast.KindObjectLiteralExpression:
		for _, property := range target.AsObjectLiteralExpression().Properties.Nodes {
			l.markAssignedOutside(property, fn)
		}
	case ast.KindBinaryExpression: // a pattern's default: `[x = 1] = …`
		l.markAssignedOutside(target.AsBinaryExpression().Left, fn)
	}
}

func (l *lowerer) markIfOutside(symbol *ast.Symbol, fn *ast.Node) {
	if symbol == nil || symbol.ValueDeclaration == nil {
		return
	}
	switch symbol.ValueDeclaration.Kind {
	case ast.KindVariableDeclaration, ast.KindParameter, ast.KindBindingElement:
		l.assignedAnywhere[symbol] = true
		if functionOf(symbol.ValueDeclaration) != fn {
			l.assignedOutside[symbol] = true
		}
	}
}

// functionOf is the function whose body node is in (a parameter's own function), or the
// source file for module-scope code; class static blocks and field initializers count as
// functions, since they run apart from the code around them.
func functionOf(node *ast.Node) *ast.Node {
	for n := node.Parent; n != nil; n = n.Parent {
		if ast.IsFunctionLike(n) || n.Kind == ast.KindClassStaticBlockDeclaration || n.Kind == ast.KindPropertyDeclaration || n.Kind == ast.KindSourceFile {
			return n
		}
	}
	return nil
}

// propertySymbol returns the property/accessor symbol referenced by a property access
// (`box.r`, `SStore.r`) or a constant-string/numeric-literal element access (`box["r"]`,
// `box[k]` where k has string-literal type, or `tup[0]`), or nil otherwise.
func (l *lowerer) propertySymbol(node *ast.Node) *ast.Symbol {
	if node == nil {
		return nil
	}
	inner := ast.SkipParentheses(node)
	switch inner.Kind {
	case ast.KindPropertyAccessExpression:
		return l.memberSymbol(inner)
	case ast.KindElementAccessExpression:
		access := inner.AsElementAccessExpression()
		index := ast.SkipParentheses(access.ArgumentExpression)
		var keyName string
		if ast.IsStringOrNumericLiteralLike(index) {
			keyName = index.Text()
		} else if idxT := l.typeAt(index); idxT != nil && idxT.Flags()&checker.TypeFlagsStringLiteral != 0 {
			keyName = idxT.AsLiteralType().Value().(string)
		}
		if keyName != "" {
			if objT := l.checker.GetNonNullableType(l.typeAt(access.Expression)); objT != nil {
				if sym := l.checker.GetPropertyOfType(objT, keyName); sym != nil {
					return sym
				}
			}
		}
		if ast.IsStringOrNumericLiteralLike(index) {
			if sym := l.checker.GetSymbolAtLocation(index); sym != nil && sym.Flags&(ast.SymbolFlagsProperty|ast.SymbolFlagsGetAccessor|ast.SymbolFlagsSetAccessor) != 0 {
				return sym
			}
		}
	}
	return nil
}

// markPropAndAncestors marks the property/accessor symbol of node and any overridden
// base-class/base-interface property symbols of the same name in widenedPropSymbols.
func (l *lowerer) markPropAndAncestors(node *ast.Node) bool {
	if node == nil {
		return false
	}
	inner := ast.SkipParentheses(node)
	sym := l.propertySymbol(inner)
	if sym == nil {
		return false
	}
	changed := false
	if !l.widenedPropSymbols[sym] {
		l.widenedPropSymbols[sym] = true
		changed = true
	}
	if ast.IsAccessExpression(inner) {
		objT := l.checker.GetNonNullableType(l.typeAt(inner.Expression()))
		if l.markBasePropSymbols(objT, sym.Name, map[*checker.Type]bool{}) {
			changed = true
		}
	}
	return changed
}

func (l *lowerer) markBasePropSymbols(t *checker.Type, name string, seen map[*checker.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	changed := false
	if t.Flags()&checker.TypeFlagsObject != 0 && t.ObjectFlags()&checker.ObjectFlagsClassOrInterface != 0 {
		for _, base := range l.checker.GetBaseTypes(t) {
			if baseSym := l.checker.GetPropertyOfType(base, name); baseSym != nil && !l.widenedPropSymbols[baseSym] {
				l.widenedPropSymbols[baseSym] = true
				changed = true
			}
			if l.markBasePropSymbols(base, name, seen) {
				changed = true
			}
		}
	}
	return changed
}

// isWidenedPropNode reports whether property/bracket access node refers to a property
// symbol (or an overridden base property symbol of the same name) marked in widenedPropSymbols.
func (l *lowerer) isWidenedPropNode(node *ast.Node) bool {
	if node == nil || len(l.widenedPropSymbols) == 0 {
		return false
	}
	inner := ast.SkipParentheses(node)
	sym := l.propertySymbol(inner)
	if sym == nil {
		return false
	}
	if l.widenedPropSymbols[sym] {
		return true
	}
	if ast.IsAccessExpression(inner) {
		objT := l.checker.GetNonNullableType(l.typeAt(inner.Expression()))
		return l.hasWidenedBaseProp(objT, sym.Name, map[*checker.Type]bool{})
	}
	return false
}

func (l *lowerer) hasWidenedBaseProp(t *checker.Type, name string, seen map[*checker.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	if t.Flags()&checker.TypeFlagsObject != 0 && t.ObjectFlags()&checker.ObjectFlagsClassOrInterface != 0 {
		for _, base := range l.checker.GetBaseTypes(t) {
			if baseSym := l.checker.GetPropertyOfType(base, name); baseSym != nil && l.widenedPropSymbols[baseSym] {
				return true
			}
			if l.hasWidenedBaseProp(base, name, seen) {
				return true
			}
		}
	}
	return false
}

// tupleSlotOf returns the (variable symbol, constant index) key when node is `tup[0]`
// indexing a tuple-typed variable at a numeric literal index.
func (l *lowerer) tupleSlotOf(node *ast.Node) (tupleSlotKey, bool) {
	if node == nil {
		return tupleSlotKey{}, false
	}
	inner := ast.SkipParentheses(node)
	if inner.Kind != ast.KindElementAccessExpression {
		return tupleSlotKey{}, false
	}
	access := inner.AsElementAccessExpression()
	index := ast.SkipParentheses(access.ArgumentExpression)
	if index.Kind != ast.KindNumericLiteral {
		return tupleSlotKey{}, false
	}
	obj := ast.SkipParentheses(access.Expression)
	if obj.Kind != ast.KindIdentifier {
		return tupleSlotKey{}, false
	}
	objT := l.checker.GetNonNullableType(l.typeAt(obj))
	if objT == nil || !checker.IsTupleType(objT) {
		return tupleSlotKey{}, false
	}
	sym := l.readSymbol(obj)
	if sym == nil {
		return tupleSlotKey{}, false
	}
	return tupleSlotKey{sym: sym, idx: index.Text()}, true
}

func (l *lowerer) markTupleSlotWidened(node *ast.Node) bool {
	if key, ok := l.tupleSlotOf(node); ok && !l.widenedTupleSlots[key] {
		l.widenedTupleSlots[key] = true
		return true
	}
	return false
}

func (l *lowerer) isWidenedTupleSlot(node *ast.Node) bool {
	if len(l.widenedTupleSlots) == 0 {
		return false
	}
	key, ok := l.tupleSlotOf(node)
	return ok && l.widenedTupleSlots[key]
}

// collectWidenedSymbols runs a fixed-point AST pre-pass over all modules before any
// bindings or statements are lowered, recording every union-typed variable, parameter,
// property/accessor symbol, and tuple slot whose initializer or assignment anywhere in
// scope (including loop backedges and closures) may receive a widened short-circuit value.
func (l *lowerer) collectWidenedSymbols(files []*ast.SourceFile) {
	if l.widenedSymbols == nil {
		l.widenedSymbols = map[*ast.Symbol]bool{}
	}
	if l.widenedPropSymbols == nil {
		l.widenedPropSymbols = map[*ast.Symbol]bool{}
	}
	if l.widenedTupleSlots == nil {
		l.widenedTupleSlots = map[tupleSlotKey]bool{}
	}
	var varDecls []*ast.Node
	var paramDecls []*ast.Node
	var bindingElems []*ast.Node
	var propDecls []*ast.Node
	var assigns []*ast.Node
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindVariableDeclaration:
			if node.Initializer() != nil {
				varDecls = append(varDecls, node)
			}
		case ast.KindParameter:
			if node.Initializer() != nil {
				paramDecls = append(paramDecls, node)
			}
		case ast.KindBindingElement:
			if node.Initializer() != nil {
				bindingElems = append(bindingElems, node)
			}
		case ast.KindPropertyDeclaration:
			if node.Initializer() != nil {
				propDecls = append(propDecls, node)
			}
		case ast.KindBinaryExpression:
			switch node.AsBinaryExpression().OperatorToken.Kind {
			case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
				assigns = append(assigns, node)
			}
		}
		node.ForEachChild(visit)
		return false
	}
	for _, file := range files {
		file.AsNode().ForEachChild(visit)
	}

	canHoldWidened := func(t *checker.Type) bool {
		return t != nil && (isUnionValue(t) || t.Flags()&checker.TypeFlagsTypeParameter != 0)
	}
	var containsAnyType func(t *checker.Type, seen map[*checker.Type]bool) bool
	containsAnyType = func(t *checker.Type, seen map[*checker.Type]bool) bool {
		if t == nil || seen[t] {
			return false
		}
		if t.Flags()&checker.TypeFlagsAny != 0 {
			return true
		}
		seen[t] = true
		if t.Flags()&checker.TypeFlagsUnion != 0 {
			for _, m := range t.Types() {
				if containsAnyType(m, seen) {
					return true
				}
			}
			return false
		}
		if l.checker.IsArrayType(t) {
			return containsAnyType(l.checker.GetElementTypeOfArrayType(t), seen)
		}
		if checker.IsTupleType(t) {
			for _, elem := range l.checker.GetTypeArguments(t) {
				if containsAnyType(elem, seen) {
					return true
				}
			}
			return false
		}
		if t.Flags()&checker.TypeFlagsObject != 0 && t.ObjectFlags()&checker.ObjectFlagsReference != 0 {
			for _, arg := range l.checker.GetTypeArguments(t) {
				if containsAnyType(arg, seen) {
					return true
				}
			}
		}
		return false
	}
	typeMayHoldFalsyOutside := func(t, whole *checker.Type) bool {
		if t == nil || whole == nil {
			return false
		}
		var check func(m *checker.Type) bool
		check = func(m *checker.Type) bool {
			if m == nil {
				return false
			}
			if m.Flags()&checker.TypeFlagsUnion != 0 {
				for _, sub := range m.Types() {
					if check(sub) {
						return true
					}
				}
				return false
			}
			if m.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) != 0 {
				return whole.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) == 0
			}
			falsy := m.Flags()&(checker.TypeFlagsNull|checker.TypeFlagsUndefined|checker.TypeFlagsVoid|
				checker.TypeFlagsBoolean|checker.TypeFlagsString|checker.TypeFlagsNumber|checker.TypeFlagsBigInt) != 0
			if !falsy && m.Flags()&checker.TypeFlagsBooleanLiteral != 0 {
				falsy = !m.AsLiteralType().Value().(bool)
			}
			if !falsy && m.Flags()&checker.TypeFlagsStringLiteral != 0 {
				falsy = m.AsLiteralType().Value().(string) == ""
			}
			if !falsy && m.Flags()&checker.TypeFlagsNumberLiteral != 0 {
				v := float64(m.AsLiteralType().Value().(jsnum.Number))
				falsy = v == 0 || math.IsNaN(v)
			}
			if !falsy {
				return false
			}
			return !l.checker.IsTypeAssignableTo(m, whole)
		}
		return check(t)
	}
	isWideningOp := func(node *ast.Node) bool {
		b := node.AsBinaryExpression()
		wholeT := l.checker.GetTypeAtLocation(node)
		rightT := l.checker.GetTypeAtLocation(b.Right)
		if wholeT == nil || rightT == nil {
			return false
		}
		if wholeT.Flags()&(checker.TypeFlagsAny|checker.TypeFlagsUnknown) == 0 && containsAnyType(rightT, map[*checker.Type]bool{}) {
			return true
		}
		return !l.checker.IsTypeAssignableTo(rightT, wholeT)
	}
	var exprWidens func(node *ast.Node) bool
	isWideningAnd := func(node *ast.Node) bool {
		b := node.AsBinaryExpression()
		wholeT := l.checker.GetTypeAtLocation(node)
		if wholeT == nil {
			return false
		}
		left := rightValue(b.Left)
		if left == nil {
			return false
		}
		if (left.Kind == ast.KindIdentifier && l.isLoose(l.readSymbol(left))) || l.isElementRead(left) || l.isMatchElement(left) {
			if !mayHoldUndefined(wholeT) {
				return true
			}
		}
		if declared, narrowed := l.readTypes(left); declared != nil && declared != narrowed {
			if (l.mayHaveChanged(left) || l.isPredicateNarrowed(left) || exprWidens(left)) && typeMayHoldFalsyOutside(declared, wholeT) {
				return true
			}
		}
		return exprWidens(left)
	}
	exprWidens = func(node *ast.Node) bool {
		if node == nil {
			return false
		}
		inner := rightValue(node)
		if inner == nil {
			return false
		}
		switch inner.Kind {
		case ast.KindIdentifier:
			sym := l.readSymbol(inner)
			return sym != nil && l.widenedSymbols[sym]
		case ast.KindPropertyAccessExpression:
			return l.isWidenedPropNode(inner)
		case ast.KindElementAccessExpression:
			return l.isWidenedTupleSlot(inner) || l.isWidenedPropNode(inner)
		case ast.KindSpreadElement:
			return exprWidens(inner.Expression())
		case ast.KindNonNullExpression:
			return exprWidens(inner.Expression())
		case ast.KindAwaitExpression:
			return exprWidens(inner.Expression())
		case ast.KindBinaryExpression:
			b := inner.AsBinaryExpression()
			switch b.OperatorToken.Kind {
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				return isWideningOp(inner) || exprWidens(b.Left) || exprWidens(b.Right)
			case ast.KindAmpersandAmpersandToken:
				return exprWidens(b.Right) || isWideningAnd(inner)
			case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
				return exprWidens(b.Right) || exprWidens(b.Left)
			}
		case ast.KindConditionalExpression:
			cond := inner.AsConditionalExpression()
			return exprWidens(cond.WhenTrue) || exprWidens(cond.WhenFalse)
		}
		return false
	}
	var rhsBranches func(n *ast.Node) []*ast.Node
	rhsBranches = func(n *ast.Node) []*ast.Node {
		if n == nil {
			return nil
		}
		inner := rightValue(n)
		if inner == nil {
			return nil
		}
		switch inner.Kind {
		case ast.KindNonNullExpression, ast.KindAwaitExpression:
			return rhsBranches(inner.Expression())
		case ast.KindConditionalExpression:
			c := inner.AsConditionalExpression()
			return append(rhsBranches(c.WhenTrue), rhsBranches(c.WhenFalse)...)
		case ast.KindBinaryExpression:
			b := inner.AsBinaryExpression()
			switch b.OperatorToken.Kind {
			case ast.KindBarBarToken, ast.KindQuestionQuestionToken:
				return append(rhsBranches(b.Left), rhsBranches(b.Right)...)
			case ast.KindAmpersandAmpersandToken, ast.KindEqualsToken, ast.KindBarBarEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
				return rhsBranches(b.Right)
			}
		}
		return []*ast.Node{inner}
	}
	type arraySliceBranch struct {
		nodes     []*ast.Node
		offset    int
		hasSpread bool
	}
	sliceElem := func(slices []arraySliceBranch, i int) (elems []*ast.Node, anyWidens bool) {
		for _, sb := range slices {
			spreadBeforeOrAt := sb.hasSpread
			if !spreadBeforeOrAt {
				limit := sb.offset + i
				if limit >= len(sb.nodes) {
					limit = len(sb.nodes) - 1
				}
				for k := 0; k <= limit; k++ {
					if sb.nodes[k].Kind == ast.KindSpreadElement {
						spreadBeforeOrAt = true
						break
					}
				}
			}
			if spreadBeforeOrAt {
				for _, n := range sb.nodes {
					if n.Kind == ast.KindOmittedExpression {
						continue
					}
					target := n
					if n.Kind == ast.KindSpreadElement {
						target = n.Expression()
					}
					elems = append(elems, target)
					if exprWidens(target) {
						anyWidens = true
					}
				}
			} else if idx := sb.offset + i; idx < len(sb.nodes) && sb.nodes[idx].Kind != ast.KindOmittedExpression {
				elems = append(elems, sb.nodes[idx])
				if exprWidens(sb.nodes[idx]) {
					anyWidens = true
				}
			}
		}
		return elems, anyWidens
	}
	sliceRest := func(slices []arraySliceBranch, i int, inspectAll bool) (nextSlices []arraySliceBranch, elems []*ast.Node, anyWidens bool) {
		for _, sb := range slices {
			hasSpread := sb.hasSpread
			if !hasSpread {
				for _, n := range sb.nodes {
					if n.Kind == ast.KindSpreadElement {
						hasSpread = true
						break
					}
				}
			}
			if hasSpread {
				nextSlices = append(nextSlices, arraySliceBranch{nodes: sb.nodes, offset: 0, hasSpread: true})
				for _, n := range sb.nodes {
					if n.Kind == ast.KindOmittedExpression {
						continue
					}
					target := n
					if n.Kind == ast.KindSpreadElement {
						target = n.Expression()
					}
					elems = append(elems, target)
					if exprWidens(target) {
						anyWidens = true
					}
				}
			} else if start := sb.offset + i; start < len(sb.nodes) {
				nextSlices = append(nextSlices, arraySliceBranch{nodes: sb.nodes, offset: start, hasSpread: false})
				if inspectAll {
					for _, n := range sb.nodes[start:] {
						if n.Kind == ast.KindOmittedExpression {
							continue
						}
						elems = append(elems, n)
						if exprWidens(n) {
							anyWidens = true
						}
					}
				}
			}
		}
		return nextSlices, elems, anyWidens
	}
	objectBranchesProp := func(branches []*ast.Node, key string) (vals []*ast.Node, anyWidens bool) {
		for _, br := range branches {
			if br.Kind != ast.KindObjectLiteralExpression {
				continue
			}
			for _, p := range br.AsObjectLiteralExpression().Properties.Nodes {
				switch p.Kind {
				case ast.KindPropertyAssignment:
					if key != "" {
						if name := p.Name(); (ast.IsIdentifier(name) || ast.IsStringOrNumericLiteralLike(name)) && name.Text() == key {
							vals = append(vals, p.Initializer())
							if exprWidens(p.Initializer()) {
								anyWidens = true
							}
						}
					}
				case ast.KindShorthandPropertyAssignment:
					if key != "" && p.Name().Text() == key {
						vals = append(vals, p.Name())
						if exprWidens(p.Name()) {
							anyWidens = true
						}
					}
				case ast.KindSpreadAssignment:
					vals = append(vals, p.Expression())
					if exprWidens(p.Expression()) {
						anyWidens = true
					}
				}
			}
		}
		return vals, anyWidens
	}
	collectArraySlices := func(branches []*ast.Node, incoming []arraySliceBranch) []arraySliceBranch {
		out := append([]arraySliceBranch(nil), incoming...)
		for _, br := range branches {
			if br.Kind == ast.KindArrayLiteralExpression {
				out = append(out, arraySliceBranch{nodes: br.AsArrayLiteralExpression().Elements.Nodes, offset: 0})
			}
		}
		return out
	}
	var markBindingPattern func(pattern *ast.Node, rhsNodes []*ast.Node, slices []arraySliceBranch, widened bool) bool
	markBindingPattern = func(pattern *ast.Node, rhsNodes []*ast.Node, slices []arraySliceBranch, widened bool) bool {
		if pattern == nil {
			return false
		}
		changed := false
		var branches []*ast.Node
		for _, r := range rhsNodes {
			branches = append(branches, rhsBranches(r)...)
		}
		arrSlices := collectArraySlices(branches, slices)
		switch pattern.Kind {
		case ast.KindIdentifier:
			if !widened {
				return false
			}
			sym := l.checker.GetSymbolAtLocation(pattern)
			if sym != nil && !l.widenedSymbols[sym] && canHoldWidened(l.checker.GetTypeOfSymbol(sym)) {
				l.widenedSymbols[sym] = true
				changed = true
			}
		case ast.KindArrayBindingPattern:
			for i, elem := range pattern.AsBindingPattern().Elements.Nodes {
				if elem.Kind == ast.KindOmittedExpression || elem.Name() == nil {
					continue
				}
				be := elem.AsBindingElement()
				var childRHS []*ast.Node
				var nextSlices []arraySliceBranch
				var anyW bool
				if be.DotDotDotToken != nil {
					nextSlices, childRHS, anyW = sliceRest(arrSlices, i, elem.Name().Kind == ast.KindIdentifier)
				} else {
					childRHS, anyW = sliceElem(arrSlices, i)
				}
				elemWidened := widened || anyW || exprWidens(elem.Initializer())
				if elem.Initializer() != nil {
					childRHS = append(childRHS, elem.Initializer())
				}
				if markBindingPattern(elem.Name(), childRHS, nextSlices, elemWidened) {
					changed = true
				}
			}
		case ast.KindObjectBindingPattern:
			for _, elem := range pattern.AsBindingPattern().Elements.Nodes {
				if elem.Name() == nil {
					continue
				}
				be := elem.AsBindingElement()
				var childRHS []*ast.Node
				var anyW bool
				if be.DotDotDotToken != nil {
					for _, br := range branches {
						if br.Kind != ast.KindObjectLiteralExpression {
							continue
						}
						for _, p := range br.AsObjectLiteralExpression().Properties.Nodes {
							switch p.Kind {
							case ast.KindPropertyAssignment:
								childRHS = append(childRHS, p.Initializer())
								if exprWidens(p.Initializer()) {
									anyW = true
								}
							case ast.KindShorthandPropertyAssignment:
								childRHS = append(childRHS, p.Name())
								if exprWidens(p.Name()) {
									anyW = true
								}
							case ast.KindSpreadAssignment:
								childRHS = append(childRHS, p.Expression())
								if exprWidens(p.Expression()) {
									anyW = true
								}
							}
						}
					}
				} else {
					key := ""
					if be.PropertyName != nil {
						if ast.IsIdentifier(be.PropertyName) || ast.IsStringOrNumericLiteralLike(be.PropertyName) {
							key = be.PropertyName.Text()
						}
					} else if elem.Name().Kind == ast.KindIdentifier {
						key = elem.Name().Text()
					}
					childRHS, anyW = objectBranchesProp(branches, key)
				}
				elemWidened := widened || anyW || exprWidens(elem.Initializer())
				if elem.Initializer() != nil {
					childRHS = append(childRHS, elem.Initializer())
				}
				if markBindingPattern(elem.Name(), childRHS, nil, elemWidened) {
					changed = true
				}
			}
		}
		return changed
	}
	var markAssignTarget func(left *ast.Node, rhsNodes []*ast.Node, slices []arraySliceBranch, widened bool) bool
	markAssignTarget = func(left *ast.Node, rhsNodes []*ast.Node, slices []arraySliceBranch, widened bool) bool {
		left = ast.SkipParentheses(left)
		if left == nil {
			return false
		}
		changed := false
		var branches []*ast.Node
		for _, r := range rhsNodes {
			branches = append(branches, rhsBranches(r)...)
		}
		arrSlices := collectArraySlices(branches, slices)
		switch left.Kind {
		case ast.KindIdentifier:
			if !widened {
				return false
			}
			sym := l.readSymbol(left)
			if sym != nil && !l.widenedSymbols[sym] && canHoldWidened(l.checker.GetTypeOfSymbol(sym)) {
				l.widenedSymbols[sym] = true
				changed = true
			}
		case ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
			if !widened {
				return false
			}
			if key, ok := l.tupleSlotOf(left); ok {
				if !l.widenedTupleSlots[key] {
					if declared, _ := l.readTypes(left); declared == nil || canHoldWidened(declared) {
						l.widenedTupleSlots[key] = true
						changed = true
					}
				}
				return changed
			}
			if sym := l.propertySymbol(left); sym != nil && canHoldWidened(l.checker.GetTypeOfSymbol(sym)) {
				if l.markPropAndAncestors(left) {
					changed = true
				}
			}
		case ast.KindArrayLiteralExpression:
			for i, elem := range left.AsArrayLiteralExpression().Elements.Nodes {
				if elem.Kind == ast.KindOmittedExpression {
					continue
				}
				target := elem
				var childRHS []*ast.Node
				var nextSlices []arraySliceBranch
				var anyW bool
				if elem.Kind == ast.KindSpreadElement {
					target = ast.SkipParentheses(elem.Expression())
					nextSlices, childRHS, anyW = sliceRest(arrSlices, i, target != nil && target.Kind != ast.KindArrayLiteralExpression)
				} else {
					childRHS, anyW = sliceElem(arrSlices, i)
					if ast.IsBinaryExpression(elem) && elem.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
						eb := elem.AsBinaryExpression()
						target = eb.Left
						if exprWidens(eb.Right) {
							anyW = true
						}
						childRHS = append(childRHS, eb.Right)
					}
				}
				elemWidened := widened || anyW
				if markAssignTarget(target, childRHS, nextSlices, elemWidened) {
					changed = true
				}
			}
		case ast.KindObjectLiteralExpression:
			for _, prop := range left.AsObjectLiteralExpression().Properties.Nodes {
				switch prop.Kind {
				case ast.KindShorthandPropertyAssignment:
					sp := prop.AsShorthandPropertyAssignment()
					_, anyW := objectBranchesProp(branches, prop.Name().Text())
					propWidened := widened || anyW || exprWidens(sp.ObjectAssignmentInitializer)
					if propWidened {
						if sym := l.followAliases(l.checker.GetShorthandAssignmentValueSymbol(prop)); sym != nil && !l.widenedSymbols[sym] && canHoldWidened(l.checker.GetTypeOfSymbol(sym)) {
							l.widenedSymbols[sym] = true
							changed = true
						}
					}
				case ast.KindPropertyAssignment:
					target := prop.Initializer()
					key := ""
					if name := prop.Name(); ast.IsIdentifier(name) || ast.IsStringOrNumericLiteralLike(name) {
						key = name.Text()
					}
					childRHS, anyW := objectBranchesProp(branches, key)
					propWidened := widened || anyW
					if binary := ast.SkipParentheses(target); ast.IsBinaryExpression(binary) && binary.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
						eb := binary.AsBinaryExpression()
						target = eb.Left
						if exprWidens(eb.Right) {
							propWidened = true
						}
						childRHS = append(childRHS, eb.Right)
					}
					if markAssignTarget(target, childRHS, nil, propWidened) {
						changed = true
					}
				}
			}
		}
		return changed
	}

	for changed := true; changed; {
		changed = false
		for _, decl := range varDecls {
			if decl.Name().Kind == ast.KindIdentifier {
				sym := l.checker.GetSymbolAtLocation(decl.Name())
				if sym == nil || l.widenedSymbols[sym] {
					continue
				}
				if !exprWidens(decl.Initializer()) {
					continue
				}
				if decl.Type() != nil && !canHoldWidened(l.checker.GetTypeOfSymbol(sym)) {
					continue
				}
				l.widenedSymbols[sym] = true
				changed = true
			} else if markBindingPattern(decl.Name(), []*ast.Node{decl.Initializer()}, nil, exprWidens(decl.Initializer())) {
				changed = true
			}
		}
		for _, param := range paramDecls {
			if param.Name().Kind == ast.KindIdentifier {
				sym := parameterSymbol(param)
				if sym == nil || l.widenedSymbols[sym] {
					continue
				}
				if !exprWidens(param.Initializer()) {
					continue
				}
				if param.Type() != nil && !canHoldWidened(l.checker.GetTypeOfSymbol(sym)) {
					continue
				}
				l.widenedSymbols[sym] = true
				changed = true
			} else if markBindingPattern(param.Name(), []*ast.Node{param.Initializer()}, nil, exprWidens(param.Initializer())) {
				changed = true
			}
		}
		for _, be := range bindingElems {
			if be.Name() != nil && markBindingPattern(be.Name(), []*ast.Node{be.Initializer()}, nil, exprWidens(be.Initializer())) {
				changed = true
			}
		}
		for _, prop := range propDecls {
			sym := l.checker.GetSymbolAtLocation(prop.Name())
			if sym == nil || l.widenedPropSymbols[sym] {
				continue
			}
			if !exprWidens(prop.Initializer()) {
				continue
			}
			if prop.Type() != nil && !canHoldWidened(l.checker.GetTypeOfSymbol(sym)) {
				continue
			}
			l.widenedPropSymbols[sym] = true
			changed = true
		}
		for _, node := range assigns {
			b := node.AsBinaryExpression()
			if markAssignTarget(b.Left, []*ast.Node{b.Right}, nil, exprWidens(b.Right)) {
				changed = true
			}
		}
	}
}

func (l *lowerer) recordWidened(expr ir.Expr, base ir.Type) {
	if expr == nil || base == nil || expr.Type() == base || targetHoldsType(base, expr.Type()) {
		return
	}
	l.widenedIR[expr] = true
}

func (l *lowerer) recordWidenedLocal(loc *ir.Local, base ir.Type) {
	if loc == nil || base == nil || loc.Type == base || targetHoldsType(base, loc.Type) {
		return
	}
	l.widenedLocals[loc] = true
}

// checkWidenedUnions is a pure-IR fixed-point post-pass that runs after every function body
// has been lowered and before prepareDynamicTypes. Starting from every IR expression or
// binding that widened beyond tsc's simplified type, it exhaustively propagates taint across
// locals, fields, objects, tuples, arrays (all ops), maps/sets/records/iterators, closures,
// calls, virtual/interface/instance calls, yields/awaits, returns, and throws, then rewrites
// every remaining unchecked *ir.FromUnion (and any non-AsIs *ir.FromUnion on a tainted value)
// into a checked as-is dynamic conversion so no widened value can ever reach an unchecked C
// pointer cast or silently copy a container (D-094).
func (l *lowerer) checkWidenedUnions(funcs []*ir.Func) {
	hasAnyWidening := len(l.widenedIR) > 0 || len(l.widenedLocals) > 0 || len(l.widenedFields) > 0 || len(l.widenedGetters) > 0
	hasLoose := len(l.looseLocals) > 0
	if !hasAnyWidening && !hasLoose {
		return
	}
	canCarry := func(t ir.Type) bool {
		if t == nil {
			return false
		}
		if isDynamic(t) || t == ir.MapIterator {
			return true
		}
		switch t.(type) {
		case *ir.Class, *ir.Interface, *ir.Array, *ir.Rest, *ir.MapType, *ir.FuncType:
			return true
		}
		return false
	}

	wLocals := maps.Clone(l.widenedLocals)
	if wLocals == nil {
		wLocals = map[*ir.Local]bool{}
	}
	if !hasAnyWidening {
		for loc := range l.looseLocals {
			if loc != nil && canCarry(loc.Type) {
				wLocals[loc] = true
			}
		}
	}
	wFields := maps.Clone(l.widenedFields)
	if wFields == nil {
		wFields = map[*ir.Field]bool{}
	}
	wFuncs := maps.Clone(l.widenedGetters)
	if wFuncs == nil {
		wFuncs = map[*ir.Func]bool{}
	}
	wIfaceFieldNames := map[string]bool{}
	wClasses := map[*ir.Class]bool{}
	for field := range wFields {
		if field != nil && canCarry(field.Type) {
			wIfaceFieldNames[field.Name] = true
			if field.Class != nil {
				wClasses[field.Class] = true
			}
		}
	}
	wArrays := map[*ir.Array]bool{}
	wMaps := map[*ir.MapType]bool{}
	wFuncTypes := map[*ir.FuncType]bool{}
	wResumed := map[*ir.Func]bool{}
	anyGenResumed := false
	anyThrown := false
	anyPromiseResolved := false
	anyPromiseRejected := false
	anyDynamicSetTainted := false
	anyIterMethodTainted := false

	// Map virtual methods, interface/variant/instance dispatch targets, accessors, and closures.
	relatedMethods := map[*ir.Method][]*ir.Method{}
	methodsByName := map[string][]*ir.Func{}
	methodClass := map[*ir.Func]*ir.Class{}
	iterMethodFuncs := map[*ir.Func]bool{}
	gettersByProp := map[string][]*ir.Func{}
	settersByProp := map[string][]*ir.Func{}
	shapeGetterFields := map[string][]*ir.Field{}
	closuresByFieldName := map[string][]*ir.Func{}
	instancesBySig := map[*ir.FuncType][]*ir.Func{}
	closuresByType := map[*ir.FuncType][]*ir.Func{}
	allClosuresSet := map[*ir.Func]bool{}
	var allClosures []*ir.Func
	allMethodsSet := map[*ir.Func]bool{}
	var allMethods []*ir.Func
	var allFields []*ir.Field
	allArraysSet := map[*ir.Array]bool{}
	var allArrays []*ir.Array
	allMapsSet := map[*ir.MapType]bool{}
	var allMaps []*ir.MapType
	hasPromiseRuntime := false
	registerArray := func(arr *ir.Array) {
		if arr != nil && canCarry(arr.Elem) && !allArraysSet[arr] {
			allArraysSet[arr] = true
			allArrays = append(allArrays, arr)
		}
	}
	registerMap := func(mp *ir.MapType) {
		if mp != nil && (canCarry(mp.Key) || canCarry(mp.Value)) && !allMapsSet[mp] {
			allMapsSet[mp] = true
			allMaps = append(allMaps, mp)
		}
	}
	registerType := func(t ir.Type) {
		switch x := t.(type) {
		case *ir.Array:
			registerArray(x)
		case *ir.Rest:
			registerArray(x.Array)
		case *ir.MapType:
			registerMap(x)
		case *ir.Union:
			for _, m := range x.Members {
				switch mm := m.(type) {
				case *ir.Array:
					registerArray(mm)
				case *ir.MapType:
					registerMap(mm)
				}
			}
		}
	}
	addMethod := func(name string, fn *ir.Func, cls *ir.Class) {
		if fn == nil {
			return
		}
		methodsByName[name] = append(methodsByName[name], fn)
		if cls != nil && methodClass[fn] == nil {
			methodClass[fn] = cls
		}
		if name == "@@iterator" || name == "@@asyncIterator" || name == "next" {
			iterMethodFuncs[fn] = true
		}
		if name == "then" {
			hasPromiseRuntime = true
		}
		if !allMethodsSet[fn] {
			allMethodsSet[fn] = true
			allMethods = append(allMethods, fn)
		}
	}
	allClasses := slices.Concat(l.classList, l.instanceClasses, l.shapeList)
	subclasses := map[*ir.Class][]*ir.Class{}
	for _, class := range allClasses {
		for anc := class.Parent; anc != nil; anc = anc.Parent {
			subclasses[anc] = append(subclasses[anc], class)
		}
		for _, field := range class.Fields {
			if canCarry(field.Type) {
				allFields = append(allFields, field)
			}
			registerType(field.Type)
			if field.Name == "then" {
				hasPromiseRuntime = true
			}
			if field.Kind == ir.Getter && field.Property != "" {
				shapeGetterFields[field.Property] = append(shapeGetterFields[field.Property], field)
			}
		}
		for _, m := range class.Methods {
			if m.Func != nil {
				addMethod(m.Name, m.Func, class)
				if m.Kind == ir.Getter {
					gettersByProp[m.Name] = append(gettersByProp[m.Name], m.Func)
				} else if m.Kind == ir.Setter {
					settersByProp[m.Name] = append(settersByProp[m.Name], m.Func)
				}
			}
			if m.Adapter != nil {
				addMethod(m.Name, m.Adapter, class)
			}
			if m.Overrides != nil {
				for anc := m.Overrides; anc != nil; anc = anc.Overrides {
					relatedMethods[anc] = append(relatedMethods[anc], m)
					relatedMethods[m] = append(relatedMethods[m], anc)
				}
			}
		}
		for _, v := range class.Variants {
			if v.Method != nil && v.Func != nil {
				addMethod(v.Method.Name, v.Func, class)
			}
		}
		for _, inst := range class.Instances {
			if inst.Func != nil {
				if inst.Name != "" {
					addMethod(inst.Name, inst.Func, class)
				}
				if inst.Signature != nil {
					instancesBySig[inst.Signature] = append(instancesBySig[inst.Signature], inst.Func)
				}
			}
		}
	}
	// Mark subclasses of already-tainted classes.
	for c := range wClasses {
		for _, sub := range subclasses[c] {
			wClasses[sub] = true
		}
	}

	promiseResolvers := map[*ir.Local]bool{}
	promiseRejecters := map[*ir.Local]bool{}

	unwrapMakeClosures := func(e ir.Expr) []*ir.Func {
		var out []*ir.Func
		var walk func(ir.Expr)
		walk = func(x ir.Expr) {
			if x == nil {
				return
			}
			switch v := x.(type) {
			case *ir.MakeClosure:
				if v.Func != nil {
					out = append(out, v.Func)
				}
			case *ir.Box:
				walk(v.X)
			case *ir.ToUnion:
				walk(v.X)
			case *ir.Published:
				walk(v.X)
			case *ir.ClassCast:
				walk(v.X)
			case *ir.Bind:
				walk(v.In)
			case *ir.Sequence:
				walk(v.Y)
			case *ir.Conditional:
				walk(v.Then)
				walk(v.Else)
			case *ir.Logical:
				walk(v.X)
				walk(v.Y)
			}
		}
		walk(e)
		return out
	}

	hasKeyExprs := map[ir.Expr]bool{}
	for _, f := range funcs {
		if f == nil {
			continue
		}
		if f.Async || f.AsyncGenerator {
			hasPromiseRuntime = true
		}
		for _, p := range f.Params {
			registerType(p.Type)
		}
		for _, inst := range f.Instances {
			if inst.Func != nil && inst.Signature != nil {
				instancesBySig[inst.Signature] = append(instancesBySig[inst.Signature], inst.Func)
			}
		}
		if f.Body == nil {
			continue
		}
		ir.Walk(f.Body.Stmts, func(s ir.Stmt) {
			if ld, ok := s.(*ir.LocalDecl); ok && ld.Local != nil {
				registerType(ld.Local.Type)
			}
		}, func(e ir.Expr) {
			registerType(e.Type())
			switch x := e.(type) {
			case *ir.HasKey:
				hasKeyExprs[x.X] = true
			case *ir.MakeClosure:
				if x.Func != nil {
					if x.FuncType != nil {
						closuresByType[x.FuncType] = append(closuresByType[x.FuncType], x.Func)
					}
					if !allClosuresSet[x.Func] {
						allClosuresSet[x.Func] = true
						allClosures = append(allClosures, x.Func)
					}
				}
			case *ir.NewObject:
				fields := x.Shape.Fields
				if x.Order >= 0 && x.Order < len(x.Shape.Orders) && len(x.Shape.Orders[x.Order]) == len(x.Values) {
					fields = x.Shape.Orders[x.Order]
				}
				for i, v := range x.Values {
					if i >= len(fields) {
						continue
					}
					fld := fields[i]
					for _, fn := range unwrapMakeClosures(v) {
						switch {
						case fld.Kind == ir.Getter && fld.Property != "":
							gettersByProp[fld.Property] = append(gettersByProp[fld.Property], fn)
							if methodClass[fn] == nil {
								methodClass[fn] = x.Shape
							}
						case fld.Kind == ir.Setter && fld.Property != "":
							settersByProp[fld.Property] = append(settersByProp[fld.Property], fn)
						case fld.Method:
							addMethod(fld.Name, fn, x.Shape)
						default:
							closuresByFieldName[fld.Name] = append(closuresByFieldName[fld.Name], fn)
							if fld.Name == "@@iterator" || fld.Name == "@@asyncIterator" || fld.Name == "next" {
								iterMethodFuncs[fn] = true
								if methodClass[fn] == nil {
									methodClass[fn] = x.Shape
								}
							}
						}
					}
				}
			case *ir.SetField:
				if x.Field != nil {
					for _, fn := range unwrapMakeClosures(x.Value) {
						closuresByFieldName[x.Field.Name] = append(closuresByFieldName[x.Field.Name], fn)
					}
				}
			case *ir.CallBuiltin:
				switch x.Builtin {
				case ir.PromiseNew:
					hasPromiseRuntime = true
					if len(x.Args) >= 1 {
						for _, fn := range unwrapMakeClosures(x.Args[0]) {
							if len(fn.Params) >= 1 {
								promiseResolvers[fn.Params[0]] = true
							}
							if len(fn.Params) >= 2 {
								promiseRejecters[fn.Params[1]] = true
							}
						}
					}
				case ir.PromiseWithResolvers, ir.PromiseResolve, ir.PromiseReject, ir.PromiseThen, ir.PromiseFinally,
					ir.PromiseAll, ir.PromiseAllSettled, ir.PromiseAny, ir.PromiseRace:
					hasPromiseRuntime = true
				}
			}
		})
	}

	unwrapCallbacks := func(e ir.Expr) (direct []*ir.Func, fts []*ir.FuncType, opaque bool) {
		var walk func(ir.Expr)
		walk = func(x ir.Expr) {
			if x == nil {
				return
			}
			switch v := x.(type) {
			case *ir.UndefinedConst, *ir.NullConst:
				return
			case *ir.MakeClosure:
				if v.Func != nil {
					direct = append(direct, v.Func)
				}
				return
			case *ir.Box:
				walk(v.X)
				return
			case *ir.ToUnion:
				walk(v.X)
				return
			case *ir.Published:
				walk(v.X)
				return
			case *ir.ClassCast:
				walk(v.X)
				return
			case *ir.Bind:
				walk(v.In)
				return
			case *ir.Sequence:
				walk(v.Y)
				return
			case *ir.Conditional:
				walk(v.Then)
				walk(v.Else)
				return
			case *ir.Logical:
				walk(v.X)
				walk(v.Y)
				return
			}
			switch t := x.Type().(type) {
			case *ir.FuncType:
				fts = append(fts, t)
			case *ir.Union:
				for _, m := range t.Members {
					if ft, ok := m.(*ir.FuncType); ok {
						fts = append(fts, ft)
					} else if m == ir.Value {
						opaque = true
					}
				}
			default:
				if x.Type() == ir.Value {
					opaque = true
				}
			}
		}
		walk(e)
		return
	}

	callbackReturnsTainted := func(cb ir.Expr) bool {
		direct, fts, opaque := unwrapCallbacks(cb)
		for _, fn := range direct {
			if wFuncs[fn] {
				return true
			}
		}
		for _, ft := range fts {
			if wFuncTypes[ft] {
				return true
			}
			for _, fn := range closuresByType[ft] {
				if wFuncs[fn] {
					return true
				}
			}
		}
		return opaque && len(wFuncs) > 0
	}

	getterPropTainted := func(prop string) bool {
		for _, fn := range gettersByProp[prop] {
			if wFuncs[fn] {
				return true
			}
		}
		for _, fld := range shapeGetterFields[prop] {
			if wFields[fld] {
				return true
			}
		}
		return false
	}

	var exprTainted func(e ir.Expr, curFunc *ir.Func) bool
	argOrContainerTainted := func(arg ir.Expr, curFunc *ir.Func) bool {
		if exprTainted(arg, curFunc) {
			return true
		}
		switch t := arg.Type().(type) {
		case *ir.Array:
			return wArrays[t]
		case *ir.Rest:
			return t.Array != nil && wArrays[t.Array]
		case *ir.MapType:
			return wMaps[t]
		case *ir.Class:
			return wClasses[t]
		case *ir.Interface:
			for _, fld := range t.Fields {
				if wIfaceFieldNames[fld.Name] || getterPropTainted(fld.Name) {
					return true
				}
			}
		}
		return false
	}
	exprTainted = func(e ir.Expr, curFunc *ir.Func) bool {
		if e == nil {
			return false
		}
		if l.widenedIR[e] {
			return true
		}
		if !canCarry(e.Type()) {
			return false
		}
		switch x := e.(type) {
		case *ir.LocalRef:
			return wLocals[x.Local]
		case *ir.FieldRef:
			if wFields[x.Field] || exprTainted(x.X, curFunc) {
				return true
			}
			if canCarry(x.Field.Type) && (wIfaceFieldNames[x.Field.Name] || getterPropTainted(x.Field.Name)) {
				return true
			}
			return false
		case *ir.Assign:
			return wLocals[x.Local] || exprTainted(x.Value, curFunc)
		case *ir.SetField:
			return wFields[x.Field] || exprTainted(x.Value, curFunc)
		case *ir.MakeClosure:
			if x.Func != nil && wFuncs[x.Func] {
				return true
			}
			if x.Func != nil {
				for _, capLoc := range x.Func.Captures {
					if wLocals[capLoc] {
						return true
					}
				}
			}
			return false
		case *ir.Call:
			if x.Func != nil && wFuncs[x.Func] {
				return true
			}
			if x.Closure != nil && exprTainted(x.Closure, curFunc) {
				return true
			}
			if x.Func != nil && x.Func.Body == nil {
				for _, arg := range x.Args {
					if argOrContainerTainted(arg, curFunc) {
						return true
					}
				}
			}
			return false
		case *ir.CallValue:
			if exprTainted(x.Callee, curFunc) {
				return true
			}
			if ft, ok := x.Callee.Type().(*ir.FuncType); ok && wFuncTypes[ft] {
				return true
			}
			return false
		case *ir.VirtualCall:
			if x.Method == nil {
				return false
			}
			if x.Method.Func != nil && wFuncs[x.Method.Func] {
				return true
			}
			for _, rel := range relatedMethods[x.Method] {
				if rel.Func != nil && wFuncs[rel.Func] {
					return true
				}
			}
			return false
		case *ir.InterfaceCall:
			if x.Method == nil {
				return false
			}
			for _, fn := range methodsByName[x.Method.Name] {
				if wFuncs[fn] {
					return true
				}
			}
			return false
		case *ir.InstanceCall:
			if exprTainted(x.Otherwise, curFunc) || exprTainted(x.X, curFunc) || exprTainted(x.This, curFunc) {
				return true
			}
			if x.Name != "" {
				for _, fn := range methodsByName[x.Name] {
					if wFuncs[fn] {
						return true
					}
				}
			}
			if x.Signature != nil {
				for _, fn := range instancesBySig[x.Signature] {
					if wFuncs[fn] {
						return true
					}
				}
			}
			return false
		case *ir.New:
			for _, arg := range x.Args {
				if argOrContainerTainted(arg, curFunc) {
					return true
				}
			}
			if x.Class != nil {
				for _, f := range x.Class.AllFields() {
					if wFields[f] {
						return true
					}
				}
			}
			return false
		case *ir.Bind:
			return exprTainted(x.In, curFunc)
		case *ir.Sequence:
			return exprTainted(x.Y, curFunc)
		case *ir.Conditional:
			return exprTainted(x.Then, curFunc) || exprTainted(x.Else, curFunc)
		case *ir.Logical:
			return exprTainted(x.X, curFunc) || exprTainted(x.Y, curFunc)
		case *ir.RestArgs:
			return argOrContainerTainted(x.X, curFunc)
		case *ir.SpreadArg:
			return argOrContainerTainted(x.X, curFunc)
		case *ir.ToUnion:
			return exprTainted(x.X, curFunc)
		case *ir.Box:
			return exprTainted(x.X, curFunc)
		case *ir.Published:
			return exprTainted(x.X, curFunc)
		case *ir.FromUnion:
			return exprTainted(x.X, curFunc)
		case *ir.ClassCast:
			return exprTainted(x.X, curFunc)
		case *ir.FamilyField:
			if exprTainted(x.X, curFunc) {
				return true
			}
			if x.Family != nil {
				for _, cls := range *x.Family {
					if fld := cls.Field(x.Name); fld != nil && wFields[fld] {
						return true
					}
				}
			}
			return false
		case *ir.FamilySetField:
			return exprTainted(x.X, curFunc) || exprTainted(x.Value, curFunc)
		case *ir.FamilyCall:
			if exprTainted(x.X, curFunc) {
				return true
			}
			if x.Family != nil {
				for _, cls := range *x.Family {
					if m := cls.Method(x.Name, ir.Plain); m != nil && wFuncs[m.Func] {
						return true
					}
				}
			}
			for _, arg := range x.Args {
				if argOrContainerTainted(arg, curFunc) {
					return true
				}
			}
			return false
		case *ir.Resumed:
			if wResumed[curFunc] {
				return true
			}
			if curFunc != nil && (curFunc.Async || curFunc.AsyncGenerator) && anyPromiseResolved {
				return true
			}
			return curFunc != nil && curFunc.Generator && !curFunc.Async && anyGenResumed
		case *ir.NewObject:
			if x.OrderOf != nil && exprTainted(x.OrderOf, curFunc) {
				return true
			}
			for _, v := range x.Values {
				if argOrContainerTainted(v, curFunc) {
					return true
				}
			}
			return false
		case *ir.NewArray:
			for _, v := range x.Elems {
				if argOrContainerTainted(v, curFunc) {
					return true
				}
			}
			return false
		case *ir.NewMap:
			return x.From != nil && argOrContainerTainted(x.From, curFunc)
		case *ir.ArrayCall:
			switch x.Op {
			case ir.ArrayLength, ir.ArraySetLength, ir.ArrayPush, ir.ArrayPushAll,
				ir.ArrayUnshift, ir.ArrayUnshiftAll, ir.ArrayIndexOf, ir.ArrayLastIndexOf,
				ir.ArrayIncludes, ir.ArrayJoin, ir.ArrayKeys, ir.ArrayHas, ir.ArrayPushFlat:
				return false
			case ir.ArraySetElement:
				return len(x.Args) >= 3 && argOrContainerTainted(x.Args[2], curFunc)
			default:
				// Covers ArrayElement, ArrayElementChecked, ArrayElementOrUndefined,
				// ArrayPop, ArrayPopChecked, ArrayShift, ArrayShiftChecked, ArrayAt,
				// ArraySlice, ArraySplice, ArrayConcat, ArraySpread, ArrayCopy,
				// ArrayWith, ArrayFlat, ArrayReverse, ArraySort, ArraySortWith, ArrayFill.
				for _, arg := range x.Args {
					if argOrContainerTainted(arg, curFunc) {
						return true
					}
				}
				return false
			}
		case *ir.MapCall:
			switch x.Op {
			case ir.MapSize, ir.MapHas, ir.MapDelete, ir.MapClear, ir.MapNext, ir.MapGetInto:
				return false
			default:
				// Covers MapGet, MapGetChecked, MapIterate, MapIteratorKey,
				// MapIteratorValue, MapSet, MapPut, MapAssign.
				if x.Map != nil && wMaps[x.Map] {
					return true
				}
				for _, arg := range x.Args {
					if argOrContainerTainted(arg, curFunc) {
						return true
					}
				}
				return false
			}
		case *ir.CallBuiltin:
			switch x.Builtin {
			case ir.IterationOpen, ir.IteratorOpen, ir.AsyncIteratorOpen, ir.IteratorValue, ir.IterationValue, ir.IterationRest,
				ir.IteratorGet, ir.IteratorOf, ir.IteratorCall, ir.AsyncIteratorResume, ir.IteratorResultValue,
				ir.ValueToArray, ir.ValueSpreadItems:
				if anyIterMethodTainted {
					return true
				}
			case ir.JSONParseRevived:
				if len(x.Args) >= 2 && callbackReturnsTainted(x.Args[1]) {
					return true
				}
			case ir.PromiseThen:
				if anyPromiseResolved {
					return true
				}
				if len(x.Args) >= 2 && callbackReturnsTainted(x.Args[1]) {
					return true
				}
				if len(x.Args) >= 3 && callbackReturnsTainted(x.Args[2]) {
					return true
				}
			case ir.PromiseFinally, ir.PromiseNew, ir.PromiseWithResolvers,
				ir.PromiseAll, ir.PromiseAllSettled, ir.PromiseAny, ir.PromiseRace:
				if anyPromiseResolved {
					return true
				}
			case ir.DynamicGet:
				if anyDynamicSetTainted {
					return true
				}
				if len(x.Args) >= 2 {
					if k, ok := unwrapStringConst(x.Args[1]); ok {
						if wIfaceFieldNames[k] || getterPropTainted(k) {
							return true
						}
					} else if len(wIfaceFieldNames) > 0 || len(wArrays) > 0 || len(wMaps) > 0 {
						return true
					}
				}
			case ir.DynamicCall:
				if len(x.Args) >= 1 && callbackReturnsTainted(x.Args[0]) {
					return true
				}
			case ir.DynamicCallMethod, ir.DynamicCallFound:
				if len(x.Args) >= 2 {
					if k, ok := unwrapStringConst(x.Args[1]); ok {
						if (k == "then" || k == "catch") && anyPromiseResolved {
							return true
						}
						for _, fn := range methodsByName[k] {
							if wFuncs[fn] {
								return true
							}
						}
						for _, fn := range closuresByFieldName[k] {
							if wFuncs[fn] {
								return true
							}
						}
						for _, fn := range allClosures {
							if wFuncs[fn] {
								return true
							}
						}
					} else if len(wFuncs) > 0 {
						return true
					}
				}
			}
			for _, arg := range x.Args {
				if argOrContainerTainted(arg, curFunc) {
					return true
				}
			}
			return false
		}
		return false
	}

	markLocal := func(loc *ir.Local) bool {
		if loc == nil || wLocals[loc] || !canCarry(loc.Type) {
			return false
		}
		wLocals[loc] = true
		return true
	}
	markClass := func(cls *ir.Class) bool {
		if cls == nil || wClasses[cls] {
			return false
		}
		wClasses[cls] = true
		for _, sub := range subclasses[cls] {
			wClasses[sub] = true
		}
		return true
	}
	markField := func(field *ir.Field) bool {
		if field == nil || !canCarry(field.Type) {
			return false
		}
		changed := false
		if !wFields[field] {
			wFields[field] = true
			changed = true
		}
		if !wIfaceFieldNames[field.Name] {
			wIfaceFieldNames[field.Name] = true
			changed = true
		}
		if field.Class != nil && markClass(field.Class) {
			changed = true
		}
		return changed
	}
	markFunc := func(fn *ir.Func) bool {
		if fn == nil || wFuncs[fn] || !canCarry(fn.Result) {
			return false
		}
		wFuncs[fn] = true
		if cls := methodClass[fn]; cls != nil {
			markClass(cls)
		}
		if iterMethodFuncs[fn] {
			anyIterMethodTainted = true
		}
		if fn.Async {
			anyPromiseResolved = true
		}
		return true
	}
	markPromiseSettled := func() bool {
		if !hasPromiseRuntime {
			return false
		}
		ch := false
		if !anyPromiseResolved {
			anyPromiseResolved = true
			ch = true
		}
		if !anyPromiseRejected {
			anyPromiseRejected = true
			ch = true
		}
		if !anyThrown {
			anyThrown = true
			ch = true
		}
		return ch
	}
	markDynamicPromiseCallback := func(cb ir.Expr) bool {
		if !hasPromiseRuntime || cb == nil {
			return false
		}
		_, fts, opaque := unwrapCallbacks(cb)
		if opaque || len(fts) > 0 {
			return markPromiseSettled()
		}
		return false
	}
	markArray := func(arr *ir.Array) bool {
		if arr == nil || wArrays[arr] || !canCarry(arr.Elem) {
			return false
		}
		wArrays[arr] = true
		return true
	}
	markMap := func(mp *ir.MapType) bool {
		if mp == nil || wMaps[mp] || (!canCarry(mp.Key) && !canCarry(mp.Value)) {
			return false
		}
		wMaps[mp] = true
		return true
	}
	markFuncParam := func(fn *ir.Func, idx int) bool {
		if fn == nil || idx < 0 || idx >= len(fn.Params) {
			return false
		}
		return markLocal(fn.Params[idx])
	}
	markAllDynamicStorage := func() bool {
		ch := false
		for _, fld := range allFields {
			if markField(fld) {
				ch = true
			}
		}
		for _, setters := range settersByProp {
			for _, setter := range setters {
				if markFuncParam(setter, 1) {
					ch = true
				}
			}
		}
		for _, arr := range allArrays {
			if markArray(arr) {
				ch = true
			}
		}
		for _, mp := range allMaps {
			if markMap(mp) {
				ch = true
			}
		}
		return ch
	}
	markAllParams := func(fn *ir.Func, start int) bool {
		if fn == nil {
			return false
		}
		ch := false
		for i := start; i < len(fn.Params); i++ {
			if markLocal(fn.Params[i]) {
				ch = true
			}
		}
		return ch
	}
	taintCallbackParam := func(cb ir.Expr, paramIdx int) bool {
		direct, fts, opaque := unwrapCallbacks(cb)
		ch := false
		for _, fn := range direct {
			if markFuncParam(fn, paramIdx) {
				ch = true
			}
		}
		for _, ft := range fts {
			for _, fn := range closuresByType[ft] {
				if markFuncParam(fn, paramIdx) {
					ch = true
				}
			}
		}
		if opaque {
			for _, fn := range allClosures {
				if markFuncParam(fn, paramIdx) {
					ch = true
				}
			}
		}
		return ch
	}
	taintCallbackAllParams := func(cb ir.Expr) bool {
		direct, fts, opaque := unwrapCallbacks(cb)
		ch := false
		for _, fn := range direct {
			if markAllParams(fn, 0) {
				ch = true
			}
		}
		for _, ft := range fts {
			for _, fn := range closuresByType[ft] {
				if markAllParams(fn, 0) {
					ch = true
				}
			}
		}
		if opaque {
			for _, fn := range allClosures {
				if markAllParams(fn, 0) {
					ch = true
				}
			}
		}
		return ch
	}
	taintDest := func(dst ir.Expr) bool {
		if dst == nil {
			return false
		}
		changed := false
		switch d := dst.(type) {
		case *ir.LocalRef:
			if markLocal(d.Local) {
				changed = true
			}
		case *ir.FieldRef:
			if markField(d.Field) {
				changed = true
			}
		}
		switch t := dst.Type().(type) {
		case *ir.Array:
			if markArray(t) {
				changed = true
			}
		case *ir.Rest:
			if t.Array != nil && markArray(t.Array) {
				changed = true
			}
		case *ir.MapType:
			if markMap(t) {
				changed = true
			}
		case *ir.Class:
			if markClass(t) {
				changed = true
			}
		}
		return changed
	}

	for changed := true; changed; {
		changed = false
		for _, f := range funcs {
			if f == nil || f.Body == nil {
				continue
			}
			ir.Walk(f.Body.Stmts, func(s ir.Stmt) {
				switch s := s.(type) {
				case *ir.LocalDecl:
					if s.Init != nil && argOrContainerTainted(s.Init, f) {
						if markLocal(s.Local) {
							changed = true
						}
					}
				case *ir.Return:
					if s.Value != nil && argOrContainerTainted(s.Value, f) {
						if markFunc(f) {
							changed = true
						}
					}
				case *ir.Yield:
					if (f.Async || (f.AsyncGenerator && s.Await)) && (anyPromiseResolved || (s.Value != nil && argOrContainerTainted(s.Value, f))) {
						if !wResumed[f] {
							wResumed[f] = true
							changed = true
						}
					}
					if s.Value != nil && argOrContainerTainted(s.Value, f) {
						if (f.Generator && !f.Async) || (f.AsyncGenerator && !s.Await) {
							if markFunc(f) {
								changed = true
							}
						}
					}
					if s.Delegate != nil && argOrContainerTainted(s.Delegate, f) {
						if markFunc(f) {
							changed = true
						}
						if !wResumed[f] {
							wResumed[f] = true
							changed = true
						}
					}
				case *ir.Throw:
					if s.Value != nil && argOrContainerTainted(s.Value, f) && !anyThrown {
						anyThrown = true
						changed = true
					}
				case *ir.Try:
					if (anyThrown || anyPromiseRejected) && s.Exception != nil && markLocal(s.Exception) {
						changed = true
					}
				}
			}, func(e ir.Expr) {
				switch e := e.(type) {
				case *ir.Assign:
					if argOrContainerTainted(e.Value, f) && markLocal(e.Local) {
						changed = true
					}
				case *ir.Bind:
					if argOrContainerTainted(e.Value, f) && markLocal(e.Local) {
						changed = true
					}
				case *ir.SetField:
					if argOrContainerTainted(e.Value, f) {
						if markField(e.Field) {
							changed = true
						}
						if taintDest(e.X) {
							changed = true
						}
						for _, setter := range settersByProp[e.Field.Name] {
							if markFuncParam(setter, 1) {
								changed = true
							}
						}
					}
				case *ir.MakeClosure:
					if e.Func != nil && wFuncs[e.Func] && e.FuncType != nil && !wFuncTypes[e.FuncType] {
						wFuncTypes[e.FuncType] = true
						changed = true
					}
				case *ir.NewObject:
					fields := e.Shape.Fields
					if e.Order >= 0 && e.Order < len(e.Shape.Orders) && len(e.Shape.Orders[e.Order]) == len(e.Values) {
						fields = e.Shape.Orders[e.Order]
					}
					for i, v := range e.Values {
						if i < len(fields) && argOrContainerTainted(v, f) && markField(fields[i]) {
							changed = true
						}
					}
					if e.OrderOf != nil && argOrContainerTainted(e.OrderOf, f) {
						for _, fld := range e.Shape.Fields {
							if markField(fld) {
								changed = true
							}
						}
					}
				case *ir.Call:
					if e.Func != nil {
						for i, arg := range e.Args {
							if i < len(e.Func.Params) && argOrContainerTainted(arg, f) && markLocal(e.Func.Params[i]) {
								changed = true
							}
						}
					}
				case *ir.New:
					if e.Class != nil && e.Class.Constructor != nil {
						for i, arg := range e.Args {
							if i+1 < len(e.Class.Constructor.Params) && argOrContainerTainted(arg, f) && markLocal(e.Class.Constructor.Params[i+1]) {
								changed = true
							}
						}
					}
				case *ir.VirtualCall:
					if e.Method != nil {
						propagate := func(fn *ir.Func) {
							if fn == nil {
								return
							}
							for i, arg := range e.Args {
								if i < len(fn.Params) && argOrContainerTainted(arg, f) && markLocal(fn.Params[i]) {
									changed = true
								}
							}
						}
						propagate(e.Method.Func)
						for _, rel := range relatedMethods[e.Method] {
							propagate(rel.Func)
						}
					}
				case *ir.CallValue:
					anyTaintedArg := false
					for _, arg := range e.Args {
						if argOrContainerTainted(arg, f) {
							anyTaintedArg = true
							break
						}
					}
					if ft, ok := e.Callee.Type().(*ir.FuncType); ok {
						for _, fn := range closuresByType[ft] {
							for i, arg := range e.Args {
								if i < len(fn.Params) && argOrContainerTainted(arg, f) && markLocal(fn.Params[i]) {
									changed = true
								}
							}
						}
					}
					if anyTaintedArg && hasPromiseRuntime {
						if lr, ok := e.Callee.(*ir.LocalRef); ok && promiseResolvers[lr.Local] {
							if !anyPromiseResolved {
								anyPromiseResolved = true
								changed = true
							}
						} else if lr, ok := e.Callee.(*ir.LocalRef); ok && promiseRejecters[lr.Local] {
							if !anyPromiseRejected {
								anyPromiseRejected = true
								changed = true
							}
							if !anyThrown {
								anyThrown = true
								changed = true
							}
						} else if _, directMC := e.Callee.(*ir.MakeClosure); !directMC {
							if !anyPromiseResolved {
								anyPromiseResolved = true
								changed = true
							}
							if !anyPromiseRejected {
								anyPromiseRejected = true
								changed = true
							}
							if !anyThrown {
								anyThrown = true
								changed = true
							}
						}
					}
				case *ir.InterfaceCall:
					if e.Method != nil {
						for _, fn := range methodsByName[e.Method.Name] {
							for i, arg := range e.Args {
								if i < len(fn.Params) && argOrContainerTainted(arg, f) && markLocal(fn.Params[i]) {
									changed = true
								}
							}
						}
					}
				case *ir.InstanceCall:
					propagateInst := func(fn *ir.Func) {
						if fn == nil {
							return
						}
						offset := 0
						if e.Name != "" && len(fn.Params) == len(e.Args)+1 {
							offset = 1
							recv := e.X
							if e.This != nil {
								recv = e.This
							}
							if argOrContainerTainted(recv, f) && markLocal(fn.Params[0]) {
								changed = true
							}
						}
						for i, arg := range e.Args {
							if i+offset < len(fn.Params) && argOrContainerTainted(arg, f) && markLocal(fn.Params[i+offset]) {
								changed = true
							}
						}
					}
					if e.Name != "" {
						for _, fn := range methodsByName[e.Name] {
							propagateInst(fn)
						}
					}
					if e.Signature != nil {
						for _, fn := range instancesBySig[e.Signature] {
							propagateInst(fn)
						}
					}
				case *ir.FamilySetField:
					if argOrContainerTainted(e.Value, f) {
						if taintDest(e.X) {
							changed = true
						}
						if e.Family != nil {
							for _, cls := range *e.Family {
								if fld := cls.Field(e.Name); fld != nil && markField(fld) {
									changed = true
								}
							}
						}
					}
				case *ir.FamilyCall:
					if e.Family != nil {
						for _, cls := range *e.Family {
							if m := cls.Method(e.Name, ir.Plain); m != nil && m.Func != nil {
								if argOrContainerTainted(e.X, f) && markFuncParam(m.Func, 0) {
									changed = true
								}
								for i, arg := range e.Args {
									if argOrContainerTainted(arg, f) && markFuncParam(m.Func, i+1) {
										changed = true
									}
								}
							}
						}
					}
				case *ir.ArrayCall:
					if len(e.Args) >= 2 {
						switch e.Op {
						case ir.ArraySetElement:
							if len(e.Args) >= 3 && argOrContainerTainted(e.Args[2], f) && taintDest(e.Args[0]) {
								changed = true
							}
						case ir.ArrayPush, ir.ArrayPushAll, ir.ArrayUnshift, ir.ArrayUnshiftAll, ir.ArrayPushFlat:
							for _, arg := range e.Args[1:] {
								if argOrContainerTainted(arg, f) && taintDest(e.Args[0]) {
									changed = true
								}
							}
						case ir.ArrayFill:
							if argOrContainerTainted(e.Args[1], f) && taintDest(e.Args[0]) {
								changed = true
							}
						case ir.ArraySplice:
							for _, arg := range e.Args[3:] {
								if argOrContainerTainted(arg, f) && taintDest(e.Args[0]) {
									changed = true
								}
							}
						case ir.ArraySortWith:
							if argOrContainerTainted(e.Args[0], f) {
								if taintCallbackParam(e.Args[1], 0) {
									changed = true
								}
								if taintCallbackParam(e.Args[1], 1) {
									changed = true
								}
							}
						}
					}
				case *ir.MapCall:
					switch e.Op {
					case ir.MapSet:
						if e.Map != nil && e.Map.Set {
							if len(e.Args) >= 2 && argOrContainerTainted(e.Args[1], f) && taintDest(e.Args[0]) {
								changed = true
							}
						} else if (len(e.Args) >= 2 && argOrContainerTainted(e.Args[1], f)) || (len(e.Args) >= 3 && argOrContainerTainted(e.Args[2], f)) {
							if taintDest(e.Args[0]) {
								changed = true
							}
						}
					case ir.MapPut:
						if len(e.Args) >= 3 && argOrContainerTainted(e.Args[2], f) && taintDest(e.Args[0]) {
							changed = true
						}
					case ir.MapAssign:
						if len(e.Args) >= 2 && argOrContainerTainted(e.Args[1], f) && taintDest(e.Args[0]) {
							changed = true
						}
					case ir.MapGetInto:
						if len(e.Args) >= 3 && (argOrContainerTainted(e.Args[0], f) || (e.Map != nil && wMaps[e.Map])) {
							if lr, ok := e.Args[2].(*ir.LocalRef); ok && markLocal(lr.Local) {
								changed = true
							}
						}
					}
				case *ir.CallBuiltin:
					switch e.Builtin {
					case ir.ObjectAssign:
						if len(e.Args) >= 2 && argOrContainerTainted(e.Args[1], f) {
							if taintDest(e.Args[0]) {
								changed = true
							}
							if e.Args[0].Type() == ir.Value && markAllDynamicStorage() {
								changed = true
							}
						}
					case ir.DynamicSet:
						if len(e.Args) >= 3 && argOrContainerTainted(e.Args[2], f) {
							if taintDest(e.Args[0]) {
								changed = true
							}
							if !anyDynamicSetTainted {
								anyDynamicSetTainted = true
								changed = true
							}
							if k, ok := unwrapStringConst(e.Args[1]); ok {
								if !wIfaceFieldNames[k] {
									wIfaceFieldNames[k] = true
									changed = true
								}
								for _, fld := range allFields {
									if fld.Name == k && markField(fld) {
										changed = true
									}
								}
								for _, setter := range settersByProp[k] {
									if markFuncParam(setter, 1) {
										changed = true
									}
								}
								for _, mp := range allMaps {
									if mp.Record && markMap(mp) {
										changed = true
									}
								}
							} else if markAllDynamicStorage() {
								changed = true
							}
						}
					case ir.JSONParseRevived:
						if len(e.Args) >= 2 && callbackReturnsTainted(e.Args[1]) {
							if taintCallbackAllParams(e.Args[1]) {
								changed = true
							}
						}
					case ir.IteratorResume, ir.IteratorCall, ir.AsyncIteratorResume:
						if len(e.Args) >= 3 && argOrContainerTainted(e.Args[2], f) && !anyGenResumed {
							anyGenResumed = true
							changed = true
						}
					case ir.PromiseReject:
						if len(e.Args) >= 1 && argOrContainerTainted(e.Args[0], f) {
							if !anyPromiseRejected {
								anyPromiseRejected = true
								changed = true
							}
							if !anyThrown {
								anyThrown = true
								changed = true
							}
						}
					case ir.PromiseThen:
						if len(e.Args) >= 2 && (argOrContainerTainted(e.Args[0], f) || anyPromiseResolved) {
							if taintCallbackAllParams(e.Args[1]) {
								changed = true
							}
							if markDynamicPromiseCallback(e.Args[1]) {
								changed = true
							}
						}
						if len(e.Args) >= 3 && (argOrContainerTainted(e.Args[0], f) || anyPromiseRejected || anyThrown) {
							if taintCallbackAllParams(e.Args[2]) {
								changed = true
							}
							if markDynamicPromiseCallback(e.Args[2]) {
								changed = true
							}
						}
					case ir.TimerSet:
						if len(e.Args) >= 3 && argOrContainerTainted(e.Args[2], f) {
							if taintCallbackAllParams(e.Args[0]) {
								changed = true
							}
							if markDynamicPromiseCallback(e.Args[0]) {
								changed = true
							}
						}
					case ir.ImmediateSet:
						if len(e.Args) >= 2 && argOrContainerTainted(e.Args[1], f) {
							if taintCallbackAllParams(e.Args[0]) {
								changed = true
							}
							if markDynamicPromiseCallback(e.Args[0]) {
								changed = true
							}
						}
					case ir.DynamicCall:
						if len(e.Args) >= 2 {
							callArgs := e.Args[2:]
							hasTainted := false
							for _, arg := range callArgs {
								if argOrContainerTainted(arg, f) {
									hasTainted = true
									break
								}
							}
							if hasTainted {
								if markPromiseSettled() {
									changed = true
								}
								// Taint all params because dynamic .bind(...) shifts argument indices at runtime.
								if taintCallbackAllParams(e.Args[0]) {
									changed = true
								}
							}
						}
					case ir.DynamicCallMethod, ir.DynamicCallFound:
						argStart := 3
						if e.Builtin == ir.DynamicCallFound {
							argStart = 4
						}
						if len(e.Args) >= argStart {
							recv := e.Args[0]
							methodName, hasConstName := unwrapStringConst(e.Args[1])
							callArgs := e.Args[argStart:]
							recvTainted := argOrContainerTainted(recv, f)
							if hasConstName && methodName == "then" {
								if len(callArgs) >= 1 && (recvTainted || anyPromiseResolved) {
									if taintCallbackAllParams(callArgs[0]) {
										changed = true
									}
									if markDynamicPromiseCallback(callArgs[0]) {
										changed = true
									}
								}
								if len(callArgs) >= 2 && (recvTainted || anyPromiseRejected || anyThrown) {
									if taintCallbackAllParams(callArgs[1]) {
										changed = true
									}
									if markDynamicPromiseCallback(callArgs[1]) {
										changed = true
									}
								}
							} else if hasConstName && methodName == "catch" {
								if len(callArgs) >= 1 && (recvTainted || anyPromiseRejected || anyThrown) {
									if taintCallbackAllParams(callArgs[0]) {
										changed = true
									}
									if markDynamicPromiseCallback(callArgs[0]) {
										changed = true
									}
								}
							}
							if recvTainted {
								for _, arg := range callArgs {
									if taintCallbackAllParams(arg) {
										changed = true
									}
									if markDynamicPromiseCallback(arg) {
										changed = true
									}
								}
							}
							hasTainted := false
							for _, arg := range callArgs {
								if argOrContainerTainted(arg, f) {
									hasTainted = true
									break
								}
							}
							if hasTainted {
								if taintDest(recv) {
									changed = true
								}
								if recv.Type() == ir.Value {
									for _, arr := range allArrays {
										if markArray(arr) {
											changed = true
										}
									}
									for _, mp := range allMaps {
										if markMap(mp) {
											changed = true
										}
									}
								}
								if hasPromiseRuntime {
									if !hasConstName || methodName == "resolve" {
										if !anyPromiseResolved {
											anyPromiseResolved = true
											changed = true
										}
									}
									if !hasConstName || methodName == "reject" {
										if !anyPromiseRejected {
											anyPromiseRejected = true
											changed = true
										}
										if !anyThrown {
											anyThrown = true
											changed = true
										}
									}
								}
								if hasConstName && (methodName == "call" || methodName == "apply" || methodName == "bind") {
									if taintCallbackAllParams(recv) {
										changed = true
									}
								} else if hasConstName {
									for _, fn := range methodsByName[methodName] {
										if markAllParams(fn, 1) {
											changed = true
										}
									}
									for _, fn := range allClosures {
										if markAllParams(fn, 0) {
											changed = true
										}
									}
								} else {
									for _, fn := range allMethods {
										if markAllParams(fn, 1) {
											changed = true
										}
									}
									for _, fn := range allClosures {
										if markAllParams(fn, 0) {
											changed = true
										}
									}
								}
							}
						}
					}
				}
			})
		}
	}

	var fallbackNode *ast.Node
	for _, f := range funcs {
		if n := l.funcNodes[f]; n != nil {
			fallbackNode = n
			break
		}
	}
	prevOpt := l.copyShapesOptional
	l.copyShapesOptional = true
	defer func() { l.copyShapesOptional = prevOpt }()
	seenTarget := map[ir.Type]bool{}
	prepareTarget := func(t ir.Type, node *ast.Node) bool {
		if node == nil {
			node = fallbackNode
		}
		return l.quietly(func() bool { return l.prepareDynamicTarget(t, node, seenTarget) == "" })
	}
	for _, f := range funcs {
		if f == nil || f.Body == nil {
			continue
		}
		fnNode := l.funcNodes[f]
		ir.Walk(f.Body.Stmts, func(ir.Stmt) {}, func(x ir.Expr) {
			fu, ok := x.(*ir.FromUnion)
			if !ok || fu.To == ir.Void || fu.To == ir.Value {
				return
			}
			tainted := exprTainted(fu.X, f)
			if fu.X.Type() == ir.Value {
				if !hasAnyWidening || !tainted {
					return
				}
				// Upgrade already-boxed typed-union FromUnion conversions (e.g. looseRead
				// or checkedConversion on a widened union binding) to AsIs so container
				// conversions never silently copy (D-094), and upgrade tainted fresh-array
				// conversions whose elements may hold containers to Fresh+AsIs so outer
				// copies never silently copy kept inner containers.
				if b, isBox := fu.X.(*ir.Box); isBox && !fu.AsIs && !l.allowedCopies[fu] && exprTainted(b.X, f) {
					if isUnion(b.X.Type()) {
						if !isCheckedClass(fu.To) && prepareTarget(fu.To, fnNode) {
							fu.AsIs = true
							fu.Defined = false
						}
					} else if srcArr, ok := b.X.Type().(*ir.Array); ok {
						if dstArr, ok := fu.To.(*ir.Array); ok && mayCopyContainerElement(srcArr.Elem, dstArr.Elem) {
							if prepareTarget(fu.To, fnNode) {
								fu.AsIs = true
								fu.Fresh = true
								fu.Defined = false
							}
						}
					}
				}
				return
			}
			if !tainted {
				if !hasAnyWidening {
					return
				}
				if hasKeyExprs[fu] {
					return
				}
				if u, ok := fu.X.Type().(*ir.Union); ok && isUpcastOfMembers(u, fu.To) {
					return
				}
			} else if !hasAnyWidening && fu.Defined {
				return
			}
			if isCheckedClass(fu.To) {
				// Clear Defined so cgen emits pts_value_as_instance rather than an unchecked
				// cast after pts_value_defined.
				fu.Defined = false
				return
			}
			if prepareTarget(fu.To, fnNode) {
				fu.X = box(fu.X)
				fu.AsIs = true
				fu.Defined = false
			}
		})
	}
}

func unwrapStringConst(e ir.Expr) (string, bool) {
	for e != nil {
		switch x := e.(type) {
		case *ir.StringConst:
			return x.Value, true
		case *ir.Box:
			e = x.X
		case *ir.ToUnion:
			e = x.X
		default:
			return "", false
		}
	}
	return "", false
}

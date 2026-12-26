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
	arrayBranchesElem := func(branches []*ast.Node, i int) (elems []*ast.Node, anyWidens bool) {
		for _, br := range branches {
			if br.Kind == ast.KindArrayLiteralExpression {
				nodes := br.AsArrayLiteralExpression().Elements.Nodes
				if i < len(nodes) && nodes[i].Kind != ast.KindOmittedExpression {
					elems = append(elems, nodes[i])
					if exprWidens(nodes[i]) {
						anyWidens = true
					}
				}
			}
		}
		return elems, anyWidens
	}
	objectBranchesProp := func(branches []*ast.Node, key string) (vals []*ast.Node, anyWidens bool) {
		if key == "" {
			return nil, false
		}
		for _, br := range branches {
			if br.Kind != ast.KindObjectLiteralExpression {
				continue
			}
			for _, p := range br.AsObjectLiteralExpression().Properties.Nodes {
				switch p.Kind {
				case ast.KindPropertyAssignment:
					if name := p.Name(); (ast.IsIdentifier(name) || ast.IsStringOrNumericLiteralLike(name)) && name.Text() == key {
						vals = append(vals, p.Initializer())
						if exprWidens(p.Initializer()) {
							anyWidens = true
						}
					}
				case ast.KindShorthandPropertyAssignment:
					if p.Name().Text() == key {
						vals = append(vals, p.Name())
						if exprWidens(p.Name()) {
							anyWidens = true
						}
					}
				}
			}
		}
		return vals, anyWidens
	}
	var markBindingPattern func(pattern *ast.Node, rhsNodes []*ast.Node, widened bool) bool
	markBindingPattern = func(pattern *ast.Node, rhsNodes []*ast.Node, widened bool) bool {
		if pattern == nil {
			return false
		}
		changed := false
		var branches []*ast.Node
		for _, r := range rhsNodes {
			branches = append(branches, rhsBranches(r)...)
		}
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
				childRHS, anyW := arrayBranchesElem(branches, i)
				elemWidened := widened || anyW || exprWidens(elem.Initializer())
				if elem.Initializer() != nil {
					childRHS = append(childRHS, elem.Initializer())
				}
				if markBindingPattern(elem.Name(), childRHS, elemWidened) {
					changed = true
				}
			}
		case ast.KindObjectBindingPattern:
			for _, elem := range pattern.AsBindingPattern().Elements.Nodes {
				if elem.Name() == nil {
					continue
				}
				be := elem.AsBindingElement()
				key := ""
				if be.PropertyName != nil {
					if ast.IsIdentifier(be.PropertyName) || ast.IsStringOrNumericLiteralLike(be.PropertyName) {
						key = be.PropertyName.Text()
					}
				} else if elem.Name().Kind == ast.KindIdentifier {
					key = elem.Name().Text()
				}
				childRHS, anyW := objectBranchesProp(branches, key)
				elemWidened := widened || anyW || exprWidens(elem.Initializer())
				if elem.Initializer() != nil {
					childRHS = append(childRHS, elem.Initializer())
				}
				if markBindingPattern(elem.Name(), childRHS, elemWidened) {
					changed = true
				}
			}
		}
		return changed
	}
	var markAssignTarget func(left *ast.Node, rhsNodes []*ast.Node, widened bool) bool
	markAssignTarget = func(left *ast.Node, rhsNodes []*ast.Node, widened bool) bool {
		left = ast.SkipParentheses(left)
		if left == nil {
			return false
		}
		changed := false
		var branches []*ast.Node
		for _, r := range rhsNodes {
			branches = append(branches, rhsBranches(r)...)
		}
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
				childRHS, anyW := arrayBranchesElem(branches, i)
				elemWidened := widened || anyW
				if elem.Kind == ast.KindSpreadElement {
					target = elem.Expression()
				} else if ast.IsBinaryExpression(elem) && elem.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
					eb := elem.AsBinaryExpression()
					target = eb.Left
					if exprWidens(eb.Right) {
						elemWidened = true
					}
					childRHS = append(childRHS, eb.Right)
				}
				if markAssignTarget(target, childRHS, elemWidened) {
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
					if markAssignTarget(target, childRHS, propWidened) {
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
			} else if markBindingPattern(decl.Name(), []*ast.Node{decl.Initializer()}, exprWidens(decl.Initializer())) {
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
			} else if markBindingPattern(param.Name(), []*ast.Node{param.Initializer()}, exprWidens(param.Initializer())) {
				changed = true
			}
		}
		for _, be := range bindingElems {
			if be.Name() != nil && markBindingPattern(be.Name(), []*ast.Node{be.Initializer()}, exprWidens(be.Initializer())) {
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
			if markAssignTarget(b.Left, []*ast.Node{b.Right}, exprWidens(b.Right)) {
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
// binding that widened beyond tsc's simplified type, it propagates taint across locals,
// fields, object/tuple literals, calls, virtual calls, returns, and union containers, then
// rewrites every remaining unchecked *ir.FromUnion over a tainted operand into a checked
// as-is dynamic conversion so no widened value can ever reach an unchecked C pointer cast.
func (l *lowerer) checkWidenedUnions(funcs []*ir.Func) {
	if len(l.widenedIR) == 0 && len(l.widenedLocals) == 0 && len(l.widenedFields) == 0 && len(l.widenedGetters) == 0 {
		return
	}
	canCarry := func(t ir.Type) bool {
		if t == nil {
			return false
		}
		if isDynamic(t) {
			return true
		}
		switch t.(type) {
		case *ir.Class, *ir.Interface, *ir.Array, *ir.MapType:
			return true
		}
		return false
	}

	wLocals := maps.Clone(l.widenedLocals)
	if wLocals == nil {
		wLocals = map[*ir.Local]bool{}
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
	wUnionArrays := map[*ir.Array]bool{}
	wUnionMaps := map[*ir.MapType]bool{}

	// Map each virtual/overridden method to all related overrides & ancestors in its hierarchy.
	relatedMethods := map[*ir.Method][]*ir.Method{}
	for _, class := range slices.Concat(l.classList, l.instanceClasses) {
		for _, m := range class.Methods {
			if m.Overrides != nil {
				for anc := m.Overrides; anc != nil; anc = anc.Overrides {
					relatedMethods[anc] = append(relatedMethods[anc], m)
					relatedMethods[m] = append(relatedMethods[m], anc)
				}
			}
		}
	}

	var exprTainted func(e ir.Expr) bool
	exprTainted = func(e ir.Expr) bool {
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
			if wFields[x.Field] || exprTainted(x.X) {
				return true
			}
			if _, isIface := x.X.Type().(*ir.Interface); isIface && wIfaceFieldNames[x.Field.Name] {
				return true
			}
			if isDynamic(x.Field.Type) && wIfaceFieldNames[x.Field.Name] {
				return true
			}
			return false
		case *ir.Assign:
			return wLocals[x.Local] || exprTainted(x.Value)
		case *ir.SetField:
			return wFields[x.Field] || exprTainted(x.Value)
		case *ir.Call:
			return x.Func != nil && wFuncs[x.Func]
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
		case *ir.Bind:
			return exprTainted(x.In)
		case *ir.Sequence:
			return exprTainted(x.Y)
		case *ir.Conditional:
			return exprTainted(x.Then) || exprTainted(x.Else)
		case *ir.Logical:
			return exprTainted(x.X) || exprTainted(x.Y)
		case *ir.ToUnion:
			return exprTainted(x.X)
		case *ir.Box:
			return exprTainted(x.X)
		case *ir.Published:
			return exprTainted(x.X)
		case *ir.FromUnion:
			return exprTainted(x.X)
		case *ir.ClassCast:
			return exprTainted(x.X)
		case *ir.NewObject:
			for _, v := range x.Values {
				if exprTainted(v) {
					return true
				}
			}
			return false
		case *ir.NewArray:
			for _, v := range x.Elems {
				if exprTainted(v) {
					return true
				}
			}
			return false
		case *ir.ArrayCall:
			switch x.Op {
			case ir.ArrayElement, ir.ArrayElementChecked, ir.ArrayPop, ir.ArrayPopChecked, ir.ArrayShift, ir.ArrayShiftChecked, ir.ArrayAt:
				if len(x.Args) > 0 {
					if exprTainted(x.Args[0]) {
						return true
					}
					if arr, ok := x.Args[0].Type().(*ir.Array); ok && wUnionArrays[arr] {
						return true
					}
				}
			}
			return false
		case *ir.MapCall:
			switch x.Op {
			case ir.MapGet, ir.MapGetChecked:
				if len(x.Args) > 0 {
					if exprTainted(x.Args[0]) {
						return true
					}
					if x.Map != nil && wUnionMaps[x.Map] {
						return true
					}
				}
			}
			return false
		case *ir.CallBuiltin:
			if x.Builtin == ir.DynamicGet && len(x.Args) > 0 {
				return exprTainted(x.Args[0])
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
	markField := func(field *ir.Field, ownerType ir.Type) bool {
		if field == nil || !canCarry(field.Type) {
			return false
		}
		changed := false
		if !wFields[field] {
			wFields[field] = true
			changed = true
		}
		if _, isIface := ownerType.(*ir.Interface); isIface && !wIfaceFieldNames[field.Name] {
			wIfaceFieldNames[field.Name] = true
			changed = true
		}
		return changed
	}
	markFunc := func(fn *ir.Func) bool {
		if fn == nil || wFuncs[fn] || !canCarry(fn.Result) {
			return false
		}
		wFuncs[fn] = true
		return true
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
					if s.Init != nil && exprTainted(s.Init) {
						if markLocal(s.Local) {
							changed = true
						}
					}
				case *ir.Return:
					if s.Value != nil && exprTainted(s.Value) {
						if markFunc(f) {
							changed = true
						}
					}
				}
			}, func(e ir.Expr) {
				switch e := e.(type) {
				case *ir.Assign:
					if exprTainted(e.Value) && markLocal(e.Local) {
						changed = true
					}
				case *ir.Bind:
					if exprTainted(e.Value) && markLocal(e.Local) {
						changed = true
					}
				case *ir.SetField:
					if exprTainted(e.Value) && markField(e.Field, e.X.Type()) {
						changed = true
					}
				case *ir.NewObject:
					fields := e.Shape.Fields
					if e.Order >= 0 && e.Order < len(e.Shape.Orders) && len(e.Shape.Orders[e.Order]) == len(e.Values) {
						fields = e.Shape.Orders[e.Order]
					}
					for i, v := range e.Values {
						if i < len(fields) && exprTainted(v) && markField(fields[i], e.Shape) {
							changed = true
						}
					}
				case *ir.Call:
					if e.Func != nil {
						for i, arg := range e.Args {
							if i < len(e.Func.Params) && exprTainted(arg) && markLocal(e.Func.Params[i]) {
								changed = true
							}
						}
					}
				case *ir.New:
					if e.Class != nil && e.Class.Constructor != nil {
						for i, arg := range e.Args {
							if i+1 < len(e.Class.Constructor.Params) && exprTainted(arg) && markLocal(e.Class.Constructor.Params[i+1]) {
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
								if i < len(fn.Params) && exprTainted(arg) && markLocal(fn.Params[i]) {
									changed = true
								}
							}
						}
						propagate(e.Method.Func)
						for _, rel := range relatedMethods[e.Method] {
							propagate(rel.Func)
						}
					}
				case *ir.ArrayCall:
					if len(e.Args) >= 2 {
						if arr, ok := e.Args[0].Type().(*ir.Array); ok && isUnion(arr.Elem) {
							switch e.Op {
							case ir.ArraySetElement:
								if len(e.Args) >= 3 && exprTainted(e.Args[2]) && !wUnionArrays[arr] {
									wUnionArrays[arr] = true
									changed = true
								}
							case ir.ArrayPush, ir.ArrayUnshift:
								for _, arg := range e.Args[1:] {
									if exprTainted(arg) && !wUnionArrays[arr] {
										wUnionArrays[arr] = true
										changed = true
									}
								}
							}
						}
					}
				case *ir.MapCall:
					if e.Op == ir.MapSet && e.Map != nil && isUnion(e.Map.Value) && len(e.Args) >= 3 && exprTainted(e.Args[2]) && !wUnionMaps[e.Map] {
						wUnionMaps[e.Map] = true
						changed = true
					}
				}
			})
		}
	}

	prevOpt := l.copyShapesOptional
	l.copyShapesOptional = true
	defer func() { l.copyShapesOptional = prevOpt }()
	seenTarget := map[ir.Type]bool{}
	for _, f := range funcs {
		if f == nil || f.Body == nil {
			continue
		}
		fnNode := l.funcNodes[f]
		ir.Walk(f.Body.Stmts, func(ir.Stmt) {}, func(x ir.Expr) {
			fu, ok := x.(*ir.FromUnion)
			if !ok || fu.X.Type() == ir.Value || fu.To == ir.Void || fu.To == ir.Value {
				return
			}
			if !exprTainted(fu.X) {
				return
			}
			if isCheckedClass(fu.To) {
				// Clear Defined so cgen emits pts_value_as_instance rather than an unchecked
				// cast after pts_value_defined.
				fu.Defined = false
				return
			}
			if l.prepareDynamicTarget(fu.To, fnNode, seenTarget) == "" {
				fu.X = box(fu.X)
				fu.AsIs = true
				fu.Defined = false
			}
		})
	}
}

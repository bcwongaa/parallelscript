package lower

import (
	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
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
	var propDecls []*ast.Node
	var assigns []*ast.Node
	var visit ast.Visitor
	visit = func(node *ast.Node) bool {
		switch node.Kind {
		case ast.KindVariableDeclaration:
			if node.Initializer() != nil && node.Name().Kind == ast.KindIdentifier {
				varDecls = append(varDecls, node)
			}
		case ast.KindParameter:
			if node.Initializer() != nil && node.Name().Kind == ast.KindIdentifier {
				paramDecls = append(paramDecls, node)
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
				return exprWidens(b.Right)
			case ast.KindEqualsToken, ast.KindQuestionQuestionEqualsToken, ast.KindBarBarEqualsToken, ast.KindAmpersandAmpersandEqualsToken:
				return exprWidens(b.Right) || exprWidens(b.Left)
			}
		case ast.KindConditionalExpression:
			cond := inner.AsConditionalExpression()
			return exprWidens(cond.WhenTrue) || exprWidens(cond.WhenFalse)
		}
		return false
	}
	var markAssignTarget func(left *ast.Node, rhs *ast.Node, widened bool) bool
	markAssignTarget = func(left *ast.Node, rhs *ast.Node, widened bool) bool {
		left = ast.SkipParentheses(left)
		if left == nil {
			return false
		}
		changed := false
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
			var rhsElems []*ast.Node
			if rhs != nil {
				if rInner := rightValue(rhs); rInner != nil && rInner.Kind == ast.KindArrayLiteralExpression {
					rhsElems = rInner.AsArrayLiteralExpression().Elements.Nodes
				}
			}
			for i, elem := range left.AsArrayLiteralExpression().Elements.Nodes {
				if elem.Kind == ast.KindOmittedExpression {
					continue
				}
				target := elem
				elemWidened := widened
				var elemRHS *ast.Node
				if i < len(rhsElems) {
					elemRHS = rhsElems[i]
					if exprWidens(elemRHS) {
						elemWidened = true
					}
				}
				if elem.Kind == ast.KindSpreadElement {
					target = elem.Expression()
				} else if ast.IsBinaryExpression(elem) && elem.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
					eb := elem.AsBinaryExpression()
					target = eb.Left
					if exprWidens(eb.Right) {
						elemWidened = true
					}
				}
				if markAssignTarget(target, elemRHS, elemWidened) {
					changed = true
				}
			}
		case ast.KindObjectLiteralExpression:
			rhsProps := map[string]*ast.Node{}
			if rhs != nil {
				if rInner := rightValue(rhs); rInner != nil && rInner.Kind == ast.KindObjectLiteralExpression {
					for _, p := range rInner.AsObjectLiteralExpression().Properties.Nodes {
						switch p.Kind {
						case ast.KindPropertyAssignment:
							if name := p.Name(); ast.IsIdentifier(name) || ast.IsStringOrNumericLiteralLike(name) {
								rhsProps[name.Text()] = p.Initializer()
							}
						case ast.KindShorthandPropertyAssignment:
							rhsProps[p.Name().Text()] = p.Name()
						}
					}
				}
			}
			for _, prop := range left.AsObjectLiteralExpression().Properties.Nodes {
				switch prop.Kind {
				case ast.KindShorthandPropertyAssignment:
					sp := prop.AsShorthandPropertyAssignment()
					propRHS := rhsProps[prop.Name().Text()]
					propWidened := widened || exprWidens(propRHS) || exprWidens(sp.ObjectAssignmentInitializer)
					if propWidened {
						if sym := l.followAliases(l.checker.GetShorthandAssignmentValueSymbol(prop)); sym != nil && !l.widenedSymbols[sym] && canHoldWidened(l.checker.GetTypeOfSymbol(sym)) {
							l.widenedSymbols[sym] = true
							changed = true
						}
					}
				case ast.KindPropertyAssignment:
					target := prop.Initializer()
					var propRHS *ast.Node
					if name := prop.Name(); ast.IsIdentifier(name) || ast.IsStringOrNumericLiteralLike(name) {
						propRHS = rhsProps[name.Text()]
					}
					propWidened := widened || exprWidens(propRHS)
					if binary := ast.SkipParentheses(target); ast.IsBinaryExpression(binary) && binary.AsBinaryExpression().OperatorToken.Kind == ast.KindEqualsToken {
						eb := binary.AsBinaryExpression()
						target = eb.Left
						if exprWidens(eb.Right) {
							propWidened = true
						}
					}
					if markAssignTarget(target, propRHS, propWidened) {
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
		}
		for _, param := range paramDecls {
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
			if markAssignTarget(b.Left, b.Right, exprWidens(b.Right)) {
				changed = true
			}
		}
	}
}

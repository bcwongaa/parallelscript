package lower

import (
	"slices"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/pts/diagnostic"
	"github.com/microsoft/typescript-go/pts/ir"
)

// withLeftOut adds to the fields and values of a new object of shape, made by a literal
// of type t, the optional properties the literal leaves out, absent (D-065): after the
// others, in the order t declares them, which is where JS puts properties assigned later.
func (l *lowerer) withLeftOut(t *checker.Type, shape *ir.Class, fields []*ir.Field, values []ir.Expr) ([]*ir.Field, []ir.Expr) {
	if len(fields) == len(shape.Fields) {
		return fields, values
	}
	for _, property := range l.checker.GetPropertiesOfType(t) {
		if field := shape.Field(property.Name); field != nil && field.Optional && !slices.Contains(fields, field) {
			fields, values = append(fields, field), append(values, &ir.Absent{T: field.Type})
		}
	}
	return fields, values
}

// isOptionalRead reports whether read reads the field of an optional property.
func isOptionalRead(read ir.Expr) bool {
	ref, ok := read.(*ir.FieldRef)
	return ok && ref.Field.Optional
}

// copiedRead is read, a property's value that a spread or rest element copies to field:
// an optional property's field is read as it is when field is optional too and of the
// same type, so that the copy of an object that leaves the property out leaves it out.
func copiedRead(read ir.Expr, field *ir.Field) ir.Expr {
	if ref, ok := read.(*ir.FieldRef); ok && ref.Field.Optional && field.Optional && ref.Field.Type == field.Type {
		ref.Raw = true
	}
	return read
}

// spreadOver is the value that a spread object's optional property, read, gives field,
// which an earlier part of the literal gave the value earlier (`{ ...defaults, ...o }`):
// earlier if the object leaves the property out, and otherwise the property's value. A
// field that can't hold undefined (tsc types `{ a: 1, ...o }`'s a as a number) keeps
// earlier for an undefined value too.
func (l *lowerer) spreadOver(read *ir.FieldRef, earlier ir.Expr, field *ir.Field, node *ast.Node) ir.Expr {
	u := read.Field.Type.(*ir.Union)
	value := l.newLocal(field.Name, u)
	ref := &ir.LocalRef{Local: value}
	if field.Optional && u == field.Type {
		read.Raw = true
		return &ir.Bind{Local: value, Value: read, In: &ir.Conditional{Cond: &ir.IsAbsent{X: ref}, Then: earlier, Else: ref}}
	}
	present := l.convert(fromUnion(ref, l.withoutUndefined(u)), field.Type, node)
	if present == nil {
		return nil
	}
	return &ir.Bind{Local: value, Value: read, In: &ir.Conditional{Cond: &ir.IsNullish{X: ref, Only: ir.Undefined}, Then: earlier, Else: present}}
}

// withDefault is part, the value of a property that an element of an object pattern
// with a default (initializer) binds: the default if part is undefined, as in JS, and
// otherwise part, as a value of the type tsc gives the element's name. A part that can't
// be undefined is itself.
func (l *lowerer) withDefault(part ir.Expr, initializer *ast.Node, name *ast.Node) ir.Expr {
	return l.withDefaultCopying(part, initializer, name, copyAsThroughAny)
}

// withDefaultCopying is withDefault converting a dynamic part that is there as rule says
// (convertMember): a destructuring assignment's (`({ opt = [] } = b)`, R6-F1).
func (l *lowerer) withDefaultCopying(part ir.Expr, initializer *ast.Node, name *ast.Node, rule memberCopy) ir.Expr {
	if part.Type() == ir.Value && initializer != nil {
		return l.dynamicWithDefault(part, initializer, name, rule)
	}
	if part.Type() == ir.Undefined && initializer != nil {
		return l.defaultOfUndefined(part, initializer, name)
	}
	u, ok := part.Type().(*ir.Union)
	if initializer == nil || !ok || !u.Has(ir.Undefined) {
		return part
	}
	t, ok := l.patternTargetType(name)
	if !ok {
		return nil
	}
	if t == nil {
		t = l.withoutUndefined(u) // a nested pattern's part
	}
	fallback := l.patternDefault(initializer, t)
	if fallback == nil {
		return nil
	}
	if fallback = l.convert(fallback, t, initializer); fallback == nil {
		return nil
	}
	value := l.newLocal("property", u)
	ref := &ir.LocalRef{Local: value}
	present := l.convert(fromUnion(ref, l.withoutUndefined(u)), t, name)
	if present == nil {
		return nil
	}
	return &ir.Bind{Local: value, Value: part, In: &ir.Conditional{Cond: &ir.IsNullish{X: ref, Only: ir.Undefined}, Then: fallback, Else: present}}
}

// defaultOfUndefined is what an element with a default binds from part, a value that is
// always undefined (`const { value = 4 } = { value: undefined }`, a getter typed
// undefined; C12): the default, after part is read where reading it may do something (a
// getter's effects), as a value of the type of what the element binds or assigns, or for
// a nested pattern of tsc's type for it. It was part itself: PTS1001 converting undefined
// to the name's type, or undefined where the name takes it (any, unknown).
func (l *lowerer) defaultOfUndefined(part ir.Expr, initializer *ast.Node, name *ast.Node) ir.Expr {
	t, ok := l.patternTargetType(name)
	if !ok {
		return nil
	}
	if t == nil {
		if t = l.irType(l.typeAt(name), name); t == nil {
			return nil
		}
	}
	fallback := l.patternDefault(initializer, t)
	if fallback == nil {
		return nil
	}
	if fallback = l.convert(fallback, t, initializer); fallback == nil {
		return nil
	}
	if isPure(part) || isPureFieldRead(part) {
		return fallback
	}
	return &ir.Sequence{X: part, Y: fallback}
}

// patternTargetType is the type of what an element of a pattern binds or assigns (name):
// a binding's name's (bindingType), an assigned variable's local's, an assignment target's
// (`o.x`, `cells[i]`); nil for a nested pattern, whose part keeps its own type. ok is false
// if it has none (reported). The default is converted to it, so a default of another type
// goes as the name's union (`{ a = "s" }` for a number a binds a `number | string`).
func (l *lowerer) patternTargetType(name *ast.Node) (t ir.Type, ok bool) {
	switch {
	case isNestedPattern(name):
		return nil, true
	case name.Kind == ast.KindIdentifier && name.Parent.Kind != ast.KindBindingElement:
		// an assigned variable: its local, of its declared type (bindingType gives the type the
		// semantic pass narrowed it to at name: `let a: boolean | number; [a = 1] = flags`)
		symbol := l.checker.GetSymbolAtLocation(name)
		if name.Parent.Kind == ast.KindShorthandPropertyAssignment {
			symbol = l.checker.GetShorthandAssignmentValueSymbol(name.Parent)
		}
		if local := l.locals[l.followAliases(symbol)]; local != nil {
			return local.Type, true
		}
		t = l.bindingType(symbol, name)
	case name.Kind == ast.KindIdentifier:
		t = l.bindingType(l.checker.GetSymbolAtLocation(name), name)
	default:
		t = l.irType(l.typeAt(name), name)
	}
	return t, t != nil
}

// isNestedPattern reports whether node, what an element of a pattern binds or assigns, is
// a pattern itself: a binding pattern, or an object or array literal on the left of a
// destructuring assignment.
func isNestedPattern(node *ast.Node) bool {
	switch ast.SkipParentheses(node).Kind {
	case ast.KindObjectBindingPattern, ast.KindArrayBindingPattern, ast.KindObjectLiteralExpression, ast.KindArrayLiteralExpression:
		return true
	}
	return false
}

// patternDefault lowers the default (initializer) of a pattern's element whose value is of
// type t: an array literal is made as t's tuple or array (`[[x = 7] = [undefined]] = t`),
// not as the type tsc derives from a nested pattern, a tuple of its own (C307); an object
// literal tsc made of such a type, whose members aren't t's (`for (const { a: { b = {} } =
// {} } of rows)`), is copied as t, a new object no one else holds (N3); a value whose type
// tsc's inference widened with undefined from the element's context (`d({ k: 5 })` for an
// optional property, `T` inferred as `{ k: number } | undefined`) where t doesn't take
// undefined is checked to be there (N4); anything else is lowered as it is.
func (l *lowerer) patternDefault(initializer *ast.Node, t ir.Type) ir.Expr {
	literal := ast.SkipParentheses(initializer)
	if literal.Kind == ast.KindArrayLiteralExpression && !slices.ContainsFunc(literal.AsArrayLiteralExpression().Elements.Nodes, isSpreadElement) {
		switch made := t.(type) {
		case *ir.Class:
			if made.Tuple && len(literal.AsArrayLiteralExpression().Elements.Nodes) <= len(made.Fields) {
				return l.tupleLiteral(literal, made)
			}
		case *ir.Array:
			return l.arrayLiteralOf(literal, made)
		}
	}
	value := l.expression(initializer)
	if value == nil {
		return nil
	}
	if iface, ok := t.(*ir.Interface); ok && literal.Kind == ast.KindObjectLiteralExpression && value.Type() != t && unprovided(value.Type(), iface) != "" && !holdsOptionally(value.Type(), iface) && copiesAsLeftOut(value.Type(), iface) {
		return l.dynamicConversion(box(value), t, initializer)
	}
	if u, ok := value.Type().(*ir.Union); ok && u.Has(ir.Undefined) && t != nil && !ir.HoldsUndefined(t) {
		return &ir.FromUnion{X: value, To: l.withoutUndefined(u), Defined: true}
	}
	return value
}

// copiesAsLeftOut reports whether a new object of shape made, an object literal's, copied
// into iface's shape is the object a JS default makes: it has no accessors (whose getters
// the copy would call early, before later defaults) and every property of iface it lacks is
// optional (a required one is tsc's pattern type, not the property's: the copy would throw;
// review round 1, R1-F6).
func copiesAsLeftOut(made ir.Type, iface *ir.Interface) bool {
	shape, ok := made.(*ir.Class)
	if !ok || !shape.Shape || slices.ContainsFunc(shape.Fields, func(field *ir.Field) bool { return field.Accessor || field.Method || field.Kind != ir.Plain }) {
		return false
	}
	return !slices.ContainsFunc(iface.Fields, func(field *ir.Field) bool { return !field.Optional && shape.Field(field.Name) == nil })
}

// isPureFieldRead reports whether x reads a field of a class or shape held in a local, which
// does nothing else; a read through an interface (Class nil) may call an object's getter (a
// literal with `get a()` is held as an interface).
func isPureFieldRead(x ir.Expr) bool {
	ref, ok := x.(*ir.FieldRef)
	return ok && isPure(ref.X) && ref.Field.Class != nil && !ref.Field.Accessor
}

// propertyIn lowers `"p" in o` for a constant key p: whether o has p. A property o's type
// declares only an optional one may leave out (D-065), so it is true for any other; a key
// of a union, or one the type doesn't declare, is looked up at run time (keyIn, D-067).
func (l *lowerer) propertyIn(expr *ast.BinaryExpression) ir.Expr {
	name := expr.Left.Text()
	t := l.typeAt(expr.Right)
	property := l.checker.GetPropertyOfType(t, name)
	if isUnionValue(t) || property == nil {
		return l.keyIn(expr)
	}
	object := l.expression(expr.Right)
	if object == nil {
		return nil
	}
	if object.Type() == ir.Value && property.Flags&ast.SymbolFlagsOptional != 0 {
		// a dynamic value's optional property (a rest of a C<any, …> place's member, R4-F4),
		// which it may leave out: looked up at run time; a required one it has, as below
		// (R5-F1: the run time doesn't know library objects' prototypes)
		return &ir.CallBuiltin{Builtin: ir.DynamicHas, Args: []ir.Expr{object, box(&ir.StringConst{Value: name})}}
	}
	var field *ir.Field
	switch t := object.Type().(type) {
	case *ir.Interface:
		field = t.Field(name)
	case *ir.Class:
		field = t.Field(name)
	}
	if field != nil && field.Optional {
		return &ir.HasField{X: object, Field: field}
	}
	return &ir.Sequence{X: object, Y: &ir.BoolConst{Value: true}}
}

// relaxedCast is a conversion of values of type from to an interface that they don't
// provide as it is, since their objects lack some of its optional properties or hold
// them as the one type besides undefined (D-066).
type relaxedCast struct {
	from ir.Type
	to   *ir.Interface
	node *ast.Node
	in   *ir.Func // the function it is in, which a failed trial may drop (D-190)
	// The code it is in (here), which a report of it is of, as one where it is lowered would
	// be (C176): it is checked after lowering.
	use use
	// What a cast to RequestInit or ResponseInit becomes instead of failing (H16).
	copy *fetchInitCopy
}

// fetchInitCopy is what a relaxed cast to RequestInit or ResponseInit becomes when values
// of its type may refer to an object that holds one of the dictionary's fields by a getter
// (fetchInitFallback): cast's value becomes object, a copy of it in the dictionary's copy
// shape, whose own relaxed casts (relaxed) are then checked too.
type fetchInitCopy struct {
	cast    *ir.ClassCast
	object  ir.Expr
	relaxed []relaxedCast
}

// copyUnheldFetchInits makes each relaxed cast that checkRelaxedCasts would report, and
// that has a copy, take the copy: the place then holds a copy made where the value
// converts, as where the value's own type has a getter (C384). It runs before the dynamic
// types are prepared, which the copies' code may need.
func (l *lowerer) copyUnheldFetchInits(funcs []*ir.Func) {
	if !slices.ContainsFunc(l.relaxedCasts, func(cast relaxedCast) bool { return cast.copy != nil }) {
		return
	}
	sources, _ := l.interfaceCasts(funcs)
	live := map[*ir.ClassCast]bool{} // a cast the code still holds: not in a dropped trial's function, nor replaced
	for _, fn := range funcs {
		if fn.Body != nil {
			ir.Walk(fn.Body.Stmts, func(ir.Stmt) {}, func(x ir.Expr) {
				if cast, ok := x.(*ir.ClassCast); ok {
					live[cast] = true
				}
			})
		}
	}
	var kept []relaxedCast
	for _, cast := range l.relaxedCasts {
		if cast.copy == nil || !live[cast.copy.cast] || !l.failsRelaxedCast(cast, sources) {
			kept = append(kept, cast)
			continue
		}
		cast.copy.cast.X = cast.copy.object
		kept = append(kept, cast.copy.relaxed...)
	}
	l.relaxedCasts = kept
}

// failsRelaxedCast reports whether values of cast's type may refer to an object that holds
// one of its interface's optional properties some other way (checkRelaxedCasts).
func (l *lowerer) failsRelaxedCast(cast relaxedCast, sources map[*ir.Interface][]ir.Type) bool {
	return slices.ContainsFunc(l.concreteTypes(cast.from, sources, map[ir.Type]bool{}), func(object ir.Type) bool {
		return unheld(object, cast.to) != nil
	})
}

// holdsOptionally reports whether values of type t may be used as an interface whose
// members they provide (providesProperty, providesMethod), except for optional properties
// that they lack or hold in a field of the one type besides undefined they have; reads and
// writes of those through the interface find what the object has (D-066).
func holdsOptionally(t ir.Type, iface *ir.Interface) bool {
	for _, property := range iface.Fields {
		if !providesProperty(t, property) && !(property.Optional && holdsAsOptional(t, property)) {
			return false
		}
	}
	for _, method := range iface.Methods {
		if !providesMethod(t, method) {
			return false
		}
	}
	return true
}

// holdsAsOptional reports whether values of type t have an optional property of an
// interface in a field of the one type besides undefined the property has, or have no
// member of its name at all.
func holdsAsOptional(t ir.Type, property *ir.Field) bool {
	plain := optionalMember(property.Type)
	switch from := t.(type) {
	case *ir.Class:
		if field := from.Field(property.Name); field != nil {
			return plain != nil && field.Type == plain && !field.Method
		}
		if from.Shape {
			return from.AccessorField(property.Name, ir.Getter) == nil && from.AccessorField(property.Name, ir.Setter) == nil
		}
		return from.Method(property.Name, ir.Plain) == nil && from.Method(property.Name, ir.Getter) == nil && from.Method(property.Name, ir.Setter) == nil
	case *ir.Interface:
		if field := from.Field(property.Name); field != nil {
			return plain != nil && field.Type == plain && !field.Optional
		}
		return from.Method(property.Name) == nil
	}
	return false
}

// optionalMember is the one type besides undefined of an optional property's type, t, if
// it has one and that isn't a union: the type of a field the runtime can convert from and
// to (D-066). Otherwise nil.
func optionalMember(t ir.Type) ir.Type {
	u, ok := t.(*ir.Union)
	if !ok || len(u.Members) != 2 {
		return nil
	}
	for _, member := range u.Members {
		if member != ir.Undefined {
			return member
		}
	}
	return nil
}

// checkRelaxedCasts reports each relaxed conversion whose values may refer to an object
// that holds one of the interface's optional properties some other way: an instance of
// a subclass that declares it, or of a type converted to the interface converted from.
// Every interface property read through a site then finds what the compiler allowed.
func (l *lowerer) checkRelaxedCasts(funcs []*ir.Func) {
	if len(l.relaxedCasts) == 0 {
		return
	}
	sources, uses := l.interfaceCasts(funcs)
	for _, cast := range l.relaxedCasts {
		if l.droppedFuncs[cast.in] {
			continue // in code a failed trial dropped (D-190)
		}
		var failure diagnostic.Diagnostic
		var objects blame
		for _, object := range l.concreteTypes(cast.from, sources, map[ir.Type]bool{}) {
			if property := unheld(object, cast.to); property != nil {
				if failure.Message == "" {
					failure = diagnostic.At(cast.node, diagnostic.NotSupportedYet, "using a `%s` as a `%s`, when it may refer to a `%s` that holds `%s` as another type, is not supported yet",
						cast.from, cast.to, objectTypeString(object), property.Name)
				}
				objects = objects.merge(l.objectBlame(cast.from, object, sources, uses, map[ir.Type]bool{}))
			}
		}
		if failure.Message != "" {
			l.reportIn(failure, l.relaxedCastUse(cast, objects))
		}
	}
}

// relaxedCastUse is what a relaxed cast's failure is of: the code the cast is in, or the code
// that makes the objects that fail it be where it meets them (objects), whichever a narrower
// lowering can leave out with fewer later fallbacks' instances (C176).
func (l *lowerer) relaxedCastUse(cast relaxedCast, objects blame) use {
	in, _ := l.blameOf(cast.use, newBlames())
	switch {
	case objects.own || len(objects.pairings) == 0:
		return cast.use
	case in.own || len(in.pairings) == 0 || objects.level() < in.level():
		return use{pairings: objects.pairings}
	}
	return cast.use
}

// objectBlame is what values of type t referring to an object of type object (a class or
// shape) is blamed on, where they may (concreteTypes): own if the program's own code may
// make them so, else the pairings and call sites of the speculative code that may: the code
// that made object's class (classUse), or the code that converts a source of an interface
// on the way (uses, of the functions that convert it: funcUses).
func (l *lowerer) objectBlame(t, object ir.Type, sources map[*ir.Interface][]ir.Type, uses map[interfaceSource][]use, seen map[ir.Type]bool) blame {
	if seen[t] {
		return blame{} // reached on another way, which is merged there
	}
	seen[t] = true
	defer delete(seen, t)
	var b blame
	switch from := t.(type) {
	case *ir.Class:
		if from == object || !from.Shape && isSubclassOf(object.(*ir.Class), from) {
			b, _ = l.blameOf(l.classUse(object.(*ir.Class)), newBlames())
		}
	case *ir.Interface:
		for _, source := range sources[from] {
			inner := l.objectBlame(source, object, sources, uses, seen)
			if !inner.own && len(inner.pairings) == 0 {
				continue // object isn't reached this way
			}
			var step blame
			for _, u := range uses[interfaceSource{from, source}] {
				ub, _ := l.blameOf(u, newBlames())
				step = step.merge(ub)
			}
			// This way is the program's own if both its conversions to here and from here
			// are; else leaving out any of its pairings breaks it.
			b = b.merge(blame{own: inner.own && step.own}.with(inner.pairings).with(step.pairings))
		}
	}
	return b
}

// interfaceSource is a type of the values the program converts to an interface.
type interfaceSource struct {
	to   *ir.Interface
	from ir.Type
}

// unheld returns the property of an interface that objects of type t (a class or shape)
// neither provide nor hold as an optional property may be held, or nil.
func unheld(t ir.Type, iface *ir.Interface) *ir.Field {
	for _, property := range iface.Fields {
		if !providesProperty(t, property) && !(property.Optional && holdsAsOptional(t, property)) {
			return property
		}
	}
	return nil
}

// objectTypeString writes a class as its name and a shape as its fields.
func objectTypeString(t ir.Type) string {
	if shape, ok := t.(*ir.Class); ok && shape.Shape {
		return strings.TrimPrefix(shape.ShapeString(), shape.Name)
	}
	return t.String()
}

// typeForDiagnostic writes t the way objectTypeString does, and a union as its members
// written that way, so a shape nested in a union is its fields and not its objectN name.
func typeForDiagnostic(t ir.Type) string {
	u, ok := t.(*ir.Union)
	if !ok {
		return objectTypeString(t)
	}
	parts := make([]string, len(u.Members))
	for i, member := range u.Members {
		parts[i] = typeForDiagnostic(member)
		if _, ok := member.(*ir.FuncType); ok {
			parts[i] = "(" + parts[i] + ")" // as Union.String writes it
		}
	}
	return strings.Join(parts, " | ")
}

// interfaceCasts lists, for each interface, the types of the values the program converts
// to it, and the code that converts each (funcUses).
func (l *lowerer) interfaceCasts(funcs []*ir.Func) (map[*ir.Interface][]ir.Type, map[interfaceSource][]use) {
	sources, uses := map[*ir.Interface][]ir.Type{}, map[interfaceSource][]use{}
	for _, fn := range funcs {
		if fn.Body == nil {
			continue
		}
		ir.Walk(fn.Body.Stmts, func(ir.Stmt) {}, func(x ir.Expr) {
			if cast, ok := x.(*ir.ClassCast); ok {
				if iface, ok := cast.To.(*ir.Interface); ok {
					if !slices.Contains(sources[iface], cast.X.Type()) {
						sources[iface] = append(sources[iface], cast.X.Type())
					}
					key, u := interfaceSource{iface, cast.X.Type()}, l.funcUses[fn]
					if !slices.ContainsFunc(uses[key], func(other use) bool { return other.subst == u.subst && slices.Equal(other.pairings, u.pairings) }) {
						uses[key] = append(uses[key], u)
					}
				}
			}
		})
	}
	return sources, uses
}

// concreteTypes are the classes and shapes of the objects that values of type t may
// refer to: a shape; a class and its subclasses; or for an interface, those of the types
// converted to it (sources).
func (l *lowerer) concreteTypes(t ir.Type, sources map[*ir.Interface][]ir.Type, seen map[ir.Type]bool) []ir.Type {
	if seen[t] {
		return nil
	}
	seen[t] = true
	var types []ir.Type
	switch from := t.(type) {
	case *ir.Class:
		if from.Shape {
			return []ir.Type{from}
		}
		for _, class := range append(slices.Clone(l.classList), l.instanceClasses...) {
			if isSubclassOf(class, from) {
				types = append(types, class)
			}
		}
	case *ir.Interface:
		for _, source := range sources[from] {
			types = append(types, l.concreteTypes(source, sources, seen)...)
		}
	}
	return types
}

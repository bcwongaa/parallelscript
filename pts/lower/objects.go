package lower

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/internal/checker"
	"github.com/microsoft/typescript-go/internal/jsnum"
	"github.com/microsoft/typescript-go/pts/diagnostic"
	"github.com/microsoft/typescript-go/pts/ir"
	"github.com/microsoft/typescript-go/pts/lib"
)

// isObjectType reports whether t is an object type of the program that a shape can hold
// (D-033): an interface, type literal or object literal type, a mapped type with
// properties only (`Partial<Point>`, D-065), or an intersection of them, not a class, a
// function type or a type of the ES library (arrays, Map, Date, …).
func (l *lowerer) isObjectType(t *checker.Type) bool {
	if t.Flags()&checker.TypeFlagsIntersection != 0 {
		return !slices.ContainsFunc(t.Types(), func(member *checker.Type) bool { return !l.isObjectType(member) }) // `Named & Aged` (D-089)
	}
	if t.Flags()&checker.TypeFlagsObject == 0 || t.ObjectFlags()&checker.ObjectFlagsClass != 0 || checker.IsTupleType(t) {
		return false
	}
	isGenericInterface := t.ObjectFlags()&checker.ObjectFlagsReference != 0 && t.Target().ObjectFlags()&checker.ObjectFlagsClass == 0 // Box<string>
	// A mapped type (`Partial<Point>`) is declared in the library, but of the program's properties.
	isMapped := t.ObjectFlags()&checker.ObjectFlagsMapped != 0
	if t.ObjectFlags()&(checker.ObjectFlagsAnonymous|checker.ObjectFlagsInterface) == 0 && !isGenericInterface && !isMapped {
		return false
	}
	if symbol := t.Symbol(); symbol != nil && !isMapped && !l.libObjectTypes[symbol] {
		for _, declaration := range symbol.Declarations {
			if l.program.IsSourceFileDefaultLibrary(ast.GetSourceFileOfNode(declaration).Path()) {
				return false
			}
		}
	}
	return len(l.checker.GetSignaturesOfType(t, checker.SignatureKindCall)) == 0 &&
		len(l.checker.GetSignaturesOfType(t, checker.SignatureKindConstruct)) == 0 && len(l.checker.GetIndexInfosOfType(t)) == 0
}

// shape returns the shape of an object type: the anonymous struct type, with a field per
// property and method in name order, of the objects that literals of the type make; a
// method's field holds its closure (D-044). Object types with the same members of the
// same types share a shape, except that a recursive type has one of its own. It reports
// (at node) why a type has no shape and returns nil.
func (l *lowerer) shape(t *checker.Type, node *ast.Node) *ir.Class {
	if shape, ok := l.shapesByType[t]; ok {
		l.noteRecursion(shape)
		return shape // nil if it failed, which was reported
	}
	mark := l.quietMark()
	shape := &ir.Class{Shape: true}
	l.shapesByType[t] = shape // a recursive type finds itself here
	l.onQuietUndo(func() { delete(l.shapesByType, t) })
	fields, methods, ok := l.membersMaking(shape, t, node)
	if !ok {
		if l.quiet > 0 {
			l.rollbackQuiet(mark)
		} else {
			l.shapesByType[t] = nil
		}
		return nil
	}
	key := membersKey(fields, methods) + l.accessorsKey(t)
	if existing, ok := l.shapesByKey[key]; ok && !l.recursiveTypes[shape] {
		l.shapesByType[t] = existing
		l.rememberShape(t, existing)
		return existing
	}
	shape.Name = "object" + strconv.Itoa(len(l.shapeList)+1)
	for _, method := range methods {
		fields = append(fields, &ir.Field{Name: method.Name, Type: l.funcType(append([]ir.Type{shape}, method.Params...), method.Result), Method: true})
	}
	fields = l.accessorFields(t, shape, fields)
	slices.SortFunc(fields, func(a, b *ir.Field) int { return strings.Compare(a.Name, b.Name) })
	for _, field := range fields {
		field.Class = shape
	}
	shape.Fields = fields
	if _, ok := l.shapesByKey[key]; !ok {
		l.shapesByKey[key] = shape
		l.onQuietUndo(func() { delete(l.shapesByKey, key) })
	}
	l.shapeList = append(l.shapeList, shape)
	l.onQuietUndo(func() { l.shapeList = l.shapeList[:len(l.shapeList)-1] })
	l.rememberShape(t, shape)
	return shape
}

// rememberShape records the object type a shape was first made from. A later type with
// the same fields shares the shape; the first type is the one whose getters the shape holds.
func (l *lowerer) rememberShape(t *checker.Type, shape *ir.Class) {
	if shape != nil && l.shapeSource[shape] == nil {
		l.shapeSource[shape] = t
		l.onQuietUndo(func() { delete(l.shapeSource, shape) })
	}
}

// accessorFields replaces the field of each accessor property that an object literal of
// type t declares with the fields that hold its getter's and setter's closures (D-045).
func (l *lowerer) accessorFields(t *checker.Type, shape *ir.Class, fields []*ir.Field) []*ir.Field {
	for _, property := range l.literalAccessors(t) {
		name := propertyName(property) // `@@iterator` for `get [Symbol.iterator]()`, as the field is named
		i := slices.IndexFunc(fields, func(field *ir.Field) bool { return field.Name == name })
		valueType := fields[i].Type
		fields = slices.Delete(fields, i, i+1)
		if ast.GetDeclarationOfKind(property, ast.KindGetAccessor) != nil {
			fields = append(fields, &ir.Field{Name: "get " + name, Type: l.funcType([]ir.Type{shape}, valueType), Method: true, Kind: ir.Getter, Property: name})
		}
		if ast.GetDeclarationOfKind(property, ast.KindSetAccessor) != nil {
			fields = append(fields, &ir.Field{Name: "set " + name, Type: l.funcType([]ir.Type{shape, valueType}, ir.Void), Method: true, Kind: ir.Setter, Property: name})
		}
	}
	return fields
}

// literalAccessors are the properties of an object type that an object literal declares
// with a getter or setter.
func (l *lowerer) literalAccessors(t *checker.Type) []*ast.Symbol {
	var accessors []*ast.Symbol
	for _, property := range l.checker.GetPropertiesOfType(t) {
		if property.Flags&ast.SymbolFlagsAccessor != 0 && property.Declarations[0].Parent.Kind == ast.KindObjectLiteralExpression {
			accessors = append(accessors, property)
		}
	}
	return accessors
}

// literalMemberName is the name of the field of an object literal's member that isn't
// named by a computed constant: `@@iterator` for `[Symbol.iterator]`, as memberName gives.
func (l *lowerer) literalMemberName(member *ast.Node) string {
	if isIteratorName(member.Name()) {
		return memberName(member)
	}
	return l.checker.GetSymbolAtLocation(member.Name()).Name
}

// accessorsKey tells a shape whose objects have accessor properties from one whose
// objects hold the same properties as values, and a getter alone from a getter and a
// setter (a literal with both took the shape of one with the getter, without the setter's
// field).
func (l *lowerer) accessorsKey(t *checker.Type) string {
	var key strings.Builder
	for _, property := range l.literalAccessors(t) {
		getter := ast.GetDeclarationOfKind(property, ast.KindGetAccessor) != nil
		setter := ast.GetDeclarationOfKind(property, ast.KindSetAccessor) != nil
		fmt.Fprintf(&key, "get %t set %t %q;", getter, setter, propertyName(property))
	}
	return key.String()
}

// interfaceOf returns the interface an object type is, as the type of a binding: object
// types with the same members of the same types are one interface, except that a
// recursive type is one of its own. It reports (at node) why a type can't be one and
// returns nil.
func (l *lowerer) interfaceOf(t *checker.Type, node *ast.Node) *ir.Interface {
	if iface, ok := l.interfacesByType[t]; ok {
		l.noteRecursion(iface)
		return iface // nil if it failed, which was reported
	}
	mark := l.quietMark()
	iface := &ir.Interface{}
	l.interfacesByType[t] = iface
	l.onQuietUndo(func() { delete(l.interfacesByType, t) })
	fields, methods, ok := l.membersMaking(iface, t, node)
	if !ok {
		if l.quiet > 0 {
			l.rollbackQuiet(mark)
		} else {
			l.interfacesByType[t] = nil
		}
		return nil
	}
	key := membersKey(fields, methods)
	if existing, ok := l.interfacesByKey[key]; ok && !l.recursiveTypes[iface] {
		l.interfacesByType[t] = existing
		return existing
	}
	iface.Fields, iface.Methods = fields, methods
	if _, ok := l.interfacesByKey[key]; !ok {
		l.interfacesByKey[key] = iface
		l.onQuietUndo(func() { delete(l.interfacesByKey, key) })
	}
	l.interfaceList = append(l.interfaceList, iface)
	l.onQuietUndo(func() { l.interfaceList = l.interfaceList[:len(l.interfaceList)-1] })
	return iface
}

// membersMaking is objectMembers for made, the shape or interface of t being made. The types
// of t's members may refer to made (`left: Expr` in a member of the union Expr); then
// made stays a type of its own, though another type has the same members (`add` and
// `mul` members of the same fields), since those references hold it.
func (l *lowerer) membersMaking(made ir.Type, t *checker.Type, node *ast.Node) ([]*ir.Field, []*ir.InterfaceMethod, bool) {
	l.typesInProgress[made] = true
	defer delete(l.typesInProgress, made)
	return l.objectMembers(t, node)
}

// noteRecursion records that a shape or interface was found while it was being made.
func (l *lowerer) noteRecursion(t ir.Type) {
	if t != nil && l.typesInProgress[t] && !l.recursiveTypes[t] {
		l.recursiveTypes[t] = true
		l.onQuietUndo(func() { delete(l.recursiveTypes, t) })
	}
}

// objectMembers makes a field (of no class yet) for each property of an object type and
// an interface method for each of its methods, both in name order, or reports a member it
// can't hold and returns false. A property may be declared with accessors, or be optional
// (D-065).
func (l *lowerer) objectMembers(t *checker.Type, node *ast.Node) ([]*ir.Field, []*ir.InterfaceMethod, bool) {
	var fields []*ir.Field
	var methods []*ir.InterfaceMethod
	for _, property := range l.checker.GetPropertiesOfType(t) {
		optional := property.Flags&ast.SymbolFlagsOptional != 0
		switch {
		case optional && property.Flags&ast.SymbolFlagsProperty == 0:
			l.notSupportedYet(node, fmt.Sprintf("optional methods and accessors (`%s?` in %s) are", property.Name, l.checker.TypeToString(t)))
			return nil, nil, false
		case isArrayIndex(property.Name):
			l.notSupportedYet(node, fmt.Sprintf("numeric property names (`%s` in %s) are", property.Name, l.checker.TypeToString(t)))
			return nil, nil, false
		case property.Flags&ast.SymbolFlagsAccessor == ast.SymbolFlagsSetAccessor && property.Declarations[0].Parent.Kind != ast.KindObjectLiteralExpression:
			l.notSupportedYet(node, fmt.Sprintf("a property with a setter but no getter (`%s` in %s) is", property.Name, l.checker.TypeToString(t)))
			return nil, nil, false
		case property.Flags&ast.SymbolFlagsMethod != 0:
			method := l.interfaceMethod(property, t, node)
			if method == nil {
				return nil, nil, false
			}
			methods = append(methods, method)
			continue
		}
		fieldType := l.propertyType(property, node)
		if fieldType == nil {
			return nil, nil, false
		}
		if optional {
			fieldType = l.withUndefined(fieldType)
		}
		fields = append(fields, &ir.Field{Name: propertyName(property), Type: fieldType, Optional: optional})
	}
	slices.SortFunc(fields, func(a, b *ir.Field) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(methods, func(a, b *ir.InterfaceMethod) int { return strings.Compare(a.Name, b.Name) })
	return fields, methods, true
}

// propertyType is the IR type of a property of an object type: the numeric type the
// semantic pass gave its declaration (its getter's result, for an accessor property),
// or the type tsc gives it.
func (l *lowerer) propertyType(property *ast.Symbol, node *ast.Node) ir.Type {
	if property.CheckFlags&ast.CheckFlagsInstantiated != 0 {
		return l.irType(l.typeOfSymbol(property), node) // a property of Box<string>, whose declaration has Box<T>'s types
	}
	if getter := ast.GetDeclarationOfKind(property, ast.KindGetAccessor); getter != nil {
		return l.resultType(getter)
	}
	if declaration := property.ValueDeclaration; declaration != nil && declaration.Name() != nil {
		if t := l.numericType(declaration.Name()); t != nil {
			return t
		}
	}
	return l.irType(l.typeOfSymbol(property), node)
}

// interfaceMethod makes the interface method for a method of an object type, or reports
// (at node, or at a parameter) why it can't and returns nil.
func (l *lowerer) interfaceMethod(property *ast.Symbol, t *checker.Type, node *ast.Node) *ir.InterfaceMethod {
	declarations := property.Declarations
	if len(declarations) != 1 {
		l.notSupportedYet(node, fmt.Sprintf("overloaded methods (`%s` in %s) are", property.Name, l.checker.TypeToString(t)))
		return nil
	}
	if typeParameters := l.checker.GetSignatureFromDeclaration(declarations[0]).TypeParameters(); len(typeParameters) > 0 {
		outer := l.subst
		l.subst = l.erasing(typeParameters, nil) // a generic method's signature is its erased copy's (D-078)
		defer func() { l.subst = outer }()
		l.wantInMethodTables(property.Name)
	}
	if property.CheckFlags&ast.CheckFlagsInstantiated != 0 { // a method of Stack<string>, whose declaration has Stack<T>'s types
		ft := l.signatureType(l.checker.GetSignaturesOfType(l.typeOfSymbol(property), checker.SignatureKindCall)[0], node)
		if ft == nil {
			return nil
		}
		return &ir.InterfaceMethod{Name: propertyName(property), Params: ft.Params, Result: ft.Result}
	}
	method := &ir.InterfaceMethod{Name: propertyName(property)}
	var ok bool
	if method.Params, ok = l.methodParamTypes(declarations[0].Parameters()); !ok {
		return nil
	}
	if method.Result = l.resultType(declarations[0]); method.Result == nil {
		return nil
	}
	return method
}

// methodParamTypes are the types of a method's parameters, params, as an interface method
// takes them: a rest parameter's array as a Rest (D-057), a rest parameter of a tuple type
// as its elements, one each, as `parameter` makes them (`...args: [string, number]`), and
// a given flag after a parameter that is optional or has a default (D-055); ok is false if
// one fails (reported).
func (l *lowerer) methodParamTypes(params []*ast.Node) (types []ir.Type, ok bool) {
	for _, param := range params {
		paramType := l.parameterType(param)
		if paramType == nil {
			return nil, false
		}
		if param.AsParameterDeclaration().DotDotDotToken != nil {
			switch t := paramType.(type) {
			case *ir.Array:
				paramType = l.restOf(t)
			case *ir.Class:
				for _, field := range t.Fields {
					types = append(types, field.Type)
				}
				continue
			default:
				l.notSupportedYet(param, fmt.Sprintf("rest parameters of type %s are", paramType))
				return nil, false
			}
		}
		types = append(types, paramType)
		if param.Initializer() != nil || param.AsParameterDeclaration().QuestionToken != nil {
			types = append(types, ir.Given) // D-055
		}
	}
	return types, true
}

// membersKey identifies a shape or interface by its members' names and types.
func membersKey(fields []*ir.Field, methods []*ir.InterfaceMethod) string {
	var key strings.Builder
	for _, field := range fields {
		marks := ""
		if field.Optional {
			marks = "?"
		}
		if field.Mixed {
			marks += "~"
		}
		fmt.Fprintf(&key, "%q%s:%s;", field.Name, marks, typeKey(field.Type))
	}
	for _, method := range methods {
		fmt.Fprintf(&key, "%q(", method.Name)
		for _, param := range method.Params {
			fmt.Fprintf(&key, "%s,", typeKey(param))
		}
		fmt.Fprintf(&key, "):%s;", typeKey(method.Result))
	}
	return key.String()
}

// typeKey identifies an IR type in membersKey: a class, interface or any type the
// lowering makes one of (unionOf, mapOf) by its identity, since a recursive type prints
// differently while its members are being made.
func typeKey(t ir.Type) string {
	switch t.(type) {
	case *ir.Class, *ir.Interface, *ir.Array, *ir.FuncType, *ir.Rest, *ir.Union, *ir.MapType:
		return fmt.Sprintf("%p", t)
	}
	return t.String()
}

// isArrayIndex reports whether a property name is an array index ("0", "42"), which JS
// orders before every other property of an object.
func isArrayIndex(name string) bool {
	n, err := strconv.ParseUint(name, 10, 32)
	return err == nil && n < 1<<32-1 && strconv.FormatUint(n, 10) == name
}

// objectLiteral lowers `{ x: 1, y }`: an object of the shape of the literal's type, with
// its properties in the order the literal writes them, or a hash-map object if its
// contextual type or its own is one (D-059).
func (l *lowerer) objectLiteral(node *ast.Node) ir.Expr {
	if t := l.recordContext(node); t != nil {
		mt, _ := l.recordType(t, node)
		if mt == nil {
			return nil // reported
		}
		l.madeLiterals[node] = mt
		return l.recordLiteral(node, mt)
	}
	literal := l.literalType(node)
	shape := l.literalShape(literal, node)
	if shape == nil {
		return nil
	}
	l.madeLiterals[node] = shape
	properties := node.AsObjectLiteralExpression().Properties.Nodes
	if slices.ContainsFunc(properties, isSpreadAssignment) {
		return l.spreadObjectLiteral(properties, shape, node)
	}
	accessors := len(l.literalAccessors(literal)) > 0
	destr := isDestructuringSource(node) && !accessors && !slices.ContainsFunc(shape.Fields, func(f *ir.Field) bool { return f.Method })
	var widenedFields map[string]ir.Type
	fields := make([]*ir.Field, len(properties))
	values := make([]ir.Expr, len(properties))
	for i, property := range properties {
		var value ir.Expr
		switch property.Kind {
		case ast.KindPropertyAssignment:
			value = l.propertyInitializer(property, shape, accessors)
		case ast.KindShorthandPropertyAssignment:
			value = l.shorthandValue(property)
		case ast.KindMethodDeclaration:
			if isIteratorName(property.Name()) || property.Name().Kind != ast.KindComputedPropertyName {
				value = l.objectMethod(property, shape.Field(l.literalMemberName(property)))
			}
		case ast.KindGetAccessor, ast.KindSetAccessor:
			if isIteratorName(property.Name()) || property.Name().Kind != ast.KindComputedPropertyName {
				kind := ir.Getter
				if property.Kind == ast.KindSetAccessor {
					kind = ir.Setter
				}
				fields[i] = shape.AccessorField(l.literalMemberName(property), kind)
				value = l.objectMethod(property, fields[i])
			}
		}
		var name string
		if isIteratorName(property.Name()) {
			name = memberName(property)
		} else if property.Name().Kind == ast.KindComputedPropertyName {
			constant, ok := l.constantName(property.Name())
			if !ok || shape.Field(constant) == nil {
				l.notSupportedYet(property.Name(), "computed property names are")
				return nil
			}
			name = constant // `{ [Color.Red]: 1 }` (D-089)
		}
		if value == nil {
			return nil
		}
		if fields[i] == nil && name != "" {
			fields[i] = shape.Field(name)
		} else if fields[i] == nil {
			fields[i] = shape.Field(l.checker.GetSymbolAtLocation(property.Name()).Name)
		}
		if destr && !fields[i].Method && isUnion(value.Type()) && value.Type() != fields[i].Type && targetHoldsType(value.Type(), fields[i].Type) {
			if widenedFields == nil {
				widenedFields = map[string]ir.Type{}
			}
			widenedFields[fields[i].Name] = value.Type()
			values[i] = value
			continue
		}
		if values[i] = l.propertyValue(value, fields[i], property); values[i] == nil {
			return nil
		}
	}
	if len(widenedFields) > 0 {
		shape = l.shapeWithFieldTypes(shape, widenedFields)
		l.madeLiterals[node] = shape
		for i, field := range fields {
			fields[i] = shape.Field(field.Name)
		}
	}
	fields, values = l.withLeftOut(literal, shape, fields, values)
	return &ir.NewObject{Shape: shape, Order: shape.Order(fields), Values: values}
}

// shapeWithFieldTypes returns a plain shape like base with the named fields widened to
// overrides (used for destructuring-source object literals whose property value widened).
func (l *lowerer) shapeWithFieldTypes(base *ir.Class, overrides map[string]ir.Type) *ir.Class {
	fields := make([]*ir.Field, len(base.Fields))
	for i, f := range base.Fields {
		ft := f.Type
		if wt, ok := overrides[f.Name]; ok {
			ft = wt
		}
		fields[i] = &ir.Field{Name: f.Name, Type: ft, Optional: f.Optional, Method: f.Method, Kind: f.Kind, Property: f.Property}
	}
	key := membersKey(fields, nil)
	if existing, ok := l.shapesByKey[key]; ok {
		return existing
	}
	shape := &ir.Class{Shape: true, Name: "object" + strconv.Itoa(len(l.shapeList)+1), Fields: fields}
	for _, f := range fields {
		f.Class = shape
	}
	l.shapesByKey[key] = shape
	l.shapeList = append(l.shapeList, shape)
	l.onQuietUndo(func() {
		delete(l.shapesByKey, key)
		l.shapeList = l.shapeList[:len(l.shapeList)-1]
	})
	return shape
}

// literalShape is the shape of the objects a literal of type t makes: an iterator
// result's (D-109), or t's.
func (l *lowerer) literalShape(t *checker.Type, node *ast.Node) *ir.Class {
	if _, ok := l.iteratorResultValue(t); ok {
		shape, _ := l.irType(t, node).(*ir.Class)
		return shape
	}
	return l.shape(t, node)
}

func isSpreadAssignment(node *ast.Node) bool { return node.Kind == ast.KindSpreadAssignment }

// propertyInitializer lowers a property assignment's value. An accessor literal keeps
// its own shape (D-045), so a nested literal there is that property's own object, not
// the contextual record a HeadersInit would make of it. The copy into RequestInit
// turns the object into a record (H16).
func (l *lowerer) propertyInitializer(property *ast.Node, shape *ir.Class, accessors bool) ir.Expr {
	init := property.Initializer()
	if !accessors {
		return l.expression(init)
	}
	return l.expressionAsWritten(init, l.writtenField(shape, property))
}

// expressionAsWritten lowers node. When field is not a record but the context would
// make node one (HeadersInit around `{ ...o, headers: { "x-n": "1" } }`), the field's
// own object is what convert expects (H16).
func (l *lowerer) expressionAsWritten(node *ast.Node, field *ir.Field) ir.Expr {
	if field == nil || isRecordType(field.Type) || l.recordContext(node) == nil {
		return l.expression(node)
	}
	saved := l.literalAsWritten
	l.literalAsWritten = true
	defer func() { l.literalAsWritten = saved }()
	return l.expression(node)
}

// writtenField is the data field a property assignment writes, or nil when its name
// is computed and not a constant.
func (l *lowerer) writtenField(shape *ir.Class, property *ast.Node) *ir.Field {
	var name string
	switch {
	case isIteratorName(property.Name()):
		name = memberName(property)
	case property.Name().Kind == ast.KindComputedPropertyName:
		constant, ok := l.constantName(property.Name())
		if !ok {
			return nil
		}
		name = constant
	default:
		symbol := l.checker.GetSymbolAtLocation(property.Name())
		if symbol == nil {
			return nil
		}
		name = symbol.Name
	}
	if name == "" {
		return nil
	}
	return shape.Field(name)
}

// isRecordType reports whether t is a record: a hash-map object, not a shape.
func isRecordType(t ir.Type) bool {
	record, ok := t.(*ir.MapType)
	return ok && record.Record
}

// propertyValue is value, written by the property assignment or method declaration
// property of an object literal, converted to the field it goes in.
func (l *lowerer) propertyValue(value ir.Expr, field *ir.Field, property *ast.Node) ir.Expr {
	if field.Method && field.Kind == ir.Plain && property.Kind != ast.KindMethodDeclaration {
		return l.functionAsMethod(value, field, property)
	}
	return l.convert(value, field.Type, property)
}

// constantName is the property name a computed name `[e]` gives when tsc types e as one
// string or number literal (an enum member, a constant): JS's string of its value.
func (l *lowerer) constantName(name *ast.Node) (string, bool) {
	t := l.typeAt(name.Expression())
	switch {
	case t.Flags()&checker.TypeFlagsStringLiteral != 0:
		return t.AsLiteralType().Value().(string), true
	case t.Flags()&checker.TypeFlagsNumberLiteral != 0:
		return t.AsLiteralType().Value().(jsnum.Number).String(), true
	}
	return "", false
}

// spreadProperty is a property of an object literal with spreads: a spread's object and
// the names it copies, or a property written with its field and value.
type spreadProperty struct {
	source ir.Expr
	names  []string
	of     ir.Type // the type a spread's diagnostics name, if not its source's (copiedNames)
	field  *ir.Field
	value  ir.Expr
	node   *ast.Node
}

// spreadObjectLiteral lowers an object literal with spreads (`{ ...o, x: 1 }`, D-058): an
// object of its shape whose properties come in the order JS defines them: each spread's
// in the order it copies them (spreadNames), and each property written, where a later
// value of a property replaces the earlier one in its place.
func (l *lowerer) spreadObjectLiteral(properties []*ast.Node, shape *ir.Class, node *ast.Node) ir.Expr {
	keyed := len(properties) // the computed properties at the end whose keys are found at run time
	for keyed > 0 && l.isKeyedProperty(properties[keyed-1], shape) {
		keyed--
	}
	parts := make([]spreadProperty, keyed)
	for i, property := range properties[:keyed] {
		part := &parts[i]
		part.node = property
		switch property.Kind {
		case ast.KindSpreadAssignment:
			if part.source = l.expression(property.Expression()); part.source == nil {
				return nil
			}
			var ok bool
			if part.names, part.of, ok = l.copiedNames(part.source, property.Expression(), property); !ok {
				return nil
			}
		case ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment:
			name := ""
			if property.Name().Kind == ast.KindComputedPropertyName {
				constant, ok := l.constantName(property.Name())
				if !ok || shape.Field(constant) == nil {
					l.notSupportedYet(property.Name(), "computed property names are")
					return nil
				}
				name = constant
			} else {
				name = l.checker.GetSymbolAtLocation(property.Name()).Name
			}
			part.field = shape.Field(name)
			if property.Kind == ast.KindPropertyAssignment {
				part.value = l.expressionAsWritten(property.Initializer(), part.field)
			} else {
				part.value = l.shorthandValue(property)
			}
			if part.value == nil {
				return nil
			}
			if part.value = l.propertyValue(part.value, part.field, property); part.value == nil {
				return nil
			}
		default:
			l.notSupportedYet(property, "methods and accessors in an object literal with a spread are")
			return nil
		}
	}
	object := l.spreadObject(parts, shape, node)
	if object == nil || keyed == len(properties) {
		return object
	}
	return l.withKeyedProperties(object, properties[keyed:])
}

// isKeyedProperty reports whether property of an object literal of the given shape has a
// computed name whose type is a union of string literals that each name a field of the
// shape (`[op.kind]: …` for a `Record<Kind, number>`).
func (l *lowerer) isKeyedProperty(property *ast.Node, shape *ir.Class) bool {
	if property.Kind != ast.KindPropertyAssignment || property.Name().Kind != ast.KindComputedPropertyName {
		return false
	}
	if _, ok := l.constantName(property.Name()); ok {
		return false
	}
	key := l.typeAt(property.Name().Expression())
	if key.Flags()&checker.TypeFlagsUnion == 0 {
		return false
	}
	for _, k := range key.Types() {
		if k.Flags()&checker.TypeFlagsStringLiteral == 0 || shape.Field(k.AsLiteralType().Value().(string)) == nil {
			return false
		}
	}
	return true
}

// withKeyedProperties is object, made from the properties of its literal before keyed
// (isKeyedProperty), with each of those written in turn by the key it computes, a checked
// write found at run time (D-089). Every field exists already, so JS keeps their order.
func (l *lowerer) withKeyedProperties(object ir.Expr, keyed []*ast.Node) ir.Expr {
	local := l.newLocal("object", object.Type())
	var result ir.Expr = &ir.LocalRef{Local: local}
	for i := len(keyed) - 1; i >= 0; i-- {
		key, value := l.valueExpression(keyed[i].Name().Expression()), l.expression(keyed[i].Initializer())
		if key == nil || value == nil {
			return nil
		}
		if l.firstDynamicWrite == nil {
			l.firstDynamicWrite = keyed[i]
		}
		write := &ir.CallBuiltin{Builtin: ir.DynamicSet, Args: []ir.Expr{box(&ir.LocalRef{Local: local}), box(key), box(value)}}
		result = &ir.Sequence{X: write, Y: result}
	}
	return &ir.Bind{Local: local, Value: object, In: result}
}

// spreadObject makes the object of an object literal with spreads from its properties,
// evaluated in the order the literal writes them: an impure value or spread object goes
// into a local first, and so do a spread's property reads when anything impure follows,
// since it could change them.
func (l *lowerer) spreadObject(parts []spreadProperty, shape *ir.Class, node *ast.Node) ir.Expr {
	lastImpure := -1
	for i, part := range parts {
		if part.source != nil && !isPure(part.source) || part.value != nil && !isPure(part.value) {
			lastImpure = i
		}
	}
	var locals []*ir.Local
	var bound []ir.Expr
	bind := func(name string, value ir.Expr) ir.Expr {
		local := l.newLocal(name, value.Type())
		locals, bound = append(locals, local), append(bound, value)
		return &ir.LocalRef{Local: local}
	}
	var orderOf ir.Expr // the first spread's source, if it gives every property (D-108)
	var order []*ir.Field
	values := map[*ir.Field]ir.Expr{}
	set := func(field *ir.Field, value ir.Expr) {
		if _, ok := values[field]; !ok {
			order = append(order, field)
		}
		values[field] = value
	}
	lastWritten := map[*ir.Field]int{} // the last property written for each field
	for i, part := range parts {
		if part.source == nil {
			lastWritten[part.field] = i
		}
	}
	for i, part := range parts {
		if part.source == nil {
			if !isPure(part.value) {
				part.value = bind("value", part.value)
			}
			set(part.field, part.value)
			continue
		}
		source := part.source
		if !isPure(source) {
			source = bind("spread", source)
		}
		if i == 0 && len(part.names) == len(shape.Fields) && (isObject(source.Type()) && !isArray(source.Type()) || source.Type() == ir.Value) {
			orderOf = source // later properties only replace values: the copy lists them in the source's order (a dynamic value's too, R5-F6)
		}
		rule := copyAsThroughAny // `{ ...b.meta }`'s (memberCopyOf)
		if part.node.Kind == ast.KindSpreadAssignment {
			rule = l.memberCopyOf(part.node.Expression())
		}
		convertRead := func(x ir.Expr, field *ir.Field) ir.Expr { return l.convertMember(x, field.Type, part.node, rule) }
		for _, name := range part.names {
			field := shape.Field(name)
			read := propertyOf(source, name)
			own := read == nil && field != nil && (isObjectOrUnionOfObjects(source.Type()) || source.Type() == ir.Value)
			if own {
				read = l.missingOwnProperty(source, name) // one a narrowing added (C222, C223), or a C<any, …> place's object's (H10b)
			}
			if field == nil || read == nil {
				of := part.of
				if of == nil {
					of = source.Type()
				}
				l.notSupportedYet(part.node, fmt.Sprintf("spreading the property `%s` of a %s is", name, of))
				return nil
			}
			if last, ok := lastWritten[field]; ok && last > i {
				set(field, nil) // a later property replaces it, whatever its type (`{ ...page, items: [] }`): only its place in the order counts
				continue
			}
			if earlier, ok := values[field]; ok && isOptionalRead(read) {
				read = l.spreadOver(read.(*ir.FieldRef), earlier, field, part.node)
			} else if own {
				read = l.copiedOwnProperty(source, name, field, values[field], func(x ir.Expr) ir.Expr { return convertRead(x, field) })
			} else {
				read = convertRead(copiedRead(read, field), field)
			}
			if read == nil {
				return nil
			}
			if i < lastImpure {
				read = bind(name, read)
			}
			set(field, read)
		}
	}
	objectValues := make([]ir.Expr, len(order))
	for i, field := range order {
		objectValues[i] = values[field]
	}
	order, objectValues = l.withLeftOut(l.literalType(node), shape, order, objectValues)
	if len(order) != len(shape.Fields) {
		l.notSupportedYet(node, "an object literal whose spreads don't give every property is")
		return nil
	}
	var object ir.Expr = &ir.NewObject{Shape: shape, Order: shape.Order(order), Values: objectValues, OrderOf: orderOf}
	for i := len(locals) - 1; i >= 0; i-- {
		object = &ir.Bind{Local: locals[i], Value: bound[i], In: object}
	}
	return object
}

// recordContext is the hash-map object type an object literal makes a hash-map object of:
// its contextual type, its context's one hash-map member (recordMemberOfContext) or its own
// type, the first that is one; nil if none is.
func (l *lowerer) recordContext(node *ast.Node) *checker.Type {
	if l.literalAsWritten {
		return nil // the shape's field holds this object, not the contextual record (H16)
	}
	for _, t := range []*checker.Type{l.literalContext(node), l.recordMemberOfContext(node), l.typeAt(node)} {
		if t != nil && (l.hasOnlyNumericKeys(t) || l.hasIndexSignatures(t)) {
			return t
		}
	}
	return nil
}

// literalType is the object type an object literal makes an object of: its contextual
// type if that is an object type with the same properties but for optional ones the
// literal leaves out (D-065), so that `{ from: pixel }` written for a `Segment` holds a
// `Point`, or for a union of object types, the one member it fits that way (D-067); and
// otherwise the literal's own type.
func (l *lowerer) literalType(node *ast.Node) *checker.Type {
	own := l.typeAt(node)
	contextual := l.literalContext(node)
	if contextual == nil {
		contextual = l.impliedType(node)
	}
	if l.literalAsWritten || contextual == nil || len(l.literalAccessors(own)) > 0 {
		return own // a literal's accessors make objects of a shape of their own (D-045); a property of one is its own type too (H16)
	}
	if contextual.Flags()&checker.TypeFlagsUnion == 0 {
		if l.fitsLiteral(own, contextual) {
			return contextual
		}
		return own
	}
	var fitting *checker.Type
	for _, member := range contextual.Types() {
		if l.fitsLiteral(own, member) && l.checker.IsTypeAssignableTo(own, member) {
			if fitting != nil {
				return own // more than one
			}
			fitting = member
		}
	}
	if fitting == nil {
		return own
	}
	return fitting
}

// fitsLiteral reports whether an object literal of type own can make an object of the
// object type t: t has every property own has, and own every required property t has.
func (l *lowerer) fitsLiteral(own *checker.Type, t *checker.Type) bool {
	if _, isIteratorResult := l.iteratorResultValue(t); !l.isObjectType(t) && !isIteratorResult {
		return false
	}
	for _, property := range l.checker.GetPropertiesOfType(own) {
		if l.checker.GetPropertyOfType(t, property.Name) == nil {
			return false
		}
	}
	for _, property := range l.checker.GetPropertiesOfType(t) {
		if property.Flags&ast.SymbolFlagsOptional == 0 && l.checker.GetPropertyOfType(own, property.Name) == nil {
			return false
		}
	}
	return true
}

// literalContext is the contextual type of an object literal without null and undefined:
// a literal written for `Point | null` makes a Point.
func (l *lowerer) literalContext(node *ast.Node) *checker.Type {
	contextual := l.literalContextualType(node)
	if contextual == nil {
		contextual = l.inferredResult(node)
	}
	if contextual == nil {
		return nil
	}
	return l.checker.GetNonNullableType(contextual)
}

// recordMemberOfContext is, where node goes into a union with a class among its members
// (Fetch's HeadersInit, `Headers | Record<string, string> | [string, string][]`), its one
// hash-map object member, if the literal's type is assignable to that and to no other
// object member: a literal can't make the class's instances. Else nil; other unions with
// hash-map members (recursive JSON types) make shapes (D-089).
func (l *lowerer) recordMemberOfContext(node *ast.Node) *checker.Type {
	context := l.literalContext(node)
	if context == nil || context.Flags()&checker.TypeFlagsUnion == 0 || !slices.ContainsFunc(context.Types(), func(member *checker.Type) bool {
		return member.Flags()&checker.TypeFlagsObject != 0 && member.ObjectFlags()&checker.ObjectFlagsClass != 0
	}) {
		return nil
	}
	literal := l.typeAt(node)
	var record *checker.Type
	for _, member := range context.Types() {
		if member.Flags()&checker.TypeFlagsObject == 0 || !l.checker.IsTypeAssignableTo(literal, member) {
			continue
		}
		if !l.hasIndexSignatures(member) || record != nil {
			return nil // an object type it may be, or a second record
		}
		record = member
	}
	return record
}

// inferredResult is the result type tsc inferred for the function that returns node (`return
// node`, an arrow's body, or a branch of a conditional there) if the function declares
// none, or nil. tsc infers the union of the literals it returns, each with the others'
// properties added as optional (`{ tag: string; reason?: undefined }`), so each literal
// makes an object of its member of it.
func (l *lowerer) inferredResult(node *ast.Node) *checker.Type {
	for node.Parent.Kind == ast.KindParenthesizedExpression || node.Parent.Kind == ast.KindConditionalExpression && node.Parent.AsConditionalExpression().Condition != node {
		node = node.Parent
	}
	var fn *ast.Node
	isYield := false
	switch parent := node.Parent; {
	case parent.Kind == ast.KindReturnStatement:
		fn = ast.GetContainingFunction(parent)
	case parent.Kind == ast.KindArrowFunction && parent.Body() == node:
		fn = parent
	case parent.Kind == ast.KindYieldExpression && parent.AsYieldExpression().AsteriskToken == nil && parent.AsYieldExpression().Expression == node:
		fn = ast.GetContainingFunction(parent)
		isYield = true
	}
	if fn == nil || fn.Type() != nil {
		return nil
	}
	ret := l.returnTypeOf(l.checker.GetSignatureFromDeclaration(fn))
	if isYield {
		yielded, _, _ := l.iterationTypes(ret)
		return yielded
	}
	return ret
}

// impliedType is the type that a literal without a contextual type takes from the
// literal it is an element or a property value of, or nil (D-089). tsc types
// `[{ tags: ["a"] }, { tags: [] }]` as a `{ tags: string[] }[]`, though the second
// element alone is a `{ tags: never[] }`: each element makes a value of the array's
// element type, and each property value one of that property's type, at any depth.
func (l *lowerer) impliedType(node *ast.Node) *checker.Type {
	parent := node.Parent
	switch {
	case parent.Kind == ast.KindArrayLiteralExpression:
		outer := l.literalTarget(parent)
		if l.checker.IsArrayType(outer) {
			return l.checker.GetElementTypeOfArrayType(outer)
		}
	case parent.Kind == ast.KindPropertyAssignment && parent.Initializer() == node:
		outer := l.literalTarget(parent.Parent)
		if property := l.checker.GetPropertyOfType(outer, parent.Name().Text()); property != nil && l.isObjectType(outer) {
			return l.checker.GetNonNullableType(l.typeOfSymbol(property))
		}
	case parent.Kind == ast.KindConditionalExpression && parent.AsConditionalExpression().Condition != node:
		conditional := parent.AsConditionalExpression()
		other := conditional.WhenTrue
		if other == node {
			other = conditional.WhenFalse
		}
		if t := l.typeAt(other); l.isObjectType(t) && ast.SkipParentheses(other).Kind != ast.KindObjectLiteralExpression {
			return t // `c ? {} : options` makes an object of options' type, if it fits (D-172)
		}
	}
	return nil
}

// literalTarget is the type of the value a literal makes: its contextual type, else the
// type implied by the literal it is in (an array type, for an array literal), else its own, widened as a variable's would be
// (`[{ a: 1 }, { b: 2 }]` makes `{ a: number; b?: undefined }`s and `{ a?: undefined; b: number }`s).
func (l *lowerer) literalTarget(node *ast.Node) *checker.Type {
	if node.Kind == ast.KindObjectLiteralExpression {
		return l.literalType(node)
	}
	if contextual := l.literalContextualType(node); contextual != nil {
		return contextual
	}
	if implied := l.impliedType(node); implied != nil && l.checker.IsArrayType(implied) {
		return implied
	}
	return l.checker.GetWidenedType(l.typeAt(node))
}

// shorthandValue lowers the value of a shorthand property `{ x }`: the binding x.
func (l *lowerer) shorthandValue(property *ast.Node) ir.Expr {
	name := property.Name()
	if x, ok := l.kept[name]; ok {
		return x // read before a yield (D-111)
	}
	symbol := l.followAliases(l.checker.GetShorthandAssignmentValueSymbol(property))
	if x, ok := l.binding(name, symbol); ok {
		if x != nil && isUnion(x.Type()) && l.isLoose(symbol) {
			t := l.irType(l.typeAt(name), name) // its narrowed type, the literal's field's
			if t == nil {
				return nil
			}
			if l.goesWhereUndefinedGoes(name) {
				return l.looseValue(x, t, name) // `{ kind, column }` for an optional column: undefined as it is
			}
			return l.looseRead(x, t, name) // D-090
		}
		return l.narrowed(name, x)
	}
	l.notSupportedYet(name, fmt.Sprintf("using `%s` is", name.Text()))
	return nil
}

// isShapeProperty reports whether a member declaration declares a property of an object
// type of the program, plain or with accessors: in an interface or type literal, or in an
// object literal.
func (l *lowerer) isShapeProperty(member *ast.Node) bool {
	if member == nil {
		return false
	}
	switch member.Kind {
	case ast.KindPropertySignature, ast.KindPropertyAssignment, ast.KindShorthandPropertyAssignment, ast.KindGetAccessor, ast.KindSetAccessor:
		return l.isObjectTypeMember(member)
	}
	return false
}

// isMappedProperty reports whether a property access reads a property of a mapped object
// type (`Partial<Point>`), which has no declaration of its own (D-065), also through an
// intersection with a class (`Animal & Record<"bark", unknown>`, which `"bark" in a` narrows
// to, C222; `C & Partial<Extra>`), whose object lacks it as a field.
func (l *lowerer) isMappedProperty(node *ast.Node) bool {
	symbol := l.memberSymbol(node)
	t := l.typeAt(node.Expression())
	return symbol != nil && symbol.CheckFlags&ast.CheckFlagsMapped != 0 && (l.isObjectType(t) || t.Flags()&checker.TypeFlagsIntersection != 0)
}

// isObjectTypeMethod reports whether a member declaration declares a method of an object
// type of the program.
func (l *lowerer) isObjectTypeMethod(member *ast.Node) bool {
	return member != nil && (member.Kind == ast.KindMethodSignature || member.Kind == ast.KindMethodDeclaration) && l.isObjectTypeMember(member)
}

// isObjectTypeMember reports whether a declaration declares a member of an object type of
// the program: in an interface, a type literal or an object literal, not in the libraries.
func (l *lowerer) isObjectTypeMember(declaration *ast.Node) bool {
	switch declaration.Parent.Kind {
	case ast.KindInterfaceDeclaration, ast.KindTypeLiteral, ast.KindObjectLiteralExpression:
		file := ast.GetSourceFileOfNode(declaration)
		if l.program.IsSourceFileDefaultLibrary(file.Path()) {
			return isIteratorResultDeclaration(declaration.Parent) // its objects are shapes (D-109)
		}
		return !lib.IsLibPath(file.FileName())
	}
	return false
}

// shapeProperty lowers the object of `o.p` for a property p of an object type and
// returns it with p's field, or reports why it can't and returns nils. An object that is
// a dynamic value (an unknown that a type guard narrowed to the object type) comes back
// without a field: its property is found at run time.
func (l *lowerer) shapeProperty(node *ast.Node) (ir.Expr, *ir.Field) {
	if l.isUnloweredOptionalChain(node) {
		l.notSupportedYet(node, "optional chaining `?.` is")
		return nil, nil
	}
	object := l.expression(node.Expression())
	if object == nil || object.Type() == ir.Value {
		return object, nil
	}
	name := node.AsPropertyAccessExpression().Name().Text()
	switch t := object.Type().(type) {
	case *ir.Interface:
		return object, t.Field(name)
	case *ir.Class:
		if t.Shape && t.AccessorField(name, ir.Getter) == nil && t.AccessorField(name, ir.Setter) == nil {
			return object, t.Field(name)
		}
		if t.Shape {
			// An accessor property of the object's own shape (`this.p` in its literal's methods)
			// is read and written as through an interface, whose sites call getters and setters.
			// `this` in a literal passed where a RequestInit is expected is that contextual
			// type, whose optional field is not the getter. The shape's own type is (H16).
			own := l.typeAt(node.Expression())
			if source := l.shapeSource[t]; source != nil && (t.AccessorField(name, ir.Getter) != nil || t.AccessorField(name, ir.Setter) != nil) {
				own = source
			}
			iface := l.interfaceOf(own, node)
			if iface == nil || iface.Field(name) == nil {
				return nil, nil
			}
			return &ir.ClassCast{X: object, To: iface}, iface.Field(name)
		}
		if t.Field(name) == nil && t.AccessorField(name, ir.Getter) == nil && t.AccessorField(name, ir.Setter) == nil {
			// A property a class's object lacks, which tsc types through an intersection
			// (`Animal & Record<"bark", unknown>` after `"bark" in a`, C222; `C &
			// Partial<Extra>`): found at run time, as a subclass's object may have it.
			return object, nil
		}
	case *ir.Union:
		if isUnionOfObjects(t) {
			// A union of objects that tsc narrowed to a type it doesn't hold: an instance's
			// union type argument that a discriminant narrowed through the constraint to a
			// member it doesn't have (`Ci` for `T = Sq | Tr` of `T extends Sq | Ci | Tr`, which
			// a lie reaches, C223). Found at run time (valueProperty, valuePlace).
			return object, nil
		}
	}
	l.notSupportedYet(node, fmt.Sprintf("a property of an object type on a %s is", object.Type()))
	return nil, nil
}

// valueProperty reads `o.p` for an object o that is a dynamic value although tsc gives it
// an object type, or whose type has no p, which a narrowing added (`"p" in o`, a
// discriminant narrowed through a type parameter's constraint): the property found at run
// time, converted to p's type with a check.
func (l *lowerer) valueProperty(node *ast.Node, object ir.Expr) ir.Expr {
	l.wantDynamicMember(node)
	if l.isWidenedRef(node) {
		if u := l.widenedRefUnion(node); u != nil {
			read := l.checkedConversion(&ir.CallBuiltin{Builtin: ir.DynamicGet, Args: []ir.Expr{box(object), l.dynamicKey(node)}}, u, node)
			if read == nil {
				return nil
			}
			return l.narrowed(node, read)
		}
	}
	t := l.irType(l.typeAt(node), node)
	if t == nil {
		return nil
	}
	return l.checkedConversion(&ir.CallBuiltin{Builtin: ir.DynamicGet, Args: []ir.Expr{box(object), l.dynamicKey(node)}}, t, node)
}

// objectCast converts value, a reference to an object, to another object type: a class
// (classCast), or an interface whose members the object provides with the same types
// (provides), so that every access through the interface finds a member it can use as is.
func (l *lowerer) objectCast(value ir.Expr, target ir.Type, node *ast.Node) ir.Expr {
	// Where Request, Response or fetch reads a RequestInit or ResponseInit (readsFetchInit),
	// it is a copy even when the value already provides it (H16): a getter plus another
	// field would be a relaxed cast whose check names an objectN. Anywhere else a value that
	// provides it is the object itself, as in JS, and only one that doesn't is copied.
	if iface, isInterface := target.(*ir.Interface); isInterface && l.readsFetchInit(node) {
		if adapted, ok := l.adaptFetchInit(value, iface, node); ok {
			return adapted
		}
	}
	if class, ok := target.(*ir.Class); ok {
		if class.Result {
			return asResult(value, class)
		}
		if _, fromInterface := value.Type().(*ir.Interface); !fromInterface {
			return l.classCast(value, class, node)
		}
		if l.isNarrowedTo(node, class) {
			return downcast(value, class)
		}
	} else if missing := unprovided(value.Type(), target.(*ir.Interface)); missing == "" {
		return l.interfaceCast(value, target.(*ir.Interface), node)
	} else if iface := target.(*ir.Interface); holdsOptionally(value.Type(), iface) {
		if l.accessorProvides(node, iface) {
			// A getter for one of the fields, which a relaxed cast to RequestInit or
			// ResponseInit can't read as the value it holds: a copy (H16).
			if adapted, ok := l.adaptFetchInit(value, iface, node); ok {
				return adapted
			}
		}
		cast := l.interfaceCast(value, iface, node)
		relaxed := relaxedCast{from: value.Type(), to: iface, node: node, in: l.function, use: l.here()}
		if classCast, ok := cast.(*ir.ClassCast); ok && !classCast.FromResult {
			relaxed.copy = l.fetchInitFallback(value, iface, node, classCast)
		}
		prevRelaxed := len(l.relaxedCasts)
		l.relaxedCasts = append(l.relaxedCasts, relaxed)
		l.onQuietUndo(func() {
			if len(l.relaxedCasts) > prevRelaxed {
				l.relaxedCasts = l.relaxedCasts[:prevRelaxed]
			}
		})
		return cast
	} else if l.isReferenceNarrowedTo(node, target) {
		// tsc narrowed it to a type that its value's type doesn't provide: by a type
		// predicate to an intersection (`x` is an `A & B` after `isB(x)` for an `x: A`), or
		// through a type parameter's union constraint to a member that the instance's type
		// isn't (`x` is an Sq after `x.kind === "sq"` for `T extends Sq | Ci`, in the
		// instance for Ci, which only a cast that lied reaches): the value it holds, which
		// converts with a check as a dynamic value does (C223), keeping the object where its
		// layout provides the type.
		return l.checkedConversion(value, target, node)
	} else if adapted, ok := l.adaptFetchInit(value, target.(*ir.Interface), node); ok {
		return adapted // a copy whose fields are RequestInit's or ResponseInit's, including ones the variable held more narrowly (H16)
	} else {
		l.notSupportedYet(node, fmt.Sprintf("using a `%s` as a `%s`, whose `%s` it doesn't provide with the same types, is", value.Type(), target, missing))
		return nil
	}
	l.notSupportedYet(node, fmt.Sprintf("using a `%s` as a `%s` is", value.Type(), target))
	return nil
}

// readsFetchInit reports whether node is an argument of a call or `new` of a function or
// class the pts: library declares (`new Request(url, init)`, `fetch(url, init)`,
// `Response.json(data, init)`), which reads a dictionary it is given once.
func (l *lowerer) readsFetchInit(node *ast.Node) bool {
	if node == nil {
		return false
	}
	argument := node
	for argument.Parent != nil && argument.Parent.Kind == ast.KindParenthesizedExpression {
		argument = argument.Parent
	}
	call := argument.Parent
	if call == nil || (call.Kind != ast.KindCallExpression && call.Kind != ast.KindNewExpression) {
		return false
	}
	arguments := call.Arguments()
	return slices.Contains(arguments, argument) && l.isDeclaredInPtsModule(l.target(call.Expression()))
}

// accessorProvides reports whether tsc's type of node declares one of iface's fields by
// an accessor (a getter literal's, also through the variable that holds it).
func (l *lowerer) accessorProvides(node *ast.Node, iface *ir.Interface) bool {
	if node == nil {
		return false
	}
	t := l.typeAt(node)
	return slices.ContainsFunc(iface.Fields, func(field *ir.Field) bool {
		property := l.checker.GetPropertyOfType(t, field.Name)
		return property != nil && property.Flags&ast.SymbolFlagsAccessor != 0
	})
}

// adaptFetchInit copies value into an object of iface's copy shape when iface is
// RequestInit or ResponseInit (fetchInit) and value is a shape, a class instance or an
// object type whose present fields convert to its fields (H16). A variable keeps its own field types (`body:
// string` where `body?: string | null` is expected, a headers object where HeadersInit
// is), so the exact interface cast does not apply; the copy holds each field as
// RequestInit does, and drops fields RequestInit does not declare. A member of the
// dictionary that the value's type doesn't declare is absent from a literal's shape, but an
// object of an interface or class type may hold it, so it is read by name at run time.
// A fresh literal's getter is called, not left out: the shape holds the getter's closure, not a value
// (D-045). The reads run in the order Node's Request or Response reads them (body,
// headers, method, redirect, signal; headers, status, statusText), into locals, and the
// shape is then built from those: its own slot order is the declaration order, and a
// getter that counts reads would otherwise store a different body. ok is false when
// iface is neither or value is not such an object, so the caller reports the ordinary cast. A field that does not convert is
// reported here, naming that field, and the result is nil.
func (l *lowerer) adaptFetchInit(value ir.Expr, iface *ir.Interface, node *ast.Node) (ir.Expr, bool) {
	kind, readOrder := fetchInit(iface)
	if readOrder == nil {
		return nil, false
	}
	switch from := value.Type().(type) {
	case *ir.Interface:
	case *ir.Class:
		if from.Tuple {
			return nil, false
		}
	default:
		return nil, false
	}
	if what := l.copyShape(iface, node); what != "" || iface.Copy == nil {
		return nil, false
	}
	if value.Type() == ir.Type(iface.Copy) {
		return &ir.ClassCast{X: value, To: iface}, true // a literal made of the copy's shape: its fields are already the dictionary's, with no getter to read in order
	}
	local := l.newLocal("init", value.Type())
	ref := &ir.LocalRef{Local: local}
	fields := iface.Copy.Orders[iface.CopyOrder]
	values := make([]ir.Expr, len(fields))
	type readValue struct {
		index int
		value ir.Expr
	}
	var reads []readValue
	for _, index := range fetchInitReadOrder(fields, readOrder) {
		field := fields[index]
		read := propertyOf(ref, field.Name)
		if read == nil {
			read = shapeGetter(ref, field.Name) // a fresh literal holds the getter's closure, not a value (D-045)
		}
		if read == nil {
			if requestMemberUnusable(value.Type(), field.Name) {
				l.report(diagnostic.At(node, diagnostic.NotSupportedYet, "%s's `%s` does not accept a method", kind, field.Name))
				return nil, true
			}
			if class, ok := value.Type().(*ir.Class); ok && class.Shape {
				values[index] = &ir.Absent{T: field.Type} // a literal's own layout holds nothing else
				continue
			}
			// An object of an interface or class type may hold a member its type doesn't
			// declare (a wider object given to a narrower options type, a subclass's getter),
			// and Node reads it: found by name at run time, then checked (H16 review 9).
			l.wantInMethodTables(field.Name)
			read = &ir.CallBuiltin{Builtin: ir.DynamicGet, Args: []ir.Expr{box(ref), box(&ir.StringConst{Value: field.Name})}}
		} else if !l.requestFieldFits(read.Type(), field.Type) {
			l.report(diagnostic.At(node, diagnostic.NotSupportedYet, "%s's `%s` does not accept `%s`", kind, field.Name, typeForDiagnostic(read.Type())))
			return nil, true
		}
		converted := l.convert(read, field.Type, node)
		if converted == nil {
			return nil, true
		}
		reads = append(reads, readValue{index, converted})
	}
	object := &ir.NewObject{Shape: iface.Copy, Order: iface.CopyOrder, Values: values}
	var body ir.Expr = &ir.ClassCast{X: object, To: iface}
	for i := len(reads) - 1; i >= 0; i-- {
		slot := l.newLocal(fields[reads[i].index].Name, fields[reads[i].index].Type)
		values[reads[i].index] = &ir.LocalRef{Local: slot}
		body = &ir.Bind{Local: slot, Value: reads[i].value, In: body}
	}
	return &ir.Bind{Local: local, Value: value, In: body}, true
}

// fetchInitFallback is the copy (adaptFetchInit) that cast, a relaxed cast of value to
// RequestInit or ResponseInit, takes instead when its values may refer to an object that
// holds one of the dictionary's fields by a getter, which only the check after lowering
// finds (copyUnheldFetchInits): another object of value's type may be a getter literal
// (H16 review 8). Nil if iface is neither or value has no copy. What making the copy
// reports is taken back, and its own relaxed casts wait until it is taken.
func (l *lowerer) fetchInitFallback(value ir.Expr, iface *ir.Interface, node *ast.Node, cast *ir.ClassCast) *fetchInitCopy {
	if _, readOrder := fetchInit(iface); readOrder == nil {
		return nil
	}
	before, start := len(l.relaxedCasts), l.tentatively()
	var adapted ir.Expr
	l.quietly(func() bool {
		var ok bool
		if adapted, ok = l.adaptFetchInit(value, iface, node); !ok || l.failedSince(start) {
			adapted = nil // a copy that reported anything is no copy
		}
		return adapted != nil
	})
	relaxed := slices.Clone(l.relaxedCasts[before:])
	l.relaxedCasts = l.relaxedCasts[:before]
	if adapted == nil {
		return nil
	}
	return &fetchInitCopy{cast: cast, object: copiedObject(adapted), relaxed: relaxed}
}

// copiedObject is adaptFetchInit's copy, adapted, as the object of the copy shape it
// makes, without its cast to the dictionary.
func copiedObject(adapted ir.Expr) ir.Expr {
	switch x := adapted.(type) {
	case *ir.ClassCast:
		return x.X
	case *ir.Bind:
		return &ir.Bind{Local: x.Local, Value: x.Value, In: copiedObject(x.In)}
	}
	panic(fmt.Sprintf("copiedObject: %T is not a copy of a fetch dictionary", adapted))
}

// fetchInitReadOrder is fields' indexes in readOrder, the order Node's constructor reads
// them, then any other field in its own order.
func fetchInitReadOrder(fields []*ir.Field, readOrder []string) []int {
	byName := make(map[string]int, len(fields))
	for i, field := range fields {
		byName[field.Name] = i
	}
	order := make([]int, 0, len(fields))
	seen := make([]bool, len(fields))
	for _, name := range readOrder {
		if i, ok := byName[name]; ok {
			order = append(order, i)
			seen[i] = true
		}
	}
	for i := range fields {
		if !seen[i] {
			order = append(order, i)
		}
	}
	return order
}

// requestMemberUnusable reports whether t has a method named name. A copy treats a
// missing field as absent; a method of that name is not absent, and is not a field
// RequestInit can store.
func requestMemberUnusable(t ir.Type, name string) bool {
	switch t := t.(type) {
	case *ir.Class:
		if field := t.Field(name); field != nil && field.Method {
			return true
		}
		return t.Method(name, ir.Plain) != nil
	case *ir.Interface:
		return t.Method(name) != nil
	}
	return false
}

// shapeGetter calls the getter name of a shape. The shape stores that getter's
// closure, not the property's value (D-045), so a copy that only reads fields would
// leave the property out. nil if source is not a shape or has no such getter.
func shapeGetter(source ir.Expr, name string) ir.Expr {
	class, ok := source.Type().(*ir.Class)
	if !ok || !class.Shape {
		return nil
	}
	getter := class.AccessorField(name, ir.Getter)
	if getter == nil {
		return nil
	}
	return &ir.CallValue{Callee: &ir.FieldRef{X: source, Field: getter}, Args: []ir.Expr{source}}
}

// fetchInit names iface and gives the order Node reads its members in (WebIDL's
// dictionary order) when iface is RequestInit or ResponseInit; nil otherwise.
func fetchInit(iface *ir.Interface) (string, []string) {
	switch {
	case isRequestInit(iface):
		return "RequestInit", []string{"body", "headers", "method", "redirect", "signal"}
	case isResponseInit(iface):
		return "ResponseInit", []string{"headers", "status", "statusText"}
	}
	return "", nil
}

// isResponseInit reports whether iface is the Fetch ResponseInit: the three optional
// fields, and no methods. An object type written with those fields is this interface.
func isResponseInit(iface *ir.Interface) bool {
	if len(iface.Methods) != 0 || len(iface.Fields) != 3 {
		return false
	}
	headers, status, statusText := iface.Field("headers"), iface.Field("status"), iface.Field("statusText")
	if headers == nil || status == nil || statusText == nil || !headers.Optional || !status.Optional || !statusText.Optional {
		return false
	}
	return unionHolds(status.Type, ir.Number, ir.Undefined) && isOptionalString(statusText.Type) && headersInitRecord(headers.Type) != nil
}

// isRequestInit reports whether iface is the Fetch RequestInit: the five optional
// fields, and no methods. An object type written with those same fields is this
// interface (one interface per member list), so it takes the same copy.
func isRequestInit(iface *ir.Interface) bool {
	if len(iface.Methods) != 0 || len(iface.Fields) != 5 {
		return false
	}
	body, headers := iface.Field("body"), iface.Field("headers")
	method, redirect, signal := iface.Field("method"), iface.Field("redirect"), iface.Field("signal")
	if body == nil || headers == nil || method == nil || redirect == nil || signal == nil {
		return false
	}
	if !body.Optional || !headers.Optional || !method.Optional || !redirect.Optional || !signal.Optional {
		return false
	}
	return isOptionalString(method.Type) && isOptionalString(redirect.Type) &&
		unionHolds(body.Type, ir.String, ir.Null, ir.Undefined) &&
		headersInitRecord(headers.Type) != nil && isSignalUnion(signal.Type)
}

// requestFieldFits reports whether a value of type from can be stored in a RequestInit
// or ResponseInit field of type target: it already is, every constituent it has is one
// target has, or (for headers) it is an object of strings that becomes the record member.
func (l *lowerer) requestFieldFits(from, target ir.Type) bool {
	if from == target || holdsAsItIs(target, from) || classFits(from, target) {
		return true
	}
	if headersInitRecord(target) == nil {
		return false
	}
	_, rest, ok := stringHeaderObjects(from)
	if !ok {
		return false
	}
	for _, member := range rest {
		if member != ir.Undefined || !target.(*ir.Union).Has(ir.Undefined) {
			return false
		}
	}
	return true
}

// classFits reports whether from is a class that target, a union, accepts by an upcast:
// from itself, or a subclass of one of the union's classes (a subclass of AbortSignal
// where a signal is expected).
func classFits(from, target ir.Type) bool {
	class, ok := from.(*ir.Class)
	union, isUnion := target.(*ir.Union)
	if !ok || class.Shape || !isUnion {
		return false
	}
	for _, member := range union.Members {
		other, ok := member.(*ir.Class)
		if ok && !other.Shape && class.IsSubclassOf(other) {
			return true
		}
	}
	return false
}

// isOptionalString reports whether t is `string | undefined`.
func isOptionalString(t ir.Type) bool {
	return unionHolds(t, ir.String, ir.Undefined)
}

// unionHolds reports whether t is a union of exactly members, in any order.
func unionHolds(t ir.Type, members ...ir.Type) bool {
	u, ok := t.(*ir.Union)
	if !ok || len(u.Members) != len(members) {
		return false
	}
	for _, member := range members {
		if !u.Has(member) {
			return false
		}
	}
	return true
}

// isSignalUnion reports whether t is one class (an AbortSignal) together with null and
// undefined, and nothing else.
func isSignalUnion(t ir.Type) bool {
	u, ok := t.(*ir.Union)
	if !ok || !u.Has(ir.Null) || !u.Has(ir.Undefined) || len(u.Members) != 3 {
		return false
	}
	for _, member := range u.Members {
		if member == ir.Null || member == ir.Undefined {
			continue
		}
		class, ok := member.(*ir.Class)
		if !ok || class.Shape || class.Tuple {
			return false
		}
	}
	return true
}

// headersInitRecord is the `Record<string, string>` member of a HeadersInit union
// (`Headers | Record<string, string> | [string, string][]`, plus undefined when the field
// is optional), or nil if t is not that union. A second class, a shape, another record or
// null is not one: those stay on the ordinary conversion.
func headersInitRecord(t ir.Type) *ir.MapType {
	u, ok := t.(*ir.Union)
	if !ok {
		return nil
	}
	var record *ir.MapType
	var class, array bool
	for _, member := range u.Members {
		switch member := member.(type) {
		case *ir.MapType:
			if record != nil || !member.Record || member.Key != ir.String || member.Value != ir.String {
				return nil
			}
			record = member
		case *ir.Class:
			if class || member.Shape || member.Tuple {
				return nil
			}
			class = true
		case *ir.Array:
			if array || !isStringPairArray(member) {
				return nil
			}
			array = true
		default:
			if member != ir.Undefined {
				return nil
			}
		}
	}
	if record == nil || !class || !array {
		return nil
	}
	return record
}

// isStringPairArray reports whether t is a `[string, string][]`.
func isStringPairArray(t ir.Type) bool {
	array, ok := t.(*ir.Array)
	if !ok {
		return false
	}
	tuple, ok := array.Elem.(*ir.Class)
	return ok && tuple.Tuple && len(tuple.Fields) == 2 && tuple.Fields[0].Type == ir.String && tuple.Fields[1].Type == ir.String
}

// stringHeaderObjects is every object member of t whose fields are strings (an interface
// or a plain shape), and t's other members. ok is false when t has no such object, or an
// object member that is not one. A union of two is one: `{ a: string } | { b: string }`
// converts to a HeadersInit (H16).
func stringHeaderObjects(t ir.Type) (objs []ir.Type, rest []ir.Type, ok bool) {
	add := func(member ir.Type) bool {
		if _, isInterface := member.(*ir.Interface); isInterface || isPlainShape(member) {
			if _, strings := stringFieldObject(member); !strings {
				return false
			}
			objs = append(objs, member)
			return true
		}
		rest = append(rest, member)
		return true
	}
	if u, isUnion := t.(*ir.Union); isUnion {
		for _, member := range u.Members {
			if !add(member) {
				return nil, nil, false
			}
		}
		return objs, rest, len(objs) > 0
	}
	if !add(t) || len(objs) != 1 {
		return nil, nil, false
	}
	return objs, rest, true
}

// stringFieldObject is the fields of t when t is an object type whose every field is a
// string or `string | undefined` and which has no methods: the shape a headers record can
// be copied from, including one with no fields. A method or any other field type is not one.
func stringFieldObject(t ir.Type) ([]*ir.Field, bool) {
	var fields []*ir.Field
	switch obj := t.(type) {
	case *ir.Interface:
		if len(obj.Methods) != 0 {
			return nil, false
		}
		fields = obj.Fields
	case *ir.Class:
		if !obj.Shape || obj.Tuple {
			return nil, false
		}
		for _, field := range obj.Fields {
			if field.Method || field.Kind != ir.Plain {
				return nil, false
			}
		}
		fields = obj.Fields
	default:
		return nil, false
	}
	for _, field := range fields {
		if field.Type != ir.String && !isOptionalString(field.Type) {
			return nil, false
		}
	}
	return fields, true
}

// headersInitValue converts value to u when u is a HeadersInit and value is an object of
// strings, a union of such objects, or undefined or that: a new record holding the fields
// that are present, then that record as a member of u. ok is false when this is not that
// conversion, so the caller keeps its ordinary path (a Headers, a record or a list of
// pairs already is a member). A copy that cannot be made is reported here and the result
// is nil.
func (l *lowerer) headersInitValue(value ir.Expr, u *ir.Union, node *ast.Node) (ir.Expr, bool) {
	record := headersInitRecord(u)
	if record == nil {
		return nil, false
	}
	if hasMethodsOrAccessors(value.Type()) {
		// A literal's own object with a getter or a method (`{ ...init, headers: { get
		// z() { … } } }`) converts to no member: what the same literal is without the
		// spread, where it is a hash-map object (H16), not a cast naming its objectN.
		l.notSupportedYet(literalMethodOrAccessor(node), "methods and accessors in hash-map objects are")
		return nil, true
	}
	objs, rest, ok := stringHeaderObjects(value.Type())
	if !ok {
		return nil, false
	}
	for _, member := range rest {
		if member != ir.Undefined || !u.Has(ir.Undefined) {
			return nil, false
		}
	}
	if len(objs) == 1 {
		obj := objs[0]
		if value.Type() == obj {
			copied := l.copyStringFields(value, obj, record, node)
			if copied == nil {
				return nil, true
			}
			return &ir.ToUnion{X: copied, To: u}, true
		}
		local := l.newLocal("headers", value.Type())
		copied := l.copyStringFields(fromUnion(&ir.LocalRef{Local: local}, obj), obj, record, node)
		if copied == nil {
			return nil, true
		}
		cond := &ir.Conditional{
			Cond: &ir.IsNullish{X: &ir.LocalRef{Local: local}, Only: ir.Undefined},
			Then: &ir.ToUnion{X: &ir.UndefinedConst{}, To: u},
			Else: &ir.ToUnion{X: copied, To: u},
		}
		return &ir.Bind{Local: local, Value: value, In: cond}, true
	}
	return l.unionHeadersValue(value, objs, record, u, node)
}

// dynamicHeadersInit converts value, a dynamic value, to u, a HeadersInit whose record
// member is record. An object of the program's that is not u's Headers is copied into a
// new record as a typed one is (headersFromObject: its own properties as strings, in its
// order, getters called, an Error's inherited name and message left out, H16). A Headers,
// a hash-map object, a list of pairs or undefined converts as dynamic data does.
func (l *lowerer) dynamicHeadersInit(value ir.Expr, u *ir.Union, record *ir.MapType, node *ast.Node) ir.Expr {
	local := l.newLocal("headers", ir.Value)
	ref := &ir.LocalRef{Local: local}
	converted := l.dynamicConversion(ref, u, node)
	if converted == nil {
		return nil
	}
	var headers *ir.Class // headersInitRecord found exactly one
	for _, member := range u.Members {
		if class, ok := member.(*ir.Class); ok {
			headers = class
		}
	}
	isObject := &ir.CallBuiltin{Builtin: ir.ValueIsProgramObject, Args: []ir.Expr{ref}}
	plain := &ir.Logical{Op: ir.And, X: isObject, Y: &ir.Unary{Op: ir.Not, X: &ir.InstanceOf{X: ref, Class: headers}}}
	copied := &ir.ToUnion{X: l.headersFromObject(ref, record), To: u}
	return &ir.Bind{Local: local, Value: value, In: &ir.Conditional{Cond: plain, Then: copied, Else: converted}}
}

// hasMethodsOrAccessors reports whether t, or a member of t, is a plain shape with a
// method or an accessor: a fresh literal's own object (D-045).
func hasMethodsOrAccessors(t ir.Type) bool {
	if u, ok := t.(*ir.Union); ok {
		return slices.ContainsFunc(u.Members, hasMethodsOrAccessors)
	}
	if !isPlainShape(t) {
		return false
	}
	return slices.ContainsFunc(t.(*ir.Class).Fields, func(field *ir.Field) bool { return field.Method || field.Kind != ir.Plain })
}

// literalMethodOrAccessor is the first method or accessor of the object literal that node
// writes, as a property's value or itself, or node when it writes none.
func literalMethodOrAccessor(node *ast.Node) *ast.Node {
	literal := node
	if node == nil {
		return nil
	}
	if node.Kind == ast.KindPropertyAssignment {
		literal = ast.SkipParentheses(node.Initializer())
	}
	if literal.Kind != ast.KindObjectLiteralExpression {
		return node
	}
	for _, member := range literal.AsObjectLiteralExpression().Properties.Nodes {
		switch member.Kind {
		case ast.KindGetAccessor, ast.KindSetAccessor, ast.KindMethodDeclaration:
			return member
		}
	}
	return node
}

// unionHeadersValue converts value, a union of the string-field objects objs, to u by
// copying whichever fields the value actually has. Undefined, when value can be it, stays
// undefined.
func (l *lowerer) unionHeadersValue(value ir.Expr, objs []ir.Type, record *ir.MapType, u *ir.Union, node *ast.Node) (ir.Expr, bool) {
	local := l.newLocal("headers", value.Type())
	ref := &ir.LocalRef{Local: local}
	copied := l.copyUnionStringFields(ref, objs, record, node)
	if copied == nil {
		return nil, true
	}
	present := &ir.ToUnion{X: copied, To: u}
	var result ir.Expr = present
	if union, ok := value.Type().(*ir.Union); ok && union.Has(ir.Undefined) {
		result = &ir.Conditional{
			Cond: &ir.IsNullish{X: ref, Only: ir.Undefined},
			Then: &ir.ToUnion{X: &ir.UndefinedConst{}, To: u},
			Else: present,
		}
	}
	return &ir.Bind{Local: local, Value: value, In: result}, true
}

// copyUnionStringFields copies whichever string fields the value actually has into a new
// record of type mt. object is a union of objs (and maybe undefined, which the caller has
// already excluded). The object's own order is the header order, including a present
// undefined stored as the header "undefined" and an absent optional left out (H16).
func (l *lowerer) copyUnionStringFields(object ir.Expr, objs []ir.Type, mt *ir.MapType, node *ast.Node) ir.Expr {
	for _, obj := range objs {
		if _, ok := stringFieldObject(obj); !ok {
			l.notSupportedYet(node, fmt.Sprintf("copying a %s into a %s is", obj, mt))
			return nil
		}
	}
	return l.headersFromObject(object, mt)
}

// headersFromObject is a new record of type mt filled from object's own string
// properties, in the object's order. Getters run there (H16).
func (l *lowerer) headersFromObject(object ir.Expr, mt *ir.MapType) ir.Expr {
	record := l.newLocal("record", mt)
	fill := &ir.CallBuiltin{Builtin: ir.HeadersFromObject, Args: []ir.Expr{&ir.LocalRef{Local: record}, box(object)}}
	filled := &ir.Bind{Local: record, Value: &ir.NewMap{Map: mt}, In: &ir.Sequence{X: fill, Y: &ir.LocalRef{Local: record}}}
	return &ir.Published{X: filled}
}

// isReferenceNarrowedTo reports whether node is a variable, property or element that tsc
// types as target there, which objectCast asks where its value's type doesn't provide
// target: a narrowing that the value's IR type doesn't follow.
func (l *lowerer) isReferenceNarrowedTo(node *ast.Node, target ir.Type) bool {
	switch node = ast.SkipParentheses(node); node.Kind {
	case ast.KindIdentifier, ast.KindPropertyAccessExpression, ast.KindElementAccessExpression:
		return l.irType(l.typeAt(node), node) == target
	}
	return false
}

// interfaceCast converts value, a reference to an object whose type provides iface's
// members, to iface: as it is, unless value is an iterator result, whose object may be of
// another layout than its shape's (D-178), and is then converted unless it is one of the
// shape's (ir.ClassCast.FromResult), so that reads through iface find its members as iface
// holds them; nil, reported, if iface can't take such a conversion.
func (l *lowerer) interfaceCast(value ir.Expr, iface *ir.Interface, node *ast.Node) ir.Expr {
	if class, ok := value.Type().(*ir.Class); !ok || !class.Result || iface.Result {
		return &ir.ClassCast{X: value, To: iface}
	}
	if what := l.prepareDynamicTarget(iface, node, map[ir.Type]bool{}); what != "" {
		l.notSupportedYet(node, fmt.Sprintf("using an iterator result, which may be an object of another layout, as a `%s` (%s) is", iface, what))
		return nil
	}
	return &ir.ClassCast{X: value, To: iface, FromResult: true}
}

// convertedResult is x, unless it is an iterator result cast to an interface (a branch of a
// conditional, by commonClass or asContextualInterface), which is then interfaceCast's.
func (l *lowerer) convertedResult(x ir.Expr, node *ast.Node) ir.Expr {
	if cast, ok := x.(*ir.ClassCast); ok && !cast.FromResult {
		// Only a result's cast changes; any other stays the node it is, which a relaxed
		// cast's copy may replace later (copyUnheldFetchInits).
		if class, ok := cast.X.Type().(*ir.Class); ok && class.Result {
			if iface, ok := cast.To.(*ir.Interface); ok {
				return l.interfaceCast(cast.X, iface, node)
			}
		}
	}
	return x
}

// unprovided returns the name of a member of an interface that values of type t (a class,
// shape or interface) don't provide with the same types, or "" if they provide them all.
// A class provides a property with a field, or with a getter (and maybe a setter), and a
// method with a method; a shape provides properties with fields; an interface provides
// what it declares.
func unprovided(t ir.Type, iface *ir.Interface) string {
	for _, property := range iface.Fields {
		if !providesProperty(t, property) {
			return property.Name
		}
	}
	for _, method := range iface.Methods {
		if !providesMethod(t, method) {
			return method.Name
		}
	}
	return ""
}

// providesProperty reports whether values of type t have a property of the same name and
// type as an interface's. Only an optional property can be left out, so only an optional
// property provides one.
func providesProperty(t ir.Type, property *ir.Field) bool {
	switch from := t.(type) {
	case *ir.Class:
		if field := from.Field(property.Name); field != nil {
			return field.Type == property.Type && (!field.Optional || property.Optional)
		}
		getField, setField := from.AccessorField(property.Name, ir.Getter), from.AccessorField(property.Name, ir.Setter)
		if from.Shape && (getField != nil || setField != nil) {
			return (getField == nil || getField.Type.(*ir.FuncType).Result == property.Type) && (setField == nil || setField.Type.(*ir.FuncType).Params[1] == property.Type)
		}
		getter, setter := from.Method(property.Name, ir.Getter), from.Method(property.Name, ir.Setter)
		return !from.Shape && getter != nil && getter.Func.Result == property.Type && (setter == nil || setter.Func.Params[1].Type == property.Type)
	case *ir.Interface:
		field := from.Field(property.Name)
		return field != nil && field.Type == property.Type && (!field.Optional || property.Optional)
	}
	return false
}

// providesMethod reports whether values of type t have a method of the same name as an
// interface's that its calls can call: of the same signature, or one taking fewer
// parameters (callsAsIs), or one with defaults or optional parameters where the
// interface's takes the arguments as required, which they call through a variant
// (adaptsParams, H17b).
func providesMethod(t ir.Type, method *ir.InterfaceMethod) bool {
	switch from := t.(type) {
	case *ir.Class:
		if from.Shape {
			field := from.Field(method.Name)
			if field == nil || !field.Method {
				return false
			}
			ft := field.Type.(*ir.FuncType)
			return ft.Result == method.Result && (slices.Equal(ft.Params[1:], method.Params) || adaptsParams(ft.Params[1:], method.Params))
		}
		own := from.Method(method.Name, ir.Plain)
		if own == nil || own.Func.Result != method.Result {
			return false
		}
		params := paramTypes(own.Func.Params[1:])
		return callsAsIs(params, method.Params) || adaptsParams(params, method.Params)
	case *ir.Interface:
		m := from.Method(method.Name)
		return m != nil && m.Result == method.Result && (slices.Equal(m.Params, method.Params) || adaptsParams(m.Params, method.Params))
	}
	return false
}

// interfaceMethodCall lowers `o.m(args)` for a method m of an object type: a call of the
// method that the class of the object o refers to has, found at run time.
func (l *lowerer) interfaceMethodCall(call *ast.CallExpression) ir.Expr {
	callee := ast.SkipParentheses(call.Expression)
	if l.isUnloweredOptionalChain(callee) {
		l.notSupportedYet(callee, "optional chaining `?.` is")
		return nil
	}
	receiver := l.expression(callee.Expression())
	if receiver == nil {
		return nil
	}
	name := l.calleeName(callee) // `m["make"]`'s too (C185)
	if shape, ok := receiver.Type().(*ir.Class); ok && shape.Shape && shape.Field(name) != nil && shape.Field(name).Method {
		field := shape.Field(name)
		ft := field.Type.(*ir.FuncType)
		if x, ok := l.namedInstanceCall(call, receiver, name, shape, ft.Params[1:], ft.Result, false, func(object ir.Expr, args []ir.Expr) ir.Expr {
			return &ir.CallValue{Callee: &ir.FieldRef{X: object, Field: field}, Args: append([]ir.Expr{object}, args...)}
		}); ok {
			return x // the instance its method's closure lists, if it lists one (D-191)
		}
		args := l.typedArguments(call.Arguments.Nodes, ft.Params[1:])
		if args == nil {
			return nil
		}
		result := l.withReceiver(receiver, func(object ir.Expr) ir.Expr {
			return &ir.CallValue{Callee: &ir.FieldRef{X: object, Field: shape.Field(name)}, Args: append([]ir.Expr{object}, args...)}
		})
		if ft.Result == ir.Value {
			return l.fromErased(result, call.AsNode()) // a generic method's result (D-078)
		}
		return result
	}
	iface, ok := receiver.Type().(*ir.Interface)
	if !ok || iface.Method(name) == nil {
		l.notSupportedYet(callee, fmt.Sprintf("calling a method of an object type on a %s is", receiver.Type()))
		return nil
	}
	method := iface.Method(name)
	if x, ok := l.namedInstanceCall(call, receiver, name, nil, method.Params, method.Result, false, func(object ir.Expr, args []ir.Expr) ir.Expr {
		return &ir.InterfaceCall{Method: method, Args: append([]ir.Expr{object}, args...)}
	}); ok {
		return x // the instance its object's class or method closure lists, if it lists one (D-191)
	}
	args := l.typedArguments(call.Arguments.Nodes, method.Params)
	if args == nil {
		return nil
	}
	result := ir.Expr(&ir.InterfaceCall{Method: method, Args: append([]ir.Expr{receiver}, args...)})
	if method.Result == ir.Value {
		return l.fromErased(result, call.AsNode()) // a generic method's result (D-078)
	}
	return result
}

// markAccessorProperties marks the properties of interfaces that some class of the
// program has a getter or setter for, so that reading and writing them through an
// interface may call it.
func (l *lowerer) markAccessorProperties() {
	accessors := map[string]bool{}
	for _, class := range l.classList {
		for _, method := range class.Methods {
			if method.Kind != ir.Plain {
				accessors[method.Name] = true
			}
		}
	}
	for _, shape := range l.shapeList {
		for _, field := range shape.Fields {
			if field.Kind != ir.Plain {
				accessors[field.Property] = true
			}
		}
	}
	for _, iface := range l.interfaceList {
		for _, property := range iface.Fields {
			property.Accessor = accessors[property.Name]
		}
	}
}

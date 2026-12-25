package lower

import (
	"slices"

	"github.com/microsoft/typescript-go/pts/ir"
)

// The static side of the runtime's conversion of dynamic values to the program's types
// (convert.c): which types' values it takes as another type as they are, checked, and which
// it copies (D-071, D-072).

// takenAsItIs reports whether a dynamic value of type from goes where a to does as it is, and
// not as a copy, which writes to the value wouldn't reach: a number, a closure (adapted), an
// instance of a subclass, or an object whose declared properties imply to's. An array, a
// tuple, a map or a set goes as its own type only.
func takenAsItIs(from, to ir.Type) bool {
	if u, ok := from.(*ir.Union); ok {
		return !slices.ContainsFunc(u.Members, func(m ir.Type) bool { return !takenAsItIs(m, to) })
	}
	if u, ok := to.(*ir.Union); ok {
		return slices.ContainsFunc(u.Members, func(m ir.Type) bool { return takenAsItIs(from, m) })
	}
	return ir.IsNumeric(from) && ir.IsNumeric(to) || isFunction(from) && isFunction(to) || implies(from, to, map[typePair]bool{})
}

// typePair is a question that implies answers.
type typePair struct{ sub, super ir.Type }

// implies reports whether every value of type sub is one of type super, held as super holds
// it, as convert.c's implies decides it at run time. It errs on the side of false. deciding
// are the pairs being decided, which hold for recursive types.
func implies(sub, super ir.Type, deciding map[typePair]bool) bool {
	pair := typePair{sub, super}
	if super == ir.Value || holdsAsItIs(super, sub) || super == ir.Number && ir.IsNumeric(sub) || deciding[pair] {
		return true
	}
	if u, ok := sub.(*ir.Union); ok {
		return !slices.ContainsFunc(u.Members, func(m ir.Type) bool { return !implies(m, super, deciding) })
	}
	switch super := super.(type) {
	case *ir.Union:
		return slices.ContainsFunc(super.Members, func(m ir.Type) bool { return implies(sub, m, deciding) })
	case *ir.Class:
		class, ok := sub.(*ir.Class)
		return ok && !super.Shape && isSubclassOf(class, super)
	case *ir.Interface:
		if super.Result || !isObject(sub) || isArray(sub) || isTuple(sub) {
			return false
		}
		deciding[pair] = true
		return !slices.ContainsFunc(super.Methods, func(method *ir.InterfaceMethod) bool { return !providesMethod(sub, method) }) &&
			!slices.ContainsFunc(super.Fields, func(property *ir.Field) bool { return !impliesProperty(sub, property, deciding) })
	}
	return false
}

// impliesProperty reports whether what objects of type t declare for an object type's
// property implies it. Only an optional property's reads take a value held in another
// representation (a string's where a `string | number | undefined` goes).
func impliesProperty(t ir.Type, property *ir.Field, deciding map[typePair]bool) bool {
	own := propertyType(t, property.Name)
	if own == nil {
		return property.Optional
	}
	if isOptionalProperty(t, property.Name) && !property.Optional {
		return false
	}
	return (isHeldAs(own, property.Type) || property.Optional && !isDynamic(own)) && implies(own, property.Type, deciding)
}

// isOptionalProperty reports whether the object type t declares its property name optional.
func isOptionalProperty(t ir.Type, name string) bool {
	var field *ir.Field
	switch t := t.(type) {
	case *ir.Class:
		field = t.Field(name)
	case *ir.Interface:
		field = t.Field(name)
	}
	return field != nil && field.Optional
}

// isHeldAs reports whether fields of types a and b hold their values in one representation.
func isHeldAs(a, b ir.Type) bool {
	isReference := func(t ir.Type) bool { return isObject(t) || isFunction(t) || isMap(t) }
	return a == b || isDynamic(a) && isDynamic(b) || isReference(a) && isReference(b)
}

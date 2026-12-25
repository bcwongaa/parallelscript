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
// instance of a subclass, or an object whose declared properties a read takes as to's
// (isReadAs). An array, a tuple, a map or a set goes as its own type only.
func takenAsItIs(from, to ir.Type) bool {
	if u, ok := from.(*ir.Union); ok {
		return !slices.ContainsFunc(u.Members, func(m ir.Type) bool { return !takenAsItIs(m, to) })
	}
	if u, ok := to.(*ir.Union); ok {
		members := covering(u, from)
		if len(members) == 0 {
			members = u.Members // which are asked next
		}
		class, ok := from.(*ir.Class)
		return slices.ContainsFunc(members, func(m ir.Type) bool { return takenAsItIs(from, m) }) ||
			ok && !class.Shape && slices.ContainsFunc(u.Members, func(m ir.Type) bool { return implies(from, m, true, map[typePair]bool{}) }) // a class's instance is copied last of all
	}
	return ir.IsNumeric(from) && ir.IsNumeric(to) || isReadAs(from, to, true, map[typePair]bool{})
}

// isReadAs reports whether a read of type to takes every value of type from as it is,
// converted (convert.c's readable_as): one that implies to, a closure where a function goes
// (adapted), or an object whose properties are read so, like a number where a `number | null`
// goes. isConverted is for the value that is converted itself, whose descriptor the runtime
// asks, not one that a property holds, of which it knows the declared type (impliesMethod).
// reading are the pairs being decided, which hold for recursive types.
func isReadAs(from, to ir.Type, isConverted bool, reading map[typePair]bool) bool {
	pair := typePair{from, to, isConverted}
	if isFunction(from) && isFunction(to) || implies(from, to, isConverted, map[typePair]bool{}) || reading[pair] {
		return true
	}
	if u, ok := from.(*ir.Union); ok {
		return !slices.ContainsFunc(u.Members, func(m ir.Type) bool { return !isReadAs(m, to, isConverted, reading) })
	}
	switch to := to.(type) {
	case *ir.Union:
		return slices.ContainsFunc(to.Members, func(m ir.Type) bool { return isReadAs(from, m, isConverted, reading) })
	case *ir.Interface:
		if to.Result || !isObject(from) || isArray(from) || isTuple(from) {
			return false
		}
		if class, ok := from.(*ir.Class); !isConverted && len(to.Methods) > 0 && (!ok || class.Shape) {
			return false
		}
		reading[pair] = true
		defer delete(reading, pair)
		return !slices.ContainsFunc(to.Methods, func(method *ir.InterfaceMethod) bool { return !impliesMethod(from, method, isConverted) }) &&
			!slices.ContainsFunc(to.Fields, func(property *ir.Field) bool {
				own := propertyType(from, property.Name)
				if own == nil || isOptionalProperty(from, property.Name) && !property.Optional {
					return own != nil || !property.Optional
				}
				return !isReadAs(own, property.Type, false, reading)
			})
	}
	return false
}

// takesElements reports whether the elements of from, an array or a tuple, go into the
// array to as they are.
func takesElements(from ir.Type, to *ir.Array) bool {
	if array, ok := from.(*ir.Array); ok {
		return takenAsItIs(array.Elem, to.Elem)
	}
	return isTuple(from) && !slices.ContainsFunc(from.(*ir.Class).Fields, func(elem *ir.Field) bool { return !takenAsItIs(elem.Type, to.Elem) })
}

// covering is the members of u that a value of type t is read as: those that declare every
// property that t declares and that one of u's object types declares (convert.c's
// covering). The others would leave out one of its properties: a `{ kind: "list", items }`
// is no `{ kind: "text" }`, though the IR's types, where a tag is a string, say it fits.
func covering(u *ir.Union, t ir.Type) []ir.Type {
	var declared []string
	objects := 0
	for _, m := range u.Members {
		if names, ok := objectProperties(m); ok {
			objects++
			declared = append(declared, names...)
		}
	}
	if objects < 2 {
		return u.Members
	}
	return slices.DeleteFunc(slices.Clone(u.Members), func(m ir.Type) bool {
		return slices.ContainsFunc(declared, func(name string) bool { return propertyType(t, name) != nil && propertyType(m, name) == nil })
	})
}

// objectProperties is the names of the properties an object type declares, other than its
// methods; ok is false for other types, classes among them.
func objectProperties(t ir.Type) (names []string, ok bool) {
	var fields []*ir.Field
	switch t := t.(type) {
	case *ir.Interface:
		fields = t.Fields
	case *ir.Class:
		if !t.Shape || t.Tuple {
			return nil, false
		}
		fields = t.Fields
	default:
		return nil, false
	}
	for _, field := range fields {
		if !field.Method {
			names = append(names, field.Name)
		}
	}
	return names, true
}

// typePair is a question that implies and isReadAs answer.
type typePair struct {
	sub, super  ir.Type
	isConverted bool
}

// implies reports whether every value of type sub is one of type super, held as super holds
// it, as convert.c's implies decides it at run time. It errs on the side of false.
// isConverted is as for isReadAs. deciding are the pairs being decided, which hold for
// recursive types; one that is decided leaves it.
func implies(sub, super ir.Type, isConverted bool, deciding map[typePair]bool) bool {
	pair := typePair{sub, super, isConverted}
	if super == ir.Value || holdsAsItIs(super, sub) || super == ir.Number && ir.IsNumeric(sub) || deciding[pair] {
		return true
	}
	if u, ok := sub.(*ir.Union); ok {
		return !slices.ContainsFunc(u.Members, func(m ir.Type) bool { return !implies(m, super, isConverted, deciding) })
	}
	switch super := super.(type) {
	case *ir.Union:
		return slices.ContainsFunc(covering(super, sub), func(m ir.Type) bool { return implies(sub, m, isConverted, deciding) })
	case *ir.Class:
		class, ok := sub.(*ir.Class)
		return ok && !super.Shape && isSubclassOf(class, super)
	case *ir.Interface:
		if super.Result || !isObject(sub) || isArray(sub) || isTuple(sub) {
			return false
		}
		deciding[pair] = true
		defer delete(deciding, pair)
		return !slices.ContainsFunc(super.Methods, func(method *ir.InterfaceMethod) bool { return !impliesMethod(sub, method, isConverted) }) &&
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
	return (isHeldAs(own, property.Type) || property.Optional && !isDynamic(own)) && implies(own, property.Type, false, deciding)
}

// impliesMethod reports whether objects of type t have an object type's method as it is. A
// class's method of the name does, and that of any object that is converted itself: a call
// converts its arguments and its result (D-078). What an object type says of an object that
// a property holds must be the same signature.
func impliesMethod(t ir.Type, method *ir.InterfaceMethod, isConverted bool) bool {
	switch t := t.(type) {
	case *ir.Class:
		if !t.Shape {
			return t.Method(method.Name, ir.Plain) != nil
		}
		field := t.Field(method.Name)
		if field == nil || !field.Method {
			return false
		}
		ft := field.Type.(*ir.FuncType)
		return isConverted || ft.Result == method.Result && slices.Equal(ft.Params[1:], method.Params)
	case *ir.Interface:
		own := t.Method(method.Name)
		return own != nil && (isConverted || own.Result == method.Result && slices.Equal(own.Params, method.Params))
	}
	return false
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

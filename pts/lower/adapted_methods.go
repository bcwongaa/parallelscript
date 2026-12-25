package lower

import (
	"fmt"
	"maps"
	"slices"

	"github.com/microsoft/typescript-go/internal/ast"
	"github.com/microsoft/typescript-go/pts/ir"
)

// Methods with a default or an optional parameter where a method that takes the argument as
// required is expected (H17b): an interface's or a shape's, which interface calls of that
// signature call through a variant (methodVariants), and an overridden method's, whose slot
// an adapter fills (reslotOverride). Both pass adaptedArguments.

// callsAsIs reports whether a method taking own (after `this`) can be called as one taking
// params as it is: params starts with own, and the arguments it passes beyond them, which
// the method doesn't read, don't split a parameter from its Given flag.
func callsAsIs(own, params []ir.Type) bool {
	if len(own) > len(params) {
		return false
	}
	for i, param := range own {
		if param != params[i] {
			return false
		}
	}
	return len(own) == len(params) || params[len(own)] != ir.Given
}

// adaptsParams reports whether a function taking from (after `this`) can be called as one
// taking to by passing adaptedArguments: they differ only where from has a parameter with a
// default or an optional one (its Given flag follows it, D-055) that to takes as required,
// which is passed with a true flag, or with one that says whether it is undefined where to's
// type is from's or undefined (or dynamic), or that to doesn't declare at all, which is left
// out; or where both may leave it out and from's type holds undefined besides to's (a default
// `a: T = x` for an optional `a?: T`, T holding undefined: C412), which to's value goes into.
// Every other parameter takes to's type as it is.
func adaptsParams(from, to []ir.Type) bool {
	return adaptsParamsAs(from, to, true)
}

// adaptsParamsAs is adaptsParams, which converts to's values only if converting: else only
// a parameter of to's type gets a true flag, and only parameters with defaults are left out,
// as an instance table's entry passes them (instanceArguments).
func adaptsParamsAs(from, to []ir.Type, converting bool) bool {
	i := 0 // in to
	for j := 0; j < len(from); j++ {
		t, optional := from[j], hasDefault(from, j)
		if optional {
			j++
		}
		switch {
		case i >= len(to):
			if !optional && !(converting && isRest(t)) {
				return false // to leaves out what from requires
			}
		case isRest(t) || isRest(to[i]):
			if t != to[i] || optional || hasDefault(to, i) {
				return false
			}
			i++
		case hasDefault(to, i):
			if !optional || t != to[i] && !undefinedOr(t, to[i]) {
				return false // to may leave out what from requires
			}
			i += 2 // a value of to's type, which from's may hold with undefined (C412), and its flag
		case optional:
			if t != to[i] && !(converting && undefinedOr(to[i], t)) {
				return false
			}
			i++
		default:
			if t != to[i] {
				return false
			}
			i++
		}
	}
	return true
}

// undefinedOr reports whether u is t or undefined: a union of undefined and t's members, or
// a dynamic value, which maybePassed passes as left out when it is undefined.
func undefinedOr(u, t ir.Type) bool {
	if u == ir.Value {
		return true
	}
	union, ok := u.(*ir.Union)
	if !ok || !union.Has(ir.Undefined) {
		return false
	}
	members := []ir.Type{t}
	if tu, ok := t.(*ir.Union); ok {
		members = tu.Members
	}
	defined := slices.DeleteFunc(slices.Clone(union.Members), func(m ir.Type) bool { return m == ir.Undefined })
	return len(defined) == len(members) && !slices.ContainsFunc(defined, func(m ir.Type) bool { return !slices.Contains(members, m) })
}

// reslotOverride makes method, which overrides overridden with a default or an optional
// parameter where overridden takes the argument as required (or with one more parameter
// with a default), start a slot of its own: calls typed as its class may leave the argument
// out, and its Adapter fills overridden's slot, calling method's slot with the arguments
// that calls through overridden pass, adapted. It reports whether method adapts overridden.
func (l *lowerer) reslotOverride(method, overridden *ir.Method) bool {
	if method.Kind != ir.Plain || !isCovariantResult(method.Func.Result, overridden.Func.Result) ||
		!adaptsParams(paramTypes(method.Func.Params[1:]), paramTypes(overridden.Func.Params[1:])) {
		return false
	}
	slot := overridden.Slot()
	from := &ir.FuncType{Params: paramTypes(method.Func.Params[1:]), Result: method.Func.Result}
	adapter := l.adapterFunc(method.Class.Name+"."+method.Name+"_adapter", slot.Class, paramTypes(overridden.Func.Params[1:]), overridden.Func.Result, from,
		l.methodDeclarations[method], func(this ir.Expr, args []ir.Expr) ir.Expr {
			return &ir.VirtualCall{Method: method, Args: append([]ir.Expr{&ir.ClassCast{X: this, To: method.Class}}, args...)}
		})
	if adapter == nil {
		return false
	}
	method.Replaces, method.Adapter, method.Virtual = overridden, adapter, true
	for m := overridden; m != nil; m = m.Overrides {
		if !m.Virtual {
			mm := m
			mm.Virtual = true
			l.onQuietUndo(func() { mm.Virtual = false })
		}
	}
	return true
}

// adapterFunc makes a function, name, that takes this, an instance of class, and parameters
// of the types to has, and returns what call returns given this and those arguments adapted
// to from (adaptedArguments), as result. It returns nil if they don't adapt (reported at node).
func (l *lowerer) adapterFunc(name string, class *ir.Class, to []ir.Type, result ir.Type, from *ir.FuncType, node *ast.Node, call func(this ir.Expr, args []ir.Expr) ir.Expr) *ir.Func {
	module := class.Module
	if module == nil {
		module = l.function.Module
	}
	fn := &ir.Func{Name: name, Module: module, Result: result}
	if node != nil {
		fn.Pos = l.pos(node)
	}
	failed := false
	l.inFunction(fn, func() {
		this := l.newLocal("this", class)
		fn.Params = append(fn.Params, this)
		for i, t := range to {
			fn.Params = append(fn.Params, l.newLocal(fmt.Sprintf("arg%d", i+1), t))
		}
		args := l.adaptedArguments(fn.Params[1:], from, &ir.FuncType{Params: to, Result: result}, node)
		if failed = args == nil; failed {
			return
		}
		x := call(&ir.LocalRef{Local: this}, args)
		if result == ir.Void {
			fn.Body = &ir.Block{At: fn.Pos, Stmts: []ir.Stmt{&ir.ExprStmt{At: fn.Pos, X: x}}}
			return
		}
		if class, ok := result.(*ir.Class); ok && x.Type() != result {
			x = upcast(x, class) // a covariant result
		}
		fn.Body = &ir.Block{At: fn.Pos, Stmts: []ir.Stmt{&ir.Return{At: fn.Pos, Value: x}}}
	})
	if failed {
		return nil
	}
	return fn
}

// fittedInstance is what an instance table's entry for a call of signature want calls for
// fn, an instance whose parameters after its first skip (`this`) are params: fn itself if
// the entry passes it the call's arguments as they are, or with flags (fitsInstance); else,
// where fn adapts want's parameters (adaptsParams, also with conversions: a default or an
// optional parameter for an argument that may be undefined or is dynamic, a rest parameter
// want doesn't declare) and returns want's result, a subclass of it or a member of want's
// union result (C432), an adapter that passes it adaptedArguments and converts its result
// (instanceAdapter); else nil.
func (l *lowerer) fittedInstance(fn *ir.Func, skip int, want *ir.FuncType, node *ast.Node) *ir.Func {
	params := fn.Params[skip:]
	switch {
	case fitsInstance(params, fn.Result, want):
		return fn
	case adaptsParams(paramTypes(params), want.Params) &&
		(isCovariantResult(fn.Result, want.Result) || unionMember(fn.Result, want.Result) != nil):
		return l.instanceAdapter(fn, skip, want, node)
	}
	return nil
}

// unionMember is what an instance table entry's adapter converts an instance's result to
// before it converts that into the union to a call returns (C432): the member of to that
// result is, or is a subclass of (`Box<T>` for `Box<T> | undefined`); result itself, a union
// of members of to (`Box<T> | null` for `Box<T> | null | undefined`); else nil.
func unionMember(result, to ir.Type) ir.Type {
	u, ok := to.(*ir.Union)
	if !ok {
		return nil
	}
	if r, ok := result.(*ir.Union); ok {
		for _, member := range r.Members {
			if !u.Has(member) {
				return nil
			}
		}
		return result
	}
	for _, member := range u.Members {
		if isCovariantResult(result, member) {
			return member
		}
	}
	return nil
}

// instanceAdapter is a function that takes inst's first skip parameters and want's, and
// calls inst with those and adaptedArguments of want's, returning its result as want's
// (upcast, or converted into want's union): an instance table entry's for a call of
// signature want (fittedInstance). For an instance of a generic arrow function or an object
// literal's method, it runs with the erased copy's closure, as the instance does (D-190),
// and hands that closure on. It returns nil, having taken back what it made, if the
// arguments or the result don't convert; a trial that fails takes it back.
func (l *lowerer) instanceAdapter(inst *ir.Func, skip int, want *ir.FuncType, node *ast.Node) *ir.Func {
	fn := &ir.Func{Name: inst.Name + "_adapted", Module: inst.Module, Pos: inst.Pos, Result: want.Result, JSName: inst.JSName}
	if inst.Closure {
		fn.Closure, fn.Outer, fn.Shares, fn.Captures = true, inst.Outer, inst.Shares, slices.Clone(inst.Captures)
	}
	from := &ir.FuncType{Params: paramTypes(inst.Params[skip:]), Result: inst.Result}
	mark := l.tentatively()
	l.inFunction(fn, func() {
		var closure ir.Expr
		if fn.Closure {
			fn.Self = l.newLocal("closure", l.typeOfFunc(inst))
			closure = &ir.LocalRef{Local: fn.Self}
		}
		args := make([]ir.Expr, 0, len(inst.Params))
		for _, param := range inst.Params[:skip] {
			local := l.newLocal(param.Name, param.Type)
			fn.Params = append(fn.Params, local)
			args = append(args, &ir.LocalRef{Local: local})
		}
		for i, t := range want.Params {
			fn.Params = append(fn.Params, l.newLocal(fmt.Sprintf("arg%d", i+1), t))
		}
		adapted := l.adaptedArguments(fn.Params[skip:], from, want, node)
		if adapted == nil {
			return
		}
		x := ir.Expr(&ir.Call{Func: inst, Closure: closure, Args: append(args, adapted...)})
		if want.Result == ir.Void {
			fn.Body = &ir.Block{At: fn.Pos, Stmts: []ir.Stmt{&ir.ExprStmt{At: fn.Pos, X: x}}}
			return
		}
		result := want.Result
		if member := unionMember(inst.Result, want.Result); member != nil {
			result = member
		}
		if class, ok := result.(*ir.Class); ok && x.Type() != result {
			x = upcast(x, class) // a covariant result
		}
		if result != want.Result {
			if x = l.convert(x, want.Result, node); x == nil { // into the call's union (C432)
				return
			}
		}
		fn.Body = &ir.Block{At: fn.Pos, Stmts: []ir.Stmt{&ir.Return{At: fn.Pos, Value: x}}}
	})
	if fn.Body == nil || l.failedSince(mark) {
		l.takeBack(mark, fn)
		return nil
	}
	if l.trial != nil {
		l.trial.funcs[fn] = true // dropped with the instance if the trial fails
	}
	l.instanceAdapters[fn] = inst
	return fn
}

// adaptLiteralMethod is adapt for an object literal's generic method fn (generic's erased
// copy, whose instances demands list, D-191) whose parameters aren't its field's, ft: a
// default or an optional parameter the field's method or function type takes as required
// or doesn't declare. The adapter forwards the typed calls of a method by its name to fn's
// instances (literalMethodForward), and those of a function-typed field's value to the
// instances fn lists as a value (adaptedForward); their table entries adapt the arguments.
// It is lowered where the literal is, outside the erased copy, whose type parameters its
// demands don't mention.
func (l *lowerer) adaptLiteralMethod(fn *ir.Func, ft *ir.FuncType, generic *genericFunc, node *ast.Node) ir.Expr {
	value := &ir.MakeClosure{Func: fn, FuncType: l.typeOfFunc(fn)}
	if x, ok := l.instantiatingAdapter(value, ft, node); ok {
		return x // a generic method for one that isn't generic: its instance (D-194)
	}
	erasing := l.subst
	l.subst = generic.outer
	defer func() { l.subst = erasing }()
	field := generic.field
	if field == nil { // `make<T>(x: T, tag = "") { … }` for a `make: <T>(x: T) => Box<T>`
		return l.adaptSkipping(value, ft, 0, node, func(wrapped *ir.Local) *forwarder {
			return &forwarder{call: l.adaptedForward(wrapped, value.FuncType, node)}
		})
	}
	literal := l.checker.GetWidenedType(l.checker.GetTypeAtLocation(node.Parent))
	if outer := generic.outer; outer != nil {
		literal = l.checker.PtsInstantiateType(literal, outer.parameters, outer.arguments)
	}
	return l.adaptSkipping(value, ft, 0, node, func(wrapped *ir.Local) *forwarder {
		return &forwarder{name: field.Name, shape: field.Class, literal: literal, call: l.literalMethodForward(wrapped, value.FuncType, field.Name)}
	})
}

// methodVariants gives each class and shape a variant (H17b) of each of its methods that an
// interface call in funcs calls with another signature, which the method adapts
// (adaptsParams) but doesn't take as it is (callsAsIs): the interface's object may be one of
// them.
func (l *lowerer) methodVariants(funcs []*ir.Func) {
	signatures := map[string][]*ir.InterfaceMethod{}
	for _, f := range funcs {
		if f.Body == nil {
			continue
		}
		ir.Walk(f.Body.Stmts, func(ir.Stmt) {}, func(x ir.Expr) {
			if call, ok := x.(*ir.InterfaceCall); ok && !slices.ContainsFunc(signatures[call.Method.Name], func(m *ir.InterfaceMethod) bool {
				return m.Result == call.Method.Result && slices.Equal(m.Params, call.Method.Params)
			}) {
				signatures[call.Method.Name] = append(signatures[call.Method.Name], call.Method)
			}
		})
	}
	if len(signatures) == 0 {
		return
	}
	outer := l.function
	defer func() { l.function = outer }()
	made := map[*ir.Func]map[*ir.InterfaceMethod]*ir.Func{} // by the method's function, or a shape's entry
	variant := func(owner *ir.Func, m *ir.InterfaceMethod, make func() *ir.Func) *ir.Func {
		if made[owner] == nil {
			made[owner] = map[*ir.InterfaceMethod]*ir.Func{}
		}
		if made[owner][m] == nil {
			made[owner][m] = make()
		}
		return made[owner][m]
	}
	for _, class := range slices.Concat(l.classList, l.instanceClasses) {
		if class.Builtin {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(signatures)) {
			method := class.Method(name, ir.Plain)
			if method == nil || method.Abstract {
				continue
			}
			own := paramTypes(method.Func.Params[1:])
			for _, m := range signatures[name] {
				if method.Func.Result != m.Result || callsAsIs(own, m.Params) || !adaptsParams(own, m.Params) {
					continue
				}
				fn := variant(method.Func, m, func() *ir.Func {
					from := &ir.FuncType{Params: own, Result: method.Func.Result}
					return l.adapterFunc(method.Class.Name+"."+name+"_variant", method.Class, m.Params, m.Result, from, l.methodDeclarations[method], func(this ir.Expr, args []ir.Expr) ir.Expr {
						return &ir.Call{Func: method.Func, Args: append([]ir.Expr{this}, args...)}
					})
				})
				if fn != nil {
					class.Variants = append(class.Variants, &ir.Variant{Method: m, Func: fn})
				}
			}
		}
	}
	for _, shape := range l.shapeList {
		for _, field := range shape.Fields {
			ft, ok := field.Type.(*ir.FuncType)
			if !field.Method || !ok {
				continue
			}
			for _, m := range signatures[field.Name] {
				if ft.Result != m.Result || slices.Equal(ft.Params[1:], m.Params) || !adaptsParams(ft.Params[1:], m.Params) {
					continue
				}
				from := &ir.FuncType{Params: ft.Params[1:], Result: ft.Result}
				fn := l.adapterFunc("variant_"+field.Name, shape, m.Params, m.Result, from, nil, func(this ir.Expr, args []ir.Expr) ir.Expr {
					return &ir.CallValue{Callee: &ir.FieldRef{X: this, Field: field}, Args: append([]ir.Expr{this}, args...)}
				})
				if fn != nil {
					shape.Variants = append(shape.Variants, &ir.Variant{Method: m, Func: fn})
				}
			}
		}
	}
}

// paramTypes are the types of params.
func paramTypes(params []*ir.Local) []ir.Type {
	types := make([]ir.Type, len(params))
	for i, param := range params {
		types[i] = param.Type
	}
	return types
}

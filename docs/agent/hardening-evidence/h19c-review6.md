# H19c review 6: the one-rule rewrite (`28032947de`)

2026-12-25, a fresh `reviewer`. Its report, as it returned it. What became of each finding is in [h19c.md](h19c.md).

**Verdict: NOT READY.** There is one memory-safety hole, and several everyday patterns that worked before the slice now fail to compile or throw.

I ran 777 programs in 38 files, each against Node and, where the result differed, the old compiler. Every output below was observed. Causes come from reading the code; I tried no patch.

The minimal programs for findings 1 to 13 are in `/tmp/h19m/rev/findings.cases`. Replay them with `/tmp/h19m/rev/run.sh /tmp/h19m/rev/findings.cases`. The other `/tmp/h19m/rev/*.cases` files hold the wider probes.

## Blocking

**1. SIGSEGV: `?.` on a short circuit that kept a generic instance's falsy value. Not a regression, but it is the hole D-246 says is closed.**
```ts
function f<T>(x: T | undefined, g: (x: T) => string): number { return (x && g(x))?.length ?? -1; }
console.log(f(0, (n) => "n" + n));
```
- Node prints -1. This compiler exits 139, and so does the old one.
- It also crashes for `?.name`, `?.[0]`, `?.join()` and `?.()`, and for a class field (`(this.v && show(this.v))?.length`).
- **Cause:** `takesFalsy` answers true for any falsy type under `?.` (`/tmp/h19m/snap/pts/lower/short_circuits.go:158-161`). `optionalChainFrom` then tests only for null and undefined, and reads the union as tsc's type unchecked (`/tmp/h19m/snap/pts/lower/chains.go:103-115`). A 0, `false` or `""` is therefore read as a pointer.

**2. PTS1001: `?.` on a short circuit whose left tsc already narrowed. Regression.**
```ts
interface U { addr: { city: string }; friend?: U }
const bob: U = { addr: { city: "y" } }; const ann: U = { addr: { city: "x" }, friend: bob };
if (ann.friend) { const c = (ann.friend && ann.friend.addr)?.city; console.log(c); }
```
- Node and the old compiler print `y`. This one reports `converting undefined to string is not supported yet`.
- The same happens for a `let` that a closure assigns, for JSON-typed objects, and for a generic instance whose type argument is a union.
- **Cause:** the `&&` result now holds null or undefined, but `mayBeMissing` (`chains.go:93`) knows only loose locals, so the chain's result type is not widened.
- **Related regression:** `[0].filter((i) => { const u = us[i]; const t = u && u.tags; return t?.length; })` prints `[ 0 ]` in both others and is PTS1001 here. `returnsMissing` (`short_circuits.go:368`) does not look at chains.

**3. PTS1001: `k++` or `++k` used as a value, when `k` came from `&&`. Regression, even when nothing is missing.**
```ts
const us: { age: number }[] = [{ age: 3 }]; const u = us[0];
let k = u && u.age; const z = k++; console.log(z, k);
```
- Node and the old compiler print `3 4`. This one reports `converting number | undefined to number`.
- `return ++k`, `xs[k++]`, `f(++k)` and `() => ++k` fail the same way.
- **Cause:** `increment` (`/tmp/h19m/snap/pts/lower/lower.go:3696`) returns the stored union as it is.
- It also reads the union unchecked. A missing `i32` followed by `k++` silently gives `-2147483647`, where Node gives NaN. The old compiler prints the same number.

**4. TypeError: compound assignment to such a local. Regression.**
```ts
const us: { age: number }[] = []; const u = us[0];
let n = u && u.age; n += 2; console.log(n);
```
- Node and the old compiler print NaN. This one throws `Expected number, got undefined`.
- `-=`, `*=` and `|=` do the same, while `n = n + 2` and a plain `n++;` give NaN. D-246 says arithmetic on numbers takes the value.
- **Cause:** `takesFalsy` accepts only the right operand of a compound assignment (`short_circuits.go:126-129`), so the target is read with a check.

**5. TypeError: a result type that comes from context is ignored outside the simplest case. Regression.**
```ts
const us: { name: string }[] = [{ name: "a" }];
const run = (f?: (i: number) => string | undefined): void => { if (f) console.log(f(0), f(5)); };
run((i) => { const u = us[i]; return u && u.name; });
```
- Node and the old compiler print `a undefined`. This one throws `Expected string, got undefined`.
- With a required `f` it works. It fails when the context is:
  - optional, `| null`, or another union;
  - an async arrow or method for `Promise<string | undefined>` or `Promise<unknown>`;
  - a generator expression for `Generator<string | undefined>`.
- **Cause:**
  - `contextualFuncType` (`/tmp/h19m/snap/pts/lower/closures.go:250`) appears to give nothing for union contexts.
  - `promisedResult` (`short_circuits.go:176`) reads the function's own inferred signature.
- **Same family:** `new Promise<string | undefined>((res) => res(u && u.name))` throws here and printed `undefined` before. `placeType` has no type for `res`'s parameter.

**6. PTS1001: an array kept by `??` or `||` that is only read. Regression.**
```ts
interface Leaf { v: number } interface Sub extends Leaf { w: string }
const leaves: Leaf[] = [{ v: 2 }]; const subs = (b: boolean): Sub[] | undefined => b ? [{ v: 1, w: "a" }] : undefined;
for (const b of [true, false]) { for (const x of subs(b) ?? leaves) console.log(x.v); console.log((subs(b) || leaves).length); }
```
- Node and the old compiler print `1 1 2 1`. This one says the array "may be changed or kept".
- `.map`, `.reduce`, `[0]`, spreads, and a `const` that is only read are refused too. None of them can reveal a copy.
- **Cause:** `mayCopyKept` (`short_circuits.go:254`) allows only new arrays and arguments that are only read.

## Should fix, or list in D-246

**7. A generic instance's 0, `""` or `false` throws. Regression.**
```ts
function fmt<T>(m: Map<string, T>, k: string, show: (x: T) => string): string { const v = m.get(k); const s = v && show(v); return s ? s : "-"; }
console.log(fmt(new Map([["a", 0]]), "a", (n) => n.toFixed(1)));
```
- Node and the old compiler print `-`. This one throws `Expected string | undefined, got number`.
- It is safe, but this source of falsy values is not in D-246's context or its known differences.

**8. A const array of an outer scope, used once in a function. Regression.**
```ts
const items = ["a", "b"];
function main(): void { const xs: (string | null)[] = items; console.log(xs.length); }
main();
```
- Node and the old compiler print 2. This one is PTS1001.
- The same applies to function expressions called on the spot, `forEach`/`then`/`setTimeout` callbacks, field initialisers and parameter defaults.
- Refusing is right in general, because the old copy was silently wrong when the function ran twice.
- Two cases have no reason to be refused: iterating only (`for (const l of subs as Leaf[])`) and a `readonly Leaf[]` result.
- **Cause:** `constMadeIn` (`/tmp/h19m/snap/pts/lower/arrays.go:1718`). D-246 does not mention the change.

**9. Copying such a local throws. Regression.** With `n = u && u.name` missing, `const m = n; console.log(m)` prints `undefined` in Node and the old compiler and throws here. `yes ? n : "z"` and `e || n` do the same. `writesShortCircuit` (`short_circuits.go:330`) does not follow names.

**10. `f32` arithmetic throws. Regression, low.** `(u && u.f) * 2` with `u` missing is NaN in Node and the old compiler and a TypeError here. `takesNaN` (`short_circuits.go:215`) treats `f32` like an integer, though it has NaN.

## Existing defects next to this change (old compiler the same)

- **11.** `const n = u?.name || "none"` with a missing `u` throws, as do `if (u?.name)` and `u?.name && …`. Chains use their own context test (`takesUndefined`, `chains.go`) instead of `takesFalsy`. This is very common code.
- **12.** `(this.a ?? new B()) ? "t" : "f"` with `a` unset prints `f`; Node prints `t`. `conditionNullish` (`lower.go:4190`) drops the right side. It also happens for `this.h.a ?? new A()`.
- **13.** `x ?? 1.5` for `x: i32 | undefined` silently gives 1; `u8 ?? -1.5` gives 0.
- **14.** `await (u && u.p)` still throws when used as its type, though D-246 lists `await` as taking any value.
- **15.** `x && g(x)` for a bare `T` is PTS1001 when the instance's operand types differ.

## What held up

- **Types:** integer types through `&&`, `||`, `??` and `?:`; `widenNumber` in static fields, `super` arguments, parameter defaults, loops, tuples and maps. Lossy number conversions were still refused.
- **Classes and data:** hierarchies, getters and setters with effects, `Map`, `Set` and `Record` values, nullable, enum, tuple and union fields.
- **Control flow:** labels, `for…of` over holes, `switch` tags and cases, templates, nested conditionals, `never` and `void` operands.
- **Suspension:** order across `await` and `yield`, including logical assignments to setters and elements.
- **Parallel code:** `.par.map/filter/some/every/forEach`, `parallel for` and `parallel` tasks. Node cannot run these, so I checked the output by hand.
- **Other:** `any` and JSON values, `flatMap` copies, and loose locals in closures and across modules.
- **Stale narrowings:** a value of the wrong type was always caught.

I found no PTS9001. Remaining failures were D-246's or D-090's documented TypeErrors, or gaps the old compiler shares.

## Not checked

- The Go tests, the suite result and the quality of the new tests.
- Sanitizer builds, aarch64, thread counts other than the default, compile time and run-time cost.
- `for await` beyond one case, decorators and JSX.
- The multi-module probe (`/tmp/h19m/rev/mod`) was stopped at compile time by the `t?.length` error of finding 2, so its run-time output was not compared.

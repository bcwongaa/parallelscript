# H19c review 8: `8675f4ff23`

**Verdict: NOT READY.** I found no crash, no PTS9001 and no value read as the wrong type in 484 new programs. But seven kinds of program that matched Node before the slice no longer do: two print wrong output silently, four throw a TypeError, and one is refused. An eighth problem used to be a compile error and is now silent wrong output.

"Base" is the compiler before the slice, snap2 is `a07059f3c8`, snap3 is `1010b46bad`. Findings 1 to 6 give the same output on snap3, so the review 7 fixes didn't cause them. Everything below was run unless marked as a suspicion. Line numbers are in `/tmp/h19m/snap4/pts/lower`.

## Must fix

### 1. Elements of a kept array are copied, so writes are lost silently
This is a regression from base, already in snap2.

```ts
class Base { constructor(public a: number) {} }
class Sub extends Base { constructor(a: number, public b: string) { super(a); } }
interface Group { n: number; items: Sub[] }
interface AnyGroup { n: number; items: Base[] }
const groups: Group[] = [{ n: 0, items: [] }];
const maybe = (): Group[] | undefined => groups;
const others: AnyGroup[] = [];
for (const g of maybe() ?? others) g.n++;
console.log(groups[0].n);
```
| Node | new | base |
|---|---|---|
| 1 | **0** | 1 |

- **What is copied:** the outer array is kept, but each element read from it is converted to the wider element type. That copies any element that is or contains an array, `Map` or `Set` of another type.
- **More lost writes that worked on base:**
  - `for (const r of subRows ?? baseRows) r.push(…)` for a `Sub[][]` and a `Base[][]`, and the same with `r.length = 0` or `r.pop()`.
  - `Map<string, Sub>` and `Set<Sub>` elements.
  - A class instance seen through an interface with a wider array field.
- **Every way of reading does it:** `for…of`, `const g = (…)[0]`, `forEach`, `find`, `filter`, `slice`, spread, `entries` and `toSorted`.
- **Identity is lost too:** `(gg ?? gw)[1]` read twice gives two objects, and a `Map` keyed by elements finds nothing.
- **Same cause, but an error:** elements of type `Bx<Sub>` read as `Bx<Base>` throw `Expected Bx | undefined, got Bx<Sub>`. So does a class instance with a method and a wider array field. Base ran both.
- **Cause:** `keepsOtherArray` (`short_circuits.go:373`) never looks at the element type. The generated C converts each element with `pts_value_convert`.
- **Suggested fix:** keep the array only where its elements convert by a check, and refuse the rest. D-246's "a kept array is never copied silently" is false until then.

### 2. A const made with `new Array<T>(n)` becomes empty
This is a silent regression, introduced by `1010b46bad`.

```ts
const cells = new Array<string>(2);
const row: (string | undefined)[] = cells;
for (let i = 0; i < row.length; i++) row[i] = "c" + i;
console.log(row);
```
| Node | new | base |
|---|---|---|
| `[ 'c0', 'c1' ]` | **`[]`** | `[ 'c0', 'c1' ]` |

- `f(h)` with a wider parameter and `return h` from a function also see length 0.
- **Cause:** `isEmptyArrayLiteral` (`arrays.go:255`) ignores `Length`, so `convert` (`lower.go:1120`) replaces the array with a new empty one.
- `const w: (number | string)[] = new Array<number>(3)` already gave `[]` on base. Making the const as its use's type now takes the same path.

### 3. A missing element of a kept array throws where the program tests for it
This is a regression, introduced by `1010b46bad`.

```ts
const e = (subs() ?? bases)[0];          // subs() is an empty Sub[]
console.log(e ? "some" : "none");
```
| Node | new | base |
|---|---|---|
| none | `TypeError: Expected Base, got undefined` | none |

- `if (!e) break` in an index loop, `list[n - 1]` of an empty list, and `(subs() ?? await later(bases))[9]` fail the same way.
- **Cause:** `lower.go:871` uses `valueExpression` only if `isElementRead` holds. That is false for these reads, because `isArrayExpression` (`arrays.go:59`) leaves out narrowed dynamic arrays. `valueExpression` already has a case for them (`lower.go:1732`).

### 4. In a generic instance, a local can't hold a `T`'s own null or undefined
This is a regression, already in snap2.

```ts
interface User { name: string }
class Cache<V> {
  items = new Map<string, V>();
  label(key: string, show: (value: V) => string): string {
    const value = this.items.get(key);
    const text = value && show(value);
    return text ? text : "miss";
  }
}
const cache = new Cache<User | null>();
cache.items.set("a", null);
console.log(cache.label("a", (u) => u!.name));
```
| Node | new | base |
|---|---|---|
| miss | `TypeError: Expected string \| undefined, got null` | miss |

- `const r = v && show(v); console.log(r)` for a bare `v: T` with `T = Base | null` or `string | undefined` also regressed.
- Testing a bare `T`'s result (`r ? r : "none"`) crashed base with 139, so there the TypeError is an improvement.
- **Cause:** `keptFalsyTypes` (`short_circuits.go:620`) drops every nullish member. Looseness only covers an undefined that tsc knows of.

### 5. A chain of three array types is refused
This is a regression, introduced by `1010b46bad`.

```ts
class A { constructor(public a: number) {} }
class B extends A { b = 1; }
class C extends B { c = 1; }
const cs = (): C[] | undefined => undefined;
const bs = (): B[] | undefined => [new B(1)];
const as: A[] = [];
for (const x of cs() ?? bs() ?? as) console.log(x.a);
```
| Node | new | base |
|---|---|---|
| 1 | PTS1001 `using a C[] as a B[]` | 1 |

- `.length` and `||` fail too. This contradicts D-246, since the place only reads.
- **Cause, from reading the code:** `short_circuits.go:375` tests `IsArrayType` on the inner type `B[] | undefined`, which is a union. It looks like it needs `GetNonNullableType`, as `isOtherArray` does.

### 6. A fraction is still cut to an integer where the other side is a union
This is new silent wrong output, already in snap2. Base refused it.

```ts
const m = new Map<string, i32>();
const yes = m.size === 0;
const rate = m.get("q") ?? (yes ? 1.5 : null);
console.log(rate);
```
| Node | new | base |
|---|---|---|
| 1.5 | **1** | PTS1001 |

- Also cut: a record element, `||`, an optional `i32` field, and `a ? ints[0] : b ? 1.5 : undefined`.
- **Cause:** `operatorType` only handles a plain numeric result, and `widenNumber` (`lower.go:1144`) then converts a `number` to `i32`. Its comment says the semantic pass rejected lossy conversions, but it didn't reject this one.
- **Smallest safe fix:** let `widenNumber` refuse lossy conversions.

## Should fix

### 7. Integer arrays kept next to a `number[]` throw in some methods
This regression involves integer types only. For `x: i32[] | undefined` and `nums: number[]`:
- `(x ?? nums).toSorted()` throws `Expected i32[], got Array`. A `u8[]` fails with `Expected u8[]`.
- `toReversed()` fails when `nums` is the array chosen.
- `Math.max(...(x ?? nums))` fails on a parameter, or when a later argument awaits. Base printed garbage for the parameter form.

`slice`, `filter`, `concat`, `map` and loops are right. I didn't find the cause.

### 8. `return once satisfies Base[]` is PTS1001
Base ran it. The const is made as `Base[]`, but tsc types the expression `Sub[]`. `arrayTypeOfOnlyUse` should give up when the use is under `satisfies`.

### 9. A stale `f32` in `++` throws
Base and Node give NaN, and D-246 says an `f32` has one. `lower.go:3740` tests `n != ir.Number`, where it should test for an integer type.

### 10. A const array still copies elements that something else holds
This isn't a regression; base was wrong too.
- `const rows = [inner]` returned as a wider `[][]` loses pushes to `inner`.
- The direct form, `return [this.rows]`, is refused.
- The comment on `arrayTypeOfOnlyUse`, "its use needn't copy it", is true only of the outer array.

## Your question c
- **Copies:** yes, silent copies remain (findings 1 and 10).
- **Consts made as their use's type:** the output changed only for `new Array(n)` (finding 2). Loops, closures, use before the initializer ran, exports across files, key order, integer elements and generic instances all matched Node, apart from finding 10's aliased elements.

## Tests (e)
All five fail without their fix and pass on snap4:

| Test | snap2 | snap3 |
|---|---|---|
| `const_array_used_as_wider_type` | PTS1001 | PTS1001 |
| `short_circuit_kept_arrays_read` | PTS1001 | passes, as expected (its fix is in `1010b46bad`) |
| `short_circuit_generic_falsy_values` | PTS1001 | PTS1001 |
| `short_circuit_updates_and_copies` | TypeError | TypeError |
| `integer_or_fraction` | wrong output | wrong output |

`errors/kept_array_given_to_callback` compiles on snap2, so it is a real test too. None of them covers findings 1 to 6. In particular, every kept-array test uses elements with only scalar fields.

## Not blocking
**Refused by D-246's "everything else", though base ran them.** These only read the array, so they may be worth allowing:
- `yield* subs ?? bases`
- `(subs ?? bases) + ""`
- `(subs ?? bases)!.length` and `((subs ?? bases) as Base[]).length`
- `(subs ?? bases).par.map(…)`
- a loop over `c ? subs ?? bases : bases`
- `throw`, `switch` and `(subs ?? bases) && 4`
- a left side typed `Sub[] | Base[]`

**Same on base, or never worked there:**
- An async function that returns a wider array copies it at each `await`.
- `byKey["z"] ?? bases` for a `Record<string, Sub[]>` throws.
- A tuple as the left operand is refused; base crashed.
- `T = null` in `v && show(v)` is PTS1001.
- Two generic locals written to each other (`b = a; a = b`) throw on a kept 0. I suspect `keptBySymbol` caches an answer computed halfway through the cycle.
- A union changed to a function before `n++` throws; base gave NaN.

## Not checked
- The full suite, sanitizer builds and other targets.
- A sweep of the generated C over the corpus.
- Speed of the dynamic reads.
- Parallel code beyond three small programs.
- The earlier 1,540 programs, as you asked.

I wrote only in `/tmp/h19m/rev8` and left no process running. The programs are in `/tmp/h19m/rev8/w` (`.cases`) and `/tmp/h19m/rev8/t` (`l1.pts` to `l6.pts` are findings 3, 1, 2, 4, 6 and 5). `python3 /tmp/h19m/rev8/c3.py FILE.cases` compares Node, snap4, base and snap3.

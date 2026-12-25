# H19c review 9: `8675f4ff23..de398b0e78`

**Verdict: NOT READY.** Nothing crashed and there was no PTS9001. The delta fixes most of review 8, but two ways to lose a write silently remain, both in programs that matched Node on base. One predates the delta; the other was a compile error on `8675f4ff23`. There are also three smaller regressions and one new silent cut.

"Old" is `8675f4ff23`. I ran every result below. Causes come from reading the code.

## Must fix

### 1. The static rule accepts a union member that the runtime copies
Regression against base; also in old.

```ts
class Base { constructor(public a: number) {} }
class Sub extends Base { b = 1; }
type Block = { kind: "text"; x: number } | { kind: "list"; x: number; items: Base[] };
interface SubList { kind: "list"; x: number; items: Sub[] }
const lists: SubList[] = [{ kind: "list", x: 1, items: [] }];
const maybe = (): SubList[] | undefined => lists;
const blocks: Block[] = [];
for (const block of maybe() ?? blocks) block.x++;
console.log(lists[0].x);
```
| Node | new | old | base |
|---|---|---|---|
| 2 | **1** | 1 | 2 |

- **Cause:** `implied_types.go:21` and `:42` accept if any union member is implied. Tags are strings there, so a `SubList` implies the `"text"` member.
- **What the runtime does:** it first tries the members that declare every property the object has (`covering` in `convert.c`). It copies into one of those before it takes the object as another member.
- **Also affected:** plain unions such as `(Plain | Tagged)[]`, element reads, `forEach`, and a union inside an optional property. Class instances are fine.
- **Fix:** a member should count only if it declares each of the value's properties that some object member of the union declares.

### 2. A chain accepts a middle array whose elements are copied
Regression against base, and new in this delta: old refused it.

```ts
interface Group { n: number; items: Sub[] }
interface NamedGroup extends Group { name: string }
interface AnyGroup { n: number; items: Base[] }
const groups: Group[] = [{ n: 0, items: [] }];
const named = (): NamedGroup[] | undefined => undefined;
const maybe = (): Group[] | undefined => groups;
const others: AnyGroup[] = [];
for (const g of named() ?? maybe() ?? others) g.n++;
console.log(groups[0].n);
```
| Node | new | old | base |
|---|---|---|---|
| 1 | **0** | PTS1001 | 1 |

- **Cause:** `isOtherArray` (`short_circuits.go:411`) returns true as soon as the inner `??` keeps its array. It never compares that array with the outer type.
- **Also affected:** `(o.a ?? o.b ?? o.c)[0]`, `||`, an `await` in the last operand, and `ag() ?? (nm() ?? gs)`.
- **Fix:** check every operand of the chain against the outermost element type.

## Should fix

### 3. `leaves ?? fallback` without a declared result is refused
Regression against base, and new in this delta.

```ts
interface Leaf { value: number }
const fallback = [{ value: 1, name: "f" }];
const pick = (leaves?: Leaf[]) => leaves ?? fallback;
console.log(pick().length, pick([]).length);
```
Node, old and base print `1 0`; new is PTS1001. A getter `get all() { return this.l ?? D; }` fails too.

**Cause:** `arrays.go:1726` now asks only for the context of the whole `??`, and here there is none. Where the whole has no context, tsc's type of the whole `??` would do.

### 4. A shared source loses its null (review 8's finding 4, in part)
Regression against base; also in old.

```ts
interface User { name: string }
const yes = Date.now() > 0;
function f<T>(v: T, s: (v: T) => string): void {
  const d = v && s(v);
  const b = !yes ? (d ?? "q") : d;
  console.log(b);
}
f<User | null>(null, (u) => u!.name);
```
Node and base print `null`; new throws `Expected string, got null`. `let a = d ?? "x"; a = d;` fails the same way.

**Cause:** `seen` (`short_circuits.go:646`) is shared by the whole search. If `d` is first met under `??`, its null is removed, and the second visit returns nothing. `seen` should cover only the variables on the current path.

### 5. The numeric check skips the operand beside an integer (C454)
New silent wrong output. Base and old refused it.

```ts
function s(n: i32): string { return "s" + n; }
function f(x: i32 | string): string { return "" + x; }
const half: number = 1.5;
const seven = 7 as i32;
console.log(f(seven > 3 ? s(half) : seven));
```
Node prints `s1.5` and new prints **`s1`**. Written directly, `s(half)` is PTS2001.

**Cause:** `pair` (`check.go:624` to `629`) returns without visiting the operand that `holdsOther` accepts. Before, that was only null, undefined or void. The same gap gives a misleading error, "the `>` operator on i32 and number is not supported yet", for `f(yes ? a > 3 : a)`. Visiting the skipped operand should fix both.

### 6. Elements the runtime takes as they are get refused
Regression against base, and new in this delta: these ran right on old.
- A callback field with another type: `click: () => number` where `click: () => void` goes, or a wider parameter.
- A method with a narrower result: `best(): Dog` where `best(): Animal` goes.
- A class getter `string` where a required `string | number` goes.

This errs on the safe side, as intended. But objects with callbacks are common, and D-246 doesn't list these cases. Either accept them or record them.

## A correction to C451
You asked me not to report C451 again, but "the same before H19c" doesn't hold when the argument is a `??`:

```ts
function fill(list: Base[][]): void { for (const row of list) row.push(new Sub(1)); }
fill(maybeRows() ?? others);   // Sub[][] | undefined, Base[][]
```
Node and base keep the push; new and old lose it silently. `f(o.b ?? o.c)` with `g.n++` in the loop does the same, and so does an array that grows during the loop. So this form is a silent regression. I'd either refuse it when `takenAsItIs` says no, or correct the ledger row.

## Your question 1: the ten findings
I replayed all 484 programs. Everything that still differs from Node is refused, documented, or was already so on base. None of them is newly silent.

| Review 8 | Now |
|---|---|
| 1, element copies | Refused in my programs, but see 1 and 2 above |
| 2, `new Array(n)` | Fixed |
| 3, a missing element | Fixed |
| 4, a `T`'s own null | Fixed, except 4 above |
| 5, chains | They run, but see 2 above |
| 6, fractions in a union | PTS2002 for literals. Variables and calls were already PTS1001 |
| 7, sorting integer arrays | Fixed |
| 8, `satisfies` | Fixed |
| 9, a stale `f32` | Fixed |
| 10, const elements | Unchanged, C451 |

## Your question 2: the risky parts
- **Getters:** kept arrays of classes with different getter types, read repeatedly at one place, print what Node prints. A getter reached through `any` runs once per read, as in Node.
- **Variables written through each other:** cycles of two and three variables are right.
- **`cutsLiteral`:** it caught enum members, constants, negatives and out-of-range values. I found no false alarm. One gap: a literal `-0` still becomes 0, where base refused the program.
- **`sameTypeOf`:** a fraction beside `user && user.count` is right.

## Tests
- The six new or extended run tests fail on old and pass on new.
- `errors/short_circuit_kept_elements_copy.pts` and `errors/integer_union_literals.pts` compile on old. `errors/array_union_entries.pts` is an internal error there.
- None of them has a union element type, a chain whose middle array would be copied, or an expression with numbers beside an integer.

## What I ran and didn't
- **Ran:** the 484 programs, 199 new ones and 7 minimal ones, one at a time. Anything that differed from Node also ran on base and old.
- **Only read:** `convert.c`, `object.c`, `implied_types.go` and the rest of the delta in `pts/lower` and `pts/check`. I skipped the macOS merge apart from skimming `tls.c`; nothing there looked mis-merged.
- **Not checked:** the full suite, sanitizer builds, other targets, a sweep of the generated C, and threads.

I wrote only in `/tmp/h19m/rev9`, apart from Node's cached outputs in `/tmp/h19m/rev8/cache`, and left no process running. The minimal programs are `/tmp/h19m/rev9/t/r1.pts` to `r7.pts`:

| File | Finding |
|---|---|
| `r1.pts` | 1 |
| `r2.pts` | 2 |
| `r3.pts` | 4 |
| `r4.pts` | 3 |
| `r5.pts` | 5 |
| `r6.pts` | C451 |
| `r7.pts` | 6 |

The other programs are in `/tmp/h19m/rev9/w`. `python3 /tmp/h19m/rev9/c5.py FILE.cases` compares Node, new, base and old.

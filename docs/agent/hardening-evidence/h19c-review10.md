# H19c review 10: `de398b0e78..41e0bf51a3`

The reviewer was cut off by the end of its session (2026-12-25 14:48) and left no verdict. Its 197 programs, comparison script and partial results were on disk, and its transcript had no report. The parent took the results as the review: it finished the comparison, reproduced each difference and looked for the cause. **Not ready**: 40 of the programs lost a write silently.

`new` is `41e0bf51a3`, `base` the compiler before H19c (`09c08c2fce`). Every result was run.

## Must fix

### 1. The elements of a new array on the left were copied

```ts
interface Conf { path: string; retries: number }
interface Loose { path: string; retries: number | null }
for (const c of maybe(confs)?.filter((c) => c.retries > 0) ?? loose) c.path += "!";
console.log(confs[0].path); // Node and base "a!", new "a"
```

`mayCopyKept` let any new array convert by a copy (D-094). That a copy of the array can't be told apart says nothing of its elements, which `confs` still holds. The same with `slice`, `toSorted`, `Object.values`, `Array.from`, a spread, `map((o) => o.c)`, a const that holds such an array, and `||`; in loops, `forEach`, an element, a pattern and 14 other ways of reading. The base printed what Node prints because it took the `Conf[]` for a `Loose[]` without a conversion, which was not memory-safe (a null written to `retries`).

### 2. A union's second member was accepted on the word of the first

```ts
interface T { n: number; box: { kind: string; inner: { l: Base[] } } | { kind: string; inner: { l: Base[] }; z?: number } | null }
for (const g of maybe(xs) ?? others) g.n++; // xs' boxes hold a Sub[]
```

`implies` marks a pair of types as being decided, so that recursive types end, and didn't take the mark back. The first member of the union failed on `Sub[]` against `Base[]` inside `inner`; the second met `inner` again and took it as holding. `convert.c` pops its stack.

### 3. `(on && subs) || bases` was refused

An ordinary guard, which ran before H19c. tsc's type of the left is `false | Sub[]`, which wasn't taken for an array, though `||` replaces the `false`.

## Later

- An element whose static type hides a property (`hid_uni`): C457.
- `for (const c of confs?.filter(…) ?? loose) console.log(c.path)`, which only reads, is refused with finding 1's fix, as a kept array's already was. C456 has the way out.
- The result array of an interface's method is copied (`method_array_result`): the same on the base, C437.

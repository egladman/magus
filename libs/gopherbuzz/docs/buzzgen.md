# buzzgen: Go to Buzz

buzzgen lowers the declarations of Go packages to Buzz modules. It reads the
packages through `go/packages`, so a type is whatever `go/types` says it is: an
alias, a named scalar, a struct from another package.

```sh
buzzgen --dir ~/src/app ./internal/...
```

Each package's module is written to a `gen` folder beside the package:
`internal/inventory` becomes `internal/inventory/gen/inventory.buzz`, imported as
`internal/inventory/gen/inventory`. Helpers for that package live in
`internal/inventory/gen/shim.buzz`. The package declares its Go name as its namespace.
The shim declares `namespace inventory\shim;`. Calls use the alias
`inventoryShim` so the checker resolves generic return types. Pass `--config .buzzgen.yaml` with `version: v1alpha1`
and a top-level `namespace: catalog` to share a namespace across packages.
The package files keep their paths and import one `gen/shim.buzz`.
Use explicit aliases for overlapping exports.
`--root <dir>` writes the same tree under another folder.

buzzgen never emits Buzz it cannot stand behind. A declaration it cannot lower
is left out and recorded in `gen/refusals.jsonl`, one line per declaration:

```json
{"package":"example.com/m/r","decl":"Later","file":"r.go","line":9,"gap":"defer","lacks":"buzz","message":"defer: Buzz has no defer, and writing the call before every return would miss a throw"}
```

`lacks` says who must change before the gap closes: `buzzgen`, `buzz` (the
language) or `library` (a Buzz module that does not exist). A caller of a
refused declaration is refused too, with the gap `call of a refused
declaration`, so one refusal can remove a chain of functions. Fix the first
cause and rerun.

## The registry

The lowering has one code path. What it knows beyond the Go source it reads
comes from a `Registry`, and a host extends the registry instead of forking
the lowering:

```go
modules, err := program.Generate(paths, buzzgen.Base().Extend(buzzgen.Registry{
    Types: []buzzgen.TypeMapper{buzzgen.TypeTable{
        "example.com/app/host.Clock": {Name: `kit\Clock`, Zero: `kit\Clock{}`, Import: "kit"},
    }},
    Calls: []buzzgen.CallMapper{buzzgen.CallTable{
        "example.com/app/host.Stamp": {Expr: `kit\stamp($1)`, Import: "kit"},
    }},
}))
```

| Extension point | Decides                                                         | Default (`Base()`)                                           |
| --------------- | --------------------------------------------------------------- | ------------------------------------------------------------ |
| `TypeMapper`    | the Buzz type a Go named type crosses as                        | `time.Time`, `time.Duration` and `strings.Builder` as `str`  |
| `CallMapper`    | the Buzz a call lowers to when a Buzz module already answers it | the `strings` and `slices` calls one built-in method answers |
| `Declarer`      | extra declarations written into a package's module              | none                                                         |
| `Placer`        | the module's file name; never its folder, which is always `gen` | the package name                                             |

`TypeTable` and `CallTable` are the shipped implementations, keyed by Go name
(`strings.ToLower`, `net/url.URL.String`). In a call's `Expr`, `$1` is the first
argument and `$0` a method's receiver. An entry in `Extend` is asked before the
base, so a host can replace a base mapping. The `buzzgen` command is the core
with `Base()`.

`RenderEnum` is the one enum renderer: the source lowering and magus's mirror
generators both write enums through it.

A generated module imports another generated module under an alias, so every
call across packages names the module it reaches.

## Types

| Go                                       | Buzz                                                    |
| ---------------------------------------- | ------------------------------------------------------- |
| `bool`, `string`                         | `bool`, `str`                                           |
| every integer type, `rune`, `byte`       | `int`                                                   |
| `float32`, `float64`                     | `double`                                                |
| `struct`                                 | `mut` object; exported and unexported fields alike      |
| `*T` where T is a struct                 | the same object, nullable: `mut T?`                     |
| named interface with methods             | a protocol, nullable: `Repository?`                     |
| `[]T`, `[N]T`                            | `mut [T]`                                               |
| `map[K]V`                                | `mut {K: V}`                                            |
| `func(A) R`                              | `fun (p0: A) > R`                                       |
| `error`                                  | `any?`                                                  |
| `any`                                    | `any?`                                                  |
| `time.Time`, `time.Duration`             | `str` as data; a call into `time` is refused            |
| named string type with constants         | `enum<str>`, with a `none = ""` case for the zero value |
| named scalar (`type Cents int64`), alias | the underlying type                                     |

A field is named by lowering the first word of its Go name (`ByLabel` becomes
`byLabel`). Functions and methods keep their Go names. Every argument after the
first is labeled with its parameter name.

`Kind(s)` from a string lowers to `Kind(s)!`. Go keeps an unknown value; Buzz
has no case for one, so the program stops there instead of carrying it on.

An interface lowers to a protocol whose methods are plain `fun`s. Each place Go
converts a `*T` to it (an assignment, an argument, a return, a field) makes T
declare the protocol, `object<Repository> Mem`, naming the protocol's module
when it is another package's. A call through an interface unwraps the value
first, so a nil interface stops the program where Go panics. When an argument
may act (a call that is not a conversion, or a receive), the call lowers as an
immediately called `fun` taking the receiver and the arguments, so the arguments
run before the unwrap, as Go evaluates them before it panics. The conversion
refuses when the `*T` may be nil, since Go then holds a typed nil and Buzz has
none; when T implements the interface by value; when T gets a method from an
embedded field; when T is a named non-struct type, as `methods on a non-struct
type`; and when importing the protocol would close a module cycle. A conversion
whose interface or implementer is declared in a package not being lowered
reports that package's own gap instead: an interface to an interface names the
source's package, a concrete value names the interface's package.
Only calls go through a protocol: comparing an interface, a type switch or
assertion on one, a method value and a conversion between two interfaces
refuse. A non-empty list or map literal whose element is nullable, an
interface or a pointer, names that element type, `mut [<Shape?>, a, b]`,
since Buzz otherwise types the literal by its first element.

## Results

A Go function reports failure through a second result. Buzz has one result, so
buzzgen applies one rule per shape:

| Go result                               | Buzz                                                              | Caller                                                              |
| --------------------------------------- | ----------------------------------------------------------------- | ------------------------------------------------------------------- |
| `T`                                     | `> T`                                                             | unchanged                                                           |
| `error`                                 | `> void !> any`; `return err` becomes `throw`                     | `if err := f(); err != nil` becomes `try`/`catch`                   |
| `(T, error)`                            | `> T !> any`; the error return becomes `throw`                    | `v, err := f()` becomes a `try` that binds `v`, with `err` nullable |
| `(T, bool)`                             | `> T?`; `return zero, false` becomes `return null`                | `v, ok := f()` binds the nullable and tests it                      |
| `(T, bool)` where T is already nullable | refused: `T?` cannot tell false from nil                          |                                                                     |
| `(A, B)`, `(A, B, C)`                   | `> obj{ a: A, b: B }`, fields named for the results or `r0`, `r1` | `a, b := f()` binds the object and reads its fields                 |
| `(A, B, error)`                         | the same object, `!> any`                                         | a `try` that reads the fields, with `err` nullable                  |

A dropped error (`_ = f()` or a bare call) is caught and ignored, as Go ignores
it.

### Error values

An error is a value of the `buzzgen` module's `Error` object: its text and the
errors it wraps.

| Go                               | Buzz                                                          |
| -------------------------------- | ------------------------------------------------------------- |
| `errors.New("x")`                | `buzzgen\newError("x")`                                       |
| `fmt.Errorf("a %s: %w", s, err)` | `buzzgen\wrap("a {s}: {buzzgen\text(err)}", wrapped: [err])`  |
| `err.Error()`                    | `buzzgen\text(err)`                                           |
| `errors.Is(err, target)`         | `buzzgen\matches(err, target: target)`, which walks `wrapped` |

`errors.As` is refused: `error` lowers to `any?`, not to a protocol, so no
custom error type declares conformance to it and there is no declared type to
ask a wrapped error for. A custom error type lowers as an object, but
`buzzgen\text` cannot reach its `Error` method for the same reason.

## Statements and expressions

Lowered: assignment and `var`, compound assignment, `++`/`--`, `if`/`else` with
an init statement, `switch` with and without a tag, `for` in all three forms,
`range` over a slice, map, integer or string, `break`/`continue`, struct, slice and map
literals, index and slice expressions, calls to functions and methods, function
literals, and `len`, `append`, `make`, `new`, `min`, `max`, `delete`. `panic`
lowers to `std\panic`. `x = append(x, v...)` appends in place; any other
`append` is refused, since Go may copy where Buzz would not.

`for i, r := range s` over a string walks runes as Go does: `buzzgen\decodeRune` reads
the rune at each byte offset, and bytes that are not UTF-8 read as U+FFFD,
one byte wide.

For a private stack, `s = s[:len(s)-1]` calls the generated `popSlice` helper.
It checks for an empty stack before removing the last item in constant time.

Slices that share storage can use a generated header. Each header
records the offset, length and capacity of its window into a backing list.
For example, after `b := a[1:3]`, writing `b[0]` changes `a[1]`. Appending
within capacity writes into that list. Growing past capacity allocates a new
one. The shim doubles capacity or takes the requested length if larger.
Go leaves that choice to the implementation. A range loop keeps its starting
header and reads elements from the backing list as it goes. An append that
spreads another slice snapshots its source before writing overlapping slots.

Before emitting code, BuzzGen follows assignments, arguments and single
unnamed slice results across direct calls in the packages generated together.
If a slice needs a window, every connected parameter and result uses the same
structural type. For `[]int` that type is
`obj{data: mut [int], start: int, size: int, limit: int}`. Generate callers
and callees together so they agree on the signature. A read-only call alone
does not change a list into a header.

A slice that escapes this analysis, for example through a captured variable
or an opaque host call, keeps the plain list behavior described below.

A slice made with `make([]T, n)` starts with `n` zero values. Each element
gets its own initializer. An explicit capacity is checked against the length.
Buzz lists do not expose spare capacity.

A method on a struct lives inside its object. A pointer receiver lowers to
`mut fun`.

Buzz attaches methods only to objects. A method on a named scalar or an enum
lowers to a function that takes the receiver first, named for the type and the
method: `func (c Cents) Share(bp int) Cents` becomes
`fun CentsShare(c: int, bp: int) > int`, called as `CentsShare(c, bp: 1250)`.
A pointer receiver on such a type is refused.

## Standard library

| Go                                                                                                                                          | Buzz                                                                            |
| ------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------- |
| `fmt.Sprintf`, `fmt.Errorf` with `%s %v %d %q %w %%`                                                                                        | string interpolation                                                            |
| a width, with the `-` and `0` flags (`%5d`, `%-6s`, `%02d`)                                                                                 | `buzzgen\pad`                                                                   |
| a value with a `String` method under `%s` or `%v`                                                                                           | its `String` is called, as fmt calls it                                         |
| `strings.ToLower ToUpper TrimSpace HasPrefix HasSuffix Repeat Contains Index ReplaceAll Split Join EqualFold TrimPrefix TrimSuffix Compare` | `str` and list methods                                                          |
| `before, after, found := strings.Cut(s, sep)`                                                                                               | one `indexOf` and two `sub` calls                                               |
| `strings.Builder` with `WriteString WriteByte Reset Len String`                                                                             | a `str` variable; a write assigns the longer text                               |
| `strconv.Itoa FormatBool FormatInt(_, 10)`                                                                                                  | string interpolation                                                            |
| `strconv.Atoi ParseInt(_, 10, _)`                                                                                                           | `buzzgen\atoi`, which throws                                                    |
| `strconv.ParseUint(_, 10, bits)`                                                                                                            | `buzzgen\parseUint`, which throws on a sign, a non-digit or a value past `bits` |
| `strconv.Quote`                                                                                                                             | `buzzgen\quote`                                                                 |
| `slices.Contains Index Clone Sort`                                                                                                          | list methods                                                                    |
| `slices.SortFunc ContainsFunc IndexFunc`                                                                                                    | `buzzgen\sortFunc`, `containsFunc`, `indexFunc`                                 |
| `cmp.Compare`, `errors.New`, `errors.Is`                                                                                                    | inline, or the `buzzgen` module                                                 |

Any other format verb, and any other call into these packages, is refused with
`lacks: buzzgen`. `strconv.ParseUint` accepts at most 47 bits of value, the
range of a Buzz `int`.

## What Buzz lacks

Each row is refused, never emulated. The last column is what would close it.

| Go                                               | Gap name                | What Buzz would need                                                                                                           |
| ------------------------------------------------ | ----------------------- | ------------------------------------------------------------------------------------------------------------------------------ |
| `defer`                                          | `defer`                 | a block-exit hook, or `try`/`finally`, so cleanup runs on every return and throw                                               |
| `go f()`                                         | `goroutine`             | preemptive or parallel tasks; fibers are cooperative and cannot stand in for code that relies on running in parallel           |
| `chan T`, send, receive                          | `channel`               | a typed queue two fibers can block on                                                                                          |
| `select`                                         | `select`                | a wait over several such queues                                                                                                |
| `&x` of a local or a field                       | `address-of`            | a reference to a variable; only `&T{}` lowers, since an object is already a reference                                          |
| `*T` param that may be nil                       | `nil pointer parameter` | a parameter of mutable type cannot be nullable (`mut T?` is refused in a parameter), so a pointer parameter lowers as non-null |
| nil function value                               | `nil function value`    | `fun () > T?` reads as a function returning `T?`; a function type has no nullable spelling                                     |
| `f(xs ...T)`                                     | `variadic parameter`    | variadic parameters in script functions; only host functions take them                                                         |
| a typed nil in an interface                      | `interface type`        | a nil object that still carries its type, so a nil `*T` in an interface is not a nil interface                                 |
| struct passed or assigned by value, then written | `struct value copy`     | a value type, or a structural clone; an object is a reference, so a write would reach the original                             |
| struct `==`                                      | `struct value copy`     | structural equality; object `==` is identity                                                                                   |
| struct, pointer or nullable map key              | `map key`               | value keys with structural hashing                                                                                             |
| `recover`                                        | `panic and recover`     | a panic that can be caught                                                                                                     |
| `goto`, labels, `fallthrough`                    | `goto and labels`       | labeled loops                                                                                                                  |
| integer constant past 48 bits                    | `integer out of range`  | 64-bit integers                                                                                                                |
| named scalar keeps its name                      | not refused             | a typedef: `type Cents int64` lowers to `int`, so the name is lost in signatures                                               |
| `Kind(s)` keeps an unknown value                 | not refused             | an open enum; the lowering stops the program on an unknown value                                                               |

Calls into `sync`, `sync/atomic`, `context`, `runtime`, `unsafe`, `reflect` and
`os/signal` are language gaps as well.

## HTTP clients

BuzzGen lowers Go client calls to the host's `http` module. A generated package
imports it through its shim only when it uses HTTP. The host supplies credentials,
network policy and request limits. Generating code makes no network requests.

Use `http.Get`, `http.Head`, `http.Post` or build a request with
`http.NewRequest` or `http.NewRequestWithContext` and send it with
`http.DefaultClient.Do` or a client with a timeout. Pass a nil body or construct
a string or byte reader at the call. Use `Header.Set`, `Header.Get` and
`Header.Del` for individual fields. Read `StatusCode` even when the error
is nil. A server can return an HTTP error status with a useful body.

The host buffers and closes the response. `io.ReadAll(resp.Body)` consumes
that buffer. Network reads therefore fail at the request, and the host exposes
one value per header. The host context governs cancellation. Custom transports,
streaming bodies and HTTP servers need additional host support.

## Missing libraries

A call into one of these is refused with `lacks: library`. A host that has the
module maps it through the registry.

| Go package                          | What is missing                                                               |
| ----------------------------------- | ----------------------------------------------------------------------------- |
| `time`                              | system access: the clock, sleep and zones wait on the host-modules design     |
| `log/slog`                          | a structured log                                                              |
| `net/http`                          | streaming and server APIs beyond the hosted client                             |
| `database/sql`                      | a SQL driver reachable from Buzz; sql.ErrNoRows is lowered                    |
| `net/url`                           | url.Parse and url.Values need a *url.URL; escaping is lowered                 |
| `io`, `io/fs`, `bufio`              | a Reader and Writer to pass around; a file system interface                   |
| `net`, `net/netip`                  | sockets, interface addresses, an address type                                 |
| `encoding/json`                     | decoding into a declared object by field tags; std serialize decodes to Boxed |
| `encoding/csv`                      | a csv writer                                                                  |
| `image`, `image/jpeg`, `image/draw` | image decoding and drawing                                                    |
| `unicode/utf8`                      | rune iteration                                                                |
| `crypto/rand`                       | a cryptographic random source                                                 |
| `regexp`                            | regular expressions                                                           |
| any third-party module              | the module itself, lowered or bound                                           |

`os`, `path/filepath`, `bytes` and `math` have Buzz std modules that buzzgen
does not map yet; those refusals say so.

## Families

Each kind of Go the lowering handles as a unit is a family: one file
`buzzgen/<name>.go` and its suite `buzzgen/<name>_test.go`. `familyList` in
`family.go` names them all. A family reaches the core two ways.

| Way     | What the family writes                                                                                      | Who calls it                                                                          |
| ------- | ----------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------- |
| a key   | an entry in `calls`, `methods`, `multi`, `rewrites`, `members`, `types` or `packages` of its `family` value | the core looks the Go name up; two families claiming one key panic at start           |
| a hook  | a function or `fn` method in its file, named in the fan-out table                                           | the core calls it at the one place it met the construct                               |
| support | Buzz text in `support`, with `needs` for the families that text calls                                       | `f.u.helper("<name>")` puts it in `gen/shim`; a module that uses none imports nothing |

A hook that still refuses is an honest stub: it returns the refusal the core
returned before the seam, word for word. Closing a gap means writing the
lowering in the hook's body. `lowering` in `family_test.go` gives every suite
`refuses`, to pin a stub, and `agree`, which runs a `Probe` function in Go and
in Buzz and requires the same text from both.

## Inventory

Every refusal the code can make, by family. Cost is what the lowering adds at
run time. Verdict: **gen** closes in buzzgen alone; **decide** closes in
buzzgen but changes something the owner must choose (see Decisions);
**blocked** needs Buzz or a library to change.

### Language

| Family        | Go                                                                                                                    | Lowering that keeps Go's behavior                                                                                                  | Cost                            | Verdict                                                                                                             |
| ------------- | --------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------- | ------------------------------- | ------------------------------------------------------------------------------------------------------------------- |
| `runes`       | `for i, r := range s`                                                                                                 | closed: a `while` over byte offsets and `buzzgen\decodeRune`                                                                       | one call per rune               | done                                                                                                                |
| `operators`   | `a &^ b`, `a &^= b`                                                                                                   | `a & ~b`                                                                                                                           | none                            | gen                                                                                                                 |
| `operators`   | `min`, `max` of calls, or of more than two                                                                            | bind each operand to a temp first, then fold                                                                                       | none                            | gen                                                                                                                 |
| `init`        | `func init()`                                                                                                         | a function per init and a top-level `final` that calls it, after the package's variables; imports already run in dependency order  | none                            | gen                                                                                                                 |
| `init`        | package variable from a multi-value call, or whose value needs statements                                             | the same wrapper function; emit variables in the order `types.Info.InitOrder` gives                                                | none                            | gen                                                                                                                 |
| `local_types` | a type declared in a function, an anonymous struct                                                                    | hoist to the top level under a name built from the function, one object per distinct struct shape                                  | none                            | gen                                                                                                                 |
| `funcvalues`  | method value `t.M`, method expression `T.M`                                                                           | a function literal that binds the receiver once, as Go does                                                                        | one closure                     | gen                                                                                                                 |
| `funcvalues`  | a literal called where written, named results in a literal                                                            | bind to a temp; reuse the named-result lowering of functions                                                                       | none                            | gen                                                                                                                 |
| `variadic`    | `f(xs ...T)`, `f(a, b)`, `f(xs...)`, variadic literal and type                                                        | the parameter is a list; a call packs its arguments, a spread passes the list itself                                               | one list per call, as in Go     | gen                                                                                                                 |
| `results`     | `(T, bool)` where T is nullable                                                                                       | return the object the tuple rule already builds, with `ok` as a field                                                              | one object per call             | gen                                                                                                                 |
| `results`     | an error or `(T, bool)` call used as an operand                                                                       | hoist the call to a temp before the statement, with the operands Go evaluates before it                                            | none                            | gen                                                                                                                 |
| `labels`      | labeled `break` and `continue`                                                                                        | a flag per label, tested after each loop the jump leaves                                                                           | one test per loop exit          | gen                                                                                                                 |
| `labels`      | `fallthrough`, `break` in a switch arm                                                                                | a `matched` flag carried from arm to arm; the arms inside a one-pass block the break leaves by flag                                | one test per arm                | gen                                                                                                                 |
| `labels`      | `goto`                                                                                                                | a forward jump is a flag and a skipped block; a backward jump needs a state loop                                                   | a dispatch per jump             | gen, rare                                                                                                           |
| `loops`       | init or post that is not one statement, `range` into existing variables                                               | a `while` with the init before it and the post before every `continue`                                                             | none                            | gen                                                                                                                 |
| `loops`       | `range` over a function iterator                                                                                      | call it with the body as the yield function; `break` returns false, `return` sets a flag                                           | one call per element            | gen                                                                                                                 |
| `generics`    | generic functions and types, instantiation, type parameters                                                           | one lowered copy per instantiation the program makes, from `types.Info.Instances`                                                  | code size                       | gen                                                                                                                 |
| `defer`       | `defer`                                                                                                               | a list of closures per call; run it before each return and in a `catch` that rethrows                                              | one closure per defer           | gen for returns and thrown errors; under a Go panic it waits on Decisions 4                                         |
| `defer`       | `recover`                                                                                                             | catch the thrown panic value in the deferred call                                                                                  | none                            | decide (4)                                                                                                          |
| `values`      | struct assigned, passed, returned or ranged by value, then written; a value receiver that writes; `*p` read as a copy | a generated `copy` per struct, called where Go copies and skipped where the source is fresh                                        | one object per copy Go makes    | gen                                                                                                                 |
| `values`      | struct `==`                                                                                                           | a generated `equals` per comparable struct                                                                                         | one call                        | gen                                                                                                                 |
| `pointers`    | `&x` of a local, `*int`, `new(int)`, `*p = v`, pointer receiver on a scalar                                           | a variable whose address is taken lives in a generated one-field box from its declaration                                          | one object per such variable    | gen                                                                                                                 |
| `pointers`    | `&s.f`, `&xs[i]`                                                                                                      | a box holding a getter and a setter; comparing two such pointers stays refused                                                     | two closures                    | gen                                                                                                                 |
| `pointers`    | `*r = T{...}` on the receiver                                                                                         | assign field by field                                                                                                              | none                            | gen                                                                                                                 |
| `embedding`   | embedded pointer, embedded non-struct, a literal naming the embedded field, `b.A` as a value, promoted methods        | keep the embedded value as a field and reach promoted names through it                                                             | none                            | decide (6): it changes the object's shape                                                                           |
| `interfaces`  | comparing one, a type switch or assertion on one, a conversion between two, a method value                            | `==`, `is` and `as?` against the objects declaring the protocol; a method value as a closure over the unwrapped receiver           | one test per case               | gen; `is` and `as?` blocked: gopherbuzz answers false and null for a declared protocol, where upstream answers true |
| `interfaces`  | a value implementer, an implementer by an embedded field, embedded interfaces                                         | a copy at the conversion; the promoted method written on the outer object; the embedded interface's methods listed in the protocol | one object per conversion       | gen                                                                                                                 |
| `interfaces`  | a named scalar stored in an interface                                                                                 | box it in a generated object at the conversion, so its type survives                                                               | one object per conversion       | gen                                                                                                                 |
| `mapkeys`     | struct or array key                                                                                                   | key the map by a generated text encoding and keep the key beside the value                                                         | one string per access           | gen                                                                                                                 |
| `mapkeys`     | pointer key                                                                                                           | a hidden serial number per object as the key                                                                                       | one field per object            | gen                                                                                                                 |
| `enumconv`    | enum to enum, bytes to enum                                                                                           | through the enum's `value` and the other's constructor                                                                             | none                            | gen                                                                                                                 |
| `enumconv`    | a constant or a string that is no case                                                                                | Go keeps it; an enum cannot                                                                                                        | none                            | decide (3)                                                                                                          |
| `integers`    | `int8(n)` and other narrowing conversions                                                                             | `buzzgen\wrap(n, bits, signed)`                                                                                                    | arithmetic per conversion       | gen                                                                                                                 |
| `integers`    | sized and unsigned arithmetic that overflows                                                                          | the same wrap after each `+`, `-`, `*`, `<<` on a sized type                                                                       | arithmetic per operation        | gen, see Footguns                                                                                                   |
| `integers`    | a constant or a value past 48 bits                                                                                    | none inside a Buzz int                                                                                                             |                                 | decide (1)                                                                                                          |
| `slices`      | `copy`, `clear`, `[]T{5: v}`, array `==`                                                                              | support functions that fill, copy, clear and compare                                                                               | linear, as in Go                | gen                                                                                                                 |
| `slices`      | `append` used as a value, `cap`, `s[a:b:c]`, a slice of a slice that is written                                       | needs the slice to share its array as Go's does                                                                                    |                                 | decide (2)                                                                                                          |
| `nil`         | `xs == nil`, `nil` as a slice or map                                                                                  | Go tells nil from empty; a Buzz list cannot be null without a nullable type                                                        |                                 | decide (5)                                                                                                          |
| `nil`         | a function compared to nil, a nil function value                                                                      | keep such a variable in a generated nullable box                                                                                   | one object                      | gen                                                                                                                 |
| `nil`         | `nil` for a pointer parameter                                                                                         | Buzz refuses a nullable mutable parameter; pass `any?` and cast inside                                                             | one cast                        | gen, or blocked on Buzz for the plain spelling                                                                      |
| `bytes`       | `[]byte(s)`, `string(b)`, `[]rune(s)`, `string(runes)`                                                                | support functions over `str.byte` and std buffer; `string(n)` and `WriteByte` through a rune encoder, since `std\char` is not Go's | linear                          | gen, after `slices`                                                                                                 |
| `concurrency` | `go`, channels, `select`, `sync`, `context`                                                                           | a scheduler in the support module: a goroutine is a fiber, a channel a queue fibers park on                                        | a switch per blocking operation | decide (7)                                                                                                          |

### Standard library

| Family        | Refused today                                                                                                                          | Lowering                                                                                                               | Verdict                                      |
| ------------- | -------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------- | -------------------------------------------- |
| `fmt`         | verbs past `%s %v %d %q %f %w`, flags past `-` and `0`, `Sprint`, `Sprintln`, `Print*`, `Fprintf`, `print`, `println`                  | support functions per verb; printing through std io                                                                    | gen; `%v` of an interface after `interfaces` |
| `strings`     | the rest of the package, `Builder.WriteRune`, `Grow`, `Write`, `Reader`, `Replacer`                                                    | `str` methods and support functions                                                                                    | gen; rune-wise calls after `utf8`            |
| `strconv`     | other bases, `ParseFloat`, `ParseBool`, `FormatFloat`, `Unquote`, `Append*`                                                            | support functions                                                                                                      | gen; 64-bit ranges wait on Decisions 1       |
| `collections` | the rest of `slices`, `maps`, `sort`, `cmp`                                                                                            | list and map methods, support functions                                                                                | gen; `sort.Interface` after `interfaces`     |
| `errors`      | `errors.As`, `Join`, `Unwrap`, a custom error's `Error` under `buzzgen\text`                                                           | dispatch on the declared type; sql.ErrNoRows is one support value                                                      | gen, after `interfaces` and `pointers`       |
| `math`        | all of `math`                                                                                                                          | std math; constants past 48 bits wait on Decisions 1                                                                   | gen                                          |
| `utf8`        | `unicode/utf8`                                                                                                                         | on `decodeRune` and a rune encoder                                                                                     | gen, after `bytes`                           |
| `utf8`        | `unicode` classes                                                                                                                      | needs the Unicode tables as a Buzz module                                                                              | blocked: library                             |
| `urls`        | `url.Parse`, `url.Values`, the rest of `net/url`                                                                                       | escape and unescape as support functions; a `*url.URL` needs the url host module's object                              | gen; `url.Parse` blocked: library            |
| `uuid`        | `NewV7`, `New`, the rest of google/uuid                                                                                                | `UUID` as its text; `NewString` draws from `std\random`, not a cryptographic source                                    | gen                                          |
| `files`       | `os`, `io`, `io/fs`, `bufio`, `path/filepath`                                                                                          | std os, fs and io; a Reader or Writer passed around needs `interfaces`                                                 | gen for paths, files and the environment     |
| `hosted`      | `time`, `log/slog`, `net/http`, `database/sql`, `net`, `net/netip`, `encoding/json`, `encoding/csv`, `image*`, `crypto/rand`, `regexp` | each needs a Buzz module or a host module mapped through the registry; a package that gains one becomes its own family | blocked: library                             |
| `hosted`      | `unsafe`, `runtime`, `os/signal`, `reflect`                                                                                            | nothing to lower to; `reflect` over declared types could be generated tables                                           | blocked: Buzz                                |

### Core

These stay in the core files and belong to no family: a function with no Go
body, the catch-all for a statement, expression, constant or type no case
names, a field the mirror leaves out, a variable whose type has no zero, and
the refusal a caller inherits from a refused callee. The first is the only
one that cannot close: there is no Go to read.

## Footguns

Go that lowers today without a refusal and does not behave as Go does. Each
belongs to the family named, which closes it with its gap.

| Family       | Go                                                                 | What the Buzz does instead                                                 |
| ------------ | ------------------------------------------------------------------ | -------------------------------------------------------------------------- |
| `slices`     | `b := a[i:j]`, then a write through `b`                            | `b` is a copy, so `a` does not change                                      |
| `slices`     | `x = append(x, v)` while another slice shares `x`'s array          | appends in place every time; Go copies only past capacity                  |
| `slices`     | `var a [4]int`; `b := a`                                           | the array starts empty, not four zeros, and `b` is the same list           |
| `slices`     | `s[i:j]` past the end                                              | clamps; Go panics                                                          |
| `values`     | a struct copied from a place the fresh-value analysis does not see | both names reach one object                                                |
| `values`     | a closure in a three-clause `for` capturing the loop variable      | every closure sees one variable; Go has one per iteration                  |
| `integers`   | `uint8`, `int32` and other sized arithmetic that overflows         | no wrap                                                                    |
| `integers`   | `int` arithmetic past 48 bits                                      | whatever a Buzz int does there                                             |
| `bytes`      | `string(n)` and `Builder.WriteByte(b)` for 128 and up              | `std\char` writes the UTF-8 of a code point and errors on one that is none |
| `bytes`      | a string constant holding bytes that are not UTF-8                 | each such byte is written as U+FFFD                                        |
| `enumconv`   | `Kind(s)` where `s` is no case                                     | the program stops; Go carries the value on                                 |
| `errors`     | `err.Error()` on a custom error type                               | `buzzgen\text` does not call the type's `Error`                            |
| `interfaces` | a type assertion to a named scalar                                 | the name is lost, so any value of the underlying type matches              |
| `embedding`  | a method promoted from an embedded struct                          | the call names a method the object does not have                           |
| `init`       | package variables that depend on a later one                       | written in source order; Go orders by dependency                           |
| `strings`    | `strings.EqualFold`                                                | compares lowercased text; Go folds by Unicode simple folding               |
| `nil`        | a write to a nil map                                               | succeeds; Go panics                                                        |
| core         | a local or a field named like a generated temp                     | the names can collide                                                      |
| core         | every lowered module                                               | nothing checks that the Buzz written compiles                              |

## Decisions

Each changes behavior someone can observe, or the shape of generated code a
Buzz caller already uses. buzzgen takes none of them on its own.

1. **Integers past 48 bits.** (a) Keep refusing constants and leave overflow
   alone, as today. (b) Check every `int` and `int64` operation and panic past
   48 bits: exact where it runs, slower everywhere. (c) Give Buzz a 64-bit
   int. (d) Carry 64-bit values as a pair in the support module: exact and
   slow.
2. **Slices.** (a) A slice object in the support module holding the array, an
   offset, a length and a capacity: exact, changes every slice-typed
   signature, costs an add per index. (b) Stay on plain lists and refuse what
   an alias analysis cannot prove safe: no cost, and some Go stays refused.
3. **Enums.** (a) Keep `enum<str>` and stop on an unknown value, as today.
   (b) Lower a named string type to `str` and its constants to `final`s: exact,
   and the Buzz enum is gone from generated signatures.
4. **Panics.** (a) Keep `std\panic`: `defer` does not run under it and
   `recover` stays refused. (b) Throw a `Panic` object: `defer` and `recover`
   are exact, and every function that can panic is declared `!> any`.
5. **Nil slices and maps.** (a) Treat nil as empty: `xs == nil` becomes a
   length test, wrong for an empty slice that is not nil. (b) Lower slices and
   maps as nullable: exact, with a null test at each use and new signatures.
6. **Embedding.** (a) Keep inlining the embedded struct's fields and refuse
   what needs the struct as a value. (b) Keep it as a field: exact, and the
   generated object's fields move under it.
7. **Goroutines.** (a) Keep refusing. (b) Run them as fibers under a scheduler
   in the support module: one legal Go schedule, without parallel speed, and
   a loop that waits on another goroutine without blocking never ends.

## Fan-out

One row per family still open, each a worker's whole write set. Every row
fills what its file already declares: the hooks named here, and the keys of
its `family` value. Its check is
`magus run test libs/gopherbuzz -- -run 'Test<Name>'`.

| Row           | Files                                                                                                                                                                        | Fills                                                                                                                                                                                                                                                                                                                                                                                                                                    | After                                            |
| ------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------ |
| `moves`       | the core set below, and each family file a move lands in                                                                                                                     | moves, with no change in output: `switchStmt`, `ifChain`, `armBody`, `refuseBreakIn` to `labels`; `forStmt` and the `range` arms to `loops`; `sliceExpr`, `appendStmt`, `listType` to `slices`; `typeSwitch` to `interfaces`; `isStructValue`, `place`, `rootsAtReceiver`, `refuseValueReceiverWrites` and the fresh marking to `values`; `fieldMember` and the embedding walk of `objectFields` to `embedding`; `narrows` to `integers` | first, alone                                     |
| `operators`   | `operators.go`, `operators_test.go`                                                                                                                                          | `andNot`, `andNotAssign`, `minMax`                                                                                                                                                                                                                                                                                                                                                                                                       | `moves`                                          |
| `init`        | `init.go`, `init_test.go`                                                                                                                                                    | `initFunc`, `valuesFromCall`, `valueNeedsStatements`                                                                                                                                                                                                                                                                                                                                                                                     | `moves`                                          |
| `local_types` | `local_types.go`, `local_types_test.go`                                                                                                                                      | `localType`, `anonStructLit`, `anonStructType`                                                                                                                                                                                                                                                                                                                                                                                           | `moves`                                          |
| `funcvalues`  | `funcvalues.go`, `funcvalues_test.go`                                                                                                                                        | `methodValue`, `methodExpr`, `namedResultsLit`, `callLiteral`                                                                                                                                                                                                                                                                                                                                                                            | `moves`                                          |
| `variadic`    | `variadic.go`, `variadic_test.go`                                                                                                                                            | `variadicFunc`, `variadicLit`, `variadicSpread`, `variadicCall`, `variadicFuncType`                                                                                                                                                                                                                                                                                                                                                      | `moves`; after `slices` if Decisions 2 picks (a) |
| `results`     | `results.go`, `results_test.go`                                                                                                                                              | `optionalOfNullable`, `raisingInExpr`, `optionalInExpr`                                                                                                                                                                                                                                                                                                                                                                                  | `moves`                                          |
| `labels`      | `labels.go`, `labels_test.go`                                                                                                                                                | `labeledJump`, `jump`, `labeled`, `fallthroughStmt`, `switchBreak`                                                                                                                                                                                                                                                                                                                                                                       | `moves`                                          |
| `loops`       | `loops.go`, `loops_test.go`                                                                                                                                                  | `forInit`, `forPost`, `forPostKind`, `rangeAssign`, `rangeFunc`                                                                                                                                                                                                                                                                                                                                                                          | `labels`: both write loop exits                  |
| `generics`    | `generics.go`, `generics_test.go`                                                                                                                                            | `genericFunc`, `genericType`, `lowerTypeParam`, `genericInstance`, `genericInstanceCall`, `genericCall`                                                                                                                                                                                                                                                                                                                                  | `moves`                                          |
| `defer`       | `defer.go`, `defer_test.go`                                                                                                                                                  | `deferStmt`, `recoverStmt`, `recoverValue`                                                                                                                                                                                                                                                                                                                                                                                               | `moves`; `recover` after Decisions 4             |
| `values`      | `values.go`, `values_test.go`                                                                                                                                                | `valueReceiverWrite`, `fieldOfCopy`, `pointerMethodOnCopy`, `structEqual`                                                                                                                                                                                                                                                                                                                                                                | `moves`                                          |
| `pointers`    | `pointers.go`, `pointers_test.go`                                                                                                                                            | `takeAddress`, `star`, `assignThroughPointer`, `assignReceiver`, `newScalar`, `scalarPointer`, `scalarPointerMethod`                                                                                                                                                                                                                                                                                                                     | `values`: `*p` copies                            |
| `embedding`   | `embedding.go`, `embedding_test.go`                                                                                                                                          | `embeddedInLiteral`, `embeddedPointer`, `embeddedNonStruct`                                                                                                                                                                                                                                                                                                                                                                              | Decisions 6; `values`                            |
| `interfaces`  | `interfaces.go`, `interfaces_test.go`                                                                                                                                        | `interfaceDecl`, `interfaceType`, `interfaceCall`                                                                                                                                                                                                                                                                                                                                                                                        | `moves`                                          |
| `mapkeys`     | `mapkeys.go`, `mapkeys_test.go`                                                                                                                                              | `mapWithKey`                                                                                                                                                                                                                                                                                                                                                                                                                             | `values`: a key is copied                        |
| `enumconv`    | `enumconv.go`, `enumconv_test.go`                                                                                                                                            | `enumToEnum`, `scalarToEnum`, `unknownCase`                                                                                                                                                                                                                                                                                                                                                                                              | Decisions 3 for `unknownCase`                    |
| `integers`    | `integers.go`, `integers_test.go`                                                                                                                                            | `intOutOfRange`, `narrowing`                                                                                                                                                                                                                                                                                                                                                                                                             | Decisions 1 for `intOutOfRange`                  |
| `slices`      | `slices.go`, `slices_test.go`                                                                                                                                                | `appendValue`, `appendCopies`, `capValue`, `copyValue`, `copyStmt`, `clearStmt`, `makeLen`, `fullSlice`, `sparseLiteral`, `arrayEqual`                                                                                                                                                                                                                                                                                                   | Decisions 2; `values`                            |
| `nil`         | `nil.go`, `nil_test.go`                                                                                                                                                      | `nilValue`, `nilCompare`, `nilFuncCompare`, `nilPointerArg`                                                                                                                                                                                                                                                                                                                                                                              | Decisions 5; `slices`                            |
| `bytes`       | `bytes.go`, `bytes_test.go`                                                                                                                                                  | `otherConversion`; `packages["bytes"]` to `calls`                                                                                                                                                                                                                                                                                                                                                                                        | `slices`                                         |
| `concurrency` | `concurrency.go`, `concurrency_test.go`                                                                                                                                      | `goStmt`, `selectStmt`, `sendStmt`, `receiveStmt`, `receiveOk`, `receiveValue`, `makeChan`, `closeChan`, `rangeChan`, `chanType`; `sync`, `context`                                                                                                                                                                                                                                                                                      | Decisions 7                                      |
| `fmt`         | `fmt.go`, `fmt_test.go`                                                                                                                                                      | `calls` for the rest of `fmt`, `printStmt`                                                                                                                                                                                                                                                                                                                                                                                               | `moves`; `interfaces` for `%v` of one            |
| `strings`     | `strings.go`, `strings_test.go`                                                                                                                                              | `calls`, `rewrites`, `methods` for the rest of `strings`                                                                                                                                                                                                                                                                                                                                                                                 | `moves`; `utf8` for rune-wise calls              |
| `strconv`     | `strconv.go`, `strconv_test.go`                                                                                                                                              | `calls` for the rest of `strconv`                                                                                                                                                                                                                                                                                                                                                                                                        | `moves`                                          |
| `collections` | `collections.go`, `collections_test.go`                                                                                                                                      | `calls`, `rewrites` for `slices`, `maps`, `sort`, `cmp`                                                                                                                                                                                                                                                                                                                                                                                  | `moves`; `interfaces` for `sort.Interface`       |
| `errors`      | `errors.go`, `errors_test.go`                                                                                                                                                | `calls` for `errors.As`, `Join`, `Unwrap`; `text` in its support                                                                                                                                                                                                                                                                                                                                                                         | `interfaces`, `pointers`                         |
| `math`        | `math.go`, `math_test.go`                                                                                                                                                    | `packages["math"]` to `calls`, `rewrites`, `members`                                                                                                                                                                                                                                                                                                                                                                                     | `moves`                                          |
| `utf8`        | `utf8.go`, `utf8_test.go`                                                                                                                                                    | `packages["unicode/utf8"]` to `calls`                                                                                                                                                                                                                                                                                                                                                                                                    | `bytes`, for the rune encoder                    |
| `files`       | `files.go`, `files_test.go`                                                                                                                                                  | its `packages` to `calls`, `members`, `types`                                                                                                                                                                                                                                                                                                                                                                                            | `moves`; `interfaces` for Reader and Writer      |
| `hosted`      | `hosted.go`, `hosted_test.go`                                                                                                                                                | a package leaves `packages` when a Buzz module answers it                                                                                                                                                                                                                                                                                                                                                                                | a library per package                            |
| `verify`      | `verify_test.go`, new                                                                                                                                                        | a check that every module a suite lowers compiles as Buzz                                                                                                                                                                                                                                                                                                                                                                                | `moves`                                          |
| `core`        | `function.go`, `expr.go`, `lower.go`, `typemap.go`, `stdlib.go`, `registry.go`, `support.go`, `refuse.go`, `family.go`, `family_test.go`, `lower_test.go`, `docs/buzzgen.md` | integration: a hook's new signature or call site, a new family's line in `familyList`, the catch-alls, the tables in this file                                                                                                                                                                                                                                                                                                           | last, and between waves                          |

Order. `moves` runs first and alone, since it writes the core files and the
family files at once. After it, every row whose last column names only
`moves` forks together. The chains are `values` then `pointers`, `mapkeys`,
`embedding` and `slices`; `slices` then `nil` and `bytes`; `bytes` then `utf8`;
`labels` then `loops`; `interfaces` then `errors`. A row waiting on a decision
does not fork until the owner has made it. A row that needs a hook to take
another argument, or a new call site, reports it and stops: that edit is
`core`'s.

Disjoint. No file is in two rows: a family row is its own two files and
`core` is the rest. `magus describe file` over the union of every row's paths
reports each path as `source` and none as a generated output. The overlaps it
lists are the targets that read all of them: `test`, `lint`, `format` and the
generators that scan Go files.

# buzzgen: Go to Buzz

buzzgen lowers the declarations of Go packages to Buzz modules. It reads the
packages through `go/packages`, so a type is whatever `go/types` says it is: an
alias, a named scalar, a struct from another package.

```sh
buzzgen --dir ~/src/app ./internal/...
```

Each package's module is written to a `gen` folder beside the package:
`internal/inventory` becomes `internal/inventory/gen/inventory.buzz`, imported as
`internal/inventory/gen/inventory`. A module that needs Go's error values or a
helper imports `gen/buzzgen`, which the command writes at the Go module root.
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

A generated module imports another generated module under an alias. An
unaliased import merges the imported names into the importer, and two modules
that export one name would then call each other's function.

## Types

| Go                                       | Buzz                                                    |
| ---------------------------------------- | ------------------------------------------------------- |
| `bool`, `string`                         | `bool`, `str`                                           |
| every integer type, `rune`, `byte`       | `int`                                                   |
| `float32`, `float64`                     | `double`                                                |
| `struct`                                 | `mut` object; exported and unexported fields alike      |
| `*T` where T is a struct                 | the same object, nullable: `mut T?`                     |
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

`errors.As` is refused: Buzz's `is` and `as?` do not match a protocol, so
there is no way to ask whether a wrapped error is of a declared type. A custom
error type lowers as an object, but `buzzgen\text` cannot reach its `Error`
method for the same reason.

## Statements and expressions

Lowered: assignment and `var`, compound assignment, `++`/`--`, `if`/`else` with
an init statement, `switch` with and without a tag, `for` in all three forms,
`range` over a slice, map or integer, `break`/`continue`, struct, slice and map
literals, index and slice expressions, calls to functions and methods, function
literals, and `len`, `append`, `make`, `new`, `min`, `max`, `delete`. `panic`
lowers to `std\panic`. `x = append(x, v...)` appends in place; any other
`append` is refused, since Go may copy where Buzz would not.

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
| interface types                                  | `interface type`        | `is` and `as?` that match a protocol, so a type switch and an interface-typed value can dispatch                               |
| struct passed or assigned by value, then written | `struct value copy`     | a value type, or a structural clone; an object is a reference, so a write would reach the original                             |
| struct `==`                                      | `struct value copy`     | structural equality; object `==` is identity                                                                                   |
| struct, pointer or nullable map key              | `map key`               | value keys with structural hashing                                                                                             |
| `recover`                                        | `panic and recover`     | a panic that can be caught                                                                                                     |
| `goto`, labels, `fallthrough`                    | `goto and labels`       | labeled loops                                                                                                                  |
| `for _, r := range s`                            | `range over a string`   | rune iteration over `str`                                                                                                      |
| integer constant past 48 bits                    | `integer out of range`  | 64-bit integers                                                                                                                |
| named scalar keeps its name                      | not refused             | a typedef: `type Cents int64` lowers to `int`, so the name is lost in signatures                                               |
| `Kind(s)` keeps an unknown value                 | not refused             | an open enum; the lowering stops the program on an unknown value                                                               |

Calls into `sync`, `sync/atomic`, `context`, `runtime`, `unsafe`, `reflect` and
`os/signal` are language gaps as well.

## Missing libraries

A call into one of these is refused with `lacks: library`. A host that has the
module maps it through the registry.

| Go package                          | What is missing                                                               |
| ----------------------------------- | ----------------------------------------------------------------------------- |
| `time`                              | a time module: instant, duration arithmetic, zone, formatting                 |
| `log/slog`                          | a structured log                                                              |
| `net/http`                          | an HTTP server; magus hosts a client module outside gopherbuzz/std            |
| `database/sql`                      | a SQL driver reachable from Buzz                                              |
| `net/url`                           | magus hosts a url module outside gopherbuzz/std                               |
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

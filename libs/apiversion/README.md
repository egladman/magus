# apiversion

Use this package when a reader needs to know which version of a record it
received. For example, a widget with a size of 3 looks like this on disk.

```json
{
  "api_version": "example.widget/v1alpha1",
  "kind": "Widget",
  "metadata": { "name": "w" },
  "spec": { "size": 3 }
}
```

Define `Kind()` and `APIVersion()` on the Go type for `spec`.
`New(metadata, spec)` fills in the header. A reader can compare that header
with `SpecHeader[S]()` before interpreting the payload.

[The widget tests](object_test.go) show how to add a record type.
[Version validation](api_version.go) defines the accepted version strings.

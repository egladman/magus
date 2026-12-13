# text

Use [plural](plural/plural.go) when a count changes the wording of a message.

```go
plural.Count(1, "target", "targets") // "1 target"
plural.Count(0, "target", "targets") // "0 targets"
```

Use `plural.Word` when the message already includes the number.
Supply both forms so irregular plurals work too.

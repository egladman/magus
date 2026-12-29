# Embedded language comparison

This Go module runs the same workloads in several embedded runtimes.
Its [go.mod](go.mod) points to the local gopherbuzz checkout and keeps
the other runtimes out of the VM's dependencies.

Run one comparison from this directory.

```sh
GOWORK=off go test -run='^$' -bench='LoopSum/Warm' -benchmem .
```

Compare engines under the same protocol. Warm runs reuse the VM. Other runs
can include the cost of creating one for each call.
See [the benchmark driver](comparison_test.go) and [recorded results](results.md)
for the optional C engines.

# gopherbuzz benchmarks

Choose a benchmark that isolates your change. Process startup can mask
a faster interpreter loop.

| Question                                                         | Suite                             |
| ---------------------------------------------------------------- | --------------------------------- |
| How does handwritten Buzz compare with Go?                       | [Baseline](baseline/)             |
| What does translating Go to Buzz cost?                           | [buzzgen](buzzgen/)               |
| How does embedding Buzz compare with other runtimes?             | [Embedded languages](comparison/) |
| How fast does a complete script run in each Buzz implementation? | [Upstream](upstream/)             |

For a change to one VM operation, start with a [VM benchmark](../vm/).
Keep the build tags, input, and machine fixed when comparing revisions.

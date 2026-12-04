### Added

- **A reply hands the person shell work as one block.** The built-in stop rule
  `reply-blocks` refuses a stop once when its reply holds more than one runnable shell
  block, or when it hands a block and the session's previous stop handed one too with no
  message from the person between them. One block passes whatever it holds, `a && b`
  included. The refusal counts the steps and names one command to hand instead: the
  workspace's served script, or `magus buzz <script>`. A `magus\guard.stop` rule reads
  the blocks and their built-in verdicts as `StopRequest.ShellBlocks`, and
  `ShellBlocksPending`.

### Removed

- **A stop no longer shows a person's advisories.** The root's stop was refused to show
  advisories its session had not seen; stop advice is gone.

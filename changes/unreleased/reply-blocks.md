### Added

- **A reply hands shell work as one block.** The on-by-default stop rule
  `reply-blocks` refuses a stop that hands the person shell work spread across several
  blocks. One block passes, `a && b` included. The refusal names one command to hand
  instead: the workspace's served script, or `magus buzz <script>`. A `magus\guard.stop`
  rule reads the blocks as `StopRequest.ShellBlocks`.

### Removed

- **A stop no longer shows a person's advisories.** The root's stop was refused to show
  advisories its session had not seen; stop advice is gone.

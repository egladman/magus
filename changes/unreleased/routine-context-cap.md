### Changed

- **The default `routine` tier allows 400000 tokens of context, up from 100000.** Past
  its price step, Haiku (0.50 input, 0.05 cache read, 2.50 output per million) still
  costs less than redoing a stopped job on Sonnet (2.00, 0.10, 10.00).

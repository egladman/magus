### Fixed

- Queue apply waits for the validation run to finish before minting its one-hour write token, so later verdicts do not arrive after the token expires. Failed and cancelled runs also reach the terminal barrier; apply inspects available verdicts and refuses candidates with incomplete streams. The earliest merge now waits for the slowest validation in the run instead of happening as each candidate turns green.

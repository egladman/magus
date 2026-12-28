### Removed

- **`magus shell --lease` is gone.** It outranked every record the guard keeps, so a caller
  could be judged under any job it named. A call acts under the job recorded for its
  caller or checkout, else the `magus.lease` in `BAGGAGE`: use
  `BAGGAGE=magus.lease=<id> magus shell '<command>'`.

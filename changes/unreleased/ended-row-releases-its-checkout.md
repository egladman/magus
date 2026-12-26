### Fixed

- **An ended job releases its checkout.** Forking an ended job's id into another directory
  removes the checkout its fork made when that loses nothing, and resumes the job's branch.
  A checkout that holds work stays, and the refusal says why and names both ways out. It no
  longer tells you to let an ended job end first.

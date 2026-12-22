### Changed

- **Ending a job you do not hold says where its work went.** `magus job exit <id>`,
  `magus job rm <id>` and `magus job prune <id>...` now place the job's head first. Work a
  base holds ends the job as landed. Work an open change or a live job carries ends it
  naming the carrier. Work nothing carries refuses the end and names both ways forward:
  merge it, or have a person set it aside with `magus job apply --stdin` and
  `left_unmerged`. A holder's own end, the automatic sweep and an unnamed `job prune`
  end as before, and their waiting work stays counted.
- **`hack/dev/settle-waiting-work.buzz` lists the work waiting off the base.** Each place
  shows its jobs, its commits and the apply records that set them aside. It applies
  nothing.

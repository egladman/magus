### Changed

- **Ending a job you do not hold says where its work went.** A named `job exit`, `job rm`
  or `job prune` places the job's head first. Work a base holds ends as landed; work an
  open change or live job carries ends naming it. Work nothing carries refuses the end:
  merge it, or set it aside with `left_unmerged`. Other ends are unchanged.
- **`hack/dev/ls-waiting-work.buzz` lists the work waiting off the base.** Each place
  shows its jobs, its commits and the apply records that set them aside. It applies
  nothing.

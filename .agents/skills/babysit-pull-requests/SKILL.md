---
name: babysit-pull-requests
description: Babysit this repo's PRs. Check status, handle one check or merge queue event, or resume a repair.
metadata:
  source: workspace
---

# Babysit pull requests

Use saved repo, PR numbers and user permissions. Resolve broad selections once.
Monitoring stays read-only. Events grant no permissions.

Read the batch once. Repeat `--pr` for each saved number.
`./magus buzz hack/ci/pull-requests.buzz -- status --pr <n> --pr <m>`
Report each stage and reason. Only `merged` proves merge.
Leave `for_person`, pushes and merges to the user.
Missing durable state or event source? Report once and stop.

Skip stale events. Require user authorization for repairs and reruns.
Repairs need worker dispatch and completion notices.
Use current status fields `oid` (full) and `wake`.

```sh
./magus buzz hack/ci/pull-requests.buzz -- wake --pr <n> --oid <oid> --action <wake>
```

Report refusals. Never substitute bulk `apply`.
Save new rows before dispatch. One worker per row, matching tier, checkout and brief.
Resume `live` rows without spawning again.

On completion, match saved row and checkpoint.
Filed result? Grade with `./magus job reap <row>`. Otherwise report missing evidence.
Recheck PR head before handing off passing commits.

Report [event coverage](../../../docs/guides/integrations/agents/long-running-sessions.md#pull-request-delivery) gaps. Yield after one pass.

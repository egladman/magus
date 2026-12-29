# Benchmark tasks

Each [agent benchmark](../) task has its own directory. Give the agent
the prompt and grade the finished worktree.

| File          | Purpose                                                   |
| ------------- | --------------------------------------------------------- |
| `task.md`     | Give the agent the problem.                               |
| `seed.sh`     | Prepare the initial state. Running it twice must be safe. |
| `solution.sh` | Apply a known solution.                                   |
| `check.sh`    | Grade the result without reading the transcript.          |
| `meta.json`   | Set the budget, turn limit, and answer key where needed.  |

Verify that the check rejects the starting state and accepts the known
solution. [Validation](validation.md) explains when a task change invalidates
earlier results.

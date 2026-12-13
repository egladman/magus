# Benchmark arms

An arm is the setup the agent receives for a trial. For example, the
full setup includes magus hooks and skills. The control gives the agent
the same fixture and binary without those integrations.

Each arm has two scripts. `provision.sh` prepares a disposable worktree
and writes its environment. `probe.sh` checks that the intended setup is
present. Provisioning clears existing agent configuration, so use only
a benchmark worktree.

Read [the controls](controls.md) before changing a switch. Keep the model,
prompt, fixture revision, and budget fixed between arms.

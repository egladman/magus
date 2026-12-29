# Benchmark arms

Each arm configures a trial. The full arm adds magus hooks and skills.
The control uses the same fixture and binary without them.

Use a disposable benchmark worktree. `provision.sh` clears existing
agent configuration and writes the environment. Run `probe.sh` to
verify the setup.

Read [the controls](controls.md) before changing a switch. Keep the model,
prompt, fixture revision, and budget fixed between arms.

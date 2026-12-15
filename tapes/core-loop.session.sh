#!/usr/bin/env bash
# core-loop.session.sh - the script cmd/magus-termcast drives to produce the
# README's terminal recording. It runs against the workspace tapes/demo-init.sh
# stages, the same one the interactive showcase uses, so the two recordings
# cannot tell different stories about the same tool.
#
# Why a script rather than typing into a live shell: a recording has to be
# reproducible enough to re-record after an output change without a human
# performing it correctly. Commands are echoed before they run so the cast reads
# as a session, and the delays exist so a viewer can follow one step before the
# next arrives - not to fake work that did not happen. Every timing in the cast
# is real; only the pauses BETWEEN commands are staged.
set -eu

# shellcheck source=/dev/null
source "$(dirname "${BASH_SOURCE[0]}")/demo-init.sh"

# say echoes a command the way the shell would, pauses so it can be read, runs
# it for real, then pauses again before the next one.
say() {
	printf '\033[38;5;73m$\033[0m %s\n' "$*"
	sleep 0.7
	"$@"
	sleep 1.6
}

sleep 0.8

# 1. What is in here. The whole workspace, one command.
say magus ls

# 2. Cold. A real first run against a genuinely empty cache.
say magus run ci

# 3. Warm. Byte-identical command, and the difference is the whole point.
say magus run ci

# 4. Affected. One file changes; the pipeline narrows to what that reaches.
say_change="echo 'const Scheme = \"Bearer\"' >> libs/authkit/authkit.go"
printf '\033[38;5;73m$\033[0m %s\n' "$say_change"
sleep 0.7
echo 'const Scheme = "Bearer"' >>libs/authkit/authkit.go
sleep 0.4
# Show the full pipeline for each affected project.
say magus affected ci --no-redundancy-check

sleep 1.2

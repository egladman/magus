//go:build !noselfupdate

package commands

import "github.com/egladman/magus/libs/clikit/command"

// selfCommand (default build) documents the `magus self` commands: update and
// install-shorthand. The update child is omitted from binaries built with
// -tags noselfupdate, so that build carries its own selfCommand.
var selfCommand = command.Command{
	Name:        "self",
	Short:       "Manage the magus binary (update, install-shorthand, completion, man)",
	Description: "Manage the magus binary in place, with a self-update subcommand supporting version pinning, dry-run, downgrade, and out-of-tree install directories, plus the mgs shorthand.",
	Tags:        []string{"cli", "magus self", "self update", "self install-shorthand", "self completion", "self man", "completion", "bash", "zsh", "fish", "powershell", "shell", "manpage", "documentation", "updates", "versioning", "install", "mgs"},
	Long: `Targets for managing the magus binary.

update is compiled in by default. Package maintainers who own the system
binary can build with -tags noselfupdate to disable the self-update mechanism.
install-shorthand is available in every build.

To bootstrap a workspace, use: magus init`,
	Usage: "magus self <subcommand> [flags]",
	Children: []command.Command{
		{
			Name:   "update",
			Effect: command.EffectLocalWrite,
			Short:  "update magus to the latest release, a specific version or a local build",
			Usage:  "magus self update [flags] [VERSION|PATH]",
			Long: `With no argument, install the latest stable release. Name a version to
select a specific release, including a prerelease. Magus verifies the
release index, Ed25519 signature and SHA-256 hash.
Set MAGUS_UPDATE_URL to use a private update channel.

For a local build, use an absolute path or start the path with ./ or ../.
Magus runs the staged file as your user to check for a clean, newer
commit stamp. It cannot verify a release signature for local builds.
Approve the SHA-256 digest at the prompt, or use --yes and --sha256
with a digest from a trusted build. A dry run hashes the file without
executing it. --check and --force apply only to releases.

Without --bin-dir, magus atomically replaces the running binary. With
--bin-dir, it installs into <dir>/magus (magus.exe on Windows).`,
			Flags: []command.Flag{
				{Name: "check", Kind: command.Bool, Effect: command.EffectRead, Default: false, Doc: "Print whether an update is available and exit without installing"},
				{Name: "version", Kind: command.String, Doc: "Install a specific release tag (e.g. v0.4.2)"},
				{Name: "bin-dir", Kind: command.String, Doc: "Install into this directory instead of replacing in place"},
				{Name: "force", Kind: command.Bool, Default: false, Doc: "Allow release downgrades and reinstalls"},
				{Name: "dry-run", Kind: command.Bool, Effect: command.EffectRead, Default: false, Doc: "Verify a release or preview local paths without running the file or installing"},
				{Name: "sha256", Kind: command.String, Doc: "Require this SHA-256 digest (64 hex digits) for a local file"},
				{Name: "yes", Kind: command.Bool, Default: false, Doc: "Skip interactive confirmation (requires --sha256 for local files)"},
				{Name: "y", Kind: command.Bool, Default: false, AliasOf: "yes", Doc: "Short for --yes"},
			},
			Examples: []command.Example{
				{Comment: "Update to the latest release", Command: "magus self update"},
				{Comment: "Check for an update without installing", Command: "magus self update --check"},
				{Comment: "Install a specific version", Command: "magus self update v0.4.2"},
				{Comment: "Install a trusted local build", Command: "magus self update ./magus-new"},
				{Comment: "Install a local build with a trusted digest", Command: "magus self update --yes --sha256 $APPROVED_SHA256 ./magus-new"},
				{Comment: "Non-interactive update (CI)", Command: "magus self update --yes"},
				{Comment: "Install into ~/bin instead of replacing in place", Command: "magus self update --bin-dir ~/bin"},
			},
		},
		selfInstallShorthandCommand,
		selfCompletionCommand,
		selfManCommand,
	},
	Examples: []command.Example{
		{Comment: "Update the running binary", Command: "magus self update"},
		{Comment: "Install the mgs shorthand", Command: "magus self install-shorthand"},
		{Comment: "Bash completion, re-read on every new shell", Command: `echo 'source <(magus self completion bash)' >> ~/.bashrc`},
		{Comment: "Install the man pages", Command: "magus self man"},
	},
}

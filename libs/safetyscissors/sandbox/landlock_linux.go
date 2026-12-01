//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
)

// fsAccessV1 is every filesystem right landlock ABI v1 (Linux 5.13) handles.
const fsAccessV1 uint64 = unix.LANDLOCK_ACCESS_FS_EXECUTE |
	unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
	unix.LANDLOCK_ACCESS_FS_READ_FILE |
	unix.LANDLOCK_ACCESS_FS_READ_DIR |
	unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
	unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
	unix.LANDLOCK_ACCESS_FS_MAKE_CHAR |
	unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
	unix.LANDLOCK_ACCESS_FS_MAKE_REG |
	unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
	unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
	unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
	unix.LANDLOCK_ACCESS_FS_MAKE_SYM

// fsAccessReadOnly grants reads without execve. The dynamic linker's mmap(PROT_EXEC)
// of shared libraries needs only READ_FILE, so a child cannot execve arbitrary
// binaries under read-only system paths.
const fsAccessReadOnly uint64 = unix.LANDLOCK_ACCESS_FS_READ_FILE |
	unix.LANDLOCK_ACCESS_FS_READ_DIR

// fsAccessFile is the kernel's ACCESS_FILE (security/landlock/fs.c): the only rights a
// non-directory can carry, else landlock_add_rule fails. An allowlist, because a
// directory-only list misses refer, and rw("/dev/null") fails.
const fsAccessFile uint64 = unix.LANDLOCK_ACCESS_FS_EXECUTE |
	unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
	unix.LANDLOCK_ACCESS_FS_READ_FILE |
	unix.LANDLOCK_ACCESS_FS_TRUNCATE |
	unix.LANDLOCK_ACCESS_FS_IOCTL_DEV

// accessForPathType drops the rights a non-directory cannot hold. Split out so tests
// need no kernel.
func accessForPathType(access uint64, isDir bool) uint64 {
	if isDir {
		return access
	}
	return access & fsAccessFile
}

// fsAccessWrite is every write, create and rename right. Device ioctls ride with write
// because they can change device state.
const fsAccessWrite uint64 = unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
	unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
	unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
	unix.LANDLOCK_ACCESS_FS_MAKE_CHAR |
	unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
	unix.LANDLOCK_ACCESS_FS_MAKE_REG |
	unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
	unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
	unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
	unix.LANDLOCK_ACCESS_FS_MAKE_SYM |
	unix.LANDLOCK_ACCESS_FS_REFER |
	unix.LANDLOCK_ACCESS_FS_TRUNCATE |
	unix.LANDLOCK_ACCESS_FS_IOCTL_DEV

// handledAccessFS is every filesystem right the kernel at abi can deny; a bit beyond
// it fails landlock_create_ruleset
// (https://docs.kernel.org/userspace-api/landlock.html#previous-limitations).
// Network rights (v4) are absent on purpose: handling them would deny every port.
func handledAccessFS(abi int) uint64 {
	access := fsAccessV1
	if abi >= 2 {
		access |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		access |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		access |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	return access
}

func handledScopes(abi int) uint64 {
	if abi >= 6 {
		return unix.LANDLOCK_SCOPE_SIGNAL | unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET
	}
	return 0
}

// ABI reports the highest landlock ABI the running kernel supports, changing no
// process state. The error is an *UnsupportedError when landlock is absent (ENOSYS),
// disabled at boot (EOPNOTSUPP) or filtered by seccomp (EPERM). The version query needs
// no privilege, so nothing else denies it.
func ABI() (int, error) {
	ret, _, errno := syscall.Syscall(
		unix.SYS_LANDLOCK_CREATE_RULESET,
		0, // NULL attr
		0, // size = 0
		unix.LANDLOCK_CREATE_RULESET_VERSION,
	)
	if errno != 0 {
		if errors.Is(errno, syscall.ENOSYS) || errors.Is(errno, syscall.EOPNOTSUPP) || errors.Is(errno, syscall.EPERM) {
			return 0, &UnsupportedError{Err: fmt.Errorf("landlock_create_ruleset(VERSION): %w", errno)}
		}
		return 0, fmt.Errorf("sandbox: landlock_create_ruleset(VERSION): %w", errno)
	}
	return int(ret), nil
}

// buildRuleset returns a close-on-exec descriptor for a ruleset of rules and scopes at
// abi, changing no process state.
func buildRuleset(rules []filesystem.Rule, abi int, scopes uint64) (int, error) {
	handledFS := handledAccessFS(abi)
	attr := unix.LandlockRulesetAttr{
		Handled_access_fs: handledFS,
		Scoped:            scopes,
	}
	fd, _, errno := syscall.Syscall(
		unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(&attr)),
		unsafe.Sizeof(attr),
		0,
	)
	if errno != 0 {
		if errors.Is(errno, syscall.ENOSYS) || errors.Is(errno, syscall.EOPNOTSUPP) {
			return -1, &UnsupportedError{Err: fmt.Errorf("landlock_create_ruleset: %w", errno)}
		}
		return -1, fmt.Errorf("sandbox: landlock_create_ruleset: %w", errno)
	}
	rulesetFD := int(fd)
	if err := addPathRules(rulesetFD, rules, handledFS); err != nil {
		unix.Close(rulesetFD)
		return -1, err
	}
	return rulesetFD, nil
}

// addPathRules attaches each of rules. A missing path is skipped, since an allowlist may
// name paths a host lacks. A missing writable Rule.Create path is made first, because
// landlock attaches a rule only to a path that exists.
func addPathRules(rulesetFD int, rules []filesystem.Rule, handledFS uint64) error {
	for _, r := range rules {
		err := addPathRule(rulesetFD, r, handledFS)
		if errors.Is(err, syscall.ENOENT) && r.Write && r.Create {
			if mkErr := os.MkdirAll(r.Path, 0o700); mkErr == nil {
				err = addPathRule(rulesetFD, r, handledFS)
			}
		}
		if err != nil && !errors.Is(err, syscall.ENOENT) {
			return fmt.Errorf("add the landlock rule for %s: %w", r.Path, err)
		}
	}
	return nil
}

// restrictSelf sets no_new_privs, which unprivileged landlock_restrict_self requires,
// and enforces the ruleset on the calling thread alone. The caller must lock the
// thread and exec from it, since sibling threads stay unconfined
// (https://docs.kernel.org/userspace-api/landlock.html#inheritance).
func restrictSelf(rulesetFD int) error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("sandbox: prctl(PR_SET_NO_NEW_PRIVS): %w", err)
	}
	if _, _, errno := syscall.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rulesetFD), 0, 0); errno != 0 {
		return fmt.Errorf("sandbox: landlock_restrict_self: %w", errno)
	}
	return nil
}

// addPathRule attaches one Rule, masking its rights to handledFS.
func addPathRule(rulesetFD int, r filesystem.Rule, handledFS uint64) error {
	if !r.Read && !r.Write && !r.Exec {
		return nil
	}
	// O_NOFOLLOW keeps a link planted since the policy was built from granting its target.
	pathFD, err := unix.Open(r.Path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(pathFD)

	var st unix.Stat_t
	if err := unix.Fstat(pathFD, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return nil
	}

	var access uint64
	if r.Read {
		access |= fsAccessReadOnly
	}
	if r.Exec {
		access |= unix.LANDLOCK_ACCESS_FS_EXECUTE
	}
	if r.Write {
		access |= fsAccessWrite
	}
	// The path may be a file or socket; ask only for rights its type can hold.
	access = accessForPathType(access&handledFS, st.Mode&unix.S_IFMT == unix.S_IFDIR)
	if access == 0 {
		return nil
	}
	pba := unix.LandlockPathBeneathAttr{
		Allowed_access: access,
		Parent_fd:      int32(pathFD),
	}
	if _, _, errno := syscall.Syscall6(
		unix.SYS_LANDLOCK_ADD_RULE,
		uintptr(rulesetFD),
		uintptr(unix.LANDLOCK_RULE_PATH_BENEATH),
		uintptr(unsafe.Pointer(&pba)),
		0, 0, 0,
	); errno != 0 {
		return errno
	}
	return nil
}

package doctor

import (
	"fmt"

	"github.com/egladman/magus/types/check"
)

const (
	containerTableHeader = "documented socket locations, listed as text and never tested:"
	containerSetHint     = "set one in your user config: user.container.socket: unix://<path>"
)

// containerSocketTable is each tool's documented socket location, as text only. Nothing
// opens, stats or expands these: doctor suggests and never guesses.
var containerSocketTable = []string{
	"Docker Desktop: /var/run/docker.sock, present only while 'Allow the default Docker socket to be used' is on",
	"colima: ~/.colima/default/docker.sock (releases before v0.4.0: ~/.colima/docker.sock)",
	"podman machine: the path 'podman machine inspect' prints, such as ~/.local/share/containers/podman/machine/podman.sock",
	"OrbStack: /var/run/docker.sock, linked only with admin access",
	"Lima: ~/.lima/<instance>/sock/, one directory per instance",
}

// checkContainerAPI reports user.container.socket. Set, it names the value and connects to
// nothing. Unset, it advises and prints containerSocketTable.
func (r *runner) checkContainerAPI() check.Check {
	const name = "container-api"
	if api := r.opts.cfg.User.Container.Socket; api != "" {
		return check.Check{Name: name, Status: check.OK, Message: fmt.Sprintf("user.container.socket is %s (not connected to)", api)}
	}
	details := append([]string{containerTableHeader}, containerSocketTable...)
	details = append(details, containerSetHint)
	return check.Check{Name: name, Status: check.Advice, Message: "user.container.socket is unset", Details: details}
}

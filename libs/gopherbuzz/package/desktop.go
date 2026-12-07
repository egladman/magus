package pack

import (
	"fmt"
	"strings"
)

// DesktopEntry renders the linux desktop entry. Exec names the executable
// bare and Icon names the bundle id, so both resolve wherever an installer
// puts the files: PATH and the icon theme. The App must already pass
// Validate.
func (a *App) DesktopEntry() []byte {
	var b strings.Builder
	b.WriteString("[Desktop Entry]\n")
	b.WriteString("Type=Application\n")
	fmt.Fprintf(&b, "Version=1.0\n")
	fmt.Fprintf(&b, "Name=%s\n", desktopString(a.Name))
	if a.Linux.Comment != "" {
		fmt.Fprintf(&b, "Comment=%s\n", desktopString(a.Linux.Comment))
	}
	fmt.Fprintf(&b, "Exec=%s\n", a.Executable)
	fmt.Fprintf(&b, "Icon=%s\n", a.BundleID)
	b.WriteString("Terminal=false\n")
	if len(a.Linux.Categories) > 0 {
		fmt.Fprintf(&b, "Categories=%s;\n", strings.Join(a.Linux.Categories, ";"))
	}
	fmt.Fprintf(&b, "X-AppVersion=%s\n", a.Version)
	return []byte(b.String())
}

// desktopString escapes a value of the entry's string type.
func desktopString(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\t", `\t`, "\r", `\r`).Replace(s)
}

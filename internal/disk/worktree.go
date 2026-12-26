package disk

import "strings"

// displayPath shortens paths inside the main checkout.
func displayPath(path, main string) string {
	if path == main {
		return "."
	}
	return strings.TrimPrefix(path, strings.TrimSuffix(main, "/")+"/")
}

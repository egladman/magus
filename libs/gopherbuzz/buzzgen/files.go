package buzzgen

// filesFamily owns the Go packages that read and write files and streams.
func filesFamily() family {
	return family{
		name: "files",
		packages: map[string]packageGap{
			"io":            library("std io has files and stdio, no Reader or Writer to pass around"),
			"io/fs":         library("std io has files and stdio, no file system interface"),
			"bufio":         library("no buffered reader or writer"),
			"os":            library("std os and fs cover files and the environment; buzzgen maps none of it yet"),
			"path/filepath": library("std fs joins and splits paths; buzzgen maps none of it yet"),
		},
	}
}

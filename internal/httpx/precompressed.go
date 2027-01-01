package httpx

import (
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

// precompressed lists the codings FileServer looks for, smallest output first. A client
// that weighs two equally gets the earlier one.
var precompressed = []struct{ coding, ext string }{
	{"br", ".br"},
	{"gzip", ".gz"},
}

// FileServer is http.FileServer that sends name.br or name.gz in place of name when the
// client accepts that coding. It never compresses.
//
// A copy older than its file is ignored, so a build that forgot to compress still serves
// new bytes. A Range request gets the plain file, since its offsets count plain bytes.
func FileServer(root http.FileSystem) http.Handler {
	plain := http.FileServer(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !servePrecompressed(w, r, root) {
			plain.ServeHTTP(w, r)
		}
	})
}

// servePrecompressed answers r from a compressed copy and reports whether it did. On
// false it has written at most a Vary header.
func servePrecompressed(w http.ResponseWriter, r *http.Request, root http.FileSystem) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	// http.FileServer redirects this path to its directory.
	if strings.HasSuffix(r.URL.Path, "/index.html") {
		return false
	}
	name := path.Clean("/" + r.URL.Path)
	if strings.HasSuffix(r.URL.Path, "/") {
		name = path.Join(name, "index.html")
	}
	src, srcInfo, ok := openRegular(root, name)
	if !ok {
		return false
	}
	defer src.Close()

	coding, ext, varies := chooseCopy(r, root, name, srcInfo)
	if varies {
		w.Header().Add("Vary", "Accept-Encoding")
	}
	if ext == "" || needsPlain(r) {
		return false
	}
	body, info, ok := openRegular(root, name+ext)
	if !ok {
		return false
	}
	defer body.Close()
	ctype, err := contentType(name, src)
	if err != nil {
		return false
	}

	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Encoding", coding)
	// ServeContent omits the length of an encoded body.
	h.Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	// Both forms share a Last-Modified. The tag stops a resumed download from joining
	// compressed bytes to plain ones.
	h.Set("Etag", fmt.Sprintf(`"%x-%x-%s"`, info.ModTime().UnixNano(), info.Size(), coding))
	http.ServeContent(w, r, name, srcInfo.ModTime(), body)
	return true
}

// chooseCopy picks the copy of name the client weighs highest, with an empty ext for none.
// varies reports whether any copy exists, usable or not.
func chooseCopy(r *http.Request, root http.FileSystem, name string, src fs.FileInfo) (coding, ext string, varies bool) {
	best := 0.0
	for _, p := range precompressed {
		f, info, ok := openRegular(root, name+p.ext)
		if !ok {
			continue
		}
		_ = f.Close() // opened only to read; nothing to flush
		varies = true
		if isStale(info.ModTime(), src.ModTime()) {
			continue
		}
		if weight := codingWeight(r, p.coding); weight > best {
			best, coding, ext = weight, p.coding, p.ext
		}
	}
	return coding, ext, varies
}

// isStale reports whether a copy predates its file. gzip -k and brotli -k give the copy
// the file's own time, cut to the microsecond and the second, which is not older.
func isStale(copied, src time.Time) bool {
	if copied.Equal(src.Truncate(time.Microsecond)) || copied.Equal(src.Truncate(time.Second)) {
		return false
	}
	return copied.Before(src)
}

// needsPlain reports whether r carries a header only the plain file can answer. The two
// preconditions fail with an empty body, which a preset Content-Length would contradict.
func needsPlain(r *http.Request) bool {
	return r.Header.Get("Range") != "" || r.Header.Get("If-Match") != "" || r.Header.Get("If-Unmodified-Since") != ""
}

// openRegular opens name when it is a regular file. The caller closes it.
func openRegular(root http.FileSystem, name string) (http.File, fs.FileInfo, bool) {
	f, err := root.Open(name)
	if err != nil {
		return nil, nil, false
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close() // opened only to read; nothing to flush
		return nil, nil, false
	}
	return f, info, true
}

// contentType names the type of the plain file as http.ServeContent would. Left to sniff
// for itself, ServeContent would read the compressed bytes.
func contentType(name string, src io.Reader) (string, error) {
	if ctype := mime.TypeByExtension(path.Ext(name)); ctype != "" {
		return ctype, nil
	}
	head, err := io.ReadAll(io.LimitReader(src, 512))
	if err != nil {
		return "", err
	}
	return http.DetectContentType(head), nil
}

// codingWeight returns the quality r's Accept-Encoding gives coding, and 0 when it is
// absent or refused. A named coding outranks "*".
func codingWeight(r *http.Request, coding string) float64 {
	wildcard := 0.0
	for _, v := range r.Header.Values("Accept-Encoding") {
		for _, tok := range strings.Split(v, ",") {
			name, params, _ := strings.Cut(tok, ";")
			name = strings.TrimSpace(name)
			switch {
			case strings.EqualFold(name, coding):
				return quality(params)
			case name == "*":
				wildcard = quality(params)
			}
		}
	}
	return wildcard
}

// quality reads the q parameter, 1 when absent and 0 when malformed.
func quality(params string) float64 {
	key, value, found := strings.Cut(params, "=")
	if !found || !strings.EqualFold(strings.TrimSpace(key), "q") {
		return 1
	}
	q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil {
		return 0
	}
	return q
}

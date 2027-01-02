---
title: http module
generated_from: reference/buzz/
aliases: [modules/http]
description: HTTP client.
tags: [http, module, stdlib, magusfile]
---

# http

HTTP client. Requests run ONCE unless given a retry policy.

> **Naming convention:** import the module under its bare name (`import "http"`), reach members with a backslash, and call methods in `camelCase`: `http\someMethod`.

<!-- -->

> [!NOTE]
> The examples below are reference-only. `http` performs real IO (filesystem, process, network, or environment access) that the in-browser playground's sandbox cannot provide, so it is not registered there and its examples have no Run button. Pure-compute modules such as `strings` and `json` run their examples live in the page.

## Methods

### get

Send a GET request; returns {status, body, headers, headerValues}; headers keeps each name's first value, headerValues every value, both keyed as Go canonicalizes names. opts is an Options (curl-style): fail, failWithBody, failEarly; timeoutSeconds (default 30); noTimeout (no overall bound; refused beside a positive timeoutSeconds); revalidate (GET only; send If-None-Match from the last ETag seen for the same URL and Authorization; a 304 returns status 304 with the cached body). Retrying is NOT configured here - pass a typed Retry as the retry argument; without one the request runs exactly once.

**Signature:** `http\get(url, [headers], [opts], [retry]) -> Response` - [source](https://github.com/egladman/magus/blob/main/std/http.go)

| Parameter | Type                | Optional | Description |
| --------- | ------------------- | -------- | ----------- |
| `url`     | `string`            |          |             |
| `headers` | `map[string]string` | yes      |             |
| `opts`    | `map[string]any`    | yes      |             |
| `retry`   | `map[string]any`    | yes      |             |

**Returns:** map[string]any

**Example:**

```buzz
import "std";
import "http";

fun main(args: [str]) > void {
    // A transport failure (DNS, TLS, timeout) raises; a 4xx/5xx does not, it arrives
    // as a status. The two are different answers and are handled separately.
    try {
        final r = http\get("https://api.github.com/repos/egladman/magus");
        std\print(r.status);
        std\print(r.body.sub(0, len: 80) + "...");
    } catch (e) {
        std\print("request never reached the server");
    }
}
```

### download

GET url and stream the response body straight to dest, returning the HTTP status. The body never becomes a Buzz string, so arbitrary binary (a release tarball, an image layer) survives intact and a large file costs no proportional memory. A non-2xx status writes nothing. Pair it with crypto.sha256_file to verify what you fetched before using it. opts is an Options (curl-style): fail, failWithBody, failEarly; timeoutSeconds (default 30); noTimeout (no overall bound; refused beside a positive timeoutSeconds); revalidate (GET only; send If-None-Match from the last ETag seen for the same URL and Authorization; a 304 returns status 304 with the cached body). Retrying is NOT configured here - pass a typed Retry as the retry argument; without one the request runs exactly once.

**Signature:** `http\download(url, dest, [headers], [opts], [retry]) -> int` - [source](https://github.com/egladman/magus/blob/main/std/http.go)

| Parameter | Type                | Optional | Description |
| --------- | ------------------- | -------- | ----------- |
| `url`     | `string`            |          |             |
| `dest`    | `string`            |          |             |
| `headers` | `map[string]string` | yes      |             |
| `opts`    | `map[string]any`    | yes      |             |
| `retry`   | `map[string]any`    | yes      |             |

**Returns:** int

### post

Send a POST request with body; returns {status, body, headers, headerValues}. opts is an Options (curl-style): fail, failWithBody, failEarly; timeoutSeconds (default 30); noTimeout (no overall bound; refused beside a positive timeoutSeconds); revalidate (GET only; send If-None-Match from the last ETag seen for the same URL and Authorization; a 304 returns status 304 with the cached body). Retrying is NOT configured here - pass a typed Retry as the retry argument; without one the request runs exactly once.

**Signature:** `http\post(url, body, [headers], [opts], [retry]) -> Response` - [source](https://github.com/egladman/magus/blob/main/std/http.go)

| Parameter | Type                | Optional | Description |
| --------- | ------------------- | -------- | ----------- |
| `url`     | `string`            |          |             |
| `body`    | `string`            |          |             |
| `headers` | `map[string]string` | yes      |             |
| `opts`    | `map[string]any`    | yes      |             |
| `retry`   | `map[string]any`    | yes      |             |

**Returns:** map[string]any

**Example:**

```buzz
import "std";
import "http";

fun main(args: [str]) > void {
    // Post JSON. Retrying is a separate typed Retry argument; without one the request runs once.
    // Escape { and } as \{ \} so Buzz does not interpolate them.
    try {
        final r = http\post(
            "https://httpbin.org/post",
            body: "\{\"target\":\"build\"\}",
            headers: {"Content-Type": "application/json"},
            opts: http\Options{timeoutSeconds = 10.0},
            retry: http\Retry{ attempts = 3, delayMs = 500.0 },
        );
        std\print(r.status);
    } catch (e) {
        std\print("post never reached the server");
    }
}
```

### request

Send an HTTP request; returns {status, body, headers, headerValues}. opts is an Options (curl-style): fail, failWithBody, failEarly; timeoutSeconds (default 30); noTimeout (no overall bound; refused beside a positive timeoutSeconds); revalidate (GET only; send If-None-Match from the last ETag seen for the same URL and Authorization; a 304 returns status 304 with the cached body). Retrying is NOT configured here - pass a typed Retry as the retry argument; without one the request runs exactly once.

**Signature:** `http\request(method, url, [body], [headers], [opts], [retry]) -> Response` - [source](https://github.com/egladman/magus/blob/main/std/http.go)

| Parameter | Type                | Optional | Description |
| --------- | ------------------- | -------- | ----------- |
| `method`  | `string`            |          |             |
| `url`     | `string`            |          |             |
| `body`    | `string`            | yes      |             |
| `headers` | `map[string]string` | yes      |             |
| `opts`    | `map[string]any`    | yes      |             |
| `retry`   | `map[string]any`    | yes      |             |

**Returns:** map[string]any

**Example:**

```buzz
import "std";
import "http";

fun main(args: [str]) > void {
    // request lets you pick any method; useful for PUT/PATCH/DELETE.
    try {
        final r = http\request(
            "PUT",
            url: "https://httpbin.org/put",
            body: "hello",
            headers: { "Content-Type": "text/plain" },
            opts: http\Options{ timeoutSeconds = 10.0 },
        );
        std\print(r.status);
    } catch (e) {
        std\print("request never reached the server");
    }
}
```

### server

Start a static file server in the background from an options map and return the bound port. opts keys: dir (string) serves a single directory; OR mounts (a map of URL-prefix -> dir, e.g. {"/": "docs/gen", "/console/": "console/gen"}) serves multiple roots where a request routes to the LONGEST matching prefix, so "/console/" wins over "/" for a /console/ path and the matched prefix is stripped before the file lookup. Exactly one of dir or mounts is required. port (int, optional) binds that port; 0 (the default) scans upward from 8080 and binds the first available one. Unknown keys are rejected. A file with a .br or .gz copy beside it is sent as that copy when the client accepts the encoding and the copy is no older than the file; nothing is compressed on request. Serves localhost only, refusing a request whose Host or Origin names another host (DNS rebinding), and runs until the process exits, so pair it with a blocking call like fs.watch.

**Signature:** `http\server(opts) -> int` - [source](https://github.com/egladman/magus/blob/main/std/http.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `opts`    | `map[string]any` |          |             |

**Returns:** int

**Example:**

```buzz
import "std";
import "http";

fun main(args: [str]) > void {
    // Serve the current build output over http on port 8080 for quick sharing.
    // Blocks until the process exits; raises when the port is already taken.
    try {
        _ = http\server(http\ServerOptions{dir = "dist/", port = 8080});
    } catch (e) {
        std\print("port 8080 is not available");
    }
}
```

### byteSize

Byte length of the file at path. The companion to uploadChunked: the size a Content-Range needs, which len() on a Buzz string cannot give for binary data.

**Signature:** `http\byteSize(path) -> int`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `path`    | `string` |          |             |

**Returns:** int

### upload_chunked

Send the file at src as the request body. chunkSize > 0 sends it in slices (capped at 32 MiB), each carrying a Content-Range header - the resumable-upload convention GitHub Actions Cache and RFC 7233 servers expect; chunkSize <= 0 sends it in one request. Returns the final [status, body].

**Signature:** `http\upload_chunked(method, url, src, chunkSize, [headers]) -> any`

| Parameter   | Type                | Optional | Description |
| ----------- | ------------------- | -------- | ----------- |
| `method`    | `string`            |          |             |
| `url`       | `string`            |          |             |
| `src`       | `string`            |          |             |
| `chunkSize` | `int`               |          |             |
| `headers`   | `map[string]string` | yes      |             |

**Returns:** any


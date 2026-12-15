package buzzgen

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"
)

func httpFamily() family {
	return family{
		name: "http",
		calls: map[string]stdRule{
			"net/http.Get":                   httpFetch("GET"),
			"net/http.Head":                  httpFetch("HEAD"),
			"net/http.Post":                  httpFetch("POST"),
			"net/http.NewRequest":            httpNewRequest,
			"net/http.NewRequestWithContext": httpNewRequest,
			"io.ReadAll":                     httpReadAll,
		},
		methods: map[string]methodRule{
			"net/http.Client": httpClient,
			"net/http.Header": httpHeader,
		},
		imports: []string{"http"},
		needs:   []string{"bytes"},
		support: httpSupport,
	}
}

func httpType(u *unit, obj *types.TypeName) (BuzzType, bool) {
	if obj.Pkg() == nil || obj.Pkg().Path() != "net/http" {
		return BuzzType{}, false
	}
	switch obj.Name() {
	case "Client":
		u.helper("http")
		name := u.shim + "\\HTTPClient"
		return BuzzType{Name: "mut " + name, Zero: "mut " + name + "{}", Mutable: true, Object: true}, true
	case "Response", "Request":
		u.helper("http")
		return BuzzType{Name: "mut " + u.shim + "\\HTTP" + obj.Name(), Mutable: true, Object: true}, true
	}
	return BuzzType{}, false
}

func httpCall(f *fn, name, args string) callText {
	f.u.helper("http")
	return callText{code: f.u.shim + "\\" + name + "(" + args + ")", rule: resultRule{Raises: true}}
}

func httpBody(f *fn, e ast.Expr) (string, error) {
	if f.info.Types[e].IsNil() {
		return "\"\"", nil
	}
	if call, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		if obj := calleeObj(f.info, call); obj != nil {
			switch GoName(obj) {
			case "strings.NewReader", "bytes.NewBufferString":
				return f.expr(call.Args[0])
			case "bytes.NewReader", "bytes.NewBuffer":
				b, err := f.expr(call.Args[0])
				return f.u.shim + "\\bytesString(" + b + ")", err
			}
		}
	}
	return "", foreign(e.Pos(), "io", "Reader")
}

func (f *fn) httpClientLiteral(x *ast.CompositeLit) (string, error) {
	timeout := "0"
	for _, elt := range x.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return "", foreign(elt.Pos(), "net/http", "custom client configuration")
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Name != "Timeout" {
			return "", foreign(elt.Pos(), "net/http", "custom client configuration")
		}
		expr, err := f.expr(kv.Value)
		if err != nil {
			return "", err
		}
		timeout = expr
	}
	return "mut " + f.u.shim + "\\HTTPClient{ timeout = " + timeout + " }", nil
}

func httpResponseCall(f *fn, name, args string) callText {
	c := httpCall(f, name, args)
	c.pair = c.code
	c.code = f.u.shim + "\\httpUnwrap(" + c.pair + ")"
	return c
}

func httpFetch(method string) stdRule {
	return httpFetchWithTimeout(method, "0")
}

func httpFetchWithTimeout(method, timeout string) stdRule {
	return func(f *fn, x *ast.CallExpr) (callText, error) {
		url, err := f.expr(x.Args[0])
		if err != nil {
			return callText{}, err
		}
		args := fmt.Sprintf("%q, url: %s", method, url)
		if method == "POST" {
			ct, err := f.expr(x.Args[1])
			if err != nil {
				return callText{}, err
			}
			body, err := httpBody(f, x.Args[2])
			if err != nil {
				return callText{}, err
			}
			args += ", headers: {\"Content-Type\": [" + ct + "]}, body: " + body
		}
		return httpResponseCall(f, "httpFetch", args+", timeout: "+timeout), nil
	}
}

func httpNewRequest(f *fn, x *ast.CallExpr) (callText, error) {
	args := x.Args
	if len(args) == 4 {
		if !f.passesContext(args[0]) {
			return callText{}, refuseContextRead(args[0].Pos(), "request context")
		}
		args = args[1:]
	}
	method, err := f.expr(args[0])
	if err != nil {
		return callText{}, err
	}
	url, err := f.expr(args[1])
	if err != nil {
		return callText{}, err
	}
	body, err := httpBody(f, args[2])
	if err != nil {
		return callText{}, err
	}
	return httpCall(f, "httpNew", method+", url: "+url+", body: "+body), nil
}

func httpClient(f *fn, x *ast.CallExpr, recv ast.Expr, method string) (callText, error) {
	timeout := "0"
	s, ok := ast.Unparen(recv).(*ast.SelectorExpr)
	if !ok || f.info.Uses[s.Sel] == nil || GoName(f.info.Uses[s.Sel]) != "net/http.DefaultClient" {
		client, err := f.deref(recv)
		if err != nil {
			return callText{}, err
		}
		timeout = paren(client) + ".timeout"
	}
	switch method {
	case "Do":
		r, err := f.deref(x.Args[0])
		if err != nil {
			return callText{}, err
		}
		return httpResponseCall(f, "httpDo", r+", timeout: "+timeout), nil
	case "Get", "Head", "Post":
		return httpFetchWithTimeout(strings.ToUpper(method), timeout)(f, x)
	}
	return callText{}, foreign(x.Pos(), "net/http", "Client."+method)
}

func httpField(f *fn, e ast.Expr, owner, name string) bool {
	s, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok || s.Sel.Name != name {
		return false
	}
	n, ok := derefType(f.exprType(s.X)).(*types.Named)
	return ok && GoName(n.Obj()) == "net/http."+owner
}

func httpHeader(f *fn, x *ast.CallExpr, recv ast.Expr, method string) (callText, error) {
	if !httpField(f, recv, "Request", "Header") && !httpField(f, recv, "Response", "Header") {
		return callText{}, foreign(x.Pos(), "net/http", "Header."+method)
	}
	h, err := f.expr(recv)
	if err != nil {
		return callText{}, err
	}
	switch method {
	case "Set", "Get", "Del":
		key, err := f.expr(x.Args[0])
		if err != nil {
			return callText{}, err
		}
		args := h + ", key: " + key
		if method == "Set" {
			v, err := f.expr(x.Args[1])
			if err != nil {
				return callText{}, err
			}
			args += ", value: " + v
		}
		f.u.helper("http")
		return callText{code: f.u.shim + "\\http" + method + "(" + args + ")"}, nil
	}
	return callText{}, foreign(x.Pos(), "net/http", "Header."+method)
}

func httpReadAll(f *fn, x *ast.CallExpr) (callText, error) {
	if !httpField(f, x.Args[0], "Response", "Body") {
		return callText{}, foreign(x.Pos(), "io", "ReadAll")
	}
	r, err := f.deref(ast.Unparen(x.Args[0]).(*ast.SelectorExpr).X)
	if err != nil {
		return callText{}, err
	}
	return httpCall(f, "httpReadAll", r), nil
}

const httpSupport = `
export object HTTPClient {
    timeout: int = 0,
}

export object HTTPRequest {
    method: str,
    url: str,
    body: str,
    header: mut {str: [str]},
}

export object HTTPResponse {
    statusCode: int,
    body: str,
    header: mut {str: [str]},
}

export fun httpNew(method: str, url: str, body: str) > mut HTTPRequest !> any {
    var verb = method;
    if (verb == "") { verb = "GET"; }
    return mut HTTPRequest{ method = verb, url = url, body = body, header = mut {<str: [str]>} };
}

export object HTTPResult {
    value: mut HTTPResponse?,
    error: any? = null,
}

export fun httpUnwrap(response: HTTPResult) > mut HTTPResponse !> any {
    if (response.error -> err) { throw err; }
    return response.value!;
}

// A Go client's zero Timeout means no timeout, which std http spells noTimeout.
export fun httpFetch(method: str, url: str, headers: {str: [str]} = {<str: [str]>}, body: str = "", timeout: int = 0) > HTTPResult {
    final options = if (timeout == 0) http\Options{ noTimeout = true } else http\Options{ timeoutSeconds = std\toDouble(timeout) / 1000000000.0 };
    final sent = mut {<str: str>};
    foreach (key, values in headers) {
        sent[key] = values.join(", ");
    }
    try {
        final response = http\request(method, url: url, body: body, headers: sent, opts: options);
        final fields = mut {<str: [str]>};
        foreach (key, values in response.headerValues) {
            fields[key] = values;
        }
        return HTTPResult{ value = mut HTTPResponse{ statusCode = response.status, body = response.body, header = fields } };
    } catch (err: any) {
        return HTTPResult{ value = null, error = err };
    }
}

export fun httpDo(req: HTTPRequest, timeout: int) > HTTPResult {
    return httpFetch(req.method, url: req.url, headers: req.header, body: req.body, timeout: timeout);
}

export fun httpReadAll(resp: mut HTTPResponse) > mut [int] !> any {
    final data = stringBytes(resp.body);
    resp.body = "";
    return data;
}

fun httpTokenByte(c: int) > bool {
    return (c >= 48 and c <= 57) or (c >= 65 and c <= 90) or (c >= 97 and c <= 122) or c == 96 or "!#$%&'*+-.^_|~".indexOf(std\char(c)) != null;
}

// httpCanonical is textproto.CanonicalMIMEHeaderKey: a key holding a byte outside
// the HTTP token set is returned unchanged.
fun httpCanonical(key: str) > str {
    for (var i = 0; i < key.len(); i = i + 1) {
        if (!httpTokenByte(key.byte(i))) { return key; }
    }
    final parts = mut [<str>];
    foreach (part in key.split("-")) {
        if (part.len() == 0) {
            parts.append(part);
        } else {
            parts.append(part.sub(0, len: 1).upper() + part.sub(1, len: part.len() - 1).lower());
        }
    }
    return parts.join("-");
}

export fun httpGet(headers: {str: [str]}, key: str) > str {
    final values = headers[httpCanonical(key)] ?? [<str>];
    if (values.len() == 0) { return ""; }
    return values[0];
}

export fun httpSet(headers: mut {str: [str]}, key: str, value: str) > void {
    headers[httpCanonical(key)] = [value];
}

export fun httpDel(headers: mut {str: [str]}, key: str) > void {
    _ = headers.remove(httpCanonical(key));
}
`

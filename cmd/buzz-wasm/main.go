//go:build js && wasm

package main

import (
	"context"
	_ "embed"
	"html"
	"runtime"
	"strconv"
	"strings"
	"syscall/js"

	"github.com/egladman/magus/internal/dry"
	"github.com/egladman/magus/internal/langservice"
	"github.com/egladman/magus/internal/playground"
)

// TinyGo lacks runtime version metadata for these fields.
const (
	builtScheduler = "asyncify"
	builtWithGo    = "go1.26.4"
)

// buildInfo reports the toolchain that produced this binary. The compiler,
// version, and target are read live, so a standard-toolchain build (the CI gate)
// describes itself accurately too.
func buildInfo() playground.BuildInfo {
	info := playground.BuildInfo{
		Compiler:  runtime.Compiler + " " + runtime.Version(),
		Target:    runtime.GOOS + "/" + runtime.GOARCH,
		Scheduler: builtScheduler,
		GoVersion: builtWithGo,
	}
	if runtime.Compiler != "tinygo" {
		// A standard build knows its own Go version; the TinyGo pins don't apply.
		info.GoVersion = runtime.Version()
		info.Scheduler = "go runtime"
	}
	return info
}

//go:embed hello.buzz
var helloSrc string // the minimal magusfile the editor opens with

// example is the entry seeded into the editor on boot.
type example struct {
	id, label, file, src string
}

var examples = []example{
	{"hello", "Hello world", "magusfile.buzz", helloSrc},
}

// ui bundles the DOM handles and the shell, captured by the event handlers.
type ui struct {
	doc    js.Value
	src    js.Value // editor textarea
	hl     js.Value // highlight overlay <code> (innerHTML + scroll transform)
	gutter js.Value // line-number gutter (textContent + scroll transform)
	out    js.Value // terminal scrollback
	in     js.Value // terminal input
	badge  js.Value // editor parse-status
	shell  *playground.Console
}

// The browser cannot launch tools or access a host filesystem. It evaluates
// targets to their graph and dry-run trace. Build with TinyGo (-target=wasm)
// or standard Go (GOOS=js GOARCH=wasm).
func main() {
	// Other pages use the runtime without mounting the editor.
	exposeDataAPI()

	doc := js.Global().Get("document")
	// If the editor's root element is absent, this page isn't the playground:
	// leave main() to keep exposeDataAPI's callbacks alive without touching the
	// missing DOM. The Run-a-snippet path only needs window.buzz.evalBuzz.
	if !doc.Call("getElementById", "src").Truthy() {
		<-make(chan struct{}) // keep callbacks alive; nothing else to wire
		return
	}

	u := &ui{
		doc:    doc,
		src:    doc.Call("getElementById", "src"),
		hl:     doc.Call("getElementById", "highlight-code"),
		gutter: doc.Call("getElementById", "gutter"),
		out:    doc.Call("getElementById", "term-out"),
		in:     doc.Call("getElementById", "term-in"),
		badge:  doc.Call("getElementById", "parse-status"),
		shell:  playground.NewConsole(buildInfo()),
	}

	u.in.Call("addEventListener", "keydown", js.FuncOf(u.onTerminalKey))
	u.src.Call("addEventListener", "input", js.FuncOf(u.onEditorInput))
	u.src.Call("addEventListener", "keydown", js.FuncOf(u.onEditorKey))
	u.src.Call("addEventListener", "scroll", js.FuncOf(func(js.Value, []js.Value) any {
		u.syncScroll()
		return nil
	}))
	doc.Call("getElementById", "term").Call("addEventListener", "click",
		js.FuncOf(func(js.Value, []js.Value) any { u.in.Call("focus"); return nil }))
	u.wireShare()
	u.wireDownload()

	// Seed the editor with the minimal example (loadExample parses + highlights),
	// then show the sandbox banner.
	u.loadExample(examples[0].id)
	// URL fragments keep shared source out of server logs.
	u.applyHashSource()
	u.render(u.shell.Banner())

	if loading := doc.Call("getElementById", "loading"); loading.Truthy() {
		loading.Call("remove")
	}
	u.in.Set("disabled", false)
	// Preserve the viewport when focusing the console.
	u.in.Call("focus", map[string]any{"preventScroll": true})
	showIntroOnce(doc)

	<-make(chan struct{}) // keep the exported callbacks alive
}

// loadExample swaps the editor to the named example: it replaces the source,
// updates the filename label, and re-parses/highlights. Unknown id is a no-op.
func (u *ui) loadExample(id string) {
	for _, ex := range examples {
		if ex.id != id {
			continue
		}
		u.src.Set("value", ex.src)
		u.src.Set("scrollTop", 0)
		if name := u.doc.Call("getElementById", "file-name"); name.Truthy() {
			name.Set("textContent", ex.file)
		}
		u.onSourceChanged()
		return
	}
}

// applyHashSource reads shared source from the URL fragment.
func (u *ui) applyHashSource() {
	src, ok := playground.SourceFromFragment(js.Global().Get("location").Get("hash").String())
	if !ok {
		return
	}
	u.src.Set("value", src)
	u.src.Set("scrollTop", 0)
	u.onSourceChanged()
}

// wireShare copies the source as a URL fragment when the clipboard is available.
func (u *ui) wireShare() {
	btn := u.doc.Call("getElementById", "share-btn")
	if !btn.Truthy() {
		return
	}
	if !js.Global().Get("navigator").Get("clipboard").Truthy() {
		btn.Set("hidden", true)
		return
	}
	label := btn.Call("querySelector", ".btn-label")
	btn.Call("addEventListener", "click", js.FuncOf(func(js.Value, []js.Value) any {
		frag, err := playground.ShareFragment(u.src.Get("value").String())
		if err != nil {
			u.flashShare(label, "Share failed")
			return nil
		}
		// Preserve the current history entry and scroll position.
		js.Global().Get("history").Call("replaceState", js.Null(), "", frag)
		copied, failed := settle(
			func() { u.flashShare(label, "Copied") },
			func() { u.flashShare(label, "Copy failed") })
		js.Global().Get("navigator").Get("clipboard").
			Call("writeText", js.Global().Get("location").Get("href")).
			Call("then", copied, failed)
		return nil
	}))
}

// wireDownload saves the editor contents locally.
func (u *ui) wireDownload() {
	btn := u.doc.Call("getElementById", "download-btn")
	if !btn.Truthy() {
		return
	}
	urlAPI := js.Global().Get("URL")
	if !urlAPI.Truthy() || !urlAPI.Get("createObjectURL").Truthy() {
		btn.Set("hidden", true)
		return
	}
	btn.Call("addEventListener", "click", js.FuncOf(func(js.Value, []js.Value) any {
		label := ""
		if name := u.doc.Call("getElementById", "file-name"); name.Truthy() {
			label = name.Get("textContent").String()
		}
		parts := js.Global().Get("Array").New()
		parts.Call("push", u.src.Get("value").String())
		blob := js.Global().Get("Blob").New(parts, map[string]any{"type": "text/plain;charset=utf-8"})
		href := urlAPI.Call("createObjectURL", blob)
		a := u.doc.Call("createElement", "a")
		a.Set("href", href)
		a.Set("download", playground.DownloadName(label))
		// In the document for the click: a detached anchor's click() is honored by
		// Chrome and not by every engine, and appending costs one line.
		u.doc.Get("body").Call("appendChild", a)
		a.Call("click")
		a.Call("remove")
		// Let the browser start the download before revoking its URL.
		js.Global().Call("setTimeout", oneShot(func() { urlAPI.Call("revokeObjectURL", href) }), 0)
		return nil
	}))
}

// flashShare reports the outcome on the button itself for 2s (the interval the
// docs site's copy controls use), then restores the resting label. Only the label
// span is touched: setting the button's own text would drop its leading icon.
func (u *ui) flashShare(label js.Value, text string) {
	if !label.Truthy() {
		return
	}
	label.Set("textContent", text)
	js.Global().Call("setTimeout", oneShot(func() { label.Set("textContent", "Share") }), 2000)
}

// oneShot releases its JavaScript callback after the first call.
func oneShot(fn func()) js.Func {
	var f js.Func
	f = js.FuncOf(func(js.Value, []js.Value) any {
		defer f.Release()
		fn()
		return nil
	})
	return f
}

// settle releases both callbacks when either outcome arrives.
func settle(onOK, onErr func()) (js.Func, js.Func) {
	var ok, err js.Func
	release := func() { ok.Release(); err.Release() }
	ok = js.FuncOf(func(js.Value, []js.Value) any {
		defer release()
		onOK()
		return nil
	})
	err = js.FuncOf(func(js.Value, []js.Value) any {
		defer release()
		onErr()
		return nil
	})
	return ok, err
}

// showIntroOnce reveals the first-visit callout unless the visitor has dismissed
// it before (a flag persisted in localStorage), and wires its dismiss button.
func showIntroOnce(doc js.Value) {
	intro := doc.Call("getElementById", "intro")
	if !intro.Truthy() {
		return
	}
	const key = "buzz.introDismissed"
	store := js.Global().Get("localStorage")
	if store.Truthy() && store.Call("getItem", key).Truthy() {
		return // already dismissed; leave it hidden
	}
	intro.Call("removeAttribute", "hidden")

	btn := doc.Call("getElementById", "intro-dismiss")
	if !btn.Truthy() {
		return
	}
	btn.Call("addEventListener", "click", js.FuncOf(func(js.Value, []js.Value) any {
		intro.Set("hidden", true)
		if store.Truthy() {
			store.Call("setItem", key, "1")
		}
		return nil
	}))
}

func (u *ui) onTerminalKey(_ js.Value, args []js.Value) any {
	e := args[0]
	switch e.Get("key").String() {
	case "Enter":
		line := u.in.Get("value").String()
		u.in.Set("value", "")
		res := u.shell.Exec(context.Background(), line)
		if res.Clear {
			u.out.Set("innerHTML", "")
		} else {
			u.render(res.Lines)
		}
	case "Tab":
		e.Call("preventDefault")
		repl, listing := u.shell.Complete(u.in.Get("value").String())
		u.in.Set("value", repl)
		if len(listing) > 0 {
			u.render(listing)
		}
	case "ArrowUp":
		e.Call("preventDefault")
		if v, ok := u.shell.HistPrevious(); ok {
			u.in.Set("value", v)
		}
	case "ArrowDown":
		e.Call("preventDefault")
		if v, ok := u.shell.HistNext(); ok {
			u.in.Set("value", v)
		}
	}
	return nil
}

func (u *ui) onEditorInput(js.Value, []js.Value) any {
	u.onSourceChanged()
	return nil
}

func (u *ui) onEditorKey(_ js.Value, args []js.Value) any {
	e := args[0]
	if e.Get("key").String() != "Tab" {
		return nil
	}
	e.Call("preventDefault")
	start := u.src.Get("selectionStart").Int()
	end := u.src.Get("selectionEnd").Int()
	val := u.src.Get("value").String()
	if start < 0 || end > len(val) || start > end {
		return nil
	}
	u.src.Set("value", val[:start]+"    "+val[end:])
	u.src.Set("selectionStart", start+4)
	u.src.Set("selectionEnd", start+4)
	u.onSourceChanged() // a programmatic value change fires no input event
	return nil
}

// onSourceChanged re-parses the editor, repaints the highlight overlay and the
// line-number gutter, and re-aligns them with the textarea's scroll position.
func (u *ui) onSourceChanged() {
	src := u.src.Get("value").String()
	u.setSource(src)

	var b strings.Builder
	for _, sp := range playground.Highlight(src) {
		if sp.Class == "" {
			b.WriteString(html.EscapeString(sp.Text))
			continue
		}
		b.WriteString(`<span class="hl-`)
		b.WriteString(sp.Class)
		b.WriteString(`">`)
		b.WriteString(html.EscapeString(sp.Text))
		b.WriteString(`</span>`)
	}
	u.hl.Set("innerHTML", b.String())
	u.gutter.Set("textContent", gutterText(src))
	u.syncScroll()
}

// gutterText is "1\n2\n...\nN" for N source lines, rendered in a white-space:pre
// gutter aligned line-for-line with the editor.
func gutterText(src string) string {
	lines := strings.Count(src, "\n") + 1
	var b strings.Builder
	for i := 1; i <= lines; i++ {
		if i > 1 {
			b.WriteByte('\n')
		}
		b.WriteString(strconv.Itoa(i))
	}
	return b.String()
}

// syncScroll mirrors the textarea's scroll onto the highlight layer and gutter
// via transforms, so the overlay never needs its own scroll container.
func (u *ui) syncScroll() {
	top := strconv.Itoa(u.src.Get("scrollTop").Int())
	left := strconv.Itoa(u.src.Get("scrollLeft").Int())
	u.hl.Get("style").Set("transform", "translate(-"+left+"px,-"+top+"px)")
	u.gutter.Get("style").Set("transform", "translateY(-"+top+"px)")
}

func (u *ui) setSource(src string) {
	ok, status := u.shell.SetSource(context.Background(), src)
	u.badge.Set("textContent", status)
	if ok {
		u.badge.Set("className", "badge ok")
	} else {
		u.badge.Set("className", "badge err")
	}
}

func (u *ui) render(lines []playground.Line) {
	for _, ln := range lines {
		div := u.doc.Call("createElement", "div")
		if ln.Class != "" {
			div.Set("className", ln.Class)
		}
		div.Set("innerHTML", ln.HTML)
		u.out.Call("appendChild", div)
	}
	u.out.Set("scrollTop", u.out.Get("scrollHeight"))
}

// diagJS converts structs to values syscall/js can marshal.
func diagJS(d *dry.Diag) any {
	if d == nil {
		return nil
	}
	return map[string]any{"msg": d.Msg, "line": d.Line, "col": d.Col}
}

// exposeDataAPI installs globalThis.buzz with the raw evaluation functions, so
// the interpreter is scriptable from the browser console independent of the UI.
func exposeDataAPI() {
	api := js.Global().Get("Object").New()
	search := new(searchIndex)
	api.Set("search", dataHandler(search.query))
	api.Set("evalBuzz", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) < 1 {
			return nil
		}
		r := dry.Eval(context.Background(), args[0].String())
		return map[string]any{"ok": r.OK, "result": r.Result, "output": r.Output, "diag": diagJS(r.Diag)}
	}))
	// Trace the operations a spell would run without executing them.
	api.Set("evalBuzzWithRecorder", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) < 1 {
			return nil
		}
		r := dry.Eval(context.Background(), args[0].String(), dry.WithTracer())
		trace := make([]any, len(r.Trace))
		for i, op := range r.Trace {
			trace[i] = map[string]any{
				"target": op.Target, "kind": op.Kind, "name": op.Name, "detail": op.Detail,
			}
		}
		return map[string]any{"ok": r.OK, "output": r.Output, "trace": trace, "diag": diagJS(r.Diag)}
	}))
	// drawDiagram(diagramJSON, anchorHref) draws a diagram\Diagram record passed as JSON, with
	// no Buzz source.
	api.Set("drawDiagram", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) < 2 || args[0].Type() != js.TypeString || args[1].Type() != js.TypeString {
			return map[string]any{"ok": false, "svg": "", "findings": "", "diag": diagJS(&dry.Diag{Msg: "drawDiagram takes (diagramJSON, anchorHref), both strings"})}
		}
		r := dry.DrawDiagram(context.Background(), args[0].String(), args[1].String())
		return map[string]any{"ok": r.OK, "svg": r.SVG, "findings": r.Findings, "diag": diagJS(r.Diag)}
	}))
	api.Set("loadMagusfile", js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) < 1 {
			return nil
		}
		g := dry.LoadMagusfile(context.Background(), args[0].String())
		return map[string]any{"ok": g.OK, "targets": targetKeys(g.Targets)}
	}))
	exposeLanguageService(api)
	// List unavailable modules from the runtime so the page stays in sync.
	api.Set("excludedModules", js.FuncOf(func(js.Value, []js.Value) any {
		mods := langservice.ExcludedModules(append(dry.PlaygroundHostModules(), dry.PlaygroundSourceModules()...))
		out := make([]any, len(mods))
		for i, m := range mods {
			out[i] = map[string]any{"name": m.Name, "doc": m.Doc}
		}
		return out
	}))
	js.Global().Set("buzz", api)
}

func exposeLanguageService(api js.Value) {
	// The editor converts UTF-16 offsets to UTF-8 bytes. Results use one-based lines and columns.
	api.Set("diagnostics", dataHandler(func(args []js.Value) any {
		if len(args) < 1 {
			return nil
		}
		ds := dry.Diagnostics(context.Background(), args[0].String())
		out := make([]any, len(ds))
		for i, d := range ds {
			out[i] = map[string]any{"line": d.Line, "col": d.Col, "msg": d.Msg}
		}
		return out
	}))
	api.Set("complete", dataHandler(func(args []js.Value) any {
		off, ok := numberArg(args, 1)
		if !ok {
			return nil
		}
		cs := langservice.CompleteAt(args[0].String(), off)
		out := make([]any, len(cs))
		for i, c := range cs {
			out[i] = map[string]any{
				"label": c.Label, "kind": string(c.Kind),
				"detail": c.Detail, "doc": c.Doc, "replace": c.Replace,
			}
		}
		return out
	}))
	api.Set("hover", dataHandler(func(args []js.Value) any {
		off, ok := numberArg(args, 1)
		if !ok {
			return nil
		}
		h := langservice.HoverAt(args[0].String(), off)
		if h == nil {
			return nil
		}
		return map[string]any{"title": h.Title, "doc": h.Doc}
	}))
	// The cursor identifies the active argument.
	api.Set("signature", dataHandler(func(args []js.Value) any {
		off, ok := numberArg(args, 1)
		if !ok {
			return nil
		}
		s := langservice.SignatureAt(args[0].String(), off)
		if s == nil {
			return nil
		}
		return map[string]any{"label": s.Label, "doc": s.Doc}
	}))
}

// dataHandler wraps a language-service callback so a panic on adversarial or
// half-typed source surfaces to JS as null instead of aborting the whole wasm
// instance. The unnamed `any` return is nil after a recovered panic.
func dataHandler(fn func(args []js.Value) any) js.Func {
	return js.FuncOf(func(_ js.Value, args []js.Value) any {
		defer func() { _ = recover() }()
		return fn(args)
	})
}

// Check the argument type before calling Int, which panics on non-numbers.
func numberArg(args []js.Value, i int) (int, bool) {
	if i >= len(args) || args[i].Type() != js.TypeNumber {
		return 0, false
	}
	return args[i].Int(), true
}

func targetKeys(ts []dry.Target) []any {
	out := make([]any, len(ts))
	for i, t := range ts {
		out[i] = t.Key
	}
	return out
}

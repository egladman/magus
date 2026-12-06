//go:build js && wasm

package pine

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall/js"
	"time"
)

// Browser is the DOM of the page this wasm module runs in. Its listeners
// stay registered for the life of the page.
func Browser() DOM[browserElement] {
	doc := js.Global().Get("document")
	b := &browser{doc: doc, measure: doc.Get("documentElement").Call("hasAttribute", "data-pine-measure").Bool()}
	if b.measure {
		js.Global().Set("pineMemStats", js.FuncOf(memStats))
	}
	return b
}

// memStats answers the page's pineMemStats() with the Go heap's size in
// bytes and what its collector has cost so far.
func memStats(js.Value, []js.Value) any {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return map[string]any{
		"heapAlloc":    float64(m.HeapAlloc),
		"heapObjects":  float64(m.HeapObjects),
		"totalAlloc":   float64(m.TotalAlloc),
		"mallocs":      float64(m.Mallocs),
		"collections":  float64(m.NumGC),
		"pauseTotalMs": float64(m.PauseTotalNs) / 1e6,
		"nextGC":       float64(m.NextGC),
	}
}

// Phase adds a "pine:<name>" entry to the browser's performance timeline
// when the page's html element carries data-pine-measure.
func (b *browser) Phase(name string, took time.Duration) {
	if !b.measure {
		return
	}
	perf := js.Global().Get("performance")
	opts := js.Global().Get("Object").New()
	opts.Set("end", perf.Call("now"))
	opts.Set("duration", float64(took)/float64(time.Millisecond))
	perf.Call("measure", "pine:"+name, opts)
}

// FetchText waits for url's body. Call it only from main's goroutine: a
// wait inside an event callback would stop the page's event loop.
func FetchText(url string) (string, error) {
	type answer struct {
		text string
		err  error
	}
	done := make(chan answer, 1)
	failed := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- answer{err: fmt.Errorf("fetch %s: %s", url, args[0].Call("toString").String())}
		return nil
	})
	defer failed.Release()
	gotText := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- answer{text: args[0].String()}
		return nil
	})
	defer gotText.Release()
	gotResponse := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if !args[0].Get("ok").Bool() {
			done <- answer{err: fmt.Errorf("fetch %s: the server answered %d", url, args[0].Get("status").Int())}
			return nil
		}
		args[0].Call("text").Call("then", gotText, failed)
		return nil
	})
	defer gotResponse.Release()
	js.Global().Call("fetch", url).Call("then", gotResponse, failed)
	got := <-done
	return got.text, got.err
}

type browser struct {
	doc js.Value
	// measure turns Phase on.
	measure bool
	// files holds each picked File object; a File's ID is its index.
	files []js.Value
}

type browserElement struct{ v js.Value }

func (b *browser) Root(id string) (browserElement, map[string]string, error) {
	el := b.doc.Call("getElementById", id)
	if !el.Truthy() {
		return browserElement{}, nil, fmt.Errorf("the page has no element with id %q", id)
	}
	flags := map[string]string{}
	attrs := el.Get("attributes")
	for i := range attrs.Length() {
		a := attrs.Index(i)
		if name, ok := strings.CutPrefix(a.Get("name").String(), "data-"); ok {
			flags[name] = a.Get("value").String()
		}
	}
	// The page may show a loading line in the root; the program replaces it.
	el.Call("replaceChildren")
	return browserElement{el}, flags, nil
}

func (b *browser) CreateElement(tag string) browserElement {
	return browserElement{b.doc.Call("createElement", tag)}
}

func (b *browser) CreateText(content string) browserElement {
	return browserElement{b.doc.Call("createTextNode", content)}
}

func (b *browser) Listen(root browserElement, event string, fn func(key string, ev Event)) {
	el := root.v
	el.Call("addEventListener", event, js.FuncOf(func(_ js.Value, args []js.Value) any {
		target := args[0].Get("target")
		if target.Get("closest").Type() != js.TypeFunction {
			return nil
		}
		holder := target.Call("closest", "[data-on-"+event+"]")
		if !holder.Truthy() || !el.Call("contains", holder).Bool() {
			return nil
		}
		fn(holder.Call("getAttribute", "data-on-"+event).String(), b.event(target))
		return nil
	}))
}

// event reads what an input reports; other elements report nothing.
func (b *browser) event(target js.Value) Event {
	var ev Event
	if v := target.Get("value"); v.Type() == js.TypeString {
		ev.Value = v.String()
	}
	if v := target.Get("checked"); v.Type() == js.TypeBoolean {
		ev.Checked = v.Bool()
	}
	if files := target.Get("files"); files.Truthy() {
		for i := range files.Length() {
			f := files.Index(i)
			ev.Files = append(ev.Files, File{
				ID:   len(b.files),
				Name: f.Get("name").String(),
				Size: f.Get("size").Int(),
				MIME: f.Get("type").String(),
			})
			b.files = append(b.files, f)
		}
	}
	return ev
}

func (b *browser) file(id int) (js.Value, error) {
	if id < 0 || id >= len(b.files) {
		return js.Undefined(), fmt.Errorf("no file %d was picked", id)
	}
	return b.files[id], nil
}

func (b *browser) PreviewURL(fileID int) (string, error) {
	f, err := b.file(fileID)
	if err != nil {
		return "", err
	}
	return js.Global().Get("URL").Call("createObjectURL", f).String(), nil
}

func (b *browser) Upload(req UploadRequest, report func(UploadState)) {
	f, err := b.file(req.FileID)
	if err != nil {
		report(UploadState{Err: err})
		return
	}
	form := js.Global().Get("FormData").New()
	form.Call("append", req.Field, f, f.Get("name"))
	xhr := js.Global().Get("XMLHttpRequest").New()

	var funcs []js.Func
	listen := func(target js.Value, event string, fn func(e js.Value)) {
		cb := js.FuncOf(func(_ js.Value, args []js.Value) any {
			fn(args[0])
			return nil
		})
		funcs = append(funcs, cb)
		target.Call("addEventListener", event, cb)
	}
	finish := func(state UploadState) {
		report(state)
		for _, cb := range funcs {
			cb.Release()
		}
	}
	listen(xhr.Get("upload"), "progress", func(e js.Value) {
		report(UploadState{Loaded: e.Get("loaded").Int(), Total: e.Get("total").Int()})
	})
	listen(xhr, "load", func(js.Value) {
		status := xhr.Get("status").Int()
		if status < 200 || status > 299 {
			finish(UploadState{Status: status, Err: fmt.Errorf("the server answered %d", status)})
			return
		}
		finish(UploadState{Status: status, Done: true})
	})
	listen(xhr, "error", func(js.Value) {
		finish(UploadState{Err: errors.New("the upload could not reach the server")})
	})
	listen(xhr, "abort", func(js.Value) {
		finish(UploadState{Err: errors.New("the upload was cancelled")})
	})
	xhr.Call("open", "POST", req.URL)
	xhr.Call("send", form)
}

func (b *browser) Report(err error) {
	js.Global().Get("console").Call("error", err.Error())
}

func (e browserElement) SetAttr(name, value string) {
	switch name {
	case "value":
		// Writing an input's value moves its caret, so skip a write that
		// changes nothing.
		if e.v.Get("value").Type() == js.TypeString && e.v.Get("value").String() != value {
			e.v.Set("value", value)
		}
	case "checked":
		e.v.Set("checked", true)
	}
	e.v.Call("setAttribute", name, value)
}

func (e browserElement) RemoveAttr(name string) {
	if name == "checked" {
		e.v.Set("checked", false)
	}
	e.v.Call("removeAttribute", name)
}

func (e browserElement) SetText(content string) { e.v.Set("nodeValue", content) }

func (e browserElement) Append(child browserElement) {
	e.v.Call("appendChild", child.v)
}

func (e browserElement) ReplaceChild(index int, child browserElement) {
	e.v.Call("replaceChild", child.v, e.v.Get("childNodes").Index(index))
}

func (e browserElement) RemoveChild(index int) {
	e.v.Call("removeChild", e.v.Get("childNodes").Index(index))
}

//go:build js && wasm

package main

import (
	"context"
	"errors"
	"slices"
	"syscall/js"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/pine"
	"github.com/egladman/magus/libs/result"
)

// offered are the gopherbuzz modules a page program may import. The rest
// reach a filesystem, a process or the FFI, which a browser has none of.
var offered = []string{"std", "math", "buffer", "errors", "serializecore", "serialize"}

// main runs the page's Buzz program: the one <script type="text/buzz">,
// inline or by src. The program's own main mounts it with the pine module.
func main() {
	mounted, err := run(context.Background())
	if err != nil || !mounted {
		shown(err)
	}
	// Returning would end the program and its event callbacks with it.
	select {}
}

// shown says why there is no page, if there is none. pine.js takes its loading
// screen away when it hears the event.
func shown(err error) {
	if err != nil {
		pine.ShowFailure(err)
	}
	js.Global().Get("document").Call("dispatchEvent", js.Global().Get("Event").New("pine:started"))
}

// run starts the page's program. mounted is false when it asked for no page.
func run(ctx context.Context) (mounted bool, err error) {
	if js.Global().Get("pineBuild").Type() != js.TypeFunction {
		return false, errors.New(`this page does not load pine.js: put <script src="pine.js"></script> in its head, in place of the script that starts pine.wasm`)
	}
	source, err := programSource()
	if err != nil {
		return false, err
	}
	prelude, err := result.Prelude()
	if err != nil {
		return false, err
	}
	sess := buzz.NewSession(ctx, buzz.WithoutFileImports(), buzz.WithCollection(), buzz.WithPrelude(prelude))
	var mods []buzz.Module
	for _, m := range std.Modules {
		if slices.Contains(offered, m.Name) {
			mods = append(mods, m)
		}
	}
	page, browser := pine.Browser()
	mods = append(mods, pine.Module(page, browser, pine.WithShown(shown), pine.WithMounted(func(string, pine.App) { mounted = true })))
	if err := addModules(sess); err != nil {
		return false, err
	}
	env := buzz.ModuleEnv{Ctx: ctx, Out: consoleWriter{}}
	if err := sess.Provide(env, mods...); err != nil {
		return false, err
	}
	if err := sess.Exec(ctx, source); err != nil {
		return false, err
	}
	entry := sess.GetGlobal("main")
	if !entry.IsFun() {
		return false, errors.New("the program declares no main")
	}
	_, err = sess.CallValue(ctx, entry, []vm.Value{vm.ListValue(nil)})
	return mounted, err
}

// addModules makes each <script type="text/buzz" data-module="name"> a module
// the program imports by that name.
func addModules(sess *buzz.Session) error {
	scripts := js.Global().Get("document").Call("querySelectorAll", `script[type="text/buzz"][data-module]`)
	for i := range scripts.Length() {
		script := scripts.Index(i)
		source, err := scriptText(script)
		if err != nil {
			return err
		}
		sess.SetModuleDecls(script.Call("getAttribute", "data-module").String(), source)
	}
	return nil
}

// programSource returns the page's Buzz program.
func programSource() (string, error) {
	script := js.Global().Get("document").Call("querySelector", `script[type="text/buzz"]:not([data-module])`)
	if !script.Truthy() {
		return "", errors.New(`the page has no <script type="text/buzz">`)
	}
	return scriptText(script)
}

// scriptText returns a script element's source, inline or by src.
func scriptText(script js.Value) (string, error) {
	if src := script.Call("getAttribute", "src"); src.Truthy() {
		return pine.FetchText(src.String())
	}
	return script.Get("textContent").String(), nil
}

// consoleWriter sends std\print to the browser console.
type consoleWriter struct{}

func (consoleWriter) Write(p []byte) (int, error) {
	js.Global().Get("console").Call("log", string(p))
	return len(p), nil
}

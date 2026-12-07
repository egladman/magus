package natives

import (
	"context"
	"io/fs"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/package/launch"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// Modules binds the externs buzz/greet.buzz declares.
func Modules(app launch.App) []buzz.Module {
	return []buzz.Module{{
		Name: "greet",
		Bind: func(s *buzz.Session, _ buzz.ModuleEnv) error {
			s.SetPrivateNatives("greet", map[string]vm.Value{
				"GreetShout": vm.DirectValue("greet.GreetShout", func(_ context.Context, args []vm.Value) (vm.Value, error) {
					return vm.StringValue(args[0].AsString() + "! (" + app.Name + " " + app.Version + ")"), nil
				}),
				"GreetMotd": vm.DirectValue("greet.GreetMotd", func(context.Context, []vm.Value) (vm.Value, error) {
					data, err := fs.ReadFile(app.Assets, "motd.txt")
					return vm.StringValue(strings.TrimSpace(string(data))), err
				}),
			})
			return nil
		},
	}}
}

package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"syscall/js"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/text"
	"github.com/egladman/magus/libs/text/search"
)

type searchVM struct {
	session *buzz.Session
	exports map[string]vm.Value
	source  js.Value
	index   vm.Value
}

func (s *searchVM) open(ctx context.Context) error {
	session := buzz.NewSession(ctx, buzz.WithoutFileImports(), buzz.WithoutFFI())
	if err := session.Provide(buzz.ModuleEnv{Ctx: ctx, Out: io.Discard}, buzzstd.Modules...); err != nil {
		_ = session.Close()
		return err
	}
	var entry string
	for _, module := range []struct {
		files  fs.FS
		prefix string
	}{{text.Sources, ""}, {search.Sources, "search/"}} {
		files, err := fs.ReadDir(module.files, "gen")
		if err != nil {
			_ = session.Close()
			return err
		}
		for _, file := range files {
			path := "gen/" + file.Name()
			src, err := fs.ReadFile(module.files, path)
			if err != nil {
				_ = session.Close()
				return err
			}
			name := module.prefix + strings.TrimSuffix(path, ".buzz")
			if name == "search/gen/search" {
				entry = string(src)
				continue
			}
			session.SetModuleDecls(name, string(src))
		}
	}
	if err := session.Exec(ctx, entry); err != nil {
		_ = session.Close()
		return err
	}
	s.session = session
	s.exports = session.Exports()
	return nil
}

func stringField(row js.Value, name string) vm.Value {
	field := row.Get(name)
	if field.Type() != js.TypeString {
		return vm.StringValue("")
	}
	return vm.StringValue(field.String())
}

func (s *searchVM) prepare(ctx context.Context, rows js.Value) error {
	docs := make([]vm.Value, rows.Length())
	for i := range docs {
		row := rows.Index(i)
		if row.Type() != js.TypeObject {
			return fmt.Errorf("invalid search entry at index %d", i)
		}
		tags := row.Get("tags")
		var values []vm.Value
		if js.Global().Get("Array").Call("isArray", tags).Bool() {
			values = make([]vm.Value, tags.Length())
			for j := range values {
				values[j] = vm.StringValue(tags.Index(j).String())
			}
		}
		entry, err := s.exports["Entry"].NewInstance([]vm.Value{
			stringField(row, "title"), vm.ListValue(values), stringField(row, "description"), stringField(row, "text"),
		})
		if err != nil {
			return err
		}
		docs[i], err = s.session.CallValue(ctx, s.exports["Prepare"], []vm.Value{entry})
		if err != nil {
			return err
		}
	}
	index, err := s.session.CallValue(ctx, s.exports["New"], []vm.Value{vm.ListValue(docs)})
	if err != nil {
		return err
	}
	s.index = index
	s.source = rows
	return nil
}

func (s *searchVM) query(args []js.Value) any {
	if len(args) != 2 || !js.Global().Get("Array").Call("isArray", args[0]).Bool() || args[1].Type() != js.TypeString {
		return map[string]any{"error": "search expects an index and a query"}
	}
	ctx := context.Background()
	if s.session == nil {
		if err := s.open(ctx); err != nil {
			return map[string]any{"error": err.Error()}
		}
	}
	if !s.source.Equal(args[0]) {
		if err := s.prepare(ctx, args[0]); err != nil {
			return map[string]any{"error": err.Error()}
		}
	}
	query, err := s.session.CallValue(ctx, s.exports["Compile"], []vm.Value{vm.StringValue(args[1].String())})
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	result, err := s.session.CallValue(ctx, s.exports["Run"], []vm.Value{s.index, query})
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	hits := result.ListItems()
	data := make([]byte, 8*len(hits))
	for i, hit := range hits {
		index, ok := hit.ObjectFieldAt(0)
		score, valid := hit.ObjectFieldAt(1)
		if !ok || !valid {
			return map[string]any{"error": fmt.Sprintf("invalid search match at index %d", i)}
		}
		binary.LittleEndian.PutUint32(data[8*i:], uint32(index.AsInt()))
		binary.LittleEndian.PutUint32(data[8*i+4:], uint32(score.AsInt()))
	}
	packed := js.Global().Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(packed, data)
	return map[string]any{"value": packed}
}

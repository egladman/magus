package main

import (
	"encoding/binary"
	"fmt"
	"syscall/js"

	"github.com/egladman/magus/libs/text/search"
)

type searchIndex struct {
	source js.Value
	index  search.Index
}

func stringField(row js.Value, name string) string {
	if field := row.Get(name); field.Type() == js.TypeString {
		return field.String()
	}
	return ""
}

func prepareSearch(rows js.Value) (search.Index, error) {
	docs := make([]search.Document, rows.Length())
	for i := range docs {
		row := rows.Index(i)
		if row.Type() != js.TypeObject {
			return search.Index{}, fmt.Errorf("invalid search entry at index %d", i)
		}
		entry := search.Entry{
			Title:       stringField(row, "title"),
			Description: stringField(row, "description"),
			Text:        stringField(row, "text"),
		}
		tags := row.Get("tags")
		if js.Global().Get("Array").Call("isArray", tags).Bool() {
			entry.Tags = make([]string, tags.Length())
			for j := range entry.Tags {
				entry.Tags[j] = tags.Index(j).String()
			}
		}
		docs[i] = search.Prepare(entry)
	}
	return search.New(docs), nil
}

func (s *searchIndex) query(args []js.Value) any {
	if len(args) != 2 || !js.Global().Get("Array").Call("isArray", args[0]).Bool() || args[1].Type() != js.TypeString {
		return map[string]any{"error": "search expects an index and a query"}
	}
	rows := args[0]
	if !s.source.Equal(rows) {
		index, err := prepareSearch(rows)
		if err != nil {
			return map[string]any{"error": err.Error()}
		}
		s.index = index
		s.source = rows
	}
	hits := search.Run(s.index, search.Compile(args[1].String()))
	data := make([]byte, 8*len(hits))
	for i, hit := range hits {
		binary.LittleEndian.PutUint32(data[8*i:], uint32(hit.Index))
		binary.LittleEndian.PutUint32(data[8*i+4:], uint32(hit.Score))
	}
	packed := js.Global().Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(packed, data)
	return map[string]any{"value": packed}
}

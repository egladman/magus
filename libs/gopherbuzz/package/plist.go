package pack

import (
	"bytes"
	_ "embed"
	"encoding/xml"
	"fmt"
	"strings"
	"text/template"
)

//go:embed Info.plist
var infoPlistSource string

var infoPlistTemplate = template.Must(template.New("Info.plist").Funcs(template.FuncMap{
	"xml": func(s string) (string, error) {
		var b strings.Builder
		err := xml.EscapeText(&b, []byte(s))
		return b.String(), err
	},
}).Parse(infoPlistSource))

// infoEntry is one key of Darwin.Info, as the template writes it.
type infoEntry struct {
	Key    string
	IsBool bool
	Bool   bool
	String string
}

// InfoPlist renders the .app's Info.plist. Darwin.Info's keys follow the ones
// buzzpack writes, in sorted order. The App must already pass Validate.
func (a *App) InfoPlist() ([]byte, error) {
	var info []infoEntry
	for _, key := range sortedKeys(a.Darwin.Info) {
		switch v := a.Darwin.Info[key].(type) {
		case bool:
			info = append(info, infoEntry{Key: key, IsBool: true, Bool: v})
		case string:
			info = append(info, infoEntry{Key: key, String: v})
		default:
			return nil, Refusal{Field: "darwin.info." + key, Reason: "is neither a string nor a bool"}
		}
	}
	var buf bytes.Buffer
	err := infoPlistTemplate.Execute(&buf, struct {
		App  *App
		Info []infoEntry
	}{a, info})
	if err != nil {
		return nil, fmt.Errorf("buzzpack: render Info.plist: %w", err)
	}
	return buf.Bytes(), nil
}

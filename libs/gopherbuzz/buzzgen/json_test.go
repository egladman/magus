package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type JSONSuite struct{ lowering }

func TestJSON(t *testing.T) { suite.Run(t, new(JSONSuite)) }

func (s *JSONSuite) TestTaggedRoundTrip() {
	s.agree(`package probe
import "encoding/json"

type Info struct { URL string; OK bool }
type Record struct {
	ID int ` + "`json:\"id,string\"`" + `
	Empty string ` + "`json:\",omitempty\"`" + `
	Skip int ` + "`json:\"-\"`" + `
	private bool
	Owner *Info ` + "`json:\"by,omitempty\"`" + `
	Items []Info
	Scores map[string]float64
	Pair [2]int
}

func Probe() string {
	r := Record{Skip: 1, Scores: map[string]float64{"z": 4.0}}
	data := []byte(` + "`" + `{"ID":"42","Skip":99,"by":{"URL":"go","OK":true},"Items":[{"URL":"a"}],"Scores":{"b":2.5,"a":1},"Pair":[5],"unknown":0}` + "`" + `)
	if err := json.Unmarshal(data, &r); err != nil { return err.Error() }
	if r.Skip != 1 || r.Owner == nil || !r.Owner.OK { return "fields" }
	out, err := json.Marshal(&r)
	if err != nil { return err.Error() }
	return string(out)
}
`)
}

func (s *JSONSuite) TestScalarAndCollectionDestinations() {
	s.agree(`package probe
import "encoding/json"

func Probe() string {
	var n int
	if err := json.Unmarshal([]byte("7"), &n); err != nil { return err.Error() }
	var names []string
	if err := json.Unmarshal([]byte("[\"x\",\"y\"]"), &names); err != nil { return err.Error() }
	var flags map[string]bool
	if err := json.Unmarshal([]byte("{\"y\":true}"), &flags); err != nil { return err.Error() }
	if !flags[names[1]] { return "flags" }
	data, err := json.Marshal(n)
	if err != nil { return err.Error() }
	return names[0] + string(data)
}
`)
}

func (s *JSONSuite) TestErrorsAndNull() {
	s.agree(`package probe
import "encoding/json"

type Item struct{ N int }
type Row struct{ Item *Item; Count uint8; Active bool }

func read(data []byte, dst *Row) error { return json.Unmarshal(data, dst) }

func Probe() string {
	r := &Row{Item: &Item{N: 3}, Count: 4, Active: true}
	for _, text := range []string{"{", "[]", "{\"Count\":true}", "{\"Count\":-1}", "{\"Count\":256}"} {
		if err := read([]byte(text), r); err == nil || err.Error() == "" { return "no error" }
	}
	if err := read([]byte("{\"Item\":null,\"Count\":null}"), r); err != nil { return err.Error() }
	out, err := json.Marshal(r)
	if err != nil { return err.Error() }
	return string(out)
}
`)
}

func (s *JSONSuite) TestUnsupportedCodecsRefuse() {
	s.refuses(`import "encoding/json"
type Record struct{ N int }
func (Record) MarshalJSON() ([]byte, error) { return []byte("0"), nil }
func F(r Record) ([]byte, error) { return json.Marshal(r) }`, stdGap("encoding/json"), "defines MarshalJSON")
	s.refuses(`import "encoding/json"
func F(b []byte) ([]byte, error) { return json.Marshal(b) }`, stdGap("encoding/json"), "base64")
}

func (s *JSONSuite) TestZeroPaddingAndOptionalObject() {
	s.agree(`package probe
import "encoding/json"

type Detail struct { Label string }
type Row struct {
	Detail *Detail ` + "`json:\"detail,omitempty\"`" + `
	Fixed [3]int
}
func Probe() string {
	r := Row{Fixed: [3]int{7}}
	first, err := json.Marshal(r)
	if err != nil { return err.Error() }
	if err = json.Unmarshal([]byte("{\"detail\":{\"label\":\"x\"},\"Fixed\":[1,2,3,4]}"), &r); err != nil { return err.Error() }
	second, err := json.Marshal(r)
	if err != nil { return err.Error() }
	return string(first) + string(second)
}
`)
}

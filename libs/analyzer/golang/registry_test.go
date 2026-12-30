package golang

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestRegistry(t *testing.T) {
	want := strings.Fields(`accessorclone asciistrings benchbeside blankerror clikitmain closedswitch diagmsg errmsg
fieldwise filenames globalrestore hostagnostic hostvocab inlineliteral internalalias jsonlstate
nameoutput namewords passthrough providerio ruletext secretfields stderrprint stringjoin
stutter testisolation testloops testpair testpairing`)
	if got := slices.Sorted(maps.Keys(registry())); !slices.Equal(got, want) {
		t.Fatalf("registered Go passes: %v, want %v", got, want)
	}
}

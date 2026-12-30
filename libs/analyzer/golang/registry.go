package golang

import (
	"github.com/egladman/magus/libs/conventions/accessorclone"
	"github.com/egladman/magus/libs/conventions/asciistrings"
	"github.com/egladman/magus/libs/conventions/benchbeside"
	"github.com/egladman/magus/libs/conventions/blankerror"
	"github.com/egladman/magus/libs/conventions/clikitmain"
	"github.com/egladman/magus/libs/conventions/closedswitch"
	"github.com/egladman/magus/libs/conventions/diagmsg"
	"github.com/egladman/magus/libs/conventions/errmsg"
	"github.com/egladman/magus/libs/conventions/fieldwise"
	"github.com/egladman/magus/libs/conventions/filenames"
	"github.com/egladman/magus/libs/conventions/globalrestore"
	"github.com/egladman/magus/libs/conventions/hostagnostic"
	"github.com/egladman/magus/libs/conventions/hostvocab"
	"github.com/egladman/magus/libs/conventions/inlineliteral"
	"github.com/egladman/magus/libs/conventions/internalalias"
	"github.com/egladman/magus/libs/conventions/jsonlstate"
	"github.com/egladman/magus/libs/conventions/nameoutput"
	"github.com/egladman/magus/libs/conventions/namewords"
	"github.com/egladman/magus/libs/conventions/passthrough"
	"github.com/egladman/magus/libs/conventions/providerio"
	"github.com/egladman/magus/libs/conventions/ruletext"
	"github.com/egladman/magus/libs/conventions/secretfields"
	"github.com/egladman/magus/libs/conventions/stderrprint"
	"github.com/egladman/magus/libs/conventions/stringjoin"
	"github.com/egladman/magus/libs/conventions/stutter"
	"github.com/egladman/magus/libs/conventions/testisolation"
	"github.com/egladman/magus/libs/conventions/testloops"
	"github.com/egladman/magus/libs/testpairing"
	"golang.org/x/tools/go/analysis"
)

type constructor func(string, map[string]any) (*analysis.Analyzer, error)

func registry() map[string]constructor {
	return map[string]constructor{
		"accessorclone":  configure(accessorclone.New),
		"asciistrings":   configure(asciistrings.New),
		"benchbeside":    configure(benchbeside.New),
		"blankerror":     configure(blankerror.New),
		"clikitmain":     configure(clikitmain.New),
		"closedswitch":   configure(closedswitch.New),
		"diagmsg":        configure(diagmsg.New),
		"errmsg":         configure(errmsg.New),
		"fieldwise":      configure(fieldwise.New),
		"filenames":      configure(filenames.New),
		"globalrestore":  configure(globalrestore.New),
		"hostagnostic":   configure(hostagnostic.New),
		"hostvocab":      configure(hostvocab.New),
		"inlineliteral":  configure(inlineliteral.New),
		"internalalias":  configure(internalalias.New),
		"jsonlstate":     configure(jsonlstate.New),
		"nameoutput":     configure(nameoutput.New),
		"namewords":      configure(namewords.New),
		"passthrough":    configure(passthrough.New),
		"providerio":     configure(providerio.New),
		"ruletext":       configure(ruletext.New),
		"secretfields":   configure(secretfields.New),
		"stderrprint":    configure(stderrprint.New),
		"stringjoin":     configure(stringjoin.New),
		"stutter":        configure(stutter.New),
		"testisolation":  configure(testisolation.New),
		"testloops":      configure(testloops.New),
		"testpair": configure(func(struct{}) (*analysis.Analyzer, error) {
			return testpairing.Pairing, nil
		}),
		"testpairing": configure(func(opts testpairing.Options) (*analysis.Analyzer, error) {
			return testpairing.New(opts), nil
		}),
	}
}

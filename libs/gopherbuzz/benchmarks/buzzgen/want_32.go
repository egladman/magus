//go:build 386 || arm

package buzzgen

// What each workload returns, with a Go int of this width.
const (
	wantLedger     = 164543248
	wantGapBuffer  = 205185083
	wantPieceTable = 205185083
	wantLines      = 633646395
	wantFuzzy      = -235868097
	wantReplace    = -105502783
	wantSearch     = -661117316
	wantTokenizer  = -239894776
)

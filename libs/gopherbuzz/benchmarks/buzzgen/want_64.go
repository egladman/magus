//go:build !(386 || arm)

package buzzgen

// What each workload returns, with a Go int of this width.
const (
	wantLedger     = 385273517
	wantGapBuffer  = 988538837
	wantPieceTable = 988538837
	wantLines      = 890780770
	wantFuzzy      = 14362726
	wantReplace    = 756154887
	wantSearch     = 222853637
	wantTokenizer  = 209847255
)

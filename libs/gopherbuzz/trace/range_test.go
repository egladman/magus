package trace

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRangeReadsAFileAndBothLines(t *testing.T) {
	r, err := ParseRange("src/app.buzz:3-9")
	require.NoError(t, err)
	assert.Equal(t, Range{File: "src/app.buzz", Start: 3, End: 9}, r)
	assert.Equal(t, "src/app.buzz:3-9", r.String(), "String writes what ParseRange reads")
}

func TestParseRangeReadsOneLine(t *testing.T) {
	r, err := ParseRange("app.buzz:7")
	require.NoError(t, err)
	assert.Equal(t, Range{File: "app.buzz", Start: 7, End: 7}, r)
}

func TestParseRangeReadsLinesWithNoFile(t *testing.T) {
	r, err := ParseRange("3-9")
	require.NoError(t, err)
	assert.Equal(t, Range{Start: 3, End: 9}, r)
	assert.Equal(t, "3-9", r.String())
}

func TestParseRangeKeepsAWindowsDriveInTheFile(t *testing.T) {
	r, err := ParseRange(`C:\src\app.buzz:3-9`)
	require.NoError(t, err)
	assert.Equal(t, Range{File: `C:\src\app.buzz`, Start: 3, End: 9}, r)
}

func TestParseRangeRefusesAStartThatIsNoNumber(t *testing.T) {
	_, err := ParseRange("app.buzz:x-9")
	assert.EqualError(t, err, `trace range "app.buzz:x-9": start line "x" is not a number; write FILE:START-END`)
}

func TestParseRangeRefusesAnEndThatIsNoNumber(t *testing.T) {
	_, err := ParseRange("app.buzz:3-")
	assert.EqualError(t, err, `trace range "app.buzz:3-": end line "" is not a number; write FILE:START-END`)
}

func TestParseRangeRefusesAnEndBeforeTheStart(t *testing.T) {
	_, err := ParseRange("app.buzz:9-3")
	assert.EqualError(t, err, "trace range app.buzz:9-3: lines run from 1 and the end is not before the start")
}

func TestParseRangeRefusesLineZero(t *testing.T) {
	_, err := ParseRange("0-3")
	assert.EqualError(t, err, "trace range 0-3: lines run from 1 and the end is not before the start")
}

func TestRangeHoldsItsOwnLinesOnly(t *testing.T) {
	r := Range{File: "app.buzz", Start: 3, End: 5}
	assert.False(t, r.holds("app.buzz", 2))
	assert.True(t, r.holds("app.buzz", 3))
	assert.True(t, r.holds("app.buzz", 5))
	assert.False(t, r.holds("app.buzz", 6))
}

func TestRangeNamesAFileByATrailingPartOfItsPath(t *testing.T) {
	r := Range{File: "src/app.buzz", Start: 1, End: 1}
	assert.True(t, r.holds("src/app.buzz", 1), "the path as stamped")
	assert.True(t, r.holds("/work/repo/src/app.buzz", 1), "a longer path that ends in it")
	assert.False(t, r.holds("/work/repo/lib/src/zapp.buzz", 1), "another file")
	assert.False(t, r.holds("/work/repo/mysrc/app.buzz", 1), "a match must start at a path separator")
	assert.False(t, r.holds("", 1), "an unstamped chunk")
}

func TestRangeWithNoFileHoldsEveryChunk(t *testing.T) {
	r := Range{Start: 1, End: 1}
	assert.True(t, r.holds("app.buzz", 1))
	assert.True(t, r.holds("", 1), "an unstamped chunk")
}

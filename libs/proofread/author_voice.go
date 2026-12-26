package proofread

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
)

// VoiceSchema is the api_version naming the shape of a voice file, so a file
// written by another version of proofread is refused rather than misread.
const VoiceSchema = "proofread.voice/v1alpha1"

// MinVoiceTexts is the fewest texts of signed prose, pooled into the
// change-description voice, a [Voice] relaxes the tense rule from.
const MinVoiceTexts = 30

// MinVoiceWords is the fewest words of one kind a [Voice] builds a reference
// from. Under it the kind keeps its counts, and voice-drift abstains on it.
const MinVoiceWords = 1000

// Feature names one measurement of a [Shape] by its JSON path: a number by
// its name, a map entry as "<map>.<key>".
type Feature string

// voiceKinds are the kinds a [Voice] measures: each built-in kind that a
// voice holds to its own measures.
var voiceKinds = func() []Kind {
	var out []Kind

	for _, s := range builtinKinds {
		if s.Voice == s.Name {
			out = append(out, s.Name)
		}
	}

	return out
}()

// sourceKinds are the kinds [BuildVoice] reads texts of: each built-in kind
// held to a voice. Their texts pool into the kind whose voice they share.
var sourceKinds = func() []Kind {
	var out []Kind

	for _, s := range builtinKinds {
		if s.Voice != "" {
			out = append(out, s.Name)
		}
	}

	return out
}()

// Voice is one author's measured style per kind of text. It holds aggregates
// alone: counts, rates and window measures, never a text, a word the author
// chose or a path.
type Voice struct {
	APIVersion string              `json:"api_version"`
	Kinds      map[Kind]VoiceStats `json:"kinds"`
}

// VoiceStats is a [Voice] over the texts of one kind.
type VoiceStats struct {
	Texts int `json:"texts"`
	Words int `json:"words"`
	// Future is the rate per 1000 words, pooled over the texts, of the future
	// tense the tense rule reports.
	Future float64 `json:"future_per_1000"`
	// Windows is the reference voice-drift ranks a draft of the kind against.
	// It is nil on commit messages, under [MinVoiceWords] words, and when no
	// window measured two features.
	Windows Windows `json:"windows,omitempty"`
	// SubjectP95 is the 95th percentile, in characters, of the author's
	// commit subjects. It is set on commit messages of [MinVoiceWords] words
	// or more, and 0 otherwise.
	SubjectP95 float64 `json:"subject_chars_p95,omitempty"`
	// Ranges are the author's 5th and 95th percentiles of each feature a
	// budget or the uniform rule reads, over the same windows. It is nil
	// under [MinVoiceWords] words.
	Ranges map[Feature]Range `json:"ranges,omitempty"`
}

// Windows is what an author's texts of one kind measure when shuffled and
// pooled into windows of 200 words or more: per window, each feature
// voice-drift ranks the kind on that the window has data for. A window with
// fewer than two is not kept. The cut a draft is held to is set when the
// draft is judged, from the windows with data for every feature the draft
// has.
type Windows []map[Feature]float64

// tenseFutureFloor is the rate of "will" per 1000 words at which a voice
// relaxes the tense rule. The study behind voice-drift measured no
// future-tense rate, so the floor is a guess at "uses will at all".
const tenseFutureFloor = 2.0

// BuildVoice measures texts, keyed by kind, into a [Voice]. Kinds that share
// a voice pool into it: descriptions, issues and reviews measure as one.
// A pooled kind of [MinVoiceWords] words or more gets a reference, subject
// lengths for commit messages and [Windows] otherwise. A kind no voice holds
// is an error, as are texts with no prose word.
func BuildVoice(texts map[Kind][]string) (*Voice, error) {
	for kind := range texts {
		if !slices.Contains(sourceKinds, kind) {
			return nil, fmt.Errorf("a voice measures %s, not %s", kindList(sourceKinds), kind)
		}
	}

	pools := map[Kind]*pooledTexts{}

	// sourceKinds order keeps the pooled list, and so the windows, the same
	// for one set of texts.
	for _, kind := range sourceKinds {
		into := spec(kind).Voice
		if pools[into] == nil {
			pools[into] = &pooledTexts{}
		}

		pools[into].add(kind, texts[kind])
	}

	v := &Voice{APIVersion: VoiceSchema, Kinds: map[Kind]VoiceStats{}}

	for _, kind := range voiceKinds {
		p := pools[kind]
		if p == nil || p.stats.Texts == 0 {
			continue
		}

		k := p.stats
		k.Future = round2(1000 * float64(p.futures) / float64(k.Words))

		switch {
		case k.Words < MinVoiceWords:
			// Too few words to rank a draft against: the tense counts alone stand.
		case spec(kind).Reader.Subject:
			k.SubjectP95 = subjectP95(p.kept)
			k.Ranges = buildRanges(kind, p.kept)
		default:
			k.Windows = buildWindows(kind, p.kept)
			k.Ranges = buildRanges(kind, p.kept)
		}

		v.Kinds[kind] = k
	}

	if len(v.Kinds) == 0 {
		return nil, errors.New("no text has a prose word to measure")
	}

	return v, nil
}

// pooledTexts gathers the texts of the kinds one voice holds.
type pooledTexts struct {
	stats   VoiceStats
	futures int
	kept    []string
}

// add counts the texts of list with a prose word, each read as kind, and
// keeps them.
func (p *pooledTexts) add(kind Kind, list []string) {
	for _, text := range list {
		words, futures := tenseCounts(text, kind)
		if words == 0 {
			continue
		}

		p.stats.Texts++
		p.stats.Words += words
		p.futures += futures
		p.kept = append(p.kept, text)
	}
}

// tenseCounts returns text's prose words and its count of the future tense,
// read as kind.
func tenseCounts(text string, kind Kind) (words, futures int) {
	paras := readKind(text, kind)

	words = measure(paras).Words
	if words == 0 {
		return 0, 0
	}

	for _, para := range paras {
		if para.head.heading {
			continue
		}

		futures += len(future.FindAllString(maskSpans(para.text), -1))
	}

	return words, futures
}

// percentile interpolates between the closest ranks of sorted, which holds at
// least one value.
func percentile(sorted []float64, p float64) float64 {
	rank := p * float64(len(sorted)-1)
	lo := int(math.Floor(rank))

	if lo+1 >= len(sorted) {
		return sorted[lo]
	}

	return sorted[lo] + (rank-float64(lo))*(sorted[lo+1]-sorted[lo])
}

// ErrOldVoice marks a voice file in the form earlier proofread versions wrote,
// which carried a schema key. Its numbers cannot be read as a [Voice], so a
// caller refuses it until `proofread voice build` rebuilds the file.
var ErrOldVoice = errors.New("voice file is from an earlier proofread")

// ReadVoice decodes a voice file. A file in the form an earlier proofread wrote
// is an [ErrOldVoice] error that names `proofread voice build`, which rebuilds
// it. A newer or other api_version than [VoiceSchema] is an error, so is a field, kind or feature proofread does
// not know, a feature voice-drift does not rank on its kind, a window with
// fewer than two features, a negative subject length, and a reference on a
// kind that cannot hold it.
func ReadVoice(r io.Reader) (*Voice, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read voice file: %w", err)
	}

	var head struct {
		APIVersion string `json:"api_version"`
		// Schema is the key earlier proofread versions wrote.
		Schema *string `json:"schema"`
	}

	if err := json.Unmarshal(data, &head); err != nil {
		return nil, fmt.Errorf("voice file api_version: %w", err)
	}

	switch {
	case head.Schema != nil:
		return nil, fmt.Errorf("%w: schema %q: rerun `proofread voice build` to rebuild the voice file",
			ErrOldVoice, *head.Schema)
	case head.APIVersion != VoiceSchema:
		return nil, fmt.Errorf("api_version %q is not %s", head.APIVersion, VoiceSchema)
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var v Voice
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("voice file: %w", err)
	}

	for kind, k := range v.Kinds {
		if err := checkVoiceStats(kind, k); err != nil {
			return nil, err
		}
	}

	return &v, nil
}

func checkVoiceStats(kind Kind, k VoiceStats) error {
	if !slices.Contains(voiceKinds, kind) {
		return fmt.Errorf("a voice measures %s, not %s", kindList(voiceKinds), kind)
	}

	if err := checkRanges(kind, k.Ranges); err != nil {
		return err
	}

	switch {
	case k.SubjectP95 < 0:
		return fmt.Errorf("%s: subject length %v is negative", kind, k.SubjectP95)
	case k.SubjectP95 > 0 && !spec(kind).Reader.Subject:
		return fmt.Errorf("%s: only commit messages keep a subject length", kind)
	case k.Windows == nil:
		return nil
	case spec(kind).Reader.Subject:
		return fmt.Errorf("%s: commit messages keep no windows", kind)
	}

	ranked := rankedFeatures(kind)

	for i, w := range k.Windows {
		if len(w) < minVoiceFeatures {
			return fmt.Errorf("%s: window %d has %d features, want %d or more", kind, i, len(w), minVoiceFeatures)
		}

		for f := range w {
			if !slices.ContainsFunc(ranked, func(r voiceFeature) bool { return r.name == f }) {
				return fmt.Errorf("%s: unknown feature %q", kind, f)
			}
		}
	}

	return nil
}

// RelaxesTense reports whether v holds the tense rule to advice on change
// descriptions: its pooled signed prose numbers at least [MinVoiceTexts]
// texts and uses the future tense at the rate an author who writes that way
// does.
func (v *Voice) RelaxesTense() bool {
	if v == nil {
		return false
	}

	k, ok := v.Kinds[KindChangeDescription]

	return ok && k.Texts >= MinVoiceTexts && k.Future >= tenseFutureFloor
}

// WithVoice judges with v: the voice-drift rule runs, which is off with no
// voice, and a deny of the tense rule on a change description becomes advice
// when v [Voice.RelaxesTense]. A nil v gives no voice. The voice rules abstain
// on a kind v holds no reference for, so check [Voice.Covers] first.
func WithVoice(v *Voice) Option { return func(o *options) { o.voice = v } }

// Covers returns nil when v holds a reference for the voice s is judged
// against, or when s is judged against none. Otherwise its error says what v
// lacks: texts of that voice, [MinVoiceWords] words of them, or a window that
// measured two features. A caller refuses such a voice rather than judge with
// the voice rules off.
func (v *Voice) Covers(s KindSpec) error {
	if s.Voice == "" {
		return nil
	}

	k, ok := v.Kinds[s.Voice]

	switch {
	case !ok:
		return fmt.Errorf("it holds no %s texts, which %s is judged against", s.Voice, s.Name)
	case k.Words < MinVoiceWords:
		return fmt.Errorf("it holds %d words of %s, under %d, so %s has no reference to be judged against",
			k.Words, s.Voice, MinVoiceWords, s.Name)
	case !s.Reader.Subject && k.Windows == nil:
		return fmt.Errorf("no window of its %s texts measured two features, so %s has no reference to be judged against",
			s.Voice, s.Name)
	}

	return nil
}

// VoiceKinds are the kinds a [Voice] holds a reference for.
func VoiceKinds() []Kind { return slices.Clone(voiceKinds) }

// VoiceSources are the built-in kinds whose texts [BuildVoice] pools into
// voice, in the order it pools them; none when voice is not a voice kind.
func VoiceSources(voice Kind) []Kind {
	var out []Kind

	for _, kind := range sourceKinds {
		if spec(kind).Voice == voice {
			out = append(out, kind)
		}
	}

	return out
}

// relaxes reports whether v turns rule's deny into advice on s.
func (v *Voice) relaxes(rule Rule, s *KindSpec) bool {
	return rule == RuleTense && s.TenseByVoice && v.RelaxesTense()
}

func kindList(kinds []Kind) string {
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = string(k)
	}

	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// budget is how many times a counting rule lets a text show its habit
// before it reports, and where that number came from.
type budget struct {
	allowed int
	// fromVoice reports whether the author's own texts set allowed.
	fromVoice bool
}

// voiceBudget scales the author's 95th percentile of feature, a rate per
// 1000 words, to in's words, rounded down. A voice never lowers a budget,
// so defaultAllowed stands with no range or a lower one.
func voiceBudget(in input, feature Feature, defaultAllowed int) budget {
	out := budget{allowed: defaultAllowed}

	if in.opts.voice == nil || in.spec.Voice == "" {
		return out
	}

	r, ok := in.opts.voice.Kinds[in.spec.Voice].Ranges[feature]
	if !ok {
		return out
	}

	words := Measure(strings.Join(in.source, "\n"), in.spec.Voice).Words

	if own := int(math.Floor(r.P95 * float64(words) / 1000)); own > defaultAllowed {
		out = budget{allowed: own, fromVoice: true}
	}

	return out
}

// note is the clause a finding adds to say a voice set its budget.
func (b budget) note() string {
	if !b.fromVoice {
		return ""
	}

	return fmt.Sprintf(" Your own texts of this length allow %d; this one has more.", b.allowed)
}

// minRangeWindows is the fewest windows with data for a feature that a
// [Range] is taken from. Under it the feature has no range, and a rule
// reading it keeps its default.
const minRangeWindows = 5

// Range is an author's 5th and 95th percentile of one feature over the
// windows [BuildVoice] pools, and how many windows had data for it.
type Range struct {
	P5      float64 `json:"p5"`
	P95     float64 `json:"p95"`
	Windows int     `json:"windows"`
}

// rangeFeature is one feature a voice keeps a [Range] of.
type rangeFeature struct {
	name Feature
	read func(Shape) (float64, bool)
}

// rangeFeatures are the features a budget or the uniform rule reads, the
// ones the paired calibration in ADR 0037 kept.
var rangeFeatures = []rangeFeature{
	{"triads_per_1000", func(s Shape) (float64, bool) { return s.Triads, s.Words > 0 }},
	{"grammar_per_1000.participial_clause", grammarRate("participial_clause")},
	{"item_words_sd", withheldUnless("item_words_sd", func(s Shape) float64 { return s.ItemWordsStdDev })},
	{"item_opener_share", withheldUnless("item_opener_share", func(s Shape) float64 { return s.ItemOpenerShare })},
	{"opener_class_entropy", withheldUnless("opener_class_entropy", func(s Shape) float64 { return s.OpenerClassEntropy })},
}

func grammarRate(key string) func(Shape) (float64, bool) {
	return func(s Shape) (float64, bool) {
		v, ok := s.Grammar[key]

		return v, ok
	}
}

func withheldUnless(name string, value func(Shape) float64) func(Shape) (float64, bool) {
	return func(s Shape) (float64, bool) { return value(s), !slices.Contains(s.Withheld, name) }
}

// readRangeFeature reads the named range feature from s.
func readRangeFeature(s Shape, name Feature) (float64, bool) {
	i := slices.IndexFunc(rangeFeatures, func(f rangeFeature) bool { return f.name == name })
	if i < 0 {
		return 0, false
	}

	return rangeFeatures[i].read(s)
}

// buildRanges pools texts into windows as voice-drift does. It returns each
// range feature's percentiles over the windows with data for it, and nil
// when no feature has [minRangeWindows].
func buildRanges(kind Kind, texts []string) map[Feature]Range {
	values := map[Feature][]float64{}

	for _, s := range MeasureWindowShapes(texts, kind, voiceWindowWords, VoiceSeed) {
		for _, f := range rangeFeatures {
			if v, ok := f.read(s); ok {
				values[f.name] = append(values[f.name], v)
			}
		}
	}

	var out map[Feature]Range

	for name, vs := range values {
		if len(vs) < minRangeWindows {
			continue
		}

		if out == nil {
			out = map[Feature]Range{}
		}

		slices.Sort(vs)
		out[name] = Range{P5: round4(percentile(vs, 0.05)), P95: round4(percentile(vs, 0.95)), Windows: len(vs)}
	}

	return out
}

func checkRanges(kind Kind, ranges map[Feature]Range) error {
	for name, r := range ranges {
		switch {
		case !slices.ContainsFunc(rangeFeatures, func(f rangeFeature) bool { return f.name == name }):
			return fmt.Errorf("%s: no range is kept of feature %q", kind, name)
		case r.Windows < minRangeWindows:
			return fmt.Errorf("%s: range of %s comes from %d windows, want %d or more", kind, name, r.Windows, minRangeWindows)
		case r.P5 > r.P95:
			return fmt.Errorf("%s: range of %s has p5 %v over p95 %v", kind, name, r.P5, r.P95)
		}
	}

	return nil
}

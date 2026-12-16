package tagwrite

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/tagread"
	"github.com/znth-cx/zentag/internal/taglib"
)

// The merge: every tag item already in the file is kept, and
// only conflicts are rewritten. An existing item is
//
//	(a) replaced when its key is one zentag writes (the field tables, covr, extra_tags; APIC with embed_cover_multifile):
//	    it gets zentag's value, or is removed when zentag has none;
//	(b) rewritten at its own key, as text, when the key is another location of a field zentag writes (tagread's
//	    sources, legacy ones included), zentag has a value for that field, and the stored value differs from it.
//	    M4B freeforms match by name whatever their mean: MediaInfo ignores the mean and joins different values of
//	    one name with " / ", which breaks the RULES §4 value;
//	(c) kept byte for byte otherwise: unknown items, raw/unparsed ones, equal values, the greedy sources
//	    (AUDIBLE_ASIN, CDEK) and the comments tagread reads only as a description fallback (©cmt, COMMENT).
//
// Values compare after the RULES §4 ';' / '\;' / '\\' grammar and trimming; a year location matches on its year.

// Action is what the merge does with one existing item.
type Action string

const (
	ActionKeep    Action = "keep"    // left as it is
	ActionRewrite Action = "rewrite" // (b): zentag's value at the item's own key
	ActionReplace Action = "replace" // (a): zentag writes this key
	ActionRemove  Action = "remove"  // (a) without a value, or an item TagLib cannot write back
)

// Decision is the merge's verdict on one existing item.
type Decision struct {
	Key    string `json:"key"`
	Action Action `json:"action"`
	Field  string `json:"field,omitempty"` // metadata.Field* the key belongs to, when it is one
	Reason string `json:"reason"`
}

// Summary counts the decisions per action and lists the rewritten keys, for the plan display.
type Summary struct {
	Kept, Rewritten, Replaced, Removed int
	RewrittenKeys, RemovedKeys         []string
}

// Summarize counts ds.
func Summarize(ds []Decision) Summary {
	var s Summary
	for _, d := range ds {
		switch d.Action {
		case ActionKeep:
			s.Kept++
		case ActionRewrite:
			s.Rewritten++
			s.RewrittenKeys = append(s.RewrittenKeys, d.Key)
		case ActionReplace:
			s.Replaced++
		case ActionRemove:
			s.Removed++
			s.RemovedKeys = append(s.RemovedKeys, d.Key)
		}
	}
	return s
}

// String is the one-line plan summary: "kept 3 existing items, rewrote 1 conflicting (----:com.apple.iTunes:LANGUAGE)".
func (s Summary) String() string {
	out := fmt.Sprintf("kept %d existing item%s, rewrote %d conflicting", s.Kept, plural(s.Kept), s.Rewritten)
	if len(s.RewrittenKeys) > 0 {
		out += " (" + strings.Join(s.RewrittenKeys, ", ") + ")"
	}
	if s.Replaced > 0 {
		out += fmt.Sprintf(", replaced %d at zentag's keys", s.Replaced)
	}
	if s.Removed > 0 {
		out += fmt.Sprintf(", removed %d (%s)", s.Removed, strings.Join(s.RemovedKeys, ", "))
	}
	return out
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// formatToken is tagread's format name for f.
func formatToken(f Format) string { return strings.ToUpper(string(f)) }

// keptSources are tagread sources (b) never rewrites: transform-only greedy fallbacks and the comments tagread reads
// only when nothing better holds a description.
var keptSources = map[Format][]string{
	M4B:  {freeform + "AUDIBLE_ASIN", "CDEK", "©cmt"},
	MP3:  {"TXXX:AUDIBLE_ASIN"},
	FLAC: {"AUDIBLE_ASIN", "COMMENT"},
}

// multiFields are RULES §4 "Multiple: Yes" fields, compared value by value.
var multiFields = map[string]bool{
	metadata.FieldAuthor: true, metadata.FieldNarrator: true, metadata.FieldPublisher: true, metadata.FieldGenre: true,
	metadata.FieldSeries: true, metadata.FieldSeriesPart: true,
}

// sameKey compares item keys the way the formats do: Vorbis names, TXXX descriptions and freeform names fold case.
func sameKey(f Format, a, b string) bool { return normKey(f, a) == normKey(f, b) }

// IsWrittenKey reports whether key is one zentag writes in format f (the field table, covr for M4B, or one of extra):
// such an item always gets zentag's value (merge rule a). check uses it to tell fixable findings from kept items.
func IsWrittenKey(f Format, key string, extra []string) bool {
	for _, r := range Table(f) {
		if sameKey(f, r.Location, key) {
			return true
		}
	}
	if f == M4B && key == "covr" {
		return true
	}
	kvs, _ := ParseExtra(f, extra)
	for _, kv := range kvs {
		if sameKey(f, kv.Key, key) {
			return true
		}
	}
	for _, e := range extra { // an entry with an empty value still claims its key
		if k, _, ok := strings.Cut(e, "="); ok && sameKey(f, strings.TrimSpace(k), key) {
			return true
		}
	}
	return false
}

// writtenFields are the fields zentag writes in f, so (b) only rewrites their other locations (M4B has no subtitle).
func writtenFields(f Format) map[string]bool {
	out := map[string]bool{}
	for _, r := range Table(f) {
		out[r.Field] = true
	}
	if f == M4B {
		out[metadata.FieldLanguage] = true
	}
	return out
}

// existing is one item already in the file, format-neutral.
type existing struct {
	key    string
	values []string // text values; nil for raw items
	raw    bool     // unparsed, binary or a non-text frame: never compared by value
}

// decide is the merge rule for one existing item; vals are zentag's Values. For (b) it returns the field.
func decide(f Format, vals map[string]string, extra []string, embedCover bool, it existing) Decision {
	d := Decision{Key: it.key}
	if IsWrittenKey(f, it.key, extra) || (embedCover && f == MP3 && it.key == "APIC") {
		d.Field = tableField(f, it.key)
		if (f == M4B && it.key == "covr") || (f == MP3 && it.key == "APIC") {
			d.Field = metadata.FieldCover
		}
		if d.Field == metadata.FieldCover {
			d.Action, d.Reason = ActionReplace, "zentag writes the cover"
			return d
		}
		v := vals[d.Field]
		if d.Field != "" && f == FLAC && (d.Field == FieldTrack || d.Field == FieldDisc) {
			v = pairValue(strings.ToUpper(it.key), v)
		}
		if d.Field == "" || v != "" { // extra_tags keys have no field
			d.Action, d.Reason = ActionReplace, "zentag writes "+it.key
			return d
		}
		if d.Field == FieldDisc {
			// Disc releases are refused, so zentag never has a disc value: an existing disc
			// number is not a conflict and stays.
			d.Action, d.Reason = ActionKeep, "zentag does not handle discs"
			return d
		}
		d.Action, d.Reason = ActionRemove, "zentag writes "+it.key+" but has no value for it now"
		return d
	}
	d.Action = ActionKeep
	field, ok := conflictField(f, it.key)
	switch {
	case !ok:
		d.Reason = "not a key zentag writes"
	case it.raw:
		d.Field, d.Reason = field, "unparsed item, kept byte for byte"
	case vals[field] == "":
		d.Field, d.Reason = field, "zentag has no "+field
	case sameValue(field, it.values, vals[field]):
		d.Field, d.Reason = field, "same "+field+" as zentag's"
	default:
		d.Field, d.Action, d.Reason = field, ActionRewrite, "another location of "+field+" with a different value"
	}
	return d
}

// tableField is the field the table row at key writes ("" for an extra tag).
func tableField(f Format, key string) string {
	for _, r := range Table(f) {
		if sameKey(f, r.Location, key) {
			return r.Field
		}
	}
	return ""
}

// mediaInfoNames are freeform names MediaInfo shows under a required standard field (measured on 26.05; names are
// case-sensitive there), so a different value would be joined into that field.
var mediaInfoNames = map[string]string{
	"Title": metadata.FieldTitle, "PERFORMER": metadata.FieldAuthor, "Performer": metadata.FieldAuthor,
}

// conflictField is the zentag field an existing item competes with: its own location, or for an M4B freeform of any
// mean the field zentag keeps under that name.
func conflictField(f Format, key string) (string, bool) {
	if f != M4B || !strings.HasPrefix(key, "----:") {
		return sourceField(f, key)
	}
	_, name, ok := strings.Cut(strings.TrimPrefix(key, "----:"), ":")
	if !ok {
		return sourceField(f, key)
	}
	if field, ok := mediaInfoNames[name]; ok {
		return field, true
	}
	return sourceField(f, freeform+name)
}

// sourceField finds key among tagread's locations of a field zentag writes in f, minus keptSources.
func sourceField(f Format, key string) (string, bool) {
	if slices.ContainsFunc(keptSources[f], func(k string) bool { return strings.EqualFold(k, key) }) {
		return "", false
	}
	written := writtenFields(f)
	fields := make([]string, 0, len(written))
	for field := range written {
		fields = append(fields, field)
	}
	slices.Sort(fields)
	for _, field := range fields {
		for _, loc := range tagread.SourcesFor(formatToken(f), field) {
			if strings.EqualFold(loc, key) {
				return field, true
			}
		}
	}
	return "", false
}

// sameValue compares stored values with zentag's value of field.
func sameValue(field string, stored []string, want string) bool {
	if field == metadata.FieldYear {
		return len(stored) > 0 && mediainfo.ParseYear(strings.TrimSpace(stored[0])) == mediainfo.ParseYear(want) && mediainfo.ParseYear(want) > 0
	}
	if multiFields[field] {
		var got []string
		for _, s := range stored {
			got = append(got, splitTrim(s)...)
		}
		return slices.Equal(got, splitTrim(want))
	}
	return len(stored) == 1 && Clean(stored[0]) == Clean(want)
}

func splitTrim(s string) []string {
	var out []string
	for _, v := range metadata.SplitTags(s) {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// M4BMerge is the merged ilst of one M4B.
type M4BMerge struct {
	// Written are zentag's items plus the rewritten conflicts: they read back with exactly these values.
	Written []taglib.MP4Item
	// Kept are the existing items left alone, as MP4Items read them: they read back identical.
	Kept []taglib.MP4Item
	// Carry are the Kept items as whole atoms (MP4ItemAtoms), written back byte for byte.
	Carry     []taglib.MP4Item
	Decisions []Decision
}

// Items is the full set for MP4ReplaceItems.
func (m M4BMerge) Items() []taglib.MP4Item { return append(slices.Clone(m.Written), m.Carry...) }

// MergeM4B merges zentag's items (M4BItems) with the existing ones; atoms are MP4ItemAtoms of the same file.
// An unparsed item MP4Items reports a second time under another key (a NUL-named atom) rides along with
// the atom kept under TagLib's key and is expected back the same way.
func MergeM4B(in Input, written, existingItems []taglib.MP4Item, atoms map[string][]byte) M4BMerge {
	vals := Values(M4B, in)
	m := M4BMerge{Written: slices.Clone(written)}
	var echoes []taglib.MP4Item
	for _, it := range existingItems {
		if it.Key == "" {
			// TagLib names no item "" in udta/meta/ilst; an mdta ilst has index-named children it reports so.
			m.Decisions = append(m.Decisions, Decision{Key: it.Key, Action: ActionRemove, Reason: "an mdta item cannot be written back as ilst"})
			continue
		}
		atom, hasAtom := atoms[it.Key]
		if !hasAtom && it.Unparsed && atomOf(atoms, it.Raw) != "" {
			echoes = append(echoes, it)
			continue
		}
		ex := existing{key: it.Key, raw: it.Unparsed || it.Type != taglib.MP4TypeText}
		if !ex.raw {
			ex.values = it.Values
		}
		d := decide(M4B, vals, in.Extra, false, ex)
		switch {
		case d.Action == ActionKeep && !hasAtom:
			d.Action, d.Reason = ActionRemove, "TagLib cannot write this item back"
		case d.Action == ActionKeep:
			m.Kept = append(m.Kept, it)
			m.Carry = append(m.Carry, taglib.MP4Item{Key: it.Key, Raw: atom})
		case d.Action == ActionRewrite:
			m.Written = append(m.Written, taglib.MP4Item{Key: it.Key, Type: taglib.MP4TypeText, Values: []string{vals[d.Field]}})
		}
		m.Decisions = append(m.Decisions, d)
	}
	for _, it := range echoes {
		k := atomOf(atoms, it.Raw)
		if slices.ContainsFunc(m.Carry, func(c taglib.MP4Item) bool { return c.Key == k }) {
			m.Kept = append(m.Kept, it)
		}
	}
	return m
}

// atomOf returns the key whose atom is raw ("" when none): an unparsed item reported twice.
func atomOf(atoms map[string][]byte, raw []byte) string {
	if raw == nil {
		return ""
	}
	for k, a := range atoms {
		if bytes.Equal(a, raw) {
			return k
		}
	}
	return ""
}

// MP3Merge is the merged ID3v2 tag of one MP3.
type MP3Merge struct {
	// Written are zentag's frames plus the rewritten conflicts (UTF-8, read back exactly).
	Written []taglib.ID3Frame
	// Kept are the existing frames left in place, as ID3v2Frames read them; Keep are their positions.
	Kept      []taglib.ID3Frame
	Keep      []int
	Decisions []Decision
}

// FrameKey is the merge key of an ID3v2 frame: "TXXX:<desc>", "COMM" for the description comment (no description),
// "COMM:<desc>" for a described one, otherwise the frame id. It matches tagread's item keys.
func FrameKey(fr taglib.ID3Frame) string {
	switch {
	case fr.ID == "TXXX":
		return "TXXX:" + fr.Description
	case fr.ID == "COMM" && fr.Description != "":
		return "COMM:" + fr.Description
	}
	return fr.ID
}

// MergeMP3 merges zentag's frames (MP3Frames) with the existing ones (ID3v2Frames of the same handle). embedCover
// is embed_cover_multifile: existing APIC frames then make way for zentag's picture; otherwise they stay.
func MergeMP3(in Input, written, existingFrames []taglib.ID3Frame, embedCover bool) MP3Merge {
	vals := Values(MP3, in)
	m := MP3Merge{Written: slices.Clone(written)}
	rewritten := map[string]bool{}
	for i, fr := range existingFrames {
		key := FrameKey(fr)
		isText := fr.Raw == nil && (fr.ID == "TXXX" || fr.ID == "COMM" || strings.HasPrefix(fr.ID, "T"))
		ex := existing{key: key, raw: !isText}
		if isText {
			ex.values = fr.Text
		}
		d := decide(MP3, vals, in.Extra, embedCover, ex)
		switch d.Action {
		case ActionKeep:
			m.Kept = append(m.Kept, fr)
			m.Keep = append(m.Keep, i)
		case ActionRewrite:
			nk := normKey(MP3, key)
			if rewritten[nk] {
				d.Action, d.Reason = ActionRemove, "duplicate of a rewritten "+key
				break
			}
			rewritten[nk] = true
			nf := taglib.ID3Frame{ID: fr.ID, Description: fr.Description, Text: []string{vals[d.Field]}, Encoding: taglib.ID3UTF8}
			m.Written = append(m.Written, nf)
		}
		m.Decisions = append(m.Decisions, d)
	}
	return m
}

// FLACMerge is the merged Vorbis comment of one FLAC.
type FLACMerge struct {
	// Written are zentag's fields plus the rewritten conflicts (cleaned, read back exactly).
	Written map[string][]string
	// Kept are the existing fields left as they were, written back verbatim.
	Kept      map[string][]string
	Decisions []Decision
}

// MergeFLAC merges zentag's fields (FLACFields) with the existing ones (XiphFields). PICTURE blocks are not
// Vorbis fields; the engine keeps them unless embed_cover_multifile replaces them.
func MergeFLAC(in Input, written, existingFields map[string][]string) FLACMerge {
	vals := Values(FLAC, in)
	m := FLACMerge{Written: map[string][]string{}, Kept: map[string][]string{}}
	for k, v := range written {
		m.Written[k] = slices.Clone(v)
	}
	keys := make([]string, 0, len(existingFields))
	for k := range existingFields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		vs := existingFields[k]
		d := decide(FLAC, vals, in.Extra, false, existing{key: k, values: vs})
		switch d.Action {
		case ActionKeep:
			m.Kept[strings.ToUpper(k)] = slices.Clone(vs)
		case ActionRewrite:
			m.Written[strings.ToUpper(k)] = []string{vals[d.Field]}
		}
		m.Decisions = append(m.Decisions, d)
	}
	return m
}

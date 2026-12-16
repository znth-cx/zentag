package mediainfo

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

// Report is one parsed `mediainfo --Output=JSON` run. check reads everything it needs from MediaInfo out of one run per file:
// codec facts (Probe), the visibility judgement and the fallback tags.
type Report struct {
	// Version is MediaInfoLib's version from creatingLibrary ("26.05"); "" when the output did not say.
	Version string
	General Fields
	// Audio is the first Audio track.
	Audio Fields
	// AudioCount counts Audio tracks; Menus counts Menu tracks (MediaInfo shows QT and Nero chapters as separate menus).
	AudioCount int
	Menus      int
}

// Fields is one MediaInfo track: its named keys and its "extra" object, values rendered as strings.
type Fields struct {
	Named map[string]string
	Extra map[string]string
}

// Get returns a named key ("Performer") or an extra key ("extra.SERIES"); extra keys match case-insensitively, as tag names do.
func (f Fields) Get(key string) string {
	if name, ok := strings.CutPrefix(key, "extra."); ok {
		if v, ok := f.Extra[name]; ok {
			return v
		}
		for k, v := range f.Extra {
			if strings.EqualFold(k, name) {
				return v
			}
		}
		return ""
	}
	return f.Named[key]
}

// Get resolves a "General.<key>" or "Audio.<key>" key-table key.
func (r *Report) Get(location string) string {
	track, key, ok := strings.Cut(location, ".")
	if !ok {
		return ""
	}
	switch track {
	case "General":
		return r.General.Get(key)
	case "Audio":
		return r.Audio.Get(key)
	}
	return ""
}

// AtLeast reports whether Version is at least major.minor; an unknown version is assumed current (the visibility rules were
// calibrated on 26.05), because an old MediaInfo prints creatingLibrary too.
func (r *Report) AtLeast(major, minor int) bool {
	if r.Version == "" {
		return true
	}
	ma, mi, ok := parseVersion(r.Version)
	if !ok {
		return true
	}
	return ma > major || (ma == major && mi >= minor)
}

// parseVersion splits "26.05" or "v25.07.1" into major and minor.
func parseVersion(v string) (int, int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	ma, err1 := strconv.Atoi(parts[0])
	mi, err2 := strconv.Atoi(parts[1])
	return ma, mi, err1 == nil && err2 == nil
}

// Technical returns the codec facts Probe reports.
func (r *Report) Technical() TechnicalInfo {
	a := r.Audio
	// BitRate absent on VBR encodes; fall back to nominal, then stream size/duration, else 0.
	bps := parseBitrateBps(a.Get("BitRate"), a.Get("BitRate_Nominal"))
	if bps == 0 {
		bps = bitrateFromStreamSize(a.Get("StreamSize"), a.Get("Duration"))
	}
	info := TechnicalInfo{
		Container: r.General.Get("Format"),
		Codec:     a.Get("Format"),
		Profile:   a.Get("Format_Profile"),
		Bitrate:   (bps + 500) / 1000,
		Atmos:     isAtmos(a),
	}
	if secs, err := strconv.ParseFloat(strings.TrimSpace(a.Get("Duration")), 64); err == nil && secs > 0 {
		info.DurationMs = int64(secs*1000 + 0.5)
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(a.Get("StreamSize")), 10, 64); err == nil && n > 0 {
		info.AudioBytes = n
	}
	return info
}

// isAtmos reads MediaInfo's Atmos finding for an audio track: Format_AdditionalFeatures "JOC" (E-AC-3 JOC), a Format
// spelled "E-AC-3 JOC" (older MediaInfo), or a commercial name "... with Dolby Atmos" (also TrueHD Atmos).
func isAtmos(a Fields) bool {
	return strings.Contains(strings.ToUpper(a.Get("Format_AdditionalFeatures")), "JOC") ||
		strings.Contains(strings.ToUpper(a.Get("Format")), "JOC") ||
		strings.Contains(strings.ToLower(a.Get("Format_Commercial_IfAny")), "atmos")
}

// Inspect runs mediainfo once on path and parses the whole report.
func (w *Wrapper) Inspect(ctx context.Context, path string) (*Report, error) {
	out, err := w.Runner.Run(ctx, w.BinPath, []string{"--Output=JSON", cliPath(path)})
	if err != nil {
		slog.ErrorContext(ctx, "mediainfo run failed", "path", path, "error", err, "output", string(out))
		return nil, fmt.Errorf("mediainfo %q: %w", path, err)
	}
	r, err := ParseReport(out)
	if err != nil {
		slog.ErrorContext(ctx, "mediainfo output parse failed", "path", path, "error", err)
		return nil, fmt.Errorf("mediainfo %q: %w", path, err)
	}
	return r, nil
}

// ParseReport decodes `mediainfo --Output=JSON` output. It fails when there is no General or no Audio track.
func ParseReport(data []byte) (*Report, error) {
	var raw struct {
		CreatingLibrary struct {
			Version string `json:"version"`
		} `json:"creatingLibrary"`
		Media struct {
			Track []map[string]json.RawMessage `json:"track"`
		} `json:"media"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse JSON: %w", err)
	}
	r := &Report{Version: raw.CreatingLibrary.Version}
	var haveGeneral, haveAudio bool
	for _, t := range raw.Media.Track {
		var typ string
		_ = json.Unmarshal(t["@type"], &typ)
		switch typ {
		case "General":
			if !haveGeneral {
				r.General, haveGeneral = decodeFields(t), true
			}
		case "Audio":
			r.AudioCount++
			if !haveAudio {
				r.Audio, haveAudio = decodeFields(t), true
			}
		case "Menu":
			r.Menus++
		}
	}
	if !haveGeneral {
		return nil, fmt.Errorf("no General track in output")
	}
	if !haveAudio {
		return nil, fmt.Errorf("no Audio track in output")
	}
	return r, nil
}

// decodeFields renders one track object; "@"-keys are dropped.
func decodeFields(t map[string]json.RawMessage) Fields {
	f := Fields{Named: map[string]string{}, Extra: map[string]string{}}
	for k, v := range t {
		switch {
		case strings.HasPrefix(k, "@"):
		case k == "extra":
			var extra map[string]json.RawMessage
			if json.Unmarshal(v, &extra) == nil {
				for ek, ev := range extra {
					f.Extra[ek] = renderValue(ev)
				}
			}
		default:
			f.Named[k] = renderValue(v)
		}
	}
	return f
}

// renderValue turns a MediaInfo JSON value into display text: strings as-is, arrays (a repeated tag) joined with " / " as MediaInfo's
// text view does, and {"@dt":"binary.base64","#value":…} (values with control characters) decoded.
func renderValue(v json.RawMessage) string {
	v = bytes.TrimSpace(v)
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var arr []json.RawMessage
	if json.Unmarshal(v, &arr) == nil {
		parts := make([]string, len(arr))
		for i, a := range arr {
			parts[i] = renderValue(a)
		}
		return strings.Join(parts, " / ")
	}
	var obj struct {
		DT    string `json:"@dt"`
		Value string `json:"#value"`
	}
	if json.Unmarshal(v, &obj) == nil && obj.Value != "" {
		if obj.DT == "binary.base64" {
			if b, err := base64.StdEncoding.DecodeString(obj.Value); err == nil {
				return string(b)
			}
		}
		return obj.Value
	}
	return strings.Trim(string(v), `"`)
}

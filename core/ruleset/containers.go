package ruleset

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
)

// CheckLossyContainer validates lossy slot contains M4B per RULES.md §6.
func CheckLossyContainer(meta *metadata.Metadata) []Violation {
	if meta == nil {
		return nil
	}

	if len(meta.Tracks) == 0 {
		return nil
	}

	var violations []Violation
	seen := make(map[string]bool)

	for _, track := range meta.Tracks {
		container := strings.ToLower(track.Container)
		codec := strings.ToLower(track.Codec)

		isLossy := codec == "aac" || codec == "mp3" || codec == "opus"

		if !isLossy {
			continue
		}

		if container != "m4b" {
			key := container + "|" + codec
			if seen[key] {
				continue
			}
			seen[key] = true
			violations = append(violations, newViolation(RuleLossyContainer, SeverityUpgradable,
				fmt.Sprintf("container %q with codec %q should be M4B", track.Container, track.Codec)).
				withHint("RULES §6: non-M4B releases in the lossy slot are upgradable"))
		}
	}

	return violations
}

// CheckMixedFormat validates every track shares one container+codec combo.
// A directory mixing formats (e.g. MP3 and FLAC) is structurally invalid per RULES.md §5 slots.
func CheckMixedFormat(meta *metadata.Metadata) []Violation {
	if meta == nil {
		return nil
	}

	if len(meta.Tracks) < 2 {
		return nil
	}

	type fmtCombo struct{ container, codec string }
	var distinct []fmtCombo
	seen := make(map[[2]string]bool)

	for _, track := range meta.Tracks {
		k := [2]string{strings.ToLower(track.Container), strings.ToLower(track.Codec)}
		if seen[k] {
			continue
		}
		seen[k] = true
		distinct = append(distinct, fmtCombo{track.Container, track.Codec})
	}

	if len(distinct) < 2 {
		return nil
	}

	parts := make([]string, len(distinct))
	for i, c := range distinct {
		parts[i] = fmt.Sprintf("container %q codec %q", c.container, c.codec)
	}

	return []Violation{newViolation(RuleMixedFormat, SeverityProhibited, "tracks have mixed formats: "+strings.Join(parts, ", "))}
}

// encoderTagKeys are tag items that name the encoder, scanned for lossy_transcode hints.
var encoderTagKeys = []string{"©too", "TSSE", "TENC", "ENCODER", "ENCODED-BY", "ENCODED_BY", "ENCODING", "ENCODEDBY"}

// CheckLossyTranscode gives RULES §6 lossy->lossy transcode hints (warn, heuristics only): MP3 audio inside an MP4 container,
// or AAC/USAC audio whose encoder tag names LAME (an MP3 encoder).
func CheckLossyTranscode(meta *metadata.Metadata) []Violation {
	if meta == nil || len(meta.Tracks) == 0 {
		return nil
	}
	tr := meta.Tracks[0]
	if strings.EqualFold(tr.Container, "M4B") && strings.EqualFold(tr.Codec, "MP3") {
		return []Violation{newViolation(RuleLossyTranscode, SeverityWarn, "MP3 audio inside an M4B container").
			withHint("RULES §6: lossy -> lossy transcodes are upgradable")}
	}
	if !strings.EqualFold(tr.Codec, "AAC") && !strings.EqualFold(tr.Codec, "USAC") {
		return nil
	}
	for _, item := range meta.FileTags {
		if !slices.ContainsFunc(encoderTagKeys, func(k string) bool { return strings.EqualFold(k, item.Key) || strings.EqualFold("TXXX:"+k, item.Key) }) {
			continue
		}
		if strings.Contains(strings.ToLower(item.Value), "lame") {
			return []Violation{newViolation(RuleLossyTranscode, SeverityWarn, fmt.Sprintf("%s audio but encoder tag %s says %q", tr.Codec, item.Key, item.Value)).
				withHint("an MP3 encoder string on AAC audio suggests an MP3 -> AAC transcode (RULES §6: upgradable)")}
		}
	}
	return nil
}

// atmosCodecs are the codecs that belong to RULES §5's Atmos slot.
var atmosCodecs = []string{"DD", "DDP", "TrueHD"}

// CheckAtmosSlot notes (warn, informational) that a Dolby codec release belongs to RULES §5's Atmos slot, not the lossy one.
// Dolby audio without Atmos gets dolby_not_atmos instead (CheckDolbyAtmos).
func CheckAtmosSlot(meta *metadata.Metadata) []Violation {
	if meta == nil || len(meta.Tracks) == 0 || !slices.Contains(atmosCodecs, meta.Tracks[0].Codec) || notAtmosTrack(meta) >= 0 {
		return nil
	}
	return []Violation{newViolation(RuleAtmosSlot, SeverityWarn, fmt.Sprintf("%s audio: this release goes in the Atmos slot", meta.Tracks[0].Codec)).
		withHint("RULES §5: Atmos slot formats are TrueHD Atmos and DD+ Atmos")}
}

// notAtmosTrack returns the index of the first Dolby track that is not Atmos, or -1: DD (AC-3) always, since it cannot carry
// Atmos; DDP and TrueHD when MediaInfo found no Atmos. DDP/TrueHD tracks with Atmos unknown (nil: a session saved before the
// probe recorded it) are skipped, so an old session is not reported on a guess.
func notAtmosTrack(meta *metadata.Metadata) int {
	for i, tr := range meta.Tracks {
		switch {
		case strings.EqualFold(tr.Codec, "DD"):
			return i
		case (strings.EqualFold(tr.Codec, "DDP") || strings.EqualFold(tr.Codec, "TrueHD")) && tr.Atmos != nil && !*tr.Atmos:
			return i
		}
	}
	return -1
}

// CheckDolbyAtmos reports Dolby audio without Atmos as not allowed: only DD+ Atmos and TrueHD Atmos are accepted for now
// (RULES §5), so plain DD+, TrueHD without Atmos and DD (AC-3) are prohibited. Not fixable: transform
// still runs when asked, but the audio itself needs an Atmos source.
func CheckDolbyAtmos(meta *metadata.Metadata) []Violation {
	if meta == nil {
		return nil
	}
	i := notAtmosTrack(meta)
	if i < 0 {
		return nil
	}
	var msg string
	switch tr := meta.Tracks[i]; tr.Codec {
	case "DD":
		msg = "DD (AC-3) audio cannot carry Dolby Atmos: DD is not allowed"
	case "DDP":
		msg = "DDP audio without Dolby Atmos (no JOC objects): plain DD+ is not allowed"
	default:
		msg = tr.Codec + " audio without Dolby Atmos: only TrueHD Atmos is allowed"
	}
	if len(meta.Tracks) > 1 {
		msg += fmt.Sprintf(" (%s)", filepath.Base(meta.Tracks[i].Path))
	}
	return []Violation{newViolation(RuleDolbyNotAtmos, SeverityProhibited, msg).
		withHint("RULES §5: only DD+ Atmos and TrueHD Atmos are allowed for now; this needs an Atmos source (zentag cannot fix the audio)")}
}

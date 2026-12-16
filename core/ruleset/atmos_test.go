package ruleset

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/metadata"
)

func ptr[T any](v T) *T { return &v }

func dolbyMeta(codec string, atmos ...*bool) *metadata.Metadata {
	m := &metadata.Metadata{}
	for i, a := range atmos {
		m.Tracks = append(m.Tracks, metadata.Track{Path: []string{"a/01.m4b", "a/02.m4b", "a/03.m4b"}[i], Container: "M4B", Codec: codec, Atmos: a})
	}
	return m
}

// Only DD+ Atmos and TrueHD Atmos are allowed (RULES §5): plain DD+, TrueHD without Atmos and DD (AC-3)
// are prohibited and not fixable, so transform still runs.
func TestCheckDolbyAtmos(t *testing.T) {
	for _, c := range []struct {
		name string
		meta *metadata.Metadata
		want string // message fragment; "" = no finding
	}{
		{"plain DD+", dolbyMeta("DDP", ptr(false)), "plain DD+ is not allowed"},
		{"TrueHD without Atmos", dolbyMeta("TrueHD", ptr(false)), "only TrueHD Atmos is allowed"},
		{"DD", dolbyMeta("DD", ptr(false)), "DD is not allowed"},
		{"DD, Atmos unknown: AC-3 never carries Atmos", dolbyMeta("DD", nil), "DD is not allowed"},
		{"DD+ Atmos", dolbyMeta("DDP", ptr(true)), ""},
		{"TrueHD Atmos", dolbyMeta("TrueHD", ptr(true)), ""},
		{"DD+, Atmos unknown (old session): no guess", dolbyMeta("DDP", nil), ""},
		{"TrueHD, Atmos unknown (old session): no guess", dolbyMeta("TrueHD", nil), ""},
		{"AAC", dolbyMeta("AAC", ptr(false)), ""},
		{"nil", nil, ""},
	} {
		vs := CheckDolbyAtmos(c.meta)
		if c.want == "" {
			assert.Empty(t, vs, c.name)
			continue
		}
		require.Len(t, vs, 1, c.name)
		assert.Equal(t, RuleDolbyNotAtmos, vs[0].Rule, c.name)
		assert.Equal(t, SeverityProhibited, vs[0].Severity, c.name)
		assert.False(t, vs[0].Fixable, "%s: transform cannot add Atmos to the audio", c.name)
		assert.Contains(t, vs[0].Message, c.want, c.name)
		assert.NotContains(t, vs[0].Message, "01.m4b", "%s: a single file needs no name", c.name)
	}

	vs := CheckDolbyAtmos(dolbyMeta("DDP", ptr(true), ptr(false), ptr(false)))
	require.Len(t, vs, 1, "one finding per item")
	assert.Contains(t, vs[0].Message, "02.m4b", "a split item names the first non-Atmos file")
}

// atmos_slot's "goes in the Atmos slot" note is wrong for non-Atmos Dolby audio, which dolby_not_atmos reports instead.
func TestCheckAtmosSlot_NotAtmos(t *testing.T) {
	assert.Empty(t, CheckAtmosSlot(dolbyMeta("DDP", ptr(false))))
	assert.Empty(t, CheckAtmosSlot(dolbyMeta("TrueHD", ptr(false))))
	assert.Empty(t, CheckAtmosSlot(dolbyMeta("DD", nil)))
	assert.Len(t, CheckAtmosSlot(dolbyMeta("DDP", ptr(true))), 1)
	assert.Len(t, CheckAtmosSlot(dolbyMeta("TrueHD", ptr(true))), 1)
	assert.Len(t, CheckAtmosSlot(dolbyMeta("DDP", nil)), 1, "unknown keeps the old note")
}

package ruleset

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/znth-cx/zentag/core/metadata"
)

func TestCheckBitrate(t *testing.T) {
	type want struct {
		sev Severity
		msg string
	}
	tests := []struct {
		name   string
		tracks []metadata.Track
		want   []want
	}{
		{"single 128", []metadata.Track{{Bitrate: 128}}, nil},
		{"single 64", []metadata.Track{{Bitrate: 64}}, nil},
		{"single 60 is the threshold", []metadata.Track{{Bitrate: 60}}, nil},
		{"single 59 upgradable", []metadata.Track{{Bitrate: 59}}, []want{{SeverityUpgradable, "bitrate 59 kbps"}}},
		{"single 32 upgradable", []metadata.Track{{Bitrate: 32}}, []want{{SeverityUpgradable, "bitrate 32 kbps"}}},
		{"multi one low track: average fine, track warns", []metadata.Track{{Bitrate: 128}, {Bitrate: 32}, {Bitrate: 128}},
			[]want{{SeverityWarn, "track 2 has bitrate 32 kbps"}}},
		{"multi two low tracks", []metadata.Track{{Bitrate: 32}, {Bitrate: 48}, {Bitrate: 128}},
			[]want{{SeverityWarn, "track 1 has bitrate 32"}, {SeverityWarn, "track 2 has bitrate 48"}}},
		{"multi average below threshold", []metadata.Track{{Bitrate: 50}, {Bitrate: 64}},
			[]want{{SeverityUpgradable, "average bitrate 57 kbps"}, {SeverityWarn, "track 1 has bitrate 50"}}},
		{"weighted average uses bytes and duration", []metadata.Track{
			{Bitrate: 64, DurationMs: 1000, AudioBytes: 8000},  // 64 kbps
			{Bitrate: 32, DurationMs: 9000, AudioBytes: 36000}, // 32 kbps, long
		}, []want{{SeverityUpgradable, "average bitrate 35 kbps"}, {SeverityWarn, "track 2 has bitrate 32"}}},
		{"unset bitrate", []metadata.Track{{Bitrate: 0}}, nil},
		{"all above", []metadata.Track{{Bitrate: 128}, {Bitrate: 256}, {Bitrate: 192}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CheckBitrate(&metadata.Metadata{Tracks: tt.tracks})
			if !assert.Len(t, got, len(tt.want)) {
				return
			}
			for i, w := range tt.want {
				assert.Equal(t, RuleBitrate, got[i].Rule)
				assert.Equal(t, w.sev, got[i].Severity)
				assert.Contains(t, got[i].Message, w.msg)
				assert.False(t, got[i].Fixable)
			}
		})
	}
}

func TestCheckBitrateNil(t *testing.T) {
	assert.Nil(t, CheckBitrate(nil))
	assert.Empty(t, CheckBitrate(&metadata.Metadata{}))
}

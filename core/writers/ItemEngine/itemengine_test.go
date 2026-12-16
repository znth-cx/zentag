package ItemEngine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/core/writers/FLACEngine"
	"github.com/znth-cx/zentag/core/writers/M4BEngine"
	"github.com/znth-cx/zentag/core/writers/MP3Engine"
)

func TestFor(t *testing.T) {
	req := func(container, codec string) writers.Request {
		return writers.Request{Meta: &metadata.Metadata{Tracks: []metadata.Track{{Container: container, Codec: codec}}}}
	}
	opts := writers.Options{Deep: true}
	e, err := For(req("M4B", "EAC3"), nil, opts)
	require.NoError(t, err)
	assert.Equal(t, &M4BEngine.Engine{Options: opts}, e)
	e, err = For(req("", "MP3"), nil, opts)
	require.NoError(t, err)
	assert.IsType(t, &MP3Engine.Engine{}, e)
	e, err = For(req("", "FLAC"), nil, opts)
	require.NoError(t, err)
	assert.IsType(t, &FLACEngine.Engine{}, e)
	_, err = For(req("", "PCM"), nil, opts)
	assert.Error(t, err)
	_, err = For(writers.Request{Meta: &metadata.Metadata{}}, nil, opts)
	assert.Error(t, err)
}

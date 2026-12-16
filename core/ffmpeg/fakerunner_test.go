package ffmpeg

import "context"

// fakeRunner records the last ffmpeg/ffprobe call and returns a canned result.
type fakeRunner struct {
	gotBinPath string
	gotArgs    []string
	returnErr  error
	returnOut  []byte
}

func (f *fakeRunner) Run(_ context.Context, binPath string, args []string) ([]byte, error) {
	f.gotBinPath = binPath
	f.gotArgs = args
	return f.returnOut, f.returnErr
}

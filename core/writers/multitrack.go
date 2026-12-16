package writers

import (
	"context"
	"fmt"

	"github.com/znth-cx/zentag/core/metadata"
)

// FileWriter writes one track of a multi-file item from src to dst.
type FileWriter func(ctx context.Context, meta *metadata.Metadata, i int, src, dst string) (*FileResult, error)

// WriteMultiFile is the shared body of the MP3/FLAC engines: the plan's disc directories, every track,
// then the loose cover.jpg. On failure it removes every output already written (the FileWriter removes the
// failed one itself, see Fail), so no partial item remains.
func WriteMultiFile(ctx context.Context, req Request, engine string, write FileWriter) (*Result, error) {
	if err := req.Check(); err != nil {
		return nil, err
	}
	if err := MakeDirs(req); err != nil {
		return nil, fmt.Errorf("%s: %w", engine, err)
	}
	res := &Result{}
	var written []string
	for _, pf := range req.Plan.Files {
		dst := req.OutputPath(pf)
		fr, err := write(ctx, req.Meta, pf.Track, req.Meta.Tracks[pf.Track].Path, dst)
		if fr != nil {
			res.Files = append(res.Files, *fr)
		}
		if err != nil {
			RemoveOutputs(ctx, engine, written)
			return res, err
		}
		written = append(written, dst)
	}
	cov, err := WriteLooseCover(ctx, req)
	if err != nil {
		RemoveOutputs(ctx, engine, written)
		return res, fmt.Errorf("%s: %w", engine, err)
	}
	res.CoverPath = cov
	return res, nil
}

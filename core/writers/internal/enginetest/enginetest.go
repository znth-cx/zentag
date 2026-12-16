// Package enginetest is shared test support for the writer engines: copies of internal/taglib's committed zt-*
// fixtures (ffmpeg 9.0.2, <= 100 KB), a RULES-complete book, staging requests and a fake ffmpeg runner.
package enginetest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/plan"
	"github.com/znth-cx/zentag/core/verify"
	"github.com/znth-cx/zentag/core/writers"
)

// TestdataDir is internal/taglib/testdata.
func TestdataDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "internal", "taglib", "testdata")
}

// Fixture copies testdata file name to <tmp>/src/<dest> (dest defaults to name) and returns the copy.
func Fixture(t testing.TB, name, dest string) string {
	t.Helper()
	if dest == "" {
		dest = name
	}
	dst := filepath.Join(t.TempDir(), "src", dest)
	if err := writers.CopyFile(filepath.Join(TestdataDir(), name), dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

// CoverJPEG is the committed 64x64 test JPEG.
func CoverJPEG(t testing.TB) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(TestdataDir(), "zt-cover.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Book returns RULES-complete metadata with one track per source.
func Book(t testing.TB, sources ...string) *metadata.Metadata {
	m := &metadata.Metadata{
		Author: []string{"Jane Doe"}, Title: "The Book", Subtitle: "A Subtitle", Year: 2021, Narrator: []string{"John Smith"},
		Language: "eng", ISBN: "9780306406157", ASIN: "B00ABCDEFG", Publisher: []string{"Pub"}, Description: "Synopsis.",
		Genre: []string{"Fiction"}, Series: []metadata.SeriesEntry{{Name: "Series", Part: "1"}},
		CoverImage: CoverJPEG(t), CoverMIME: "image/jpeg",
	}
	for i, s := range sources {
		m.Tracks = append(m.Tracks, metadata.Track{Path: s, PartNumber: i + 1})
	}
	return m
}

// Request builds a staging request with one plan file per track named "<n>. Part.<ext>", under dirs[i] when given.
func Request(t testing.TB, m *metadata.Metadata, ext string, cover bool, dirs ...string) writers.Request {
	t.Helper()
	p := &plan.Plan{Root: "Item", Layout: plan.LayoutMulti}
	for i := range m.Tracks {
		rel := fmt.Sprintf("%d. Part%s", i+1, ext)
		if i < len(dirs) && dirs[i] != "" {
			rel = dirs[i] + "/" + rel
			if !slices.Contains(p.Dirs, dirs[i]) {
				p.Dirs = append(p.Dirs, dirs[i])
			}
			p.Layout = plan.LayoutDiscDirs
		}
		p.Files = append(p.Files, plan.File{Track: i, RelPath: rel})
	}
	if cover {
		p.CoverFile = plan.CoverFileName
	}
	dir := filepath.Join(t.TempDir(), "staging", "Item")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return writers.Request{Meta: m, Plan: p, StagingDir: dir}
}

// FakeFFmpeg records every argv; Act (optional) plays ffmpeg and returns its output.
type FakeFFmpeg struct {
	Calls [][]string
	Act   func(args []string) ([]byte, error)
}

// Run implements ffmpeg.Runner.
func (f *FakeFFmpeg) Run(_ context.Context, _ string, args []string) ([]byte, error) {
	f.Calls = append(f.Calls, slices.Clone(args))
	if f.Act != nil {
		return f.Act(args)
	}
	return nil, nil
}

// ErrorCodes lists the Error-severity problem codes.
func ErrorCodes(ps []verify.Problem) []string {
	var out []string
	for _, p := range verify.Errors(ps) {
		out = append(out, p.Code)
	}
	return out
}

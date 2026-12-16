package isobmff

import (
	"fmt"
	"io"
	"math"
	"os"
	"strings"
)

// containers are the box types walked into.
var containers = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true, "stbl": true, "udta": true, "edts": true, "dinf": true,
	"tref": true, "moof": true, "traf": true, "mvex": true, "mfra": true, "sinf": true, "schi": true, "ilst": true,
	"gmhd": true, "wave": true, "meco": true, "tapt": true, "clip": true, "matt": true, "imap": true, "rinf": true,
}

// metaChildren are the child types that mark a QuickTime-style meta without the full-box header.
var metaChildren = map[string]bool{"hdlr": true, "keys": true, "ilst": true, "free": true, "xml ": true, "iinf": true}

// Walk limits against pathological nesting and box counts.
const (
	maxBoxesPerLevel = 200000
	maxDepth         = 64
)

// Walk opens path read-only and decodes its box tree, tracks, metadata and chapters.
func Walk(path string) (*File, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("isobmff: open %s: %w", path, err)
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return nil, fmt.Errorf("isobmff: stat %s: %w", path, err)
	}
	f := Parse(fh, st.Size())
	f.Path = path
	return f, nil
}

// Parse decodes a file of the given size from r. It never fails: problems are recorded in File.Errors.
func Parse(r io.ReaderAt, size int64) *File {
	w := &walker{src: &source{r: r, size: size}, f: &File{Size: size}}
	w.f.Top = w.walk(0, size, "", 0, nil)
	w.src.win = nil
	w.decode()
	w.src.win = nil
	return w.f
}

type walker struct {
	src *source
	f   *File
}

func (w *walker) errorf(at int64, path string, format string, args ...any) {
	w.f.Errors = append(w.f.Errors, WalkError{Msg: fmt.Sprintf(format, args...), At: at, Path: path})
}

// header parses the box header at off.
func (w *walker) header(off, end int64) (size int64, typ string, hsz int64, sizeField uint32, ok bool) {
	if end-off < 8 {
		return 0, "", 0, 0, false
	}
	hdr := w.src.read(off, 16)
	if len(hdr) < 8 {
		return 0, "", 0, 0, false
	}
	sizeField = be32(hdr)
	typ = string(hdr[4:8])
	size = int64(sizeField)
	hsz = 8
	switch sizeField {
	case 1:
		if len(hdr) < 16 {
			return 0, "", 0, 0, false
		}
		large := be64(hdr[8:])
		if large > math.MaxInt64 {
			large = math.MaxInt64
		}
		size = int64(large)
		hsz = 16
	case 0:
		size = end - off
	}
	if typ == "uuid" {
		hsz += 16
	}
	return size, typ, hsz, sizeField, true
}

// walk records the boxes in [off, end) and recurses into containers.
func (w *walker) walk(off, end int64, path string, depth int, parent *Box) []*Box {
	var children []*Box
	guard := 0
	for off < end {
		guard++
		if guard > maxBoxesPerLevel || depth > maxDepth {
			w.errorf(off, path, "walk guard")
			break
		}
		size, typ, hsz, sizeField, ok := w.header(off, end)
		if !ok {
			if end-off >= 1 {
				w.errorf(off, path, "trailing %d bytes", end-off)
			}
			break
		}
		if size < hsz || off+size > end || off+size < off {
			w.f.Errors = append(w.f.Errors, WalkError{Msg: "atom size out of parent bounds", At: off, Path: path, Type: typ, Size: size})
			break
		}
		b := &Box{Type: typ, Path: path + "/" + typ, Offset: off, Size: size, Header: hsz, SizeField: sizeField,
			Depth: depth, Parent: parent}
		w.f.Boxes = append(w.f.Boxes, b)
		children = append(children, b)
		body := off + hsz
		if depth == 0 {
			w.windowFor(b)
		}
		switch {
		case typ == "meta":
			peek := w.src.read(body, 8)
			if len(peek) == 8 && metaChildren[string(peek[4:8])] {
				b.FullBox = false
				b.Children = w.walk(body, off+size, b.Path, depth+1, b)
			} else {
				b.FullBox = true
				b.Children = w.walk(body+4, off+size, b.Path, depth+1, b)
			}
		case containers[typ] || strings.HasSuffix(path, "/ilst"):
			b.Children = w.walk(body, off+size, b.Path, depth+1, b)
		case typ == "stsd":
			b.Children = w.walk(body+8, off+size, b.Path, depth+1, b)
		}
		off += size
	}
	return children
}

// windowFor caches a top-level container in memory; leaf boxes such as mdat and free are never read whole.
func (w *walker) windowFor(b *Box) {
	if containers[b.Type] || b.Type == "meta" {
		w.src.setWindow(b.Offset, b.Size)
	} else {
		w.src.win = nil
	}
}

// body returns the payload of b (capped at maxRead).
func (w *walker) body(b *Box) []byte {
	return w.src.read(b.Offset+b.Header, b.Size-b.Header)
}

// preorder calls fn for every box under b (b excluded) in walk order.
func preorder(b *Box, fn func(*Box)) {
	for _, c := range b.Children {
		fn(c)
		preorder(c, fn)
	}
}

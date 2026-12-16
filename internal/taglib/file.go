package taglib

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"
)

// Kind is the TagLib file class behind a File; format-specific methods need the matching kind.
type Kind int

// Kinds; values match shim/zentag.cpp.
const (
	KindMP4   Kind = 1
	KindMPEG  Kind = 2
	KindFLAC  Kind = 3
	KindOther Kind = 4
)

func (k Kind) String() string {
	switch k {
	case KindMP4:
		return "mp4"
	case KindMPEG:
		return "mpeg"
	case KindFLAC:
		return "flac"
	case KindOther:
		return "other"
	}
	return fmt.Sprintf("kind(%d)", int(k))
}

// OpenOptions configures Open.
type OpenOptions struct {
	// ReadOnly mounts the directory read-only and opens the file read-only, so nothing can write it.
	ReadOnly bool
}

// Shim status codes; values match shim/zentag.cpp.
const (
	stOK          = 0
	stNotOpen     = 1
	stOpen        = 2
	stKind        = 3
	stPayload     = 4
	stRejected    = 5
	stSave        = 6
	stReadOnly    = 7
	stUnsupported = 8
)

func statusErr(st int32) error {
	switch st {
	case stNotOpen:
		return ErrClosed
	case stOpen:
		return ErrInvalidFile
	case stKind:
		return ErrWrongKind
	case stPayload:
		return ErrInvalidValue
	case stRejected:
		return ErrRejected
	case stSave:
		return ErrSavingFile
	case stReadOnly:
		return ErrReadOnly
	case stUnsupported:
		return ErrUnsupported
	}
	return fmt.Errorf("taglib status %d", st)
}

// File is one open audio file. It owns its own wasm module instance, so no other handle shares
// TagLib state with it. Writes happen only in Save. A File is safe for concurrent use, but calls run
// one at a time.
type File struct {
	mu     sync.Mutex
	mod    module
	path   string
	opts   OpenOptions
	kind   Kind
	unlock func()
	broken error // set after a wasm failure; every later call returns it
	closed bool
}

// Open opens path through TagLib. A writable open fails with ErrBusy while another writable handle
// to the same file is open in this process.
func Open(path string, opts OpenOptions) (_ *File, err error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("taglib open %q: %w", path, err)
	}
	unlock := func() {}
	if !opts.ReadOnly {
		if unlock, err = lockWriter(abs); err != nil {
			return nil, err
		}
	}
	var mod module
	// One deferred func, so a panic still closes the module and releases the lock.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("taglib open %q: %w: %v", abs, ErrWasm, r)
		}
		if err != nil {
			if mod.mod != nil {
				_ = mod.mod.Close(context.Background())
			}
			unlock()
		}
	}()

	if mod, err = newModuleOpt(filepath.Dir(abs), opts.ReadOnly); err != nil {
		return nil, fmt.Errorf("taglib open %q: init module: %w", abs, err)
	}
	f := &File{mod: mod, path: abs, opts: opts, unlock: unlock}

	var st wasmInt
	if err := mod.call("zt_open", &st, wasmString(wasmPath(abs)), wasmBool(opts.ReadOnly)); err != nil {
		return nil, fmt.Errorf("taglib open %q: %w: %w", abs, ErrWasm, err)
	}
	if st != stOK {
		return nil, f.statusError("open", int32(st))
	}
	var k wasmInt
	if err := mod.call("zt_kind", &k); err != nil {
		return nil, fmt.Errorf("taglib open %q: %w: %w", abs, ErrWasm, err)
	}
	f.kind = Kind(k)
	return f, nil
}

// Path returns the absolute path the file was opened with.
func (f *File) Path() string { return f.path }

// Kind reports which TagLib file class handles the file.
func (f *File) Kind() Kind { return f.kind }

// Close releases the module and the writable lock. Unsaved changes are dropped. It is idempotent.
func (f *File) Close() (err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	defer f.unlock()
	defer recoverWasm("close", f.path, &err)
	if f.broken == nil {
		_ = f.mod.call("zt_close", nil)
	}
	return f.mod.mod.Close(context.Background())
}

// do runs fn under the handle's lock and turns a wasm panic into ErrWasm, after which the handle
// refuses further calls: TagLib's state after a trap is unknown.
func (f *File) do(op string, fn func() error) (err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return fmt.Errorf("taglib %s %q: %w", op, f.path, ErrClosed)
	}
	if f.broken != nil {
		return fmt.Errorf("taglib %s %q: %w", op, f.path, f.broken)
	}
	defer func() {
		if r := recover(); r != nil {
			f.broken = fmt.Errorf("%w: %v", ErrWasm, r)
			err = fmt.Errorf("taglib %s %q: %w", op, f.path, f.broken)
		}
	}()
	return fn()
}

// invoke calls a shim export and marks the handle broken when the call itself fails (a trap).
func (f *File) invoke(name string, dest wasmResult, args ...wasmArg) {
	if err := f.mod.call(name, dest, args...); err != nil {
		panic(err)
	}
}

func (f *File) lastError() string {
	var s wasmString
	f.invoke("zt_last_error", &s)
	return string(s)
}

func (f *File) statusError(op string, st int32) error {
	msg := f.lastError()
	if msg == "" {
		return fmt.Errorf("taglib %s %q: %w", op, f.path, statusErr(st))
	}
	return fmt.Errorf("taglib %s %q: %w: %s", op, f.path, statusErr(st), msg)
}

// status calls an export that returns a shim status.
func (f *File) status(op, name string, args ...wasmArg) error {
	var st wasmInt
	f.invoke(name, &st, args...)
	if st != stOK {
		return f.statusError(op, int32(st))
	}
	return nil
}

// buffer calls an export that returns a TLV block and decodes it.
func (f *File) buffer(op, name string, args ...wasmArg) ([]record, error) {
	var ptr wasmUint32
	f.invoke(name, &ptr, args...)
	if ptr == 0 {
		var st wasmInt
		f.invoke("zt_last_status", &st)
		if st == stOK {
			st = stOpen
		}
		return nil, f.statusError(op, int32(st))
	}
	defer f.mod.free(uint32(ptr))
	mem := f.mod.mod.Memory()
	n, ok := mem.ReadUint32Le(uint32(ptr))
	if !ok {
		panic("memory error")
	}
	b, ok := mem.Read(uint32(ptr)+4, n)
	if !ok {
		panic("memory error")
	}
	rs, err := decodeTLV(append([]byte{}, b...))
	if err != nil {
		return nil, fmt.Errorf("taglib %s %q: %w", op, f.path, err)
	}
	return rs, nil
}

// payload calls an export taking (ptr, len) of a TLV block, plus any leading args.
func (f *File) payload(op, name string, w *tlvWriter, lead ...wasmArg) error {
	ptr := f.mod.malloc(uint32(len(w.b)))
	defer f.mod.free(ptr)
	if !f.mod.mod.Memory().Write(ptr, w.b) {
		panic("failed to write to module memory")
	}
	args := append(lead, wasmUint32(ptr), wasmUint32(len(w.b)))
	return f.status(op, name, args...)
}

func (f *File) needKind(op string, k Kind) error {
	if f.kind != k {
		return fmt.Errorf("taglib %s %q: %w: %s file", op, f.path, ErrWrongKind, f.kind)
	}
	return nil
}

// Save writes every pending change in one TagLib save, then reopens the file so later reads see
// what is on disk. MPEG files are saved as ID3v2.4 without duplicating ID3v1.
func (f *File) Save() error {
	return f.do("save", func() error {
		if f.opts.ReadOnly {
			return fmt.Errorf("taglib save %q: %w", f.path, ErrReadOnly)
		}
		return f.status("save", "zt_save")
	})
}

// Properties reads the audio properties. InnerCodec also names the fork's MP4 codecs (ac3, eac3, flac,
// dts, opus), and Encrypted is set for protected MP4 sample entries.
func (f *File) Properties() (Properties, error) {
	var p Properties
	err := f.do("properties", func() error {
		rs, err := f.buffer("properties", "zt_properties")
		if err != nil {
			return err
		}
		p, err = decodeProperties(rs)
		return err
	})
	return p, err
}

func decodeProperties(rs []record) (Properties, error) {
	var p Properties
	for _, r := range rs {
		switch r.typ {
		case tFormat:
			p.Format = r.text()
		case tCodec:
			p.InnerCodec = r.text()
		case tImage:
			img, err := decodeImage(r.data)
			if err != nil {
				return Properties{}, err
			}
			p.Images = append(p.Images, img)
		case tLengthMS, tChannels, tSampleRate, tBitRate, tBitDepth, tEncrypted:
			v, err := r.int()
			if err != nil {
				return Properties{}, err
			}
			v = max(v, 0)
			switch r.typ {
			case tLengthMS:
				p.Length = time.Duration(v) * time.Millisecond
			case tChannels:
				p.Channels = uint(v)
			case tSampleRate:
				p.SampleRate = uint(v)
			case tBitRate:
				p.BitRate = uint(v)
			case tBitDepth:
				p.BitDepth = uint(v)
			case tEncrypted:
				p.Encrypted = v != 0
			}
		}
	}
	return p, nil
}

func decodeImage(b []byte) (ImageDesc, error) {
	rs, err := decodeTLV(b)
	if err != nil {
		return ImageDesc{}, err
	}
	var d ImageDesc
	for _, r := range rs {
		switch r.typ {
		case tImageType:
			d.Type = r.text()
		case tImageDesc:
			d.Description = r.text()
		case tImageMIME:
			d.MIMEType = r.text()
		}
	}
	return d, nil
}

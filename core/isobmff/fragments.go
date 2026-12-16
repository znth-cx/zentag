package isobmff

// tfhd and trun flags (ISO 14496-12:2020 8.8.7.1, 8.8.8.1).
const (
	tfhdBaseDataOffset    = 0x000001
	tfhdSampleDescIndex   = 0x000002
	tfhdDefaultDuration   = 0x000008
	tfhdDefaultSize       = 0x000010
	tfhdDefaultFlags      = 0x000020
	tfhdDefaultBaseIsMoof = 0x020000

	trunDataOffset       = 0x000001
	trunFirstSampleFlags = 0x000004
	trunSampleDuration   = 0x000100
	trunSampleSize       = 0x000200
	trunSampleFlags      = 0x000400
	trunSampleCTO        = 0x000800
)

// maxRunSamples caps one trun, so a corrupt sample_count cannot allocate gigabytes.
const maxRunSamples = 1 << 24

// decodeFragments resolves every moof/traf/trun into absolute sample runs per track, so fragmented sources
// can be hashed and compared with their normalised output. Without base-data-offset and
// default-base-is-moof, the first traf is anchored at the moof and later ones at the end of the previous
// traf's data, which is what the 2015 text of 8.8.7.1 says and what ffmpeg's mov demuxer does.
func (w *walker) decodeFragments() {
	if !w.f.HasMoof {
		return
	}
	defSize := map[uint32]uint32{}
	for _, b := range w.f.Boxes {
		if b.Path == "/moov/mvex/trex" {
			p := w.body(b)
			id, ok1 := u32at(p, 4)
			sz, ok2 := u32at(p, 16)
			if ok1 && ok2 {
				defSize[id] = sz
			}
		}
	}
	for _, moof := range w.f.Top {
		if moof.Type != "moof" {
			continue
		}
		w.windowFor(moof)
		implicit := moof.Offset
		for _, traf := range moof.Children {
			if traf.Type != "traf" {
				continue
			}
			var t *Track
			var base int64
			size := uint32(0)
			for _, c := range traf.Children {
				if c.Type != "tfhd" {
					continue
				}
				p := w.body(c)
				if len(p) < 8 {
					w.errorf(c.Offset, c.Path, "tfhd truncated")
					break
				}
				flags := uint32(p[1])<<16 | uint32(p[2])<<8 | uint32(p[3])
				id := be32(p[4:])
				t = w.f.TrackByID(id)
				size = defSize[id]
				q := 8
				base = implicit
				if flags&tfhdBaseDataOffset != 0 {
					v, _ := u64at(p, q)
					base = int64(v)
					q += 8
				} else if flags&tfhdDefaultBaseIsMoof != 0 {
					base = moof.Offset
				}
				if flags&tfhdSampleDescIndex != 0 {
					q += 4
				}
				if flags&tfhdDefaultDuration != 0 {
					q += 4
				}
				if flags&tfhdDefaultSize != 0 {
					if v, ok := u32at(p, q); ok {
						size = v
					}
				}
				break
			}
			if t == nil {
				w.errorf(traf.Offset, traf.Path, "traf without a known track")
				continue
			}
			pos := base
			for _, c := range traf.Children {
				if c.Type != "trun" {
					continue
				}
				run, ok := w.decodeTrun(c, base, pos, size)
				if !ok {
					break
				}
				t.Runs = append(t.Runs, run)
				pos = run.Offset + run.Bytes
				implicit = pos
			}
		}
	}
}

// decodeTrun reads one track run. start is where the run begins when it has no data_offset.
func (w *walker) decodeTrun(c *Box, base, start int64, defSize uint32) (Run, bool) {
	p := w.body(c)
	if len(p) < 8 {
		w.errorf(c.Offset, c.Path, "trun truncated")
		return Run{}, false
	}
	flags := uint32(p[1])<<16 | uint32(p[2])<<8 | uint32(p[3])
	n := be32(p[4:])
	q := 8
	run := Run{Offset: start}
	if flags&trunDataOffset != 0 {
		v, ok := u32at(p, q)
		if !ok {
			w.errorf(c.Offset, c.Path, "trun truncated")
			return Run{}, false
		}
		run.Offset = base + int64(int32(v))
		q += 4
	}
	if flags&trunFirstSampleFlags != 0 {
		q += 4
	}
	rec := 0
	for _, f := range []uint32{trunSampleDuration, trunSampleSize, trunSampleFlags, trunSampleCTO} {
		if flags&f != 0 {
			rec += 4
		}
	}
	if rec > 0 && int64(n) > int64(len(p)-q)/int64(rec) || n > maxRunSamples {
		w.errorf(c.Offset, c.Path, "trun count %d > available", n)
		return Run{}, false
	}
	run.Count = int64(n)
	if flags&trunSampleSize == 0 {
		run.ConstSize = defSize
		run.Bytes = int64(n) * int64(defSize)
		return run, true
	}
	run.Sizes = make([]uint32, n)
	for i := range run.Sizes {
		r := q + i*rec
		if flags&trunSampleDuration != 0 {
			r += 4
		}
		run.Sizes[i] = be32(p[r:])
		run.Bytes += int64(run.Sizes[i])
	}
	return run, true
}

// FragmentSamples returns how many samples movie fragments add to the track.
func (t *Track) FragmentSamples() int64 {
	var n int64
	for _, r := range t.Runs {
		n += r.Count
	}
	return n
}

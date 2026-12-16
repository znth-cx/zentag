package taglib

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// XiphFields returns the FLAC file's Vorbis comment fields; TagLib upper-cases the keys.
func (f *File) XiphFields() (map[string][]string, error) {
	var m map[string][]string
	err := f.do("xiph fields", func() error {
		if err := f.needKind("xiph fields", KindFLAC); err != nil {
			return err
		}
		rs, err := f.buffer("xiph fields", "zt_xiph_fields")
		if err != nil {
			return err
		}
		m, err = decodeFields(rs)
		return err
	})
	return m, err
}

func decodeFields(rs []record) (map[string][]string, error) {
	m := map[string][]string{}
	for _, r := range rs {
		if r.typ != tField {
			continue
		}
		fs, err := decodeTLV(r.data)
		if err != nil {
			return nil, err
		}
		var key string
		var vals []string
		for _, x := range fs {
			switch x.typ {
			case tKey:
				key = x.text()
			case tText:
				vals = append(vals, x.text())
			}
		}
		m[key] = append(m[key], vals...)
	}
	return m, nil
}

// XiphReplaceFields replaces every Vorbis comment field on the next Save; STREAMINFO, SEEKTABLE,
// PADDING and pictures stay. Keys are upper-cased (Vorbis field names are case-insensitive) and
// must be ASCII 0x20–0x7D without '='. Values are sanitised; a key left without values is dropped.
func (f *File) XiphReplaceFields(m map[string][]string) error {
	return f.XiphUpdateFields(m, nil)
}

// XiphUpdateFields is XiphReplaceFields plus verbatim: fields written exactly as given, unsanitised,
// for values read back from a file (kept existing tags); only empty values go, as TagLib stores
// none. A key may not be in both.
func (f *File) XiphUpdateFields(m, verbatim map[string][]string) error {
	return f.do("xiph replace fields", func() error {
		if err := f.needKind("xiph replace fields", KindFLAC); err != nil {
			return err
		}
		w, err := encodeFields(m, verbatim)
		if err != nil {
			return fmt.Errorf("taglib xiph replace fields %q: %w", f.path, err)
		}
		return f.payload("xiph replace fields", "zt_xiph_replace_fields", w)
	})
}

func encodeFields(m, verbatim map[string][]string) (*tlvWriter, error) {
	keys := make([]string, 0, len(m)+len(verbatim))
	seen := map[string]string{}
	for _, src := range []map[string][]string{m, verbatim} {
		for k := range src {
			u := strings.ToUpper(k)
			if !validXiphKey(u) {
				return nil, fmt.Errorf("%w: Vorbis comment key %q", ErrInvalidValue, k)
			}
			if other, dup := seen[u]; dup {
				return nil, fmt.Errorf("%w: keys %q and %q are the same field", ErrInvalidValue, other, k)
			}
			seen[u] = k
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var w tlvWriter
	for _, k := range keys {
		vals := sanitizeAll(m[k])
		if v, ok := verbatim[k]; ok {
			vals = nil
			for _, s := range v {
				if s != "" && utf8.ValidString(s) && !strings.ContainsRune(s, 0) {
					vals = append(vals, s)
				}
			}
		}
		if len(vals) == 0 {
			continue
		}
		var x tlvWriter
		x.text(tKey, strings.ToUpper(k))
		for _, v := range vals {
			x.text(tText, v)
		}
		w.nested(tField, &x)
	}
	return &w, nil
}

// validXiphKey follows the Vorbis comment spec: ASCII 0x20 through 0x7D, '=' excluded.
func validXiphKey(k string) bool {
	if k == "" {
		return false
	}
	for i := range len(k) {
		if c := k[i]; c < 0x20 || c > 0x7D || c == '=' {
			return false
		}
	}
	return true
}

// FLACMD5 returns the STREAMINFO MD5 of the unencoded audio; all zero means unset.
func (f *File) FLACMD5() ([16]byte, error) {
	var sum [16]byte
	err := f.do("flac md5", func() error {
		if err := f.needKind("flac md5", KindFLAC); err != nil {
			return err
		}
		rs, err := f.buffer("flac md5", "zt_flac_md5")
		if err != nil {
			return err
		}
		for _, r := range rs {
			if r.typ == tBytes {
				if len(r.data) != len(sum) {
					return fmt.Errorf("taglib flac md5 %q: %w: %d-byte signature", f.path, errTLV, len(r.data))
				}
				copy(sum[:], r.data)
			}
		}
		return nil
	})
	return sum, err
}

// FLACRemovePictures removes every PICTURE block on the next Save.
func (f *File) FLACRemovePictures() error {
	return f.do("flac remove pictures", func() error {
		if err := f.needKind("flac remove pictures", KindFLAC); err != nil {
			return err
		}
		return f.status("flac remove pictures", "zt_flac_remove_pictures")
	})
}

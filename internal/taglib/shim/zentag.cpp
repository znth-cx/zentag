//go:build ignore
// zentag exports: one module instance holds at most one open file, so a second, stale handle
// to the same file cannot exist inside a module. Payloads cross the boundary as
// length-prefixed TLV records (u32 little-endian length, u8 type, bytes); the Go side is tlv.go,
// and the record types below must match its constants. Every setter returns a status, and
// zt_last_error explains a non-zero one, so no value is dropped silently.
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <memory>
#include <string>
#include <type_traits>
#include <vector>

#include "fileref.h"
#include "tdebuglistener.h"
#include "tfilestream.h"
#include "tpropertymap.h"

#include "flac/flacfile.h"
#include "flac/flacproperties.h"
#include "mp4/mp4atom.h"
#include "mp4/mp4chapter.h"
#include "mp4/mp4coverart.h"
#include "mp4/mp4file.h"
#include "mp4/mp4item.h"
#include "mp4/mp4itemfactory.h"
#include "mp4/mp4properties.h"
#include "mp4/mp4tag.h"
#include "mpeg/id3v2/frames/commentsframe.h"
#include "mpeg/id3v2/frames/textidentificationframe.h"
#include "mpeg/id3v2/id3v2tag.h"
#include "mpeg/mpegfile.h"
#include "ogg/xiphcomment.h"

using namespace TagLib;

// Defined in taglib.cpp (upstream's format/codec/bit-depth probe).
void zt_format_codec_depth(const TagLib::File *file, char **format, char **innerCodec, uint32_t *bitsPerSample);

namespace {

// Status codes; keep in sync with file.go.
enum Status : int32_t {
  stOK = 0,
  stNotOpen = 1,
  stOpen = 2,
  stKind = 3,
  stPayload = 4,
  stRejected = 5,
  stSave = 6,
  stReadOnly = 7,
  stUnsupported = 8,
};

// Kinds; keep in sync with file.go.
enum Kind : int32_t { kNone = 0, kMP4 = 1, kMPEG = 2, kFLAC = 3, kOther = 4 };

// Record types; keep in sync with tlv.go.
enum Tag : uint8_t {
  tKey = 1,
  tType = 2,
  tDataType = 3,
  tText = 4,
  tInt = 5,
  tBytes = 6,
  tCover = 7,
  tRaw = 8,
  tUnparsed = 9,
  tKeep = 10,

  tItem = 16,
  tChapter = 32,

  tFormat = 48,
  tCodec = 49,
  tLengthMS = 50,
  tChannels = 51,
  tSampleRate = 52,
  tBitRate = 53,
  tBitDepth = 54,
  tEncrypted = 55,
  tImage = 56,
  tImageType = 57,
  tImageDesc = 58,
  tImageMIME = 59,

  tFragmented = 64,
  tMdta = 65,
  tMoovFirst = 66,
  tTrack = 67,
  tTrackID = 68,
  tHandler = 69,
  tSampleEntry = 70,
  tChunkTable = 71,
  tChapRef = 72,
  tNero = 73,
  tIlst = 74,

  tFrame = 80,
  tFrameID = 81,
  tDesc = 82,
  tLang = 83,
  tEncoding = 84,

  tField = 96,
};

// TagMask bits; the MPEG::File::TagTypes values, mapped for FLAC.
constexpr int32_t maskID3v1 = 1, maskID3v2 = 2, maskAPE = 4;

// Raw ilst children larger than this are reported without their bytes.
constexpr offset_t maxRawAtom = 64 * 1024 * 1024;

// DebugLog keeps the last TagLib debug messages (built with TRACE_IN_RELEASE) for zt_last_error.
class DebugLog : public DebugListener {
public:
  void printMessage(const String &msg) override {
    if(lines.size() >= 8)
      lines.erase(lines.begin());
    std::string s = msg.to8Bit(true);
    while(!s.empty() && (s.back() == '\n' || s.back() == '\r'))
      s.pop_back();
    lines.push_back(s);
  }
  std::vector<std::string> lines;
};

DebugLog debugLog;

struct State {
  std::string path;
  bool readOnly = false;
  std::unique_ptr<FileStream> stream;
  std::unique_ptr<FileRef> ref;
  int32_t mpegStrip = 0;
  int32_t status = stOK;
  std::string err;
};

State g;

// begin resets the per-call error state.
void begin() {
  g.status = stOK;
  g.err.clear();
  debugLog.lines.clear();
}

int32_t fail(int32_t status, const std::string &msg) {
  g.status = status;
  g.err = msg;
  for(const auto &l : debugLog.lines)
    g.err += "; " + l;
  return status;
}

////////////////////////////////////////////////////////////////////////////////
// TLV
////////////////////////////////////////////////////////////////////////////////

struct Out {
  std::vector<uint8_t> b;

  void rec(uint8_t t, const void *p, size_t n) {
    const uint32_t len = static_cast<uint32_t>(n);
    const uint8_t hdr[5] = {
      static_cast<uint8_t>(len), static_cast<uint8_t>(len >> 8),
      static_cast<uint8_t>(len >> 16), static_cast<uint8_t>(len >> 24), t};
    b.insert(b.end(), hdr, hdr + 5);
    const auto *u = static_cast<const uint8_t *>(p);
    b.insert(b.end(), u, u + n);
  }
  void bytes(uint8_t t, const ByteVector &v) { rec(t, v.data(), v.size()); }
  void text(uint8_t t, const String &s) {
    const std::string u = s.to8Bit(true);
    rec(t, u.data(), u.size());
  }
  void str(uint8_t t, const std::string &s) { rec(t, s.data(), s.size()); }
  void i64(uint8_t t, long long v) {
    uint8_t x[8];
    const auto u = static_cast<uint64_t>(v);
    for(int i = 0; i < 8; i++)
      x[i] = static_cast<uint8_t>(u >> (8 * i));
    rec(t, x, 8);
  }
  void nested(uint8_t t, const Out &o) { rec(t, o.b.data(), o.b.size()); }

  // finish hands Go a malloc'd block: u32 total length, then the records. Go frees it.
  uint8_t *finish() const {
    auto *p = static_cast<uint8_t *>(malloc(4 + b.size()));
    if(!p)
      return nullptr;
    const auto n = static_cast<uint32_t>(b.size());
    p[0] = static_cast<uint8_t>(n);
    p[1] = static_cast<uint8_t>(n >> 8);
    p[2] = static_cast<uint8_t>(n >> 16);
    p[3] = static_cast<uint8_t>(n >> 24);
    if(n)
      memcpy(p + 4, b.data(), n);
    return p;
  }
};

struct Rec {
  uint8_t type;
  const uint8_t *data;
  uint32_t len;

  ByteVector bytes() const { return ByteVector(reinterpret_cast<const char *>(data), len); }
  String text() const { return String(bytes(), String::UTF8); }
  bool i64(long long &v) const {
    if(len != 8)
      return false;
    uint64_t u = 0;
    for(int i = 0; i < 8; i++)
      u |= static_cast<uint64_t>(data[i]) << (8 * i);
    v = static_cast<long long>(u);
    return true;
  }
};

// parse splits p[0:n] into records; false when a record runs past the end.
bool parse(const uint8_t *p, uint32_t n, std::vector<Rec> &out) {
  uint32_t i = 0;
  while(i < n) {
    if(n - i < 5)
      return false;
    const uint32_t len = static_cast<uint32_t>(p[i]) | static_cast<uint32_t>(p[i + 1]) << 8 |
                         static_cast<uint32_t>(p[i + 2]) << 16 | static_cast<uint32_t>(p[i + 3]) << 24;
    const uint8_t t = p[i + 4];
    i += 5;
    if(len > n - i)
      return false;
    out.push_back({t, p + i, len});
    i += len;
  }
  return true;
}

////////////////////////////////////////////////////////////////////////////////
// file access
////////////////////////////////////////////////////////////////////////////////

TagLib::File *file() { return g.ref ? g.ref->file() : nullptr; }
MP4::File *mp4() { return dynamic_cast<MP4::File *>(file()); }
MPEG::File *mpeg() { return dynamic_cast<MPEG::File *>(file()); }
FLAC::File *flac() { return dynamic_cast<FLAC::File *>(file()); }

int32_t kind() {
  if(!file())
    return kNone;
  if(mp4())
    return kMP4;
  if(mpeg())
    return kMPEG;
  if(flac())
    return kFLAC;
  return kOther;
}

void closeFile() {
  g.ref.reset();
  g.stream.reset();
  g.mpegStrip = 0;
}

int32_t openFile() {
  g.stream = std::make_unique<FileStream>(g.path.c_str(), g.readOnly);
  if(!g.stream->isOpen()) {
    closeFile();
    return fail(stOpen, "cannot open " + g.path);
  }
  if(!g.readOnly && g.stream->readOnly()) {
    closeFile();
    return fail(stReadOnly, "cannot open " + g.path + " for writing");
  }
  g.ref = std::make_unique<FileRef>(g.stream.get(), true, AudioProperties::Average);
  if(g.ref->isNull() || !g.ref->file()->isValid()) {
    closeFile();
    return fail(stOpen, "not a supported audio file: " + g.path);
  }
  return stOK;
}

// need checks that a file of kind k (or any, for kNone) is open.
int32_t need(int32_t k) {
  if(!file())
    return fail(stNotOpen, "no file open");
  if(k != kNone && kind() != k)
    return fail(stKind, "operation not valid for this file kind");
  return stOK;
}

int32_t needWritable(int32_t k) {
  if(auto st = need(k))
    return st;
  if(g.readOnly)
    return fail(stReadOnly, "file opened read-only");
  return stOK;
}

ByteVector readAt(TagLib::File *f, offset_t off, size_t n) {
  f->seek(off);
  return f->readBlock(n);
}

// headerSize is 16 for an atom with a 64-bit size, else 8.
offset_t headerSize(TagLib::File *f, const MP4::Atom *a) {
  const ByteVector h = readAt(f, a->offset(), 4);
  return h.size() == 4 && h.toUInt() == 1 ? 16 : 8;
}

// payload returns an atom's bytes after its header, capped at max.
ByteVector payload(TagLib::File *f, const MP4::Atom *a, offset_t max = maxRawAtom) {
  const offset_t hs = headerSize(f, a);
  if(a->length() < hs || a->length() - hs > max)
    return ByteVector();
  return readAt(f, a->offset() + hs, static_cast<size_t>(a->length() - hs));
}

// childBoxes splits a raw box payload into (name, payload) pairs; it ignores 64-bit sizes.
std::vector<std::pair<ByteVector, ByteVector>> childBoxes(const ByteVector &data) {
  std::vector<std::pair<ByteVector, ByteVector>> out;
  unsigned int i = 0;
  while(i + 8 <= data.size()) {
    const unsigned int size = data.toUInt(i);
    if(size < 8 || size > data.size() - i)
      break;
    out.emplace_back(data.mid(i + 4, 4), data.mid(i + 8, size - 8));
    i += size;
  }
  return out;
}

// handlerOf reads hdlr.handler_type (ISO 14496-12 §8.4.3) from a container's hdlr child.
std::string handlerOf(TagLib::File *f, MP4::Atom *parent) {
  MP4::Atom *h = parent ? parent->find("hdlr") : nullptr;
  if(!h)
    return std::string();
  const ByteVector p = payload(f, h, 4096);
  if(p.size() < 12)
    return std::string();
  return std::string(p.data() + 8, 4);
}

////////////////////////////////////////////////////////////////////////////////
// MP4 items
////////////////////////////////////////////////////////////////////////////////

void putItem(Out &o, const String &key, const MP4::Item &item) {
  Out it;
  it.text(tKey, key);
  // In the zentag fork, children TagLib cannot parse stay in itemMap() as raw items holding
  // the whole atom; report them as unparsed so callers can see and delete them.
  if(item.isRaw()) {
    it.i64(tType, static_cast<long long>(MP4::Item::Type::Void));
    it.rec(tUnparsed, nullptr, 0);
    const ByteVectorList raw = item.toByteVectorList();
    if(!raw.isEmpty() && raw.front().size() <= maxRawAtom)
      it.bytes(tRaw, raw.front());
    o.nested(tItem, it);
    return;
  }
  it.i64(tType, static_cast<long long>(item.type()));
  it.i64(tDataType, static_cast<long long>(item.atomDataType()));
  switch(item.type()) {
  case MP4::Item::Type::Bool: it.i64(tInt, item.toBool() ? 1 : 0); break;
  case MP4::Item::Type::Int: it.i64(tInt, item.toInt()); break;
  case MP4::Item::Type::IntPair:
    it.i64(tInt, item.toIntPair().first);
    it.i64(tInt, item.toIntPair().second);
    break;
  case MP4::Item::Type::Byte: it.i64(tInt, item.toByte()); break;
  case MP4::Item::Type::UInt: it.i64(tInt, item.toUInt()); break;
  case MP4::Item::Type::LongLong: it.i64(tInt, item.toLongLong()); break;
  case MP4::Item::Type::StringList:
    for(const auto &s : item.toStringList())
      it.text(tText, s);
    break;
  case MP4::Item::Type::ByteVectorList:
    for(const auto &b : item.toByteVectorList())
      it.bytes(tBytes, b);
    break;
  case MP4::Item::Type::CoverArtList:
    for(const auto &c : item.toCoverArtList()) {
      Out cv;
      cv.i64(tDataType, static_cast<long long>(c.format()));
      cv.bytes(tBytes, c.data());
      it.nested(tCover, cv);
    }
    break;
  default: break;
  }
  o.nested(tItem, it);
}

// rawKey names an ilst child the way TagLib's ItemFactory keys it ("----:mean:name" for freeforms).
String rawKey(const ByteVector &name, const ByteVector &body) {
  if(name != "----")
    return String(name, String::Latin1);
  String mean, nm;
  for(const auto &[n, p] : childBoxes(body)) {
    if(p.size() < 4)
      continue;
    if(n == "mean")
      mean = String(p.mid(4), String::UTF8);
    else if(n == "name")
      nm = String(p.mid(4), String::UTF8);
  }
  return "----:" + mean + ":" + nm;
}

// putUnparsed reports ilst children TagLib dropped while parsing, with their raw
// atoms, so callers can see and delete them.
void putUnparsed(Out &o, MP4::File *f, const MP4::ItemMap &items) {
  MP4::Atoms atoms(f);
  MP4::Atom *ilst = atoms.find("moov", "udta", "meta", "ilst");
  if(!ilst)
    return;
  for(MP4::Atom *child : ilst->children()) {
    const ByteVector body = payload(f, child);
    const String key = rawKey(child->name(), body);
    if(items.contains(key))
      continue;
    Out it;
    it.text(tKey, key);
    it.i64(tType, static_cast<long long>(MP4::Item::Type::Void));
    it.rec(tUnparsed, nullptr, 0);
    if(child->length() <= maxRawAtom)
      it.bytes(tRaw, readAt(f, child->offset(), static_cast<size_t>(child->length())));
    o.nested(tItem, it);
  }
}

// buildItem turns one tItem record into a TagLib item; the key decides how TagLib renders it.
bool buildItem(const Rec &r, String &key, MP4::Item &item, std::string &why) {
  std::vector<Rec> fs;
  if(!parse(r.data, r.len, fs)) {
    why = "malformed item";
    return false;
  }
  long long type = -1, dataType = -1;
  bool hasKey = false, hasRaw = false;
  ByteVector raw;
  StringList texts;
  std::vector<long long> ints;
  ByteVectorList bytes;
  MP4::CoverArtList covers;
  for(const auto &f : fs) {
    switch(f.type) {
    case tKey: key = f.text(); hasKey = true; break;
    case tType: if(!f.i64(type)) { why = "bad type"; return false; } break;
    case tDataType: if(!f.i64(dataType)) { why = "bad data type"; return false; } break;
    case tText: texts.append(f.text()); break;
    case tInt: {
      long long v;
      if(!f.i64(v)) { why = "bad int"; return false; }
      ints.push_back(v);
      break;
    }
    case tBytes: bytes.append(f.bytes()); break;
    case tCover: {
      std::vector<Rec> cs;
      long long fmt = MP4::CoverArt::Unknown;
      ByteVector data;
      if(!parse(f.data, f.len, cs)) { why = "malformed cover"; return false; }
      for(const auto &c : cs) {
        if(c.type == tDataType && !c.i64(fmt)) { why = "bad cover format"; return false; }
        if(c.type == tBytes) data = c.bytes();
      }
      covers.append(MP4::CoverArt(static_cast<MP4::CoverArt::Format>(fmt), data));
      break;
    }
    case tRaw: raw = f.bytes(); hasRaw = true; break;
    default: break;
    }
  }
  if(!hasKey || key.isEmpty()) {
    why = "item without key";
    return false;
  }
  if(hasRaw) {
    // A whole ilst child atom (header included), kept by MP4::Tag::save byte for byte. Used to carry
    // items to another file (a remux drops them) without re-encoding them.
    if(raw.size() < 8 || raw.toUInt() != raw.size()) {
      why = "raw item " + key.to8Bit(true) + " is not one whole atom";
      return false;
    }
    item = MP4::Item::fromRawAtom(raw);
    return true;
  }
  auto needInts = [&](size_t n) {
    if(ints.size() != n)
      why = "item " + key.to8Bit(true) + " needs " + std::to_string(n) + " integer value(s)";
    return ints.size() == n;
  };
  switch(static_cast<MP4::Item::Type>(type)) {
  case MP4::Item::Type::Bool: if(!needInts(1)) return false; item = MP4::Item(ints[0] != 0); break;
  case MP4::Item::Type::Int: if(!needInts(1)) return false; item = MP4::Item(static_cast<int>(ints[0])); break;
  case MP4::Item::Type::IntPair:
    if(!needInts(2)) return false;
    item = MP4::Item(static_cast<int>(ints[0]), static_cast<int>(ints[1]));
    break;
  case MP4::Item::Type::Byte: if(!needInts(1)) return false; item = MP4::Item(static_cast<unsigned char>(ints[0])); break;
  case MP4::Item::Type::UInt: if(!needInts(1)) return false; item = MP4::Item(static_cast<unsigned int>(ints[0])); break;
  case MP4::Item::Type::LongLong: if(!needInts(1)) return false; item = MP4::Item(ints[0]); break;
  case MP4::Item::Type::StringList: item = MP4::Item(texts); break;
  case MP4::Item::Type::ByteVectorList: item = MP4::Item(bytes); break;
  case MP4::Item::Type::CoverArtList: item = MP4::Item(covers); break;
  default:
    why = "unsupported item type for " + key.to8Bit(true);
    return false;
  }
  if(dataType >= 0)
    item.setAtomDataType(static_cast<MP4::AtomDataType>(dataType));
  return true;
}

////////////////////////////////////////////////////////////////////////////////
// MP4 chapters and language: the fork may return bool, upstream returns void
////////////////////////////////////////////////////////////////////////////////

template <typename F>
bool accepted(F &&call) {
  if constexpr(std::is_same_v<decltype(call()), bool>)
    return call();
  else {
    call();
    return true;
  }
}

////////////////////////////////////////////////////////////////////////////////
// ID3v2
////////////////////////////////////////////////////////////////////////////////

bool validFrameID(const ByteVector &id) {
  if(id.size() != 4)
    return false;
  for(char c : id)
    if(!((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')))
      return false;
  return true;
}

// buildFrame makes a UTF-8 text, TXXX or COMM frame; other frame types are not written.
ID3v2::Frame *buildFrame(const Rec &r, std::string &why) {
  std::vector<Rec> fs;
  if(!parse(r.data, r.len, fs)) {
    why = "malformed frame";
    return nullptr;
  }
  ByteVector id, lang;
  String desc;
  StringList texts;
  for(const auto &f : fs) {
    switch(f.type) {
    case tFrameID: id = f.bytes(); break;
    case tDesc: desc = f.text(); break;
    case tLang: lang = f.bytes(); break;
    case tText: texts.append(f.text()); break;
    case tRaw: why = "raw frames cannot be written"; return nullptr;
    default: break;
    }
  }
  if(!validFrameID(id)) {
    why = "invalid frame id \"" + std::string(id.data(), id.size()) + "\"";
    return nullptr;
  }
  if(id == "TXXX")
    return new ID3v2::UserTextIdentificationFrame(desc, texts, String::UTF8);
  if(id == "COMM") {
    if(lang.size() != 3) {
      why = "COMM needs a three-letter language";
      return nullptr;
    }
    auto *c = new ID3v2::CommentsFrame(String::UTF8);
    c->setLanguage(lang);
    c->setDescription(desc);
    c->setText(texts.toString("\n"));
    return c;
  }
  if(id[0] == 'T') {
    auto *t = new ID3v2::TextIdentificationFrame(id, String::UTF8);
    t->setText(texts);
    return t;
  }
  why = "frame " + std::string(id.data(), id.size()) + " is not supported for writing";
  return nullptr;
}

}  // namespace

////////////////////////////////////////////////////////////////////////////////
// exports
////////////////////////////////////////////////////////////////////////////////

__attribute__((export_name("free"))) void exported_free(void *p) { free(p); }

__attribute__((export_name("zt_last_error"))) const char *zt_last_error() { return g.err.c_str(); }

// zt_last_status is the status of the last call; reads that return NULL set it.
__attribute__((export_name("zt_last_status"))) int32_t zt_last_status() { return g.status; }

__attribute__((export_name("zt_open"))) int32_t zt_open(const char *path, int32_t readOnly) {
  begin();
  static bool listening = false;
  if(!listening) {
    setDebugListener(&debugLog);
    listening = true;
  }
  if(!path)
    return fail(stPayload, "no path");
  if(file())
    return fail(stOpen, "a file is already open in this module");
  g.path = path;
  g.readOnly = readOnly != 0;
  return openFile();
}

__attribute__((export_name("zt_close"))) void zt_close() {
  begin();
  closeFile();
}

__attribute__((export_name("zt_kind"))) int32_t zt_kind() { return kind(); }

// zt_save saves, then reopens, so later reads see the file as written rather than TagLib's
// in-memory state after a rewrite.
__attribute__((export_name("zt_save"))) int32_t zt_save() {
  begin();
  if(auto st = needWritable(kNone))
    return st;
  bool ok;
  if(auto m = mpeg()) {
    const int strip = g.mpegStrip;
    ok = m->save(MPEG::File::AllTags & ~strip, strip ? TagLib::File::StripOthers : TagLib::File::StripNone,
                 ID3v2::v4, TagLib::File::DoNotDuplicate);
  }
  else {
    ok = file()->save();
  }
  if(!ok)
    return fail(stSave, "TagLib save failed");
  closeFile();
  if(auto st = openFile())
    return fail(st, "saved, but reopening failed: " + g.err);
  return stOK;
}

__attribute__((export_name("zt_properties"))) uint8_t *zt_properties() {
  begin();
  if(need(kNone))
    return nullptr;
  const AudioProperties *ap = file()->audioProperties();
  if(!ap) {
    fail(stOpen, "no audio properties");
    return nullptr;
  }
  Out o;
  char *format = nullptr, *codec = nullptr;
  uint32_t depth = 0;
  zt_format_codec_depth(file(), &format, &codec, &depth);
  o.str(tFormat, format ? format : "");
  o.str(tCodec, codec ? codec : "");
  free(format);
  free(codec);
  o.i64(tLengthMS, ap->lengthInMilliseconds());
  o.i64(tChannels, ap->channels());
  o.i64(tSampleRate, ap->sampleRate());
  o.i64(tBitRate, ap->bitrate());
  o.i64(tBitDepth, depth);
  if(auto p = dynamic_cast<const MP4::Properties *>(ap))
    o.i64(tEncrypted, p->isEncrypted() ? 1 : 0);
  for(const auto &p : file()->complexProperties("PICTURE")) {
    Out im;
    im.text(tImageType, p["pictureType"].toString());
    im.text(tImageDesc, p["description"].toString());
    im.text(tImageMIME, p["mimeType"].toString());
    o.nested(tImage, im);
  }
  return o.finish();
}

__attribute__((export_name("zt_mp4_items"))) uint8_t *zt_mp4_items() {
  begin();
  if(need(kMP4))
    return nullptr;
  MP4::File *f = mp4();
  Out o;
  const MP4::ItemMap &items = f->tag()->itemMap();
  for(const auto &[key, item] : items)
    putItem(o, key, item);
  putUnparsed(o, f, items);
  return o.finish();
}

// zt_mp4_item_atoms returns every ilst item as the whole atom MP4::Tag::save writes for it (a raw item's
// bytes, otherwise the factory's rendering), so a caller can carry items to another file byte for byte
// after a remux dropped them. An item TagLib cannot render is left out; stem lives in udta, not ilst.
__attribute__((export_name("zt_mp4_item_atoms"))) uint8_t *zt_mp4_item_atoms() {
  begin();
  if(need(kMP4))
    return nullptr;
  const MP4::ItemFactory *factory = MP4::ItemFactory::instance();
  Out o;
  for(const auto &[key, item] : mp4()->tag()->itemMap()) {
    if(key == "stem")
      continue;
    const ByteVector atom = item.isRaw() ? item.toByteVectorList().front() : factory->renderItem(key, item);
    if(atom.isEmpty() || atom.size() > maxRawAtom)
      continue;
    Out it;
    it.text(tKey, key);
    it.bytes(tRaw, atom);
    o.nested(tItem, it);
  }
  return o.finish();
}

// zt_mp4_replace_items removes every ilst item and sets the given ones. Nothing
// changes when any record is invalid.
__attribute__((export_name("zt_mp4_replace_items"))) int32_t zt_mp4_replace_items(const uint8_t *p, uint32_t n) {
  begin();
  if(auto st = needWritable(kMP4))
    return st;
  std::vector<Rec> rs;
  if(!parse(p, n, rs))
    return fail(stPayload, "malformed item list");
  std::vector<std::pair<String, MP4::Item>> next;
  for(const auto &r : rs) {
    if(r.type != tItem)
      continue;
    String key;
    MP4::Item item;
    std::string why;
    if(!buildItem(r, key, item, why))
      return fail(stPayload, why);
    next.emplace_back(key, item);
  }
  MP4::Tag *tag = mp4()->tag();
  StringList keys;
  for(const auto &[k, v] : tag->itemMap())
    keys.append(k);
  for(const auto &k : keys)
    tag->removeItem(k);
  for(const auto &[k, v] : next)
    tag->setItem(k, v);
  return stOK;
}

__attribute__((export_name("zt_mp4_media_language"))) uint8_t *zt_mp4_media_language() {
  begin();
  if(need(kMP4))
    return nullptr;
  Out o;
  o.text(tText, mp4()->mediaLanguage());
  return o.finish();
}

__attribute__((export_name("zt_mp4_set_media_language"))) int32_t zt_mp4_set_media_language(const char *code) {
  begin();
  if(auto st = needWritable(kMP4))
    return st;
  const String c(code ? code : "", String::UTF8);
  MP4::File *f = mp4();
  if(!accepted([&] { return f->setMediaLanguage(c); }))
    return fail(stRejected, "media language \"" + c.to8Bit(true) + "\" rejected");
  // A void setMediaLanguage (upstream) drops invalid codes silently, so check the result.
  if(f->mediaLanguage() != c)
    return fail(stRejected, "media language \"" + c.to8Bit(true) + "\" rejected");
  return stOK;
}

__attribute__((export_name("zt_mp4_chapters"))) uint8_t *zt_mp4_chapters(int32_t which) {
  begin();
  if(need(kMP4))
    return nullptr;
  const MP4::ChapterList list = which == 1 ? mp4()->neroChapters() : mp4()->qtChapters();
  Out o;
  for(const auto &c : list) {
    Out ch;
    ch.text(tText, c.title());
    ch.i64(tInt, c.startTime());
    o.nested(tChapter, ch);
  }
  return o.finish();
}

__attribute__((export_name("zt_mp4_set_chapters"))) int32_t zt_mp4_set_chapters(int32_t which, const uint8_t *p, uint32_t n) {
  begin();
  if(auto st = needWritable(kMP4))
    return st;
  std::vector<Rec> rs;
  if(!parse(p, n, rs))
    return fail(stPayload, "malformed chapter list");
  MP4::ChapterList list;
  for(const auto &r : rs) {
    if(r.type != tChapter)
      continue;
    std::vector<Rec> fs;
    if(!parse(r.data, r.len, fs))
      return fail(stPayload, "malformed chapter");
    String title;
    long long start = 0;
    for(const auto &f : fs) {
      if(f.type == tText)
        title = f.text();
      else if(f.type == tInt && !f.i64(start))
        return fail(stPayload, "bad chapter start");
    }
    list.append(MP4::Chapter(title, start));
  }
  MP4::File *f = mp4();
  const bool ok = which == 1 ? accepted([&] { return f->setNeroChapters(list); })
                             : accepted([&] { return f->setQtChapters(list); });
  if(!ok)
    return fail(stRejected, which == 1 ? "Nero chapters rejected" : "QuickTime chapters rejected");
  return stOK;
}

// zt_mp4_structure reports what the preflight needs: fragmentation, mdta metadata,
// moov position, and per track its id, handler, sample entry, chunk offset table and chapter refs.
__attribute__((export_name("zt_mp4_structure"))) uint8_t *zt_mp4_structure() {
  begin();
  if(need(kMP4))
    return nullptr;
  MP4::File *f = mp4();
  MP4::Atoms atoms(f);
  Out o;

  int moovAt = -1, mdatAt = -1, i = 0;
  bool fragmented = false;
  for(const MP4::Atom *a : atoms.atoms()) {
    if(a->name() == "moov" && moovAt < 0) moovAt = i;
    if(a->name() == "mdat" && mdatAt < 0) mdatAt = i;
    if(a->name() == "moof") fragmented = true;
    i++;
  }
  MP4::Atom *moov = atoms.find("moov");
  if(moov && moov->find("mvex"))
    fragmented = true;
  o.i64(tFragmented, fragmented);
  o.i64(tMoovFirst, moovAt >= 0 && (mdatAt < 0 || moovAt < mdatAt));
  o.i64(tIlst, atoms.find("moov", "udta", "meta", "ilst") != nullptr);
  o.i64(tNero, atoms.find("moov", "udta", "chpl") != nullptr);

  bool mdta = false;
  auto checkMeta = [&](MP4::Atom *meta) {
    if(meta && (handlerOf(f, meta) == "mdta" || meta->find("keys")))
      mdta = true;
  };
  if(moov) {
    checkMeta(moov->find("meta"));
    checkMeta(moov->find("udta", "meta"));
    for(MP4::Atom *trak : moov->findall("trak")) {
      checkMeta(trak->find("meta"));
      checkMeta(trak->find("udta", "meta"));

      Out t;
      if(MP4::Atom *tkhd = trak->find("tkhd")) {
        const ByteVector p = payload(f, tkhd, 4096);
        const unsigned int at = !p.isEmpty() && p[0] == 1 ? 20 : 12;
        if(p.size() >= at + 4)
          t.i64(tTrackID, p.toUInt(at));
      }
      t.str(tHandler, handlerOf(f, trak->find("mdia")));
      if(MP4::Atom *stsd = trak->find("mdia", "minf", "stbl", "stsd"); stsd && !stsd->children().isEmpty())
        t.bytes(tSampleEntry, stsd->children().front()->name());
      if(MP4::Atom *stbl = trak->find("mdia", "minf", "stbl")) {
        if(stbl->find("co64"))
          t.str(tChunkTable, "co64");
        else if(stbl->find("stco"))
          t.str(tChunkTable, "stco");
      }
      if(MP4::Atom *tref = trak->find("tref")) {
        for(const auto &[n, body] : childBoxes(payload(f, tref, 1 << 20))) {
          if(n != "chap")
            continue;
          for(unsigned int j = 0; j + 4 <= body.size(); j += 4)
            t.i64(tChapRef, body.toUInt(j));
        }
      }
      o.nested(tTrack, t);
    }
  }
  o.i64(tMdta, mdta);
  return o.finish();
}

__attribute__((export_name("zt_id3v2_frames"))) uint8_t *zt_id3v2_frames() {
  begin();
  if(need(kMPEG))
    return nullptr;
  Out o;
  ID3v2::Tag *tag = mpeg()->ID3v2Tag(false);
  if(!tag)
    return o.finish();
  for(ID3v2::Frame *fr : tag->frameList()) {
    Out x;
    x.bytes(tFrameID, fr->frameID());
    if(auto u = dynamic_cast<ID3v2::UserTextIdentificationFrame *>(fr)) {
      x.text(tDesc, u->description());
      const StringList fl = u->fieldList();
      for(auto it = fl.begin(); it != fl.end(); ++it)
        if(it != fl.begin())
          x.text(tText, *it);
      x.i64(tEncoding, u->textEncoding());
    }
    else if(auto t = dynamic_cast<ID3v2::TextIdentificationFrame *>(fr)) {
      for(const auto &s : t->fieldList())
        x.text(tText, s);
      x.i64(tEncoding, t->textEncoding());
    }
    else if(auto c = dynamic_cast<ID3v2::CommentsFrame *>(fr)) {
      x.text(tDesc, c->description());
      x.bytes(tLang, c->language());
      x.text(tText, c->text());
      x.i64(tEncoding, c->textEncoding());
    }
    else {
      x.text(tText, fr->toString());
      x.bytes(tRaw, fr->render());
    }
    o.nested(tFrame, x);
  }
  return o.finish();
}

// zt_id3v2_replace_frames removes every ID3v2 frame and adds the given ones as UTF-8 frames; the
// tag is saved as ID3v2.4. tKeep records name frames to leave in place by their position in
// zt_id3v2_frames' order (kept existing tags). Nothing changes when any record is invalid.
__attribute__((export_name("zt_id3v2_replace_frames"))) int32_t zt_id3v2_replace_frames(const uint8_t *p, uint32_t n) {
  begin();
  if(auto st = needWritable(kMPEG))
    return st;
  std::vector<Rec> rs;
  if(!parse(p, n, rs))
    return fail(stPayload, "malformed frame list");
  ID3v2::Tag *existing = mpeg()->ID3v2Tag(false);
  const long long count = existing ? static_cast<long long>(existing->frameList().size()) : 0;
  std::vector<bool> keep(static_cast<size_t>(count), false);
  std::vector<std::unique_ptr<ID3v2::Frame>> next;
  for(const auto &r : rs) {
    if(r.type == tKeep) {
      long long i;
      if(!r.i64(i) || i < 0 || i >= count)
        return fail(stPayload, "kept frame index out of range");
      keep[static_cast<size_t>(i)] = true;
      continue;
    }
    if(r.type != tFrame)
      continue;
    std::string why;
    ID3v2::Frame *fr = buildFrame(r, why);
    if(!fr)
      return fail(stPayload, why);
    next.emplace_back(fr);
  }
  ID3v2::Tag *tag = mpeg()->ID3v2Tag(true);
  // A plain vector: a FrameList copy shares the tag's auto-deleting list and would free the
  // frames a second time when it goes out of scope.
  const std::vector<ID3v2::Frame *> old(tag->frameList().begin(), tag->frameList().end());
  for(size_t i = 0; i < old.size(); i++)
    if(i >= keep.size() || !keep[i])
      tag->removeFrame(old[i], true);
  for(auto &fr : next)
    tag->addFrame(fr.release());
  return stOK;
}

// zt_mpeg_strip marks tags to remove on the next save: ID3v1/APE/ID3v2 for MPEG, ID3v1/ID3v2 for
// FLAC (ID3 tags on a FLAC file are non-standard).
__attribute__((export_name("zt_mpeg_strip"))) int32_t zt_mpeg_strip(int32_t mask) {
  begin();
  if(auto st = needWritable(kNone))
    return st;
  if(mpeg()) {
    g.mpegStrip |= mask & (maskID3v1 | maskID3v2 | maskAPE);
    return stOK;
  }
  if(auto fl = flac()) {
    int t = 0;
    if(mask & maskID3v1) t |= FLAC::File::ID3v1;
    if(mask & maskID3v2) t |= FLAC::File::ID3v2;
    fl->strip(t);
    return stOK;
  }
  return fail(stKind, "strip needs an MPEG or FLAC file");
}

__attribute__((export_name("zt_xiph_fields"))) uint8_t *zt_xiph_fields() {
  begin();
  if(need(kFLAC))
    return nullptr;
  Out o;
  Ogg::XiphComment *x = flac()->xiphComment(false);
  if(!x)
    return o.finish();
  for(const auto &[k, vs] : x->fieldListMap()) {
    Out fl;
    fl.text(tKey, k);
    for(const auto &v : vs)
      fl.text(tText, v);
    o.nested(tField, fl);
  }
  return o.finish();
}

// zt_xiph_replace_fields replaces every Vorbis comment field; pictures, STREAMINFO, SEEKTABLE and
// PADDING are left alone. Nothing changes when any key is invalid.
__attribute__((export_name("zt_xiph_replace_fields"))) int32_t zt_xiph_replace_fields(const uint8_t *p, uint32_t n) {
  begin();
  if(auto st = needWritable(kFLAC))
    return st;
  std::vector<Rec> rs;
  if(!parse(p, n, rs))
    return fail(stPayload, "malformed field list");
  std::vector<std::pair<String, StringList>> next;
  for(const auto &r : rs) {
    if(r.type != tField)
      continue;
    std::vector<Rec> fs;
    if(!parse(r.data, r.len, fs))
      return fail(stPayload, "malformed field");
    String key;
    StringList vals;
    for(const auto &f : fs) {
      if(f.type == tKey) key = f.text();
      else if(f.type == tText) vals.append(f.text());
    }
    if(!Ogg::XiphComment::checkKey(key))
      return fail(stPayload, "invalid Vorbis comment key \"" + key.to8Bit(true) + "\"");
    next.emplace_back(key, vals);
  }
  Ogg::XiphComment *x = flac()->xiphComment(true);
  x->removeAllFields();
  for(const auto &[k, vs] : next)
    for(const auto &v : vs)
      x->addField(k, v, false);
  return stOK;
}

__attribute__((export_name("zt_flac_md5"))) uint8_t *zt_flac_md5() {
  begin();
  if(need(kFLAC))
    return nullptr;
  auto p = dynamic_cast<const FLAC::Properties *>(file()->audioProperties());
  if(!p) {
    fail(stOpen, "no FLAC properties");
    return nullptr;
  }
  Out o;
  o.bytes(tBytes, p->signature());
  return o.finish();
}

__attribute__((export_name("zt_flac_remove_pictures"))) int32_t zt_flac_remove_pictures() {
  begin();
  if(auto st = needWritable(kFLAC))
    return st;
  flac()->removePictures();
  if(Ogg::XiphComment *x = flac()->xiphComment(false))
    x->removeAllPictures();
  return stOK;
}

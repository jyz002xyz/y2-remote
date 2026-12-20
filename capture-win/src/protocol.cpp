#include "protocol.h"

#include <algorithm>
#include <cstring>

namespace y2w {

// ---- commands ----

Command ParseCommand(std::string_view line) {
  if (line == "keyframe") return Command::Keyframe;
  if (line == "resend") return Command::Resend;
  if (line == "refresh") return Command::Refresh;
  if (line == "stop") return Command::Stop;
  return Command::Invalid;
}

void CommandReader::Feed(const std::uint8_t* data, std::size_t len, std::vector<Command>& out) {
  for (std::size_t i = 0; i < len; i++) {
    const char c = static_cast<char>(data[i]);
    if (c == '\n') {
      if (!overflow_) out.push_back(ParseCommand(line_));
      line_.clear();
      overflow_ = false;
      continue;
    }
    if (overflow_) continue;
    if (line_.size() >= kMaxCommandLine) {
      out.push_back(Command::Invalid);
      line_.clear();
      overflow_ = true;
      continue;
    }
    line_.push_back(c);
  }
}

// ---- options ----

namespace {

// Parses a canonical non-negative decimal (no sign, no leading zeros, at most 20 digits) into v.
bool ParseUint(std::string_view s, std::uint64_t max, std::uint64_t& v) {
  if (s.empty() || s.size() > 20 || (s.size() > 1 && s[0] == '0')) return false;
  std::uint64_t r = 0;
  for (char c : s) {
    if (c < '0' || c > '9') return false;
    const std::uint64_t d = static_cast<std::uint64_t>(c - '0');
    if (r > (max - d) / 10) return false;
    r = r * 10 + d;
  }
  v = r;
  return true;
}

bool ParseInt(std::string_view s, int lo, int hi, int& v) {
  std::uint64_t u = 0;
  if (lo < 0 || !ParseUint(s, static_cast<std::uint64_t>(hi), u) || u < static_cast<std::uint64_t>(lo)) return false;
  v = static_cast<int>(u);
  return true;
}

}  // namespace

bool ParseOptions(int argc, const char* const* argv, Options& opt, std::string& err) {
  opt = Options{};
  std::vector<std::string_view> seen;
  for (int i = 1; i < argc; i++) {
    if (argv[i] == nullptr) {
      err = "missing argument";
      return false;
    }
    const std::string_view a = argv[i];
    if (std::find(seen.begin(), seen.end(), a) != seen.end()) {
      err = "repeated option";
      return false;
    }
    seen.push_back(a);
    if (a == "--framed") {
      opt.framed = true;
      continue;
    }
    if (a == "--follow-input-desktop") {
      opt.follow_input_desktop = true;
      continue;
    }
    if (a == "--check") {
      opt.check_only = true;
      continue;
    }
    if (i + 1 >= argc || argv[i + 1] == nullptr) {
      err = "option needs a value";
      return false;
    }
    const std::string_view v = argv[++i];
    bool ok = false;
    if (a == "--meta-handle") {
      ok = ParseUint(v, UINT32_MAX, opt.meta_handle) && opt.meta_handle != 0;
    } else if (a == "--fps") {
      ok = ParseInt(v, 1, 60, opt.fps);
    } else if (a == "--bitrate") {
      ok = ParseInt(v, 100, 50000, opt.bitrate_kbps);
    } else if (a == "--max-width") {
      ok = ParseInt(v, 0, 7680, opt.max_width) && (opt.max_width == 0 || opt.max_width >= 320);
    } else if (a == "--output") {
      if (v == "primary") {
        opt.output = -1;
        ok = true;
      } else {
        ok = ParseInt(v, 0, 15, opt.output);
      }
    } else if (a == "--idr-ms") {
      ok = ParseInt(v, 100, 10000, opt.idr_ms);
    } else {
      err = "unknown option";
      return false;
    }
    if (!ok) {
      err = "invalid value for an option";
      return false;
    }
  }
  if (!opt.check_only && (!opt.framed || opt.meta_handle == 0)) {
    err = "--framed and --meta-handle are required";
    return false;
  }
  return true;
}

bool OutputSize(std::uint32_t w, std::uint32_t h, std::uint32_t max_width, std::uint32_t& ow, std::uint32_t& oh) {
  if (w < 2 || h < 2 || w > 16384 || h > 16384) return false;
  if (max_width > 0 && w > max_width) {
    h = static_cast<std::uint32_t>((static_cast<std::uint64_t>(h) * max_width + w / 2) / w);
    w = max_width;
  }
  ow = w & ~1u;
  oh = std::max<std::uint32_t>(h & ~1u, 2);
  return true;
}

// ---- colour conversion ----

bool BgraToNv12(const std::uint8_t* src, std::size_t src_size, std::size_t src_pitch, std::uint32_t w, std::uint32_t h,
                std::uint8_t* dst_y, std::size_t y_size, std::size_t y_pitch, std::uint8_t* dst_uv, std::size_t uv_size,
                std::size_t uv_pitch, std::uint32_t ow, std::uint32_t oh) {
  if (src == nullptr || dst_y == nullptr || dst_uv == nullptr || w == 0 || h == 0 || w > 16384 || h > 16384 ||
      ow < 2 || oh < 2 || ow % 2 != 0 || oh % 2 != 0 || ow > 16384 || oh > 16384) {
    return false;
  }
  if (src_pitch < static_cast<std::size_t>(w) * 4 || y_pitch < ow || uv_pitch < ow) return false;
  if (src_pitch * (h - 1) + static_cast<std::size_t>(w) * 4 > src_size) return false;
  if (y_pitch * (oh - 1) + ow > y_size || uv_pitch * (oh / 2 - 1) + ow > uv_size) return false;

  auto pixel = [&](std::uint32_t ox, std::uint32_t oy) -> const std::uint8_t* {
    const std::uint64_t sx = static_cast<std::uint64_t>(ox) * w / ow;
    const std::uint64_t sy = static_cast<std::uint64_t>(oy) * h / oh;
    return src + static_cast<std::size_t>(sy) * src_pitch + static_cast<std::size_t>(sx) * 4;
  };
  for (std::uint32_t y = 0; y < oh; y++) {
    std::uint8_t* row = dst_y + static_cast<std::size_t>(y) * y_pitch;
    for (std::uint32_t x = 0; x < ow; x++) {
      const std::uint8_t* p = pixel(x, y);
      const int b = p[0], g = p[1], r = p[2];
      row[x] = static_cast<std::uint8_t>(((47 * r + 157 * g + 16 * b + 128) >> 8) + 16);
    }
  }
  for (std::uint32_t y = 0; y < oh / 2; y++) {
    std::uint8_t* row = dst_uv + static_cast<std::size_t>(y) * uv_pitch;
    for (std::uint32_t x = 0; x < ow / 2; x++) {
      int r = 0, g = 0, b = 0;
      for (std::uint32_t dy = 0; dy < 2; dy++) {
        for (std::uint32_t dx = 0; dx < 2; dx++) {
          const std::uint8_t* p = pixel(2 * x + dx, 2 * y + dy);
          b += p[0];
          g += p[1];
          r += p[2];
        }
      }
      r = (r + 2) / 4;
      g = (g + 2) / 4;
      b = (b + 2) / 4;
      // offset by 128 << 8 so that the shifted values are never negative
      row[2 * x] = static_cast<std::uint8_t>((-26 * r - 87 * g + 112 * b + 128 + (128 << 8)) >> 8);
      row[2 * x + 1] = static_cast<std::uint8_t>((112 * r - 102 * g - 10 * b + 128 + (128 << 8)) >> 8);
    }
  }
  return true;
}

// ---- output ----

namespace {

void PutBE32(std::uint8_t* p, std::uint32_t v) {
  p[0] = static_cast<std::uint8_t>(v >> 24);
  p[1] = static_cast<std::uint8_t>(v >> 16);
  p[2] = static_cast<std::uint8_t>(v >> 8);
  p[3] = static_cast<std::uint8_t>(v);
}

void AppendLE32(std::vector<std::uint8_t>& out, std::uint32_t v) {
  for (int i = 0; i < 4; i++) out.push_back(static_cast<std::uint8_t>(v >> (8 * i)));
}

void AppendLE16(std::vector<std::uint8_t>& out, std::uint32_t v) {
  out.push_back(static_cast<std::uint8_t>(v));
  out.push_back(static_cast<std::uint8_t>(v >> 8));
}

std::size_t StartLen(const std::uint8_t* b, std::size_t len, std::size_t i) {
  if (i + 3 <= len && b[i] == 0 && b[i + 1] == 0 && b[i + 2] == 1) return 3;
  if (i + 4 <= len && b[i] == 0 && b[i + 1] == 0 && b[i + 2] == 0 && b[i + 3] == 1) return 4;
  return 0;
}

}  // namespace

bool AUHeader(std::uint8_t out[kAUHeader], std::size_t len, std::uint64_t pts_us) {
  if (len == 0 || len > kMaxAU) return false;
  std::memcpy(out, "Y2AU", 4);
  PutBE32(out + 4, static_cast<std::uint32_t>(len));
  PutBE32(out + 8, static_cast<std::uint32_t>(pts_us >> 32));
  PutBE32(out + 12, static_cast<std::uint32_t>(pts_us));
  return true;
}

bool IsAnnexB(const std::uint8_t* au, std::size_t len) {
  if (au == nullptr || len == 0 || len > kMaxAU || StartLen(au, len, 0) == 0) return false;
  bool slice = false;
  for (std::size_t i = 0; i < len;) {
    const std::size_t n = StartLen(au, len, i);
    if (n == 0) {
      i++;
      continue;
    }
    const std::size_t h = i + n;
    if (h >= len || StartLen(au, len, h) != 0) return false;  // empty NAL unit
    if ((au[h] & 0x80) != 0) return false;                     // forbidden_zero_bit
    const unsigned type = au[h] & 0x1fu;
    if (type == 1 || type == 5) slice = true;
    i = h + 1;
  }
  return slice;
}

bool HasIDR(const std::uint8_t* au, std::size_t len) {
  for (std::size_t i = 0; i + 3 < len; i++) {
    if (au[i] == 0 && au[i + 1] == 0 && au[i + 2] == 1) {
      if ((au[i + 3] & 0x1f) == 5) return true;
      i += 2;
    }
  }
  return false;
}

void MsgFormat(std::vector<std::uint8_t>& out, std::uint32_t w, std::uint32_t h) {
  AppendLE32(out, kMsgFormat);
  AppendLE32(out, 8);
  AppendLE32(out, w);
  AppendLE32(out, h);
}

void MsgState(std::vector<std::uint8_t>& out, bool visible, std::uint32_t id, std::int32_t x, std::int32_t y) {
  AppendLE32(out, kMsgState);
  AppendLE32(out, 16);
  AppendLE32(out, visible ? 1u : 0u);
  AppendLE32(out, id);
  AppendLE32(out, static_cast<std::uint32_t>(x));
  AppendLE32(out, static_cast<std::uint32_t>(y));
}

void MsgMonitor(std::vector<std::uint8_t>& out, std::int32_t left, std::int32_t top, std::uint32_t w, std::uint32_t h) {
  AppendLE32(out, kMsgMonitor);
  AppendLE32(out, 16);
  AppendLE32(out, static_cast<std::uint32_t>(left));
  AppendLE32(out, static_cast<std::uint32_t>(top));
  AppendLE32(out, w);
  AppendLE32(out, h);
}

void MsgShape(std::vector<std::uint8_t>& out, const Shape& s) {
  AppendLE32(out, kMsgShape);
  AppendLE32(out, static_cast<std::uint32_t>(12 + s.rgba.size()));
  AppendLE32(out, s.id);
  AppendLE16(out, s.width);
  AppendLE16(out, s.height);
  AppendLE16(out, s.hot_x);
  AppendLE16(out, s.hot_y);
  out.insert(out.end(), s.rgba.begin(), s.rgba.end());
}

// ---- pointer shapes ----

namespace {

bool Fail(const char** why, const char* reason) {
  if (why != nullptr) *why = reason;
  return false;
}

// Halves a premultiplied RGBA image (rounding up) by averaging 2x2 blocks.
void Halve(Shape& s) {
  const std::uint32_t w = (s.width + 1) / 2, h = (s.height + 1) / 2;
  std::vector<std::uint8_t> out(static_cast<std::size_t>(w) * h * 4);
  for (std::uint32_t y = 0; y < h; y++) {
    for (std::uint32_t x = 0; x < w; x++) {
      unsigned sum[4] = {0, 0, 0, 0};
      unsigned n = 0;
      for (std::uint32_t dy = 0; dy < 2; dy++) {
        for (std::uint32_t dx = 0; dx < 2; dx++) {
          const std::uint32_t sx = 2 * x + dx, sy = 2 * y + dy;
          if (sx >= s.width || sy >= s.height) continue;
          const std::size_t o = (static_cast<std::size_t>(sy) * s.width + sx) * 4;
          for (int c = 0; c < 4; c++) sum[c] += s.rgba[o + static_cast<std::size_t>(c)];
          n++;
        }
      }
      const std::size_t o = (static_cast<std::size_t>(y) * w + x) * 4;
      for (int c = 0; c < 4; c++) out[o + static_cast<std::size_t>(c)] = static_cast<std::uint8_t>(sum[c] / n);
    }
  }
  s.rgba.swap(out);
  s.width = w;
  s.height = h;
  s.hot_x = std::min(s.hot_x / 2, w);
  s.hot_y = std::min(s.hot_y / 2, h);
}

void SetPixel(Shape& s, std::uint32_t x, std::uint32_t y, std::uint8_t r, std::uint8_t g, std::uint8_t b,
              std::uint8_t a) {
  const std::size_t o = (static_cast<std::size_t>(y) * s.width + x) * 4;
  // premultiply
  s.rgba[o] = static_cast<std::uint8_t>((r * a + 127) / 255);
  s.rgba[o + 1] = static_cast<std::uint8_t>((g * a + 127) / 255);
  s.rgba[o + 2] = static_cast<std::uint8_t>((b * a + 127) / 255);
  s.rgba[o + 3] = a;
}

}  // namespace

bool ConvertPointerShape(const PointerShapeInfo& info, const std::uint8_t* buf, std::size_t buf_size, Shape& out,
                         const char** why) {
  if (buf == nullptr) return Fail(why, "no shape buffer");
  if (info.width == 0 || info.height == 0 || info.width > 4096 || info.height > 4096) {
    return Fail(why, "shape size out of range");
  }
  std::uint32_t h = info.height;
  std::uint64_t min_pitch = 0;
  switch (info.type) {
    case kPointerMonochrome:
      if (info.height % 2 != 0) return Fail(why, "monochrome shape height is odd");
      h = info.height / 2;
      min_pitch = (static_cast<std::uint64_t>(info.width) + 7) / 8;
      break;
    case kPointerColor:
    case kPointerMaskedColor:
      min_pitch = static_cast<std::uint64_t>(info.width) * 4;
      break;
    default:
      return Fail(why, "unknown shape type");
  }
  if (info.pitch < min_pitch || info.pitch > 65536) return Fail(why, "shape pitch out of range");
  const std::uint64_t need = static_cast<std::uint64_t>(info.pitch) * info.height;
  if (need > buf_size) return Fail(why, "shape buffer too small");

  Shape s;
  s.width = info.width;
  s.height = h;
  s.hot_x = static_cast<std::uint32_t>(std::clamp<std::int64_t>(info.hot_x, 0, info.width));
  s.hot_y = static_cast<std::uint32_t>(std::clamp<std::int64_t>(info.hot_y, 0, h));
  s.rgba.assign(static_cast<std::size_t>(s.width) * s.height * 4, 0);
  for (std::uint32_t y = 0; y < h; y++) {
    for (std::uint32_t x = 0; x < info.width; x++) {
      if (info.type == kPointerMonochrome) {
        const std::size_t byte = x / 8;
        const unsigned bit = 0x80u >> (x % 8);
        const bool and_bit = (buf[static_cast<std::size_t>(y) * info.pitch + byte] & bit) != 0;
        const bool xor_bit = (buf[static_cast<std::size_t>(y + h) * info.pitch + byte] & bit) != 0;
        if (!and_bit) {
          const std::uint8_t v = xor_bit ? 255 : 0;
          SetPixel(s, x, y, v, v, v, 255);
        } else if (xor_bit) {
          SetPixel(s, x, y, 0, 0, 0, 255);  // inverts the screen: drawn black
        }
        continue;
      }
      const std::uint8_t* p = buf + static_cast<std::size_t>(y) * info.pitch + static_cast<std::size_t>(x) * 4;
      const std::uint8_t b = p[0], g = p[1], r = p[2], a = p[3];
      if (info.type == kPointerColor) {
        SetPixel(s, x, y, r, g, b, a);
      } else if (a == 0) {
        SetPixel(s, x, y, r, g, b, 255);  // masked color: mask 0 replaces the screen pixel
      } else if (r != 0 || g != 0 || b != 0) {
        SetPixel(s, x, y, 0, 0, 0, 255);  // mask set and a colour: XOR with the screen, drawn black
      }
    }
  }
  while (s.width > kMaxShape || s.height > kMaxShape) Halve(s);
  s.id = ShapeID(s);
  out = std::move(s);
  return true;
}

std::uint32_t ShapeID(const Shape& s) {
  std::uint64_t h = 1469598103934665603ull;
  auto mix = [&h](std::uint32_t v) {
    for (int i = 0; i < 4; i++) {
      h ^= static_cast<std::uint8_t>(v >> (8 * i));
      h *= 1099511628211ull;
    }
  };
  mix(s.width);
  mix(s.height);
  mix(s.hot_x);
  mix(s.hot_y);
  for (std::uint8_t b : s.rgba) {
    h ^= b;
    h *= 1099511628211ull;
  }
  const std::uint32_t id = static_cast<std::uint32_t>(h ^ (h >> 32));
  return id == 0 ? 1 : id;
}

// ---- cursor tracking ----

std::uint32_t CursorTracker::SetShape(const Shape& s, std::vector<std::uint8_t>& out) {
  current_ = s;
  have_shape_ = true;
  if (std::find(sent_.begin(), sent_.end(), s.id) == sent_.end()) {
    MsgShape(out, s);
    if (sent_.size() < kSentShapes) {
      sent_.push_back(s.id);
    } else {
      sent_[next_] = s.id;
      next_ = (next_ + 1) % kSentShapes;
    }
  }
  return s.id;
}

void CursorTracker::SetState(bool visible, std::int32_t x, std::int32_t y, std::vector<std::uint8_t>& out) {
  const bool vis = visible && have_shape_;
  const std::uint32_t id = have_shape_ ? current_.id : 0;
  if (state_sent_ && vis == visible_ && x == x_ && y == y_ && id == last_state_id_) return;
  visible_ = vis;
  x_ = x;
  y_ = y;
  last_state_id_ = id;
  state_sent_ = true;
  MsgState(out, vis, vis ? id : 0, x, y);
}

void CursorTracker::Resend(std::vector<std::uint8_t>& out) {
  if (have_shape_) MsgShape(out, current_);
  if (state_sent_) MsgState(out, visible_, visible_ ? last_state_id_ : 0, x_, y_);
}

void CursorTracker::Reset() {
  sent_.clear();
  next_ = 0;
  state_sent_ = false;
}

}  // namespace y2w

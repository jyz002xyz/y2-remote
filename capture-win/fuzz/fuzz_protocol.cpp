// libFuzzer target for everything y2-wincap parses: the command lines on standard input, the command line options,
// DXGI pointer shapes and encoder output. The first byte selects the parser. Built with clang -fsanitize=fuzzer,address
// (capture-win/Makefile) and MSVC /fsanitize=fuzzer /fsanitize=address (capture-win/build.cmd fuzz).
#include <cstddef>
#include <cstdint>
#include <cstdlib>
#include <string>
#include <vector>

#include "../src/protocol.h"

namespace {

std::uint32_t LE32(const std::uint8_t* p) {
  return static_cast<std::uint32_t>(p[0]) | static_cast<std::uint32_t>(p[1]) << 8 |
         static_cast<std::uint32_t>(p[2]) << 16 | static_cast<std::uint32_t>(p[3]) << 24;
}

void FuzzCommands(const std::uint8_t* d, std::size_t n) {
  y2w::CommandReader r;
  std::vector<y2w::Command> out;
  // feed in two pieces to exercise lines split across reads
  const std::size_t half = n / 2;
  r.Feed(d, half, out);
  r.Feed(d + half, n - half, out);
  for (y2w::Command c : out) {
    if (c != y2w::Command::Keyframe && c != y2w::Command::Resend && c != y2w::Command::Refresh &&
        c != y2w::Command::Stop &&
        c != y2w::Command::Invalid) {
      std::abort();
    }
  }
}

void FuzzOptions(const std::uint8_t* d, std::size_t n) {
  // NUL-separated arguments
  std::vector<std::string> args{"y2-wincap"};
  std::string cur;
  for (std::size_t i = 0; i < n && args.size() < 32; i++) {
    if (d[i] == 0) {
      args.push_back(cur);
      cur.clear();
    } else {
      cur.push_back(static_cast<char>(d[i]));
    }
  }
  args.push_back(cur);
  std::vector<const char*> argv;
  for (const auto& a : args) argv.push_back(a.c_str());
  y2w::Options o;
  std::string err;
  if (y2w::ParseOptions(static_cast<int>(argv.size()), argv.data(), o, err)) {
    if (o.fps < 1 || o.fps > 60 || o.bitrate_kbps < 100 || o.output < -1 || o.output > 15) std::abort();
  }
}

void FuzzShape(const std::uint8_t* d, std::size_t n) {
  if (n < 24) return;
  y2w::PointerShapeInfo info;
  info.type = LE32(d) % 6;
  info.width = LE32(d + 4) % 600;
  info.height = LE32(d + 8) % 600;
  info.pitch = LE32(d + 12) % 2500;
  info.hot_x = static_cast<std::int32_t>(LE32(d + 16));
  info.hot_y = static_cast<std::int32_t>(LE32(d + 20));
  // copy so that AddressSanitizer sees the exact buffer bounds
  std::vector<std::uint8_t> buf(d + 24, d + n);
  y2w::Shape s;
  const char* why = nullptr;
  if (y2w::ConvertPointerShape(info, buf.data(), buf.size(), s, &why)) {
    if (s.width == 0 || s.height == 0 || s.width > y2w::kMaxShape || s.height > y2w::kMaxShape ||
        s.rgba.size() != static_cast<std::size_t>(s.width) * s.height * 4 || s.hot_x > s.width ||
        s.hot_y > s.height || s.id == 0) {
      std::abort();
    }
    std::vector<std::uint8_t> msg;
    y2w::MsgShape(msg, s);
  }
}

void FuzzAnnexB(const std::uint8_t* d, std::size_t n) {
  std::vector<std::uint8_t> au(d, d + n);
  if (y2w::IsAnnexB(au.data(), au.size())) {
    std::uint8_t hdr[y2w::kAUHeader];
    if (!y2w::AUHeader(hdr, au.size(), 0)) std::abort();
  }
  (void)y2w::HasIDR(au.data(), au.size());
}

void FuzzNv12(const std::uint8_t* d, std::size_t n) {
  if (n < 12) return;
  const std::uint32_t w = d[0] % 40, h = d[1] % 40, ow = d[2] % 40, oh = d[3] % 40;
  const std::size_t pitch = d[4] % 200, yp = d[5] % 60, uvp = d[6] % 60;
  std::vector<std::uint8_t> src(d + 12, d + n);
  std::vector<std::uint8_t> ys(static_cast<std::size_t>(d[7]) * 8), uv(static_cast<std::size_t>(d[8]) * 4);
  (void)y2w::BgraToNv12(src.data(), src.size(), pitch, w, h, ys.data(), ys.size(), yp, uv.data(), uv.size(), uvp,
                        ow, oh);
}

}  // namespace

extern "C" int LLVMFuzzerTestOneInput(const std::uint8_t* data, std::size_t size) {
  if (size == 0) return 0;
  const std::uint8_t* d = data + 1;
  const std::size_t n = size - 1;
  switch (data[0] % 5) {
    case 0:
      FuzzCommands(d, n);
      break;
    case 1:
      FuzzOptions(d, n);
      break;
    case 2:
      FuzzShape(d, n);
      break;
    case 3:
      FuzzAnnexB(d, n);
      break;
    default:
      FuzzNv12(d, n);
      break;
  }
  return 0;
}

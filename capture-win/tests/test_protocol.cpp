// Unit tests of the portable parts of y2-wincap (run on Windows in CI, normally and under AddressSanitizer, and on
// Linux with g++/clang through capture-win/Makefile).
#include <atomic>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <string>
#include <vector>

#include "../src/protocol.h"

namespace {

int failures = 0;

void Check(bool ok, const char* file, int line, const char* what) {
  if (!ok) {
    std::fprintf(stderr, "%s:%d: CHECK failed: %s\n", file, line, what);
    failures++;
  }
}

#define CHECK(cond) Check(static_cast<bool>(cond), __FILE__, __LINE__, #cond)

using y2w::Command;

std::vector<Command> Feed(const std::string& s) {
  y2w::CommandReader r;
  std::vector<Command> out;
  r.Feed(reinterpret_cast<const std::uint8_t*>(s.data()), s.size(), out);
  return out;
}

void TestCommands() {
  CHECK(y2w::ParseCommand("keyframe") == Command::Keyframe);
  CHECK(y2w::ParseCommand("resend") == Command::Resend);
  CHECK(y2w::ParseCommand("refresh") == Command::Refresh);
  CHECK(y2w::ParseCommand("stop") == Command::Stop);
  for (const char* bad : {"", "Keyframe", "keyframe ", " stop", "stop\r", "embed 1", "Refresh", "refresh "}) {
    CHECK(y2w::ParseCommand(bad) == Command::Invalid);
  }
  CHECK(y2w::ParseCommand(std::string("keyframe\0", 9)) == Command::Invalid);
  auto c = Feed("keyframe\nresend\nrefresh\nstop\n");
  CHECK(c.size() == 4 && c[0] == Command::Keyframe && c[1] == Command::Resend && c[2] == Command::Refresh &&
        c[3] == Command::Stop);
  // split across reads
  y2w::CommandReader r;
  std::vector<Command> out;
  r.Feed(reinterpret_cast<const std::uint8_t*>("key"), 3, out);
  CHECK(out.empty());
  r.Feed(reinterpret_cast<const std::uint8_t*>("frame\n"), 6, out);
  CHECK(out.size() == 1 && out[0] == Command::Keyframe);
  // an overlong line is reported once and skipped up to its newline
  c = Feed(std::string(100, 'a') + "\nstop\n");
  CHECK(c.size() == 2 && c[0] == Command::Invalid && c[1] == Command::Stop);
  // no newline yet: nothing
  CHECK(Feed("stop").empty());
}

// A picture from before a refresh is not encoded, also when the keyframe request came with the refresh
void TestTakeKeyframe() {
  std::atomic<bool> keyframe{false}, refresh{false};
  bool key = true;
  CHECK(y2w::TakeKeyframe(keyframe, refresh, key) && !key);
  keyframe = true;
  CHECK(y2w::TakeKeyframe(keyframe, refresh, key) && key);
  CHECK(y2w::TakeKeyframe(keyframe, refresh, key) && !key);  // taken once
  refresh = true;
  CHECK(!y2w::TakeKeyframe(keyframe, refresh, key));
  keyframe = true;
  CHECK(!y2w::TakeKeyframe(keyframe, refresh, key));
  CHECK(refresh.load());  // the capture loop does it
}

bool Parse(std::vector<const char*> args, y2w::Options& o) {
  args.insert(args.begin(), "y2-wincap");
  std::string err;
  return y2w::ParseOptions(static_cast<int>(args.size()), args.data(), o, err);
}

void TestOptions() {
  y2w::Options o;
  CHECK(Parse({"--framed", "--meta-handle", "1234", "--fps", "30", "--bitrate", "4000", "--max-width", "0",
               "--output", "primary", "--idr-ms", "1000"},
              o));
  CHECK(o.framed && o.meta_handle == 1234 && o.fps == 30 && o.bitrate_kbps == 4000 && o.max_width == 0 &&
        o.output == -1 && o.idr_ms == 1000 && !o.follow_input_desktop);
  CHECK(Parse({"--framed", "--meta-handle", "8", "--output", "3", "--follow-input-desktop"}, o));
  CHECK(o.output == 3 && o.follow_input_desktop);
  CHECK(Parse({"--check"}, o) && o.check_only);
  const std::vector<std::vector<const char*>> bad = {
      {},                                                    // required options missing
      {"--framed"},                                          // no handle
      {"--framed", "--meta-handle", "0"},                    // handle 0
      {"--framed", "--meta-handle", "012"},                  // leading zero
      {"--framed", "--meta-handle", "-1"},                   // sign
      {"--framed", "--meta-handle", "99999999999"},          // above 32 bits
      {"--framed", "--meta-handle", "5", "--fps", "61"},     // range
      {"--framed", "--meta-handle", "5", "--fps"},           // missing value
      {"--framed", "--meta-handle", "5", "--max-width", "100"},
      {"--framed", "--meta-handle", "5", "--output", "16"},
      {"--framed", "--meta-handle", "5", "--output", "Primary"},
      {"--framed", "--meta-handle", "5", "--idr-ms", "50"},
      {"--framed", "--meta-handle", "5", "--bogus", "1"},
      {"--framed", "--framed", "--meta-handle", "5"},        // repeated
      {"--framed", "--meta-handle", "5", "--fps", "3x"},
  };
  for (const auto& b : bad) CHECK(!Parse(b, o));
}

void TestOutputSize() {
  // the same cases as video.OutputSize in helper-windows
  std::uint32_t w = 0, h = 0;
  CHECK(y2w::OutputSize(1920, 1080, 0, w, h) && w == 1920 && h == 1080);
  CHECK(y2w::OutputSize(1921, 1081, 0, w, h) && w == 1920 && h == 1080);
  CHECK(y2w::OutputSize(2560, 1440, 1280, w, h) && w == 1280 && h == 720);
  CHECK(y2w::OutputSize(1366, 768, 1280, w, h) && w == 1280 && h == 720);
  CHECK(y2w::OutputSize(1280, 720, 1920, w, h) && w == 1280 && h == 720);
  CHECK(!y2w::OutputSize(1, 720, 0, w, h));
}

void TestNv12() {
  // 4x2 BGRA: white, black, red, blue in the top row; the bottom row the same
  const std::uint8_t px[4][4] = {{255, 255, 255, 255}, {0, 0, 0, 255}, {0, 0, 255, 255}, {255, 0, 0, 255}};
  std::vector<std::uint8_t> src(4 * 4 * 2);
  for (int y = 0; y < 2; y++)
    for (int x = 0; x < 4; x++) std::memcpy(&src[static_cast<std::size_t>(y * 16 + x * 4)], px[x], 4);
  std::vector<std::uint8_t> ys(4 * 2), uv(4 * 1);
  CHECK(y2w::BgraToNv12(src.data(), src.size(), 16, 4, 2, ys.data(), ys.size(), 4, uv.data(), uv.size(), 4, 4, 2));
  CHECK(ys[0] == 235 && ys[1] == 16 && ys[4] == 235);  // white, black (limited range)
  CHECK(ys[2] == 63 && ys[3] == 32);                   // red, blue (BT.709)
  // chroma of white+black is neutral; of red+blue: U and V above 128
  CHECK(uv[0] == 128 && uv[1] == 128);
  CHECK(uv[2] > 128 && uv[3] > 128);
  // downscale 4x2 -> 2x2 samples every other column
  std::vector<std::uint8_t> ys2(2 * 2), uv2(2);
  CHECK(y2w::BgraToNv12(src.data(), src.size(), 16, 4, 2, ys2.data(), ys2.size(), 2, uv2.data(), uv2.size(), 2, 2, 2));
  CHECK(ys2[0] == 235 && ys2[1] == 63);
  // inconsistent sizes are refused
  CHECK(!y2w::BgraToNv12(src.data(), src.size() - 1, 16, 4, 2, ys.data(), ys.size(), 4, uv.data(), uv.size(), 4, 4, 2));
  CHECK(!y2w::BgraToNv12(src.data(), src.size(), 15, 4, 2, ys.data(), ys.size(), 4, uv.data(), uv.size(), 4, 4, 2));
  CHECK(!y2w::BgraToNv12(src.data(), src.size(), 16, 4, 2, ys.data(), ys.size() - 1, 4, uv.data(), uv.size(), 4, 4, 2));
  CHECK(!y2w::BgraToNv12(src.data(), src.size(), 16, 4, 2, ys.data(), ys.size(), 4, uv.data(), uv.size(), 4, 3, 2));
  CHECK(!y2w::BgraToNv12(nullptr, 0, 16, 4, 2, ys.data(), ys.size(), 4, uv.data(), uv.size(), 4, 4, 2));
}

void TestAU() {
  std::uint8_t hdr[y2w::kAUHeader];
  CHECK(y2w::AUHeader(hdr, 0x0102, 0x1122334455667788ull));
  const std::uint8_t want[] = {'Y', '2', 'A', 'U', 0, 0, 1, 2, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88};
  CHECK(std::memcmp(hdr, want, sizeof(want)) == 0);
  CHECK(!y2w::AUHeader(hdr, 0, 0));
  CHECK(!y2w::AUHeader(hdr, y2w::kMaxAU + 1, 0));

  const std::uint8_t idr[] = {0, 0, 0, 1, 0x67, 0x42, 0, 0, 0, 1, 0x68, 0xce, 0, 0, 1, 0x65, 0x88, 0x84};
  CHECK(y2w::IsAnnexB(idr, sizeof(idr)) && y2w::HasIDR(idr, sizeof(idr)));
  const std::uint8_t p[] = {0, 0, 1, 0x41, 0x9a};
  CHECK(y2w::IsAnnexB(p, sizeof(p)) && !y2w::HasIDR(p, sizeof(p)));
  const std::uint8_t no_start[] = {0x65, 0x88};
  const std::uint8_t empty_nal[] = {0, 0, 1, 0, 0, 1, 0x65};
  const std::uint8_t forbidden[] = {0, 0, 1, 0xe5, 0x88};
  const std::uint8_t no_slice[] = {0, 0, 1, 0x67, 0x42};
  const std::uint8_t avcc[] = {0, 0, 0, 5, 0x65, 0x88, 0x84, 0x00, 0x11};
  CHECK(!y2w::IsAnnexB(no_start, sizeof(no_start)));
  CHECK(!y2w::IsAnnexB(empty_nal, sizeof(empty_nal)));
  CHECK(!y2w::IsAnnexB(forbidden, sizeof(forbidden)));
  CHECK(!y2w::IsAnnexB(no_slice, sizeof(no_slice)));
  CHECK(!y2w::IsAnnexB(avcc, sizeof(avcc)));
  CHECK(!y2w::IsAnnexB(nullptr, 0));
}

void TestMessages() {
  std::vector<std::uint8_t> m;
  y2w::MsgFormat(m, 1920, 1080);
  const std::uint8_t fmt[] = {1, 0, 0, 0, 8, 0, 0, 0, 0x80, 7, 0, 0, 0x38, 4, 0, 0};
  CHECK(m.size() == sizeof(fmt) && std::memcmp(m.data(), fmt, sizeof(fmt)) == 0);
  m.clear();
  y2w::MsgMonitor(m, -256, 0, 1280, 1024);
  const std::uint8_t mon[] = {4, 0, 0, 0, 16, 0, 0, 0, 0x00, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0, 5, 0, 0, 0, 4, 0, 0};
  CHECK(m.size() == sizeof(mon) && std::memcmp(m.data(), mon, sizeof(mon)) == 0);
  m.clear();
  y2w::MsgState(m, true, 7, 100, -2);
  const std::uint8_t st[] = {3, 0, 0, 0, 16, 0, 0, 0, 1, 0, 0, 0, 7, 0, 0, 0, 100, 0, 0, 0, 0xfe, 0xff, 0xff, 0xff};
  CHECK(m.size() == sizeof(st) && std::memcmp(m.data(), st, sizeof(st)) == 0);
}

void TestPointerShapes() {
  const char* why = nullptr;
  y2w::Shape s;
  // colour: 2x1 BGRA, straight alpha -> premultiplied RGBA
  const std::uint8_t color[] = {0x10, 0x20, 0x30, 0xff, 0xff, 0xff, 0xff, 0x80};
  y2w::PointerShapeInfo ci{y2w::kPointerColor, 2, 1, 8, 1, 0};
  CHECK(y2w::ConvertPointerShape(ci, color, sizeof(color), s, &why));
  CHECK(s.width == 2 && s.height == 1 && s.hot_x == 1 && s.id != 0);
  CHECK(s.rgba[0] == 0x30 && s.rgba[1] == 0x20 && s.rgba[2] == 0x10 && s.rgba[3] == 0xff);
  CHECK(s.rgba[4] == 0x80 && s.rgba[7] == 0x80);
  // monochrome 8x1: AND row then XOR row
  const std::uint8_t mono[] = {0x0f, 0x33};  // pixels: and=0 for x<4, xor bits 0x33
  y2w::PointerShapeInfo mi{y2w::kPointerMonochrome, 8, 2, 1, 0, 0};
  CHECK(y2w::ConvertPointerShape(mi, mono, sizeof(mono), s, &why));
  CHECK(s.width == 8 && s.height == 1);
  CHECK(s.rgba[3] == 255 && s.rgba[0] == 0);                    // x=0: and 0, xor 0 -> black
  CHECK(s.rgba[2 * 4 + 3] == 255 && s.rgba[2 * 4] == 255);      // x=2: and 0, xor 1 -> white
  CHECK(s.rgba[4 * 4 + 3] == 0);                                 // x=4: and 1, xor 0 -> transparent
  CHECK(s.rgba[6 * 4 + 3] == 255 && s.rgba[6 * 4] == 0);        // x=6: and 1, xor 1 -> invert, drawn black
  // masked colour
  const std::uint8_t masked[] = {0, 0, 0xff, 0x00, 0, 0, 0, 0xff, 0x10, 0x10, 0x10, 0xff};
  y2w::PointerShapeInfo ki{y2w::kPointerMaskedColor, 3, 1, 12, 0, 0};
  CHECK(y2w::ConvertPointerShape(ki, masked, sizeof(masked), s, &why));
  CHECK(s.rgba[0] == 0xff && s.rgba[3] == 0xff);  // replaced: red
  CHECK(s.rgba[7] == 0);                          // XOR with black: transparent
  CHECK(s.rgba[11] == 0xff && s.rgba[8] == 0);    // XOR with a colour: black
  // large shapes are scaled down to 256
  std::vector<std::uint8_t> big(static_cast<std::size_t>(512) * 512 * 4, 0xff);
  y2w::PointerShapeInfo bi{y2w::kPointerColor, 512, 512, 2048, 300, 600};
  CHECK(y2w::ConvertPointerShape(bi, big.data(), big.size(), s, &why));
  CHECK(s.width == 256 && s.height == 256 && s.hot_x == 150 && s.hot_y == 256 && s.rgba.size() == 256u * 256 * 4);
  // invalid inputs
  CHECK(!y2w::ConvertPointerShape(ci, color, sizeof(color) - 1, s, &why));
  y2w::PointerShapeInfo bad = ci;
  bad.pitch = 7;
  CHECK(!y2w::ConvertPointerShape(bad, color, sizeof(color), s, &why));
  bad = ci;
  bad.type = 3;
  CHECK(!y2w::ConvertPointerShape(bad, color, sizeof(color), s, &why));
  bad = mi;
  bad.height = 3;
  CHECK(!y2w::ConvertPointerShape(bad, mono, sizeof(mono), s, &why));
  bad = ci;
  bad.width = 0;
  CHECK(!y2w::ConvertPointerShape(bad, color, sizeof(color), s, &why));
  bad = ci;
  bad.height = 0x40000000u;
  CHECK(!y2w::ConvertPointerShape(bad, color, sizeof(color), s, &why));
  CHECK(!y2w::ConvertPointerShape(ci, nullptr, 0, s, &why));
}

void TestTracker() {
  y2w::CursorTracker t;
  std::vector<std::uint8_t> out;
  t.SetState(true, 1, 1, out);  // no shape yet: invisible
  CHECK(out.size() == 24 && out[8] == 0);
  y2w::Shape s;
  s.width = s.height = 1;
  s.rgba = {1, 2, 3, 255};
  s.id = y2w::ShapeID(s);
  out.clear();
  t.SetShape(s, out);
  CHECK(out.size() == 8 + 12 + 4);
  out.clear();
  t.SetShape(s, out);  // already sent
  CHECK(out.empty());
  t.SetState(true, 5, 6, out);
  CHECK(out.size() == 24 && out[8] == 1);
  out.clear();
  t.SetState(true, 5, 6, out);  // unchanged
  CHECK(out.empty());
  t.Resend(out);
  CHECK(out.size() == 24 + 24);
  out.clear();
  t.Reset();
  t.SetShape(s, out);  // forgotten: sent again
  CHECK(out.size() == 24);
}

}  // namespace

int main() {
  TestCommands();
  TestTakeKeyframe();
  TestOptions();
  TestOutputSize();
  TestNv12();
  TestAU();
  TestMessages();
  TestPointerShapes();
  TestTracker();
  if (failures != 0) {
    std::fprintf(stderr, "%d check(s) failed\n", failures);
    return 1;
  }
  std::printf("all tests passed\n");
  return 0;
}

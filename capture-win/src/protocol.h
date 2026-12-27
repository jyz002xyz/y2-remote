// Portable parts of y2-wincap (D7, docs/HELPER-WINDOWS.md section 8): everything that handles data from another
// process or from the system before it is used, and everything that builds the output the helper parses.
// No Windows headers here, so the parts are unit-tested and fuzzed on every platform (and under AddressSanitizer).
//
// Output formats (shared with y2-capture on Linux; helper-windows/internal/video and internal/cursor parse them):
//   standard output: access units, each with a 16-byte header: "Y2AU", u32 length (BE), u64 PTS in microseconds (BE)
//   metadata pipe (--meta-handle): little-endian messages, header u32 type + u32 body length:
//     FORMAT (1): u32 width, u32 height                     (frame pixels; the coordinate system of positions)
//     SHAPE (2): u32 id, u16 w, u16 h, u16 hot x, u16 hot y, w*h*4 bytes of premultiplied RGBA
//     STATE (3): u32 visible, u32 shape id, i32 x, i32 y
//     MONITOR (4): i32 left, i32 top, u32 width, u32 height (virtual-desktop pixels of the captured output)
// Commands on standard input (one per line, exactly these words): keyframe, resend, refresh, stop.
#ifndef Y2W_PROTOCOL_H
#define Y2W_PROTOCOL_H

#include <atomic>
#include <cstddef>
#include <cstdint>
#include <string>
#include <string_view>
#include <vector>

namespace y2w {

// ---- commands ----

// Refresh: re-create the duplication, whose first frame is the whole current screen (after the display was woken
// up, the frame taken while it was coming on may be black and a still screen gives no new frame)
enum class Command { Keyframe, Resend, Refresh, Stop, Invalid };

// Longest accepted command line (without the newline). Longer lines are Invalid.
constexpr std::size_t kMaxCommandLine = 16;

// Parses one line (without its newline). Only the exact words are accepted (no spaces, no carriage return).
Command ParseCommand(std::string_view line);

// Splits the bytes read from standard input into commands. A line that is too long is reported as Invalid once and
// skipped up to its newline. The caller exits on Invalid (the helper never sends anything else).
class CommandReader {
 public:
  void Feed(const std::uint8_t* data, std::size_t len, std::vector<Command>& out);

 private:
  std::string line_;
  bool overflow_ = false;
};

// TakeKeyframe is asked right before a picture is encoded. It takes the keyframe request (key) and returns whether the
// picture may be encoded: not when a refresh is still to be done, because the picture is from before it. In this order:
// the helper asks for the refresh first, so whoever sees its keyframe request also sees the refresh. Re-creating the
// duplication asks for a keyframe again, so the request is not lost.
inline bool TakeKeyframe(std::atomic<bool>& keyframe, const std::atomic<bool>& refresh, bool& key) {
  key = keyframe.exchange(false);
  return !refresh.load();
}

// ---- options ----

struct Options {
  bool framed = false;
  std::uint64_t meta_handle = 0;  // inherited handle value of the metadata pipe (0: none)
  int fps = 30;                   // 1..60
  int bitrate_kbps = 4000;        // 100..50000
  int max_width = 0;              // 0 or 320..7680
  int output = -1;                // -1: primary (the output at the virtual-desktop origin), else 0..15
  int idr_ms = 1000;              // 100..10000
  bool follow_input_desktop = false;
  bool check_only = false;        // --check: probe the system and exit
};

// Parses the command line (argv[0] is the program). Unknown options, repeated options, missing values, values out of
// range and non-canonical numbers are errors (err gets a message without user data).
bool ParseOptions(int argc, const char* const* argv, Options& opt, std::string& err);

// Encoded size for a captured w x h: scaled down to max_width (if > 0 and smaller) keeping the aspect ratio, rounded
// down to even values (the same as video.OutputSize in helper-windows). Returns false for sizes below 2x2.
bool OutputSize(std::uint32_t w, std::uint32_t h, std::uint32_t max_width, std::uint32_t& ow, std::uint32_t& oh);

// ---- colour conversion ----

// Converts a BGRA image (w x h, src_pitch bytes per row) to NV12 of ow x oh (both even), scaling by nearest-neighbour
// sampling, with BT.709 limited-range coefficients (the encoder is told the same). dst_y has y_pitch bytes per row and
// oh rows; dst_uv has uv_pitch bytes per row and oh/2 rows. Returns false (and writes nothing) if a size or pitch is
// inconsistent or src_size / dst sizes are too small.
bool BgraToNv12(const std::uint8_t* src, std::size_t src_size, std::size_t src_pitch, std::uint32_t w, std::uint32_t h,
                std::uint8_t* dst_y, std::size_t y_size, std::size_t y_pitch, std::uint8_t* dst_uv, std::size_t uv_size,
                std::size_t uv_pitch, std::uint32_t ow, std::uint32_t oh);

// ---- output ----

constexpr std::size_t kAUHeader = 16;
constexpr std::size_t kMaxAU = 4u << 20;  // h264.MaxAU in helper-windows
constexpr std::uint64_t kPTSNone = UINT64_MAX;

// Writes the access unit header. Returns false (writes nothing) if len is 0 or above kMaxAU.
bool AUHeader(std::uint8_t out[kAUHeader], std::size_t len, std::uint64_t pts_us);

// Checks that an access unit from the encoder is Annex-B: starts with a start code, has no empty NAL unit and no
// NAL unit with forbidden_zero_bit, contains a slice, and is at most kMaxAU bytes.
bool IsAnnexB(const std::uint8_t* au, std::size_t len);

// Reports whether an access unit has an IDR slice (NAL type 5).
bool HasIDR(const std::uint8_t* au, std::size_t len);

constexpr std::uint32_t kMsgFormat = 1, kMsgShape = 2, kMsgState = 3, kMsgMonitor = 4;
constexpr std::uint32_t kMaxShape = 256;  // cursor.MaxShapeSize in helper-windows

// Builders of metadata messages (append to out).
void MsgFormat(std::vector<std::uint8_t>& out, std::uint32_t w, std::uint32_t h);
void MsgState(std::vector<std::uint8_t>& out, bool visible, std::uint32_t id, std::int32_t x, std::int32_t y);
void MsgMonitor(std::vector<std::uint8_t>& out, std::int32_t left, std::int32_t top, std::uint32_t w, std::uint32_t h);

struct Shape {
  std::uint32_t id = 0;
  std::uint32_t width = 0, height = 0;
  std::uint32_t hot_x = 0, hot_y = 0;
  std::vector<std::uint8_t> rgba;  // premultiplied, width*height*4
};
void MsgShape(std::vector<std::uint8_t>& out, const Shape& s);

// ---- pointer shapes (DXGI_OUTDUPL_POINTER_SHAPE_INFO and the buffer from GetFramePointerShape) ----

constexpr std::uint32_t kPointerMonochrome = 1, kPointerColor = 2, kPointerMaskedColor = 4;

struct PointerShapeInfo {
  std::uint32_t type = 0;
  std::uint32_t width = 0, height = 0;  // for monochrome, height covers the AND and XOR masks (twice the cursor)
  std::uint32_t pitch = 0;              // bytes per row
  std::int32_t hot_x = 0, hot_y = 0;
};

// Converts a pointer shape to premultiplied RGBA, scaled down by an integer factor if larger than kMaxShape, and
// computes its id. Everything is checked against buf_size; inconsistent data returns false and sets why (a static
// string). XOR (inverting) pixels cannot be represented and are drawn opaque black.
bool ConvertPointerShape(const PointerShapeInfo& info, const std::uint8_t* buf, std::size_t buf_size, Shape& out,
                         const char** why);

// Identifier of a shape: FNV-1a over its size, hotspot and pixels; never 0.
std::uint32_t ShapeID(const Shape& s);

// Tracks what was sent: shapes are sent once (the last kSentShapes ids are remembered), states when they change.
class CursorTracker {
 public:
  static constexpr std::size_t kSentShapes = 64;
  // Records a new shape; appends SHAPE if it was not sent before. Returns the id.
  std::uint32_t SetShape(const Shape& s, std::vector<std::uint8_t>& out);
  // Appends STATE if visibility or position changed. Without a shape the state is invisible.
  void SetState(bool visible, std::int32_t x, std::int32_t y, std::vector<std::uint8_t>& out);
  // Appends the current shape and state again (the resend command).
  void Resend(std::vector<std::uint8_t>& out);
  // Forgets the sent shapes (when the metadata pipe is new).
  void Reset();

 private:
  Shape current_;
  bool have_shape_ = false;
  bool visible_ = false;
  std::int32_t x_ = 0, y_ = 0;
  bool state_sent_ = false;
  std::uint32_t last_state_id_ = 0;
  std::vector<std::uint32_t> sent_;
  std::size_t next_ = 0;
};

}  // namespace y2w

#endif  // Y2W_PROTOCOL_H

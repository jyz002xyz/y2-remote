// y2-wincap: captures one monitor with DXGI Desktop Duplication, converts it to NV12 and encodes it with the Media
// Foundation H.264 encoder (baseline, low latency, no B-frames), started by helper-windows (D7,
// docs/HELPER-WINDOWS.md sections 3 and 8).
//
//   y2-wincap --framed --meta-handle <N> [--fps N] [--bitrate KBPS] [--max-width N] [--output primary|N] [--idr-ms N]
//             [--follow-input-desktop]
//   y2-wincap --check     probe the capture and the encoder and exit (0: usable)
//
// Standard output: access units with the Y2AU header (protocol.h). The metadata pipe (an inherited handle):
// FORMAT, MONITOR, SHAPE and STATE messages. Standard input: the commands keyframe, resend, refresh, stop; anything
// else ends the program (the helper never sends anything else). End of input ends the program. Standard error: logs,
// which never contain screen content.
//
// First version: frames are converted on the CPU (BgraToNv12) and encoded with a synchronous (software) encoder MFT,
// which also works in virtual machines without a GPU. TODO: the GPU path (ID3D11VideoProcessor and an asynchronous
// hardware MFT with a DXGI device manager).
// TODO: rotated outputs (DXGI_OUTDUPL_DESC.Rotation) are captured unrotated.

#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#ifndef NOMINMAX
#define NOMINMAX
#endif
#include <windows.h>

#include <objbase.h>
#include <oleauto.h>

#include <d3d11.h>
#include <dxgi1_2.h>
#include <mfapi.h>
#include <mferror.h>
#include <mfidl.h>
#include <mftransform.h>
#include <strmif.h>  // ICodecAPI
#include <wrl/client.h>

#include <initguid.h>  // instantiates the CODECAPI_* GUIDs of codecapi.h
#include <codecapi.h>

#include <atomic>
#include <chrono>
#include <cstdarg>
#include <cstdio>
#include <cstring>
#include <string>
#include <thread>
#include <vector>

#include "protocol.h"

using Microsoft::WRL::ComPtr;

namespace {

constexpr int kExitInit = 1;
constexpr int kExitBadCommand = 2;
constexpr int kExitAccessLost = 3;

void Log(const char* fmt, ...) {
  std::va_list ap;
  va_start(ap, fmt);
  std::fputs("y2-wincap: ", stderr);
  std::vfprintf(stderr, fmt, ap);
  std::fputc('\n', stderr);
  std::fflush(stderr);
  va_end(ap);
}

// WriteAll writes the whole buffer to h. Returns false if the reader is gone.
bool WriteAll(HANDLE h, const std::uint8_t* p, std::size_t n) {
  while (n > 0) {
    const DWORD chunk = static_cast<DWORD>(n > (1u << 20) ? (1u << 20) : n);
    DWORD done = 0;
    if (!WriteFile(h, p, chunk, &done, nullptr) || done == 0) return false;
    p += done;
    n -= done;
  }
  return true;
}

// Commands from the stdin thread to the capture loop.
std::atomic<bool> g_stop{false};
std::atomic<bool> g_keyframe{false};
std::atomic<bool> g_resend{false};
std::atomic<bool> g_refresh{false};
std::atomic<int> g_exit{0};

void StdinThread() {
  HANDLE in = GetStdHandle(STD_INPUT_HANDLE);
  y2w::CommandReader reader;
  std::vector<y2w::Command> cmds;
  std::uint8_t buf[256];
  for (;;) {
    DWORD n = 0;
    if (!ReadFile(in, buf, sizeof(buf), &n, nullptr) || n == 0) {
      Log("standard input closed (the helper is gone); exiting");
      g_stop = true;
      return;
    }
    cmds.clear();
    reader.Feed(buf, n, cmds);
    for (y2w::Command c : cmds) {
      switch (c) {
        case y2w::Command::Keyframe:
          g_keyframe = true;
          break;
        case y2w::Command::Resend:
          g_resend = true;
          break;
        case y2w::Command::Refresh:
          g_refresh = true;
          break;
        case y2w::Command::Stop:
          g_stop = true;
          return;
        case y2w::Command::Invalid:
          Log("invalid command on standard input; exiting");
          g_exit = kExitBadCommand;
          g_stop = true;
          return;
      }
    }
  }
}

// Attaches the calling thread to the input desktop (the secure helper captures the Winlogon desktop).
bool FollowInputDesktop() {
  HDESK desk = OpenInputDesktop(0, FALSE, GENERIC_ALL);
  if (desk == nullptr) {
    Log("OpenInputDesktop failed: %lu", GetLastError());
    return false;
  }
  if (!SetThreadDesktop(desk)) {
    Log("SetThreadDesktop failed: %lu", GetLastError());
    CloseDesktop(desk);
    return false;
  }
  // The previous thread desktop handle is left open: closing a desktop that another handle of this thread may still
  // reference is not worth the risk; the process is short-lived per capture.
  return true;
}

struct Capture {
  ComPtr<ID3D11Device> device;
  ComPtr<ID3D11DeviceContext> context;
  ComPtr<IDXGIOutputDuplication> dup;
  ComPtr<ID3D11Texture2D> staging;  // BGRA, CPU readable copy of the last frame
  DXGI_OUTPUT_DESC desc{};
  std::uint32_t width = 0, height = 0;
};

// Opens the duplication of the selected output (index, or -1 for the output at the virtual-desktop origin).
bool OpenCapture(int output, Capture& cap) {
  ComPtr<IDXGIFactory1> factory;
  if (FAILED(CreateDXGIFactory1(IID_PPV_ARGS(&factory)))) {
    Log("CreateDXGIFactory1 failed");
    return false;
  }
  int index = 0;
  for (UINT a = 0;; a++) {
    ComPtr<IDXGIAdapter1> adapter;
    if (factory->EnumAdapters1(a, &adapter) == DXGI_ERROR_NOT_FOUND) break;
    for (UINT o = 0;; o++) {
      ComPtr<IDXGIOutput> out;
      if (adapter->EnumOutputs(o, &out) == DXGI_ERROR_NOT_FOUND) break;
      DXGI_OUTPUT_DESC d{};
      if (FAILED(out->GetDesc(&d)) || !d.AttachedToDesktop) continue;
      const bool match = output < 0 ? (d.DesktopCoordinates.left == 0 && d.DesktopCoordinates.top == 0)
                                     : index == output;
      index++;
      if (!match) continue;
      ComPtr<IDXGIOutput1> out1;
      if (FAILED(out.As(&out1))) continue;
      const D3D_FEATURE_LEVEL levels[] = {D3D_FEATURE_LEVEL_11_0, D3D_FEATURE_LEVEL_10_1, D3D_FEATURE_LEVEL_10_0};
      HRESULT hr = D3D11CreateDevice(adapter.Get(), D3D_DRIVER_TYPE_UNKNOWN, nullptr, D3D11_CREATE_DEVICE_BGRA_SUPPORT,
                                     levels, static_cast<UINT>(ARRAYSIZE(levels)), D3D11_SDK_VERSION, &cap.device, nullptr, &cap.context);
      if (FAILED(hr)) {
        Log("D3D11CreateDevice failed: 0x%08lx", static_cast<unsigned long>(hr));
        return false;
      }
      hr = out1->DuplicateOutput(cap.device.Get(), &cap.dup);
      if (FAILED(hr)) {
        Log("DuplicateOutput failed: 0x%08lx", static_cast<unsigned long>(hr));
        return false;
      }
      DXGI_OUTDUPL_DESC dd{};
      cap.dup->GetDesc(&dd);
      if (dd.Rotation != DXGI_MODE_ROTATION_IDENTITY && dd.Rotation != DXGI_MODE_ROTATION_UNSPECIFIED) {
        Log("the output is rotated; it is captured unrotated");
      }
      cap.desc = d;
      cap.width = dd.ModeDesc.Width;
      cap.height = dd.ModeDesc.Height;
      D3D11_TEXTURE2D_DESC td{};
      td.Width = cap.width;
      td.Height = cap.height;
      td.MipLevels = 1;
      td.ArraySize = 1;
      td.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
      td.SampleDesc.Count = 1;
      td.Usage = D3D11_USAGE_STAGING;
      td.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
      hr = cap.device->CreateTexture2D(&td, nullptr, &cap.staging);
      if (FAILED(hr)) {
        Log("CreateTexture2D failed: 0x%08lx", static_cast<unsigned long>(hr));
        return false;
      }
      return true;
    }
  }
  Log("no matching output attached to the desktop");
  return false;
}

struct Encoder {
  ComPtr<IMFTransform> mft;
  ComPtr<ICodecAPI> codec;
  std::uint32_t width = 0, height = 0;
  bool provides_samples = false;
  DWORD out_size = 0;
};

void SetCodecValue(ICodecAPI* codec, const GUID& key, VARIANT v, const char* name) {
  if (codec == nullptr || FAILED(codec->SetValue(&key, &v))) Log("encoder does not take %s", name);
}

VARIANT U4(ULONG v) {
  VARIANT var;
  VariantInit(&var);
  var.vt = VT_UI4;
  var.ulVal = v;
  return var;
}

VARIANT Bool(bool b) {
  VARIANT var;
  VariantInit(&var);
  var.vt = VT_BOOL;
  var.boolVal = b ? VARIANT_TRUE : VARIANT_FALSE;
  return var;
}

bool OpenEncoder(const y2w::Options& opt, std::uint32_t w, std::uint32_t h, Encoder& enc) {
  MFT_REGISTER_TYPE_INFO in_type{MFMediaType_Video, MFVideoFormat_NV12};
  MFT_REGISTER_TYPE_INFO out_type{MFMediaType_Video, MFVideoFormat_H264};
  IMFActivate** acts = nullptr;
  UINT32 count = 0;
  HRESULT hr = MFTEnumEx(MFT_CATEGORY_VIDEO_ENCODER, MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_SORTANDFILTER, &in_type,
                         &out_type, &acts, &count);
  if (FAILED(hr) || count == 0) {
    Log("no synchronous H.264 encoder MFT found");
    return false;
  }
  hr = acts[0]->ActivateObject(IID_PPV_ARGS(&enc.mft));
  for (UINT32 i = 0; i < count; i++) acts[i]->Release();
  CoTaskMemFree(acts);
  if (FAILED(hr)) {
    Log("cannot activate the encoder: 0x%08lx", static_cast<unsigned long>(hr));
    return false;
  }
  enc.width = w;
  enc.height = h;
  enc.mft.As(&enc.codec);

  ComPtr<IMFMediaType> out;
  MFCreateMediaType(&out);
  out->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
  out->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_H264);
  out->SetUINT32(MF_MT_AVG_BITRATE, static_cast<UINT32>(opt.bitrate_kbps) * 1000u);
  MFSetAttributeSize(out.Get(), MF_MT_FRAME_SIZE, w, h);
  MFSetAttributeRatio(out.Get(), MF_MT_FRAME_RATE, static_cast<UINT32>(opt.fps), 1);
  MFSetAttributeRatio(out.Get(), MF_MT_PIXEL_ASPECT_RATIO, 1, 1);
  out->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
  out->SetUINT32(MF_MT_MPEG2_PROFILE, eAVEncH264VProfile_Base);
  hr = enc.mft->SetOutputType(0, out.Get(), 0);
  if (FAILED(hr)) {
    Log("encoder rejected the output type: 0x%08lx", static_cast<unsigned long>(hr));
    return false;
  }
  ComPtr<IMFMediaType> in;
  MFCreateMediaType(&in);
  in->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video);
  in->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_NV12);
  MFSetAttributeSize(in.Get(), MF_MT_FRAME_SIZE, w, h);
  MFSetAttributeRatio(in.Get(), MF_MT_FRAME_RATE, static_cast<UINT32>(opt.fps), 1);
  MFSetAttributeRatio(in.Get(), MF_MT_PIXEL_ASPECT_RATIO, 1, 1);
  in->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive);
  in->SetUINT32(MF_MT_YUV_MATRIX, MFVideoTransferMatrix_BT709);
  in->SetUINT32(MF_MT_VIDEO_NOMINAL_RANGE, MFNominalRange_16_235);
  hr = enc.mft->SetInputType(0, in.Get(), 0);
  if (FAILED(hr)) {
    Log("encoder rejected the input type: 0x%08lx", static_cast<unsigned long>(hr));
    return false;
  }
  SetCodecValue(enc.codec.Get(), CODECAPI_AVLowLatencyMode, Bool(true), "low latency mode");
  SetCodecValue(enc.codec.Get(), CODECAPI_AVEncCommonRateControlMode, U4(eAVEncCommonRateControlMode_CBR), "CBR");
  SetCodecValue(enc.codec.Get(), CODECAPI_AVEncMPVDefaultBPictureCount, U4(0), "no B-frames");
  SetCodecValue(enc.codec.Get(), CODECAPI_AVEncMPVGOPSize,
                U4(static_cast<ULONG>(opt.fps) * static_cast<ULONG>(opt.idr_ms) / 1000u), "GOP size");

  MFT_OUTPUT_STREAM_INFO info{};
  if (FAILED(enc.mft->GetOutputStreamInfo(0, &info))) return false;
  enc.provides_samples = (info.dwFlags & (MFT_OUTPUT_STREAM_PROVIDES_SAMPLES | MFT_OUTPUT_STREAM_CAN_PROVIDE_SAMPLES)) != 0;
  enc.out_size = info.cbSize > 0 ? info.cbSize : w * h * 2;
  enc.mft->ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0);
  enc.mft->ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0);
  return true;
}

// Drains the encoder and writes every access unit. Returns false if standard output is gone.
bool DrainEncoder(Encoder& enc, HANDLE out, int& bad_output) {
  for (;;) {
    MFT_OUTPUT_DATA_BUFFER db{};
    ComPtr<IMFSample> sample;
    if (!enc.provides_samples) {
      ComPtr<IMFMediaBuffer> buf;
      if (FAILED(MFCreateMemoryBuffer(enc.out_size, &buf)) || FAILED(MFCreateSample(&sample)) ||
          FAILED(sample->AddBuffer(buf.Get()))) {
        return true;
      }
      db.pSample = sample.Get();
    }
    DWORD status = 0;
    const HRESULT hr = enc.mft->ProcessOutput(0, 1, &db, &status);
    if (db.pEvents != nullptr) db.pEvents->Release();
    if (hr == MF_E_TRANSFORM_NEED_MORE_INPUT) return true;
    if (hr == MF_E_TRANSFORM_STREAM_CHANGE) {
      ComPtr<IMFMediaType> t;
      if (SUCCEEDED(enc.mft->GetOutputAvailableType(0, 0, &t))) enc.mft->SetOutputType(0, t.Get(), 0);
      continue;
    }
    if (FAILED(hr)) {
      Log("ProcessOutput failed: 0x%08lx", static_cast<unsigned long>(hr));
      return true;
    }
    ComPtr<IMFSample> got;
    if (enc.provides_samples) {
      got.Attach(db.pSample);  // the MFT allocated it; we release it
    } else {
      got = sample;
    }
    if (!got) continue;
    ComPtr<IMFMediaBuffer> cb;
    if (FAILED(got->ConvertToContiguousBuffer(&cb))) continue;
    BYTE* data = nullptr;
    DWORD len = 0;
    if (FAILED(cb->Lock(&data, nullptr, &len))) continue;
    LONGLONG t100 = 0;
    const std::uint64_t pts = SUCCEEDED(got->GetSampleTime(&t100)) && t100 >= 0
                                  ? static_cast<std::uint64_t>(t100) / 10u
                                  : y2w::kPTSNone;
    bool ok = true;
    if (y2w::IsAnnexB(data, len)) {
      std::uint8_t hdr[y2w::kAUHeader];
      if (y2w::AUHeader(hdr, len, pts)) {
        ok = WriteAll(out, hdr, sizeof(hdr)) && WriteAll(out, data, len);
      }
    } else if (++bad_output <= 3) {
      Log("encoder output is not Annex-B; dropped");
    }
    cb->Unlock();
    if (!ok) return false;
  }
}

// Encodes one NV12 frame.
bool EncodeFrame(Encoder& enc, const std::vector<std::uint8_t>& nv12, LONGLONG time100, LONGLONG dur100,
                 bool keyframe, HANDLE out, int& bad_output) {
  if (keyframe) SetCodecValue(enc.codec.Get(), CODECAPI_AVEncVideoForceKeyFrame, U4(1), "forced keyframes");
  ComPtr<IMFMediaBuffer> buf;
  ComPtr<IMFSample> sample;
  const DWORD size = static_cast<DWORD>(nv12.size());
  if (FAILED(MFCreateMemoryBuffer(size, &buf))) return true;
  BYTE* p = nullptr;
  if (FAILED(buf->Lock(&p, nullptr, nullptr))) return true;
  std::memcpy(p, nv12.data(), nv12.size());
  buf->Unlock();
  buf->SetCurrentLength(size);
  if (FAILED(MFCreateSample(&sample)) || FAILED(sample->AddBuffer(buf.Get()))) return true;
  sample->SetSampleTime(time100);
  sample->SetSampleDuration(dur100);
  HRESULT hr = enc.mft->ProcessInput(0, sample.Get(), 0);
  if (hr == MF_E_NOTACCEPTING) {
    if (!DrainEncoder(enc, out, bad_output)) return false;
    hr = enc.mft->ProcessInput(0, sample.Get(), 0);
  }
  if (FAILED(hr)) Log("ProcessInput failed: 0x%08lx", static_cast<unsigned long>(hr));
  return DrainEncoder(enc, out, bad_output);
}

// Metadata writer (cursor and monitor messages).
struct Meta {
  HANDLE h = nullptr;
  y2w::CursorTracker tracker;
  std::vector<std::uint8_t> buf;
  bool alive = true;
  std::int32_t hot_x = 0, hot_y = 0;
  bool flush() {
    if (alive && !buf.empty()) alive = WriteAll(h, buf.data(), buf.size());
    buf.clear();
    return alive;
  }
};

void SendGeometry(Meta& meta, const Capture& cap) {
  const RECT& r = cap.desc.DesktopCoordinates;
  y2w::MsgMonitor(meta.buf, r.left, r.top, static_cast<std::uint32_t>(r.right - r.left),
                  static_cast<std::uint32_t>(r.bottom - r.top));
  y2w::MsgFormat(meta.buf, cap.width, cap.height);
}

// Reads the pointer of an acquired frame into the metadata messages.
void UpdatePointer(Meta& meta, const Capture& cap, const DXGI_OUTDUPL_FRAME_INFO& fi, std::vector<std::uint8_t>& shape_buf) {
  if (fi.PointerShapeBufferSize > 0) {
    if (shape_buf.size() < fi.PointerShapeBufferSize) shape_buf.resize(fi.PointerShapeBufferSize);
    UINT need = 0;
    DXGI_OUTDUPL_POINTER_SHAPE_INFO si{};
    if (SUCCEEDED(cap.dup->GetFramePointerShape(static_cast<UINT>(shape_buf.size()), shape_buf.data(), &need, &si))) {
      y2w::PointerShapeInfo info;
      info.type = si.Type;
      info.width = si.Width;
      info.height = si.Height;
      info.pitch = si.Pitch;
      info.hot_x = si.HotSpot.x;
      info.hot_y = si.HotSpot.y;
      y2w::Shape s;
      const char* why = nullptr;
      if (y2w::ConvertPointerShape(info, shape_buf.data(), need, s, &why)) {
        meta.tracker.SetShape(s, meta.buf);
        meta.hot_x = si.HotSpot.x;
        meta.hot_y = si.HotSpot.y;
      } else {
        Log("pointer shape dropped: %s", why);
      }
    }
  }
  if (fi.LastMouseUpdateTime.QuadPart != 0) {
    // DXGI gives the top-left of the shape; the messages carry the hotspot position (as on Linux)
    meta.tracker.SetState(fi.PointerPosition.Visible != FALSE, fi.PointerPosition.Position.x + meta.hot_x,
                          fi.PointerPosition.Position.y + meta.hot_y, meta.buf);
  }
}

int Run(const y2w::Options& opt) {
  HANDLE out = GetStdHandle(STD_OUTPUT_HANDLE);
  Meta meta;
  meta.h = reinterpret_cast<HANDLE>(static_cast<std::uintptr_t>(opt.meta_handle));
  if (!opt.check_only && GetFileType(meta.h) != FILE_TYPE_PIPE) {
    Log("--meta-handle is not a pipe");
    return kExitInit;
  }
  if (opt.follow_input_desktop && !FollowInputDesktop()) return kExitInit;
  Capture cap;
  if (!OpenCapture(opt.output, cap)) return kExitInit;
  std::uint32_t ow = 0, oh = 0;
  if (!y2w::OutputSize(cap.width, cap.height, static_cast<std::uint32_t>(opt.max_width), ow, oh)) {
    Log("unusable output size");
    return kExitInit;
  }
  Encoder enc;
  if (!OpenEncoder(opt, ow, oh, enc)) return kExitInit;
  if (opt.check_only) {
    Log("capture and encoder are usable");
    return 0;
  }
  std::thread(StdinThread).detach();
  Log("capturing %ux%u, encoding %ux%u at %d fps", cap.width, cap.height, ow, oh, opt.fps);

  SendGeometry(meta, cap);
  meta.flush();
  std::vector<std::uint8_t> nv12(static_cast<std::size_t>(ow) * oh * 3 / 2);
  std::vector<std::uint8_t> shape_buf;
  bool have_frame = false;
  int bad_output = 0;
  int lost = 0;
  const auto interval = std::chrono::microseconds(1000000 / opt.fps);
  const auto start = std::chrono::steady_clock::now();
  auto next = start;
  auto last_idr = start;
  bool first = true;
  while (!g_stop) {
    const auto now = std::chrono::steady_clock::now();
    const auto wait = next > now ? std::chrono::duration_cast<std::chrono::milliseconds>(next - now).count() : 0;
    DXGI_OUTDUPL_FRAME_INFO fi{};
    ComPtr<IDXGIResource> res;
    HRESULT hr;
    if (g_refresh.exchange(false)) {
      // the refresh command: take the same path as a lost duplication (its first frame is the whole screen)
      Log("re-creating the duplication (refresh)");
      hr = DXGI_ERROR_ACCESS_LOST;
    } else {
      hr = cap.dup->AcquireNextFrame(static_cast<UINT>(wait), &fi, &res);
    }
    if (hr == DXGI_ERROR_ACCESS_LOST) {
      // desktop switch, mode change, a full-screen application or the refresh command: re-create the duplication
      bool reopened = false;
      while (!g_stop && !reopened) {
        if (++lost > 50) {
          Log("duplication lost repeatedly; exiting");
          return kExitAccessLost;
        }
        cap = Capture{};
        Sleep(100);
        if (opt.follow_input_desktop) FollowInputDesktop();
        reopened = OpenCapture(opt.output, cap);
      }
      if (!reopened) break;
      std::uint32_t nw = 0, nh = 0;
      if (!y2w::OutputSize(cap.width, cap.height, static_cast<std::uint32_t>(opt.max_width), nw, nh) || nw != ow ||
          nh != oh) {
        Log("the output size changed; exiting so that the helper restarts the capture");
        return kExitAccessLost;
      }
      meta.tracker.Reset();
      SendGeometry(meta, cap);
      if (!meta.flush()) break;
      have_frame = false;  // the last picture may show another desktop: nothing is encoded before the first new one
      g_keyframe = true;
      continue;
    }
    if (SUCCEEDED(hr)) {
      lost = 0;
      UpdatePointer(meta, cap, fi, shape_buf);
      if (fi.LastPresentTime.QuadPart != 0) {
        ComPtr<ID3D11Texture2D> tex;
        if (SUCCEEDED(res.As(&tex))) {
          cap.context->CopyResource(cap.staging.Get(), tex.Get());
          D3D11_MAPPED_SUBRESOURCE m{};
          if (SUCCEEDED(cap.context->Map(cap.staging.Get(), 0, D3D11_MAP_READ, 0, &m))) {
            const std::size_t src_size = static_cast<std::size_t>(m.RowPitch) * cap.height;
            std::uint8_t* y = nv12.data();
            std::uint8_t* uv = nv12.data() + static_cast<std::size_t>(ow) * oh;
            have_frame = y2w::BgraToNv12(static_cast<const std::uint8_t*>(m.pData), src_size, m.RowPitch, cap.width,
                                         cap.height, y, static_cast<std::size_t>(ow) * oh, ow, uv,
                                         static_cast<std::size_t>(ow) * oh / 2, ow, ow, oh) ||
                         have_frame;
            cap.context->Unmap(cap.staging.Get(), 0);
          }
        }
      }
      cap.dup->ReleaseFrame();
    } else if (hr != DXGI_ERROR_WAIT_TIMEOUT) {
      Log("AcquireNextFrame failed: 0x%08lx", static_cast<unsigned long>(hr));
      Sleep(10);
    }
    if (g_resend.exchange(false)) {
      SendGeometry(meta, cap);
      meta.tracker.Resend(meta.buf);
    }
    if (!meta.flush()) {
      Log("metadata pipe closed; exiting");
      break;
    }
    // Encode at the frame rate, repeating the last frame while the screen does not change
    const auto t = std::chrono::steady_clock::now();
    if (t < next || !have_frame) continue;
    bool key = false;
    if (!y2w::TakeKeyframe(g_keyframe, g_refresh, key)) continue;  // the refresh comes first
    next += interval;
    if (next < t) next = t + interval;
    key = key || first || t - last_idr >= std::chrono::milliseconds(opt.idr_ms);
    if (key) last_idr = t;
    first = false;
    const LONGLONG t100 = std::chrono::duration_cast<std::chrono::microseconds>(t - start).count() * 10;
    if (!EncodeFrame(enc, nv12, t100, static_cast<LONGLONG>(interval.count()) * 10, key, out, bad_output)) {
      Log("standard output closed; exiting");
      break;
    }
  }
  enc.mft->ProcessMessage(MFT_MESSAGE_NOTIFY_END_OF_STREAM, 0);
  return g_exit.load();
}

}  // namespace

int main(int argc, char** argv) {
  // Harden the process before anything else: no DLLs from the current directory or PATH
  SetDefaultDllDirectories(LOAD_LIBRARY_SEARCH_SYSTEM32);
  SetDllDirectoryW(L"");
  y2w::Options opt;
  std::string err;
  if (!y2w::ParseOptions(argc, argv, opt, err)) {
    Log("invalid arguments: %s", err.c_str());
    return kExitInit;
  }
  if (FAILED(CoInitializeEx(nullptr, COINIT_MULTITHREADED))) {
    Log("CoInitializeEx failed");
    return kExitInit;
  }
  if (FAILED(MFStartup(MF_VERSION, MFSTARTUP_NOSOCKET))) {
    Log("MFStartup failed");
    return kExitInit;
  }
  const int rc = Run(opt);
  MFShutdown();
  CoUninitialize();
  return rc;
}

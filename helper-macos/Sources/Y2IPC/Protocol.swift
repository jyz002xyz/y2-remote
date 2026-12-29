// Constants of IPC v1 (docs/IPC.md; the reference implementation is ipc/protocol.go). Values must stay identical to
// the Go package.

public enum IPC {
    public static let protocolVersion = 1

    // Limits
    public static let maxHelloPayload = 4 << 10
    public static let maxControlPayload = 16 << 10
    public static let maxTextBytes = 1024
    public static let maxKeyCodeLen = 32
    public static let maxCapabilities = 32
    public static let maxCapabilityLen = 32
    public static let maxEchoLen = 256
    public static let maxHostLayout = 64
    public static let maxHostLayoutFrom = 200
    public static let maxCursorSize = 256
    public static let maxCursorPNG = 32 << 10

    /// Writing one frame must complete within this time (seconds); otherwise the writer closes the connection.
    public static let writeTimeout = 2.0
    /// Handshake timeout (seconds).
    public static let handshakeTimeout = 3.0
}

public enum Role {
    public static let gateway = "gateway"
    public static let helper = "helper"
}

public enum Platform {
    public static let macOS = "macos"
    public static let windows = "windows"
    public static let linuxWayland = "linux-wayland"
    public static let linuxX11 = "linux-x11"
    public static let mock = "mock"
    public static let all: Set<String> = [macOS, windows, linuxWayland, linuxX11, mock]
}

public enum Capability {
    public static let windowCapture = "window_capture"
    public static let textInput = "text_input"
    public static let clipboard = "clipboard"
    public static let clipboardFiles = "clipboard_files"
    public static let inputEcho = "input_echo"
    public static let captureOnDemand = "capture_on_demand"
    public static let textMethodSelect = "text_method_select"
    public static let cursorMetadata = "cursor_metadata"
    public static let secureInput = "secure_input"
    public static let inputCounts = "input_counts"
    public static let secureDesktop = "secure_desktop"
    public static let captureRecreate = "capture_recreate"
    /// Declared by a gateway that understands CONTROL no_picture.
    public static let noPicture = "no_picture"
}

/// CONTROL kinds.
public enum ControlKind {
    public static let keyframeRequest = "keyframe_request"
    public static let setVideo = "set_video"
    public static let videoInfo = "video_info"
    public static let inputEcho = "input_echo"
    public static let releaseAll = "release_all"
    public static let captureStart = "capture_start"
    public static let captureStop = "capture_stop"
    public static let setTextMethod = "set_text_method"
    public static let textMethod = "text_method"
    public static let scrollPref = "scroll_pref"
    public static let setCursorMode = "set_cursor_mode"
    public static let cursorMode = "cursor_mode"
    public static let imeReverted = "ime_reverted"
    public static let inputScene = "input_scene"
    public static let secureInputRefused = "secure_input_refused"
    public static let hostLayout = "host_layout"
    public static let inputCountsRequest = "input_counts_request"
    public static let inputCounts = "input_counts"
    /// Where the following KEY messages come from (input_counts; KeySource).
    public static let keySource = "key_source"
    public static let desktop = "desktop"
    public static let captureClosed = "capture_closed"
    /// Why there is no picture although screen sharing was asked for (NoPicture).
    public static let noPicture = "no_picture"

    /// Kinds the helper may send.
    public static let fromHelper: Set<String> = [
        videoInfo, inputEcho, textMethod, scrollPref, cursorMode, imeReverted, inputScene, secureInputRefused,
        inputCounts, desktop, captureClosed, noPicture,
    ]
    /// Kinds the gateway may send.
    public static let fromGateway: Set<String> = [
        keyframeRequest, setVideo, releaseAll, captureStart, captureStop, setTextMethod, setCursorMode, hostLayout,
        inputCountsRequest, keySource,
    ]
}

/// Sources of CONTROL key_source.
public enum KeySource {
    /// A key pressed on the client's keyboard.
    public static let direct = "direct"
    /// A key made from the key-input field.
    public static let keyField = "keyfield"
}

public enum Scene {
    public static let normal = "normal"
    public static let locked = "locked"
    public static let password = "password"
    public static let unknown = "unknown"
    public static func isScene(_ s: String) -> Bool { s == normal || s == locked || s == password || s == unknown }
}

/// Reasons of CONTROL capture_closed.
public enum CaptureClosed {
    public static let external = "external"
    public static let repeated = "repeated"
}

/// Reasons of CONTROL no_picture.
public enum NoPicture {
    /// The system does not allow screen recording.
    public static let permission = "permission"
    public static let displayOff = "display_off"
    /// Capturing or encoding failed.
    public static let failed = "failed"
    public static func isReason(_ s: String) -> Bool { s == permission || s == displayOff || s == failed }
}

public enum HostLayout {
    public static let us = "us"
    public static let jp = "jp"
}

public enum CursorMode {
    public static let client = "client"
    public static let embedded = "embedded"
    public static func isMode(_ m: String) -> Bool { m == client || m == embedded }
}

public enum TextMethod {
    public static let ibus = "ibus"
    public static let clipboard = "clipboard"
    /// Unicode key events (macOS CGEventKeyboardSetUnicodeString); does not use the clipboard.
    public static let keyEvent = "keyevent"
    public static func isMethod(_ m: String) -> Bool { m == ibus || m == clipboard || m == keyEvent }
}

/// Pointer button bits (W3C PointerEvent.buttons).
public enum ButtonBits {
    public static let left: UInt8 = 1 << 0
    public static let right: UInt8 = 1 << 1
    public static let middle: UInt8 = 1 << 2
    public static let back: UInt8 = 1 << 3
    public static let forward: UInt8 = 1 << 4
    public static let mask: UInt8 = 0x1F
}

/// Modifier bits of KEY (informational).
public enum ModBits {
    public static let shift: UInt8 = 1 << 0
    public static let ctrl: UInt8 = 1 << 1
    public static let alt: UInt8 = 1 << 2
    public static let meta: UInt8 = 1 << 3
    public static let capsLock: UInt8 = 1 << 4
    public static let mask: UInt8 = 0x1F
}

/// Clipboard protocol constants (ipc/clip.go).
public enum Clip {
    public static let policy = "clip_policy"
    public static let offer = "clip_offer"
    public static let accept = "clip_accept"
    public static let reject = "clip_reject"
    public static let end = "clip_end"
    public static let done = "clip_done"
    public static let abort = "clip_abort"
    public static let available = "clip_available"
    public static let fetch = "clip_fetch"

    public static let text = "text"
    public static let image = "image"
    public static let file = "file"
    public static let kinds = [text, image, file]
    public static func isKind(_ k: String) -> Bool { kinds.contains(k) }

    public static let rejectReasons = ["disabled", "too_large", "busy", "locked", "no_space", "invalid", "empty", "secret"]
    public static let abortReasons = ["canceled", "timeout", "too_large", "locked", "disconnected", "error"]

    public static let maxID: UInt32 = (1 << 31) - 1
    public static let maxItems = 100
    public static let maxNameBytes = 255
    public static let maxChunk = 16 << 10
    public static let maxControl = 60 << 10
    public static let maxText: Int64 = 16 << 20
    public static let maxImage: Int64 = 256 << 20
    public static let maxFile: Int64 = 4 << 30
    public static let maxTotal: Int64 = 16 << 30
    public static let minRate: Int64 = 256 << 10
    public static let maxRate: Int64 = 100 << 20
    public static let dataHeaderSize = 4 + 2 + 8
}

/// Errors. For all of them the receiving side closes the connection.
public enum IPCError: Error, Equatable, CustomStringConvertible {
    case frameTooLarge(UInt32)
    case emptyFrame
    case unknownType(UInt8)
    case invalidPayload(String)
    case wrongDirection(String)
    case handshake(String)
    case peerUID(peer: UInt32, own: UInt32)
    case sequence(String)
    /// EOF in the middle of a frame.
    case truncated
    case io(String)

    public var description: String {
        switch self {
        case .frameTooLarge(let n): return "ipc: frame length exceeds the limit (\(n) bytes)"
        case .emptyFrame: return "ipc: frame length is 0"
        case .unknownType(let t): return "ipc: unknown message type (0x\(String(t, radix: 16)))"
        case .invalidPayload(let s): return "ipc: invalid payload: \(s)"
        case .wrongDirection(let s): return "ipc: message type not accepted in this direction: \(s)"
        case .handshake(let s): return "ipc: HELLO handshake failed: \(s)"
        case .peerUID(let p, let o): return "ipc: peer UID does not match (peer \(p), self \(o))"
        case .sequence(let s): return "ipc: input message sequence numbers are not contiguous (\(s))"
        case .truncated: return "ipc: connection closed in the middle of a frame"
        case .io(let s): return "ipc: \(s)"
        }
    }

    /// Reports whether this is an invalid-content error (ErrInvalidPayload in Go).
    public var isInvalidPayload: Bool {
        if case .invalidPayload = self { return true }
        return false
    }
}

func invalid(_ s: String) -> IPCError { .invalidPayload(s) }

/// [a-z0-9_]{1,max}
func isIdent(_ s: String, _ max: Int) -> Bool {
    let b = Array(s.utf8)
    guard !b.isEmpty, b.count <= max else { return false }
    for c in b {
        let ok = (c >= UInt8(ascii: "a") && c <= UInt8(ascii: "z")) || (c >= UInt8(ascii: "0") && c <= UInt8(ascii: "9"))
            || c == UInt8(ascii: "_")
        if !ok { return false }
    }
    return true
}

/// At most max bytes of printable ASCII.
func isPrintableASCII(_ s: String, _ max: Int) -> Bool {
    let b = Array(s.utf8)
    guard b.count <= max else { return false }
    return b.allSatisfy { $0 >= 0x20 && $0 <= 0x7E }
}

/// The format of a W3C KeyboardEvent.code: ^[A-Z][A-Za-z0-9]{0,31}$
public func isKeyCode(_ s: String) -> Bool {
    let b = Array(s.utf8)
    guard !b.isEmpty, b.count <= IPC.maxKeyCodeLen, b[0] >= UInt8(ascii: "A"), b[0] <= UInt8(ascii: "Z") else {
        return false
    }
    for c in b {
        let ok = (c >= UInt8(ascii: "A") && c <= UInt8(ascii: "Z")) || (c >= UInt8(ascii: "a") && c <= UInt8(ascii: "z"))
            || (c >= UInt8(ascii: "0") && c <= UInt8(ascii: "9"))
        if !ok { return false }
    }
    return true
}

// IPC v1 messages: layouts, validation and payload encoding (docs/IPC.md section 4). The reference implementation is
// ipc/message.go, ipc/cursor.go and ipc/clip.go; every check here mirrors a check there, in the same order where the
// order matters.

// MARK: - Big-endian helpers

@inline(__always) func be16(_ b: [UInt8], _ o: Int) -> UInt16 { (UInt16(b[o]) << 8) | UInt16(b[o + 1]) }
@inline(__always) func be32(_ b: [UInt8], _ o: Int) -> UInt32 {
    (UInt32(b[o]) << 24) | (UInt32(b[o + 1]) << 16) | (UInt32(b[o + 2]) << 8) | UInt32(b[o + 3])
}
@inline(__always) func be64(_ b: [UInt8], _ o: Int) -> UInt64 { (UInt64(be32(b, o)) << 32) | UInt64(be32(b, o + 4)) }
@inline(__always) func beFloat(_ b: [UInt8], _ o: Int) -> Float { Float(bitPattern: be32(b, o)) }

@inline(__always) func put16(_ out: inout [UInt8], _ v: UInt16) {
    out.append(UInt8(truncatingIfNeeded: v >> 8))
    out.append(UInt8(truncatingIfNeeded: v))
}
@inline(__always) func put32(_ out: inout [UInt8], _ v: UInt32) {
    out.append(UInt8(truncatingIfNeeded: v >> 24))
    out.append(UInt8(truncatingIfNeeded: v >> 16))
    out.append(UInt8(truncatingIfNeeded: v >> 8))
    out.append(UInt8(truncatingIfNeeded: v))
}
@inline(__always) func put64(_ out: inout [UInt8], _ v: UInt64) {
    put32(&out, UInt32(truncatingIfNeeded: v >> 32))
    put32(&out, UInt32(truncatingIfNeeded: v))
}
@inline(__always) func putFloat(_ out: inout [UInt8], _ f: Float) { put32(&out, f.bitPattern) }

/// 0..1 and not NaN.
func unitFloat(_ f: Float) -> Bool { !f.isNaN && f >= 0 && f <= 1 }

/// Above 0, at most 1 and not NaN.
func dispFloat(_ f: Float) -> Bool { !f.isNaN && f > 0 && f <= 1 }

func parseJSON(_ p: [UInt8]) throws -> JSONValue {
    do {
        return try StrictJSON.parse(p)
    } catch let e as JSONError {
        throw invalid("cannot parse JSON: \(e.message)")
    }
}

func readerFor(_ v: JSONValue, _ allowed: Set<String>) throws -> JSONObjectReader {
    do {
        return try JSONObjectReader(v, allowed: allowed)
    } catch let e as JSONError {
        throw invalid("cannot parse JSON: \(e.message)")
    }
}

/// Runs a JSON field read and turns JSONError into an invalid-payload error.
func field<T>(_ f: () throws -> T) throws -> T {
    do {
        return try f()
    } catch let e as JSONError {
        throw invalid("cannot parse JSON: \(e.message)")
    }
}

// MARK: - HELLO

public struct Hello: Equatable {
    public var version: Int
    public var role: String
    public var platform: String
    public var capabilities: [String]
    /// The host's keyboard layout found by the helper ("us", "jp", or empty if unknown). Helper only.
    public var hostLayout: String
    /// Where hostLayout was found, for logs. Helper only.
    public var hostLayoutFrom: String

    public init(version: Int = IPC.protocolVersion, role: String, platform: String = "", capabilities: [String] = [],
                hostLayout: String = "", hostLayoutFrom: String = "") {
        self.version = version
        self.role = role
        self.platform = platform
        self.capabilities = capabilities
        self.hostLayout = hostLayout
        self.hostLayoutFrom = hostLayoutFrom
    }

    public func has(_ capability: String) -> Bool { capabilities.contains(capability) }

    public func validate() throws {
        switch role {
        case Role.gateway:
            if platform != "" { throw invalid("gateway HELLO must not specify platform") }
        case Role.helper:
            if !Platform.all.contains(platform) { throw invalid("unknown platform \"\(platform)\"") }
        default:
            throw invalid("unknown role \"\(role)\"")
        }
        if capabilities.count > IPC.maxCapabilities { throw invalid("too many capabilities (\(capabilities.count))") }
        for c in capabilities where !isIdent(c, IPC.maxCapabilityLen) {
            throw invalid("invalid capability format \"\(c)\"")
        }
        if role == Role.gateway && (hostLayout != "" || hostLayoutFrom != "") {
            throw invalid("gateway HELLO must not specify host_layout")
        }
        if !isPrintableASCII(hostLayout, IPC.maxHostLayout) || !isPrintableASCII(hostLayoutFrom, IPC.maxHostLayoutFrom) {
            throw invalid("invalid host_layout or host_layout_from")
        }
    }

    func payload() throws -> [UInt8] {
        var w = JSONObjectWriter()
        w.int("version", Int64(version))
        w.string("role", role)
        w.string("platform", platform)
        w.strings("capabilities", capabilities)
        if hostLayout != "" { w.string("host_layout", hostLayout) }
        if hostLayoutFrom != "" { w.string("host_layout_from", hostLayoutFrom) }
        let b = w.finish()
        if b.count > IPC.maxHelloPayload { throw invalid("JSON is too large (\(b.count) bytes)") }
        return b
    }

    static func decode(_ p: [UInt8]) throws -> Hello {
        if p.count > IPC.maxHelloPayload { throw invalid("HELLO is too large (\(p.count) bytes)") }
        let r = try readerFor(try parseJSON(p),
                              ["version", "role", "platform", "capabilities", "host_layout", "host_layout_from"])
        guard let version = try field({ try r.int("version") }) else { throw invalid("HELLO has no version") }
        let h = Hello(version: version, role: try field { try r.string("role") } ?? "",
                      platform: try field { try r.string("platform") } ?? "",
                      capabilities: try field { try r.stringArray("capabilities") } ?? [],
                      hostLayout: try field { try r.string("host_layout") } ?? "",
                      hostLayoutFrom: try field { try r.string("host_layout_from") } ?? "")
        try h.validate()
        return h
    }
}

// MARK: - VIDEO_FRAME

public struct VideoFrame: Equatable {
    public var ptsMicros: UInt64
    public var keyframe: Bool
    /// One H.264 Annex-B access unit.
    public var data: [UInt8]

    public init(ptsMicros: UInt64, keyframe: Bool, data: [UInt8]) {
        self.ptsMicros = ptsMicros
        self.keyframe = keyframe
        self.data = data
    }

    public func validate() throws {
        if !hasStartCode(data) { throw invalid("VIDEO_FRAME data does not start with an Annex-B start code") }
        if 9 + data.count + 1 > Int(maxFrameLength) { throw invalid("VIDEO_FRAME is too large") }
    }

    func payload() -> [UInt8] {
        var out: [UInt8] = []
        out.reserveCapacity(9 + data.count)
        put64(&out, ptsMicros)
        out.append(keyframe ? 1 : 0)
        out.append(contentsOf: data)
        return out
    }

    static func decode(_ p: [UInt8]) throws -> VideoFrame {
        if p.count < 9 { throw invalid("VIDEO_FRAME is too short (\(p.count) bytes)") }
        let f = p[8]
        if f & ~UInt8(1) != 0 { throw invalid("VIDEO_FRAME has undefined flags set") }
        let v = VideoFrame(ptsMicros: be64(p, 0), keyframe: f & 1 != 0, data: Array(p[9...]))
        try v.validate()
        return v
    }
}

public func hasStartCode(_ b: [UInt8]) -> Bool {
    (b.count >= 3 && b[0] == 0 && b[1] == 0 && b[2] == 1) || (b.count >= 4 && b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 1)
}

// MARK: - MOTION

public struct Motion: Equatable {
    public var x: Float
    public var y: Float

    public init(x: Float, y: Float) {
        self.x = x
        self.y = y
    }

    public func validate() throws {
        if !unitFloat(x) || !unitFloat(y) { throw invalid("MOTION coordinates are outside 0..1") }
    }

    func payload() -> [UInt8] {
        var out: [UInt8] = []
        putFloat(&out, x)
        putFloat(&out, y)
        return out
    }

    static func decode(_ p: [UInt8]) throws -> Motion {
        if p.count != 8 { throw invalid("invalid MOTION length (\(p.count) bytes)") }
        let m = Motion(x: beFloat(p, 0), y: beFloat(p, 4))
        try m.validate()
        return m
    }
}

// MARK: - BUTTON

public struct Button: Equatable {
    public var seq: UInt64
    public var x: Float
    public var y: Float
    /// The full set of buttons held after the change (ButtonBits).
    public var buttons: UInt8

    public init(seq: UInt64 = 0, x: Float, y: Float, buttons: UInt8) {
        self.seq = seq
        self.x = x
        self.y = y
        self.buttons = buttons
    }

    public func validate() throws {
        if seq == 0 { throw invalid("sequence number 0 is not allowed") }
        if !unitFloat(x) || !unitFloat(y) { throw invalid("BUTTON coordinates are outside 0..1") }
        if buttons & ~ButtonBits.mask != 0 { throw invalid("undefined BUTTON bits") }
    }

    func payload() -> [UInt8] {
        var out: [UInt8] = []
        put64(&out, seq)
        putFloat(&out, x)
        putFloat(&out, y)
        out.append(buttons)
        return out
    }

    static func decode(_ p: [UInt8]) throws -> Button {
        if p.count != 17 { throw invalid("invalid BUTTON length (\(p.count) bytes)") }
        let b = Button(seq: be64(p, 0), x: beFloat(p, 8), y: beFloat(p, 12), buttons: p[16])
        try b.validate()
        return b
    }
}

// MARK: - WHEEL

public struct Wheel: Equatable {
    public var seq: UInt64
    public var x: Float
    public var y: Float
    /// 1 notch = 120; positive is right / down.
    public var dx: Int16
    public var dy: Int16

    public init(seq: UInt64 = 0, x: Float, y: Float, dx: Int16, dy: Int16) {
        self.seq = seq
        self.x = x
        self.y = y
        self.dx = dx
        self.dy = dy
    }

    public func validate() throws {
        if seq == 0 { throw invalid("sequence number 0 is not allowed") }
        if !unitFloat(x) || !unitFloat(y) { throw invalid("WHEEL coordinates are outside 0..1") }
        if dx == 0 && dy == 0 { throw invalid("WHEEL amount is 0") }
    }

    func payload() -> [UInt8] {
        var out: [UInt8] = []
        put64(&out, seq)
        putFloat(&out, x)
        putFloat(&out, y)
        put16(&out, UInt16(bitPattern: dx))
        put16(&out, UInt16(bitPattern: dy))
        return out
    }

    static func decode(_ p: [UInt8]) throws -> Wheel {
        if p.count != 20 { throw invalid("invalid WHEEL length (\(p.count) bytes)") }
        let w = Wheel(seq: be64(p, 0), x: beFloat(p, 8), y: beFloat(p, 12),
                      dx: Int16(bitPattern: be16(p, 16)), dy: Int16(bitPattern: be16(p, 18)))
        try w.validate()
        return w
    }
}

// MARK: - KEY

public struct Key: Equatable {
    public var seq: UInt64
    /// W3C KeyboardEvent.code
    public var code: String
    public var down: Bool
    public var mods: UInt8

    public init(seq: UInt64 = 0, code: String, down: Bool, mods: UInt8 = 0) {
        self.seq = seq
        self.code = code
        self.down = down
        self.mods = mods
    }

    public func validate() throws {
        if seq == 0 { throw invalid("sequence number 0 is not allowed") }
        if !isKeyCode(code) { throw invalid("invalid KEY code") }
        if mods & ~ModBits.mask != 0 { throw invalid("undefined KEY modifier bits") }
    }

    func payload() -> [UInt8] {
        var out: [UInt8] = []
        put64(&out, seq)
        let c = Array(code.utf8)
        out.append(down ? 1 : 0)
        out.append(mods)
        out.append(UInt8(truncatingIfNeeded: c.count))
        out.append(contentsOf: c)
        return out
    }

    static func decode(_ p: [UInt8]) throws -> Key {
        if p.count < 11 { throw invalid("invalid KEY length (\(p.count) bytes)") }
        if p.count != 11 + Int(p[10]) { throw invalid("invalid KEY length (\(p.count) bytes)") }
        if p[8] & ~UInt8(1) != 0 { throw invalid("undefined KEY flags") }
        let codeBytes = Array(p[11...])
        // isKeyCode accepts ASCII only, so decoding as UTF-8 cannot change what is checked
        let k = Key(seq: be64(p, 0), code: String(decoding: codeBytes, as: UTF8.self), down: p[8] & 1 != 0, mods: p[9])
        if !codeBytes.allSatisfy({ $0 < 0x80 }) { throw invalid("invalid KEY code") }
        try k.validate()
        return k
    }
}

// MARK: - TEXT

/// Committed text (TEXT). The content is never logged.
public struct TextInput: Equatable {
    public var seq: UInt64
    public var text: String

    public init(seq: UInt64 = 0, text: String) {
        self.seq = seq
        self.text = text
    }

    public func validate() throws {
        if seq == 0 { throw invalid("sequence number 0 is not allowed") }
        let n = text.utf8.count
        if n == 0 || n > IPC.maxTextBytes { throw invalid("invalid TEXT length (\(n) bytes)") }
        for r in text.unicodeScalars {
            let v = r.value
            // Control characters other than newline and tab are rejected (control keys are sent as KEY)
            if (v < 0x20 && v != 0x0A && v != 0x09) || v == 0x7F || (v >= 0x80 && v < 0xA0) {
                throw invalid("TEXT contains a control character")
            }
        }
    }

    func payload() -> [UInt8] {
        var out: [UInt8] = []
        put64(&out, seq)
        out.append(contentsOf: Array(text.utf8))
        return out
    }

    static func decode(_ p: [UInt8]) throws -> TextInput {
        if p.count < 8 { throw invalid("invalid TEXT length (\(p.count) bytes)") }
        let body = Array(p[8...])
        if !isValidUTF8(body) { throw invalid("TEXT is not valid UTF-8") }
        let t = TextInput(seq: be64(p, 0), text: String(decoding: body, as: UTF8.self))
        try t.validate()
        return t
    }
}

// MARK: - CONTROL

/// Counts of input injected by the helper (CONTROL input_counts). No content, no times, no key identities; input in
/// secure scenes is counted only as secureInputSends.
public struct InputCounts: Equatable {
    public var keys: UInt64 = 0
    public var textIBus: UInt64 = 0
    public var textIBusChars: UInt64 = 0
    public var textClipboard: UInt64 = 0
    public var textClipboardChars: UInt64 = 0
    public var secureInputSends: UInt64 = 0
    /// Committed text sent with the keyevent method (omitted from JSON when zero, like Go's omitempty).
    public var textKeyEvent: UInt64 = 0
    public var textKeyEventChars: UInt64 = 0

    public init(keys: UInt64 = 0, textIBus: UInt64 = 0, textIBusChars: UInt64 = 0, textClipboard: UInt64 = 0,
                textClipboardChars: UInt64 = 0, secureInputSends: UInt64 = 0, textKeyEvent: UInt64 = 0,
                textKeyEventChars: UInt64 = 0) {
        self.keys = keys
        self.textIBus = textIBus
        self.textIBusChars = textIBusChars
        self.textClipboard = textClipboard
        self.textClipboardChars = textClipboardChars
        self.secureInputSends = secureInputSends
        self.textKeyEvent = textKeyEvent
        self.textKeyEventChars = textKeyEventChars
    }

    func json() -> [UInt8] {
        var w = JSONObjectWriter()
        w.uint("keys", keys)
        w.uint("text_ibus", textIBus)
        w.uint("text_ibus_chars", textIBusChars)
        w.uint("text_clipboard", textClipboard)
        w.uint("text_clipboard_chars", textClipboardChars)
        w.uint("secure_input_sends", secureInputSends)
        if textKeyEvent != 0 { w.uint("text_keyevent", textKeyEvent) }
        if textKeyEventChars != 0 { w.uint("text_keyevent_chars", textKeyEventChars) }
        return w.finish()
    }

    static func decode(_ v: JSONValue) throws -> InputCounts {
        let r = try readerFor(v, ["keys", "text_ibus", "text_ibus_chars", "text_clipboard", "text_clipboard_chars",
                                  "secure_input_sends", "text_keyevent", "text_keyevent_chars"])
        return try field {
            InputCounts(keys: try r.uint64("keys") ?? 0, textIBus: try r.uint64("text_ibus") ?? 0,
                        textIBusChars: try r.uint64("text_ibus_chars") ?? 0,
                        textClipboard: try r.uint64("text_clipboard") ?? 0,
                        textClipboardChars: try r.uint64("text_clipboard_chars") ?? 0,
                        secureInputSends: try r.uint64("secure_input_sends") ?? 0,
                        textKeyEvent: try r.uint64("text_keyevent") ?? 0,
                        textKeyEventChars: try r.uint64("text_keyevent_chars") ?? 0)
        }
    }
}

/// A control message (JSON). The fields used depend on kind (ControlKind).
public struct Control: Equatable {
    public var kind: String
    public var width: Int
    public var height: Int
    public var fps: Int
    public var text: String
    public var encoder: String
    public var method: String
    public var methods: [String]?
    public var natural: Bool?
    public var mode: String
    public var modes: [String]?
    public var scene: String
    public var layout: String
    public var counts: InputCounts?
    public var active: Bool?
    public var reason: String
    public var source: String

    public init(kind: String, width: Int = 0, height: Int = 0, fps: Int = 0, text: String = "", encoder: String = "",
                method: String = "", methods: [String]? = nil, natural: Bool? = nil, mode: String = "",
                modes: [String]? = nil, scene: String = "", layout: String = "", counts: InputCounts? = nil,
                active: Bool? = nil, reason: String = "", source: String = "") {
        self.kind = kind
        self.width = width
        self.height = height
        self.fps = fps
        self.text = text
        self.encoder = encoder
        self.method = method
        self.methods = methods
        self.natural = natural
        self.mode = mode
        self.modes = modes
        self.scene = scene
        self.layout = layout
        self.counts = counts
        self.active = active
        self.reason = reason
        self.source = source
    }

    private var hasVideoOrText: Bool { width != 0 || height != 0 || fps != 0 || text != "" || encoder != "" }

    public func validate() throws {
        if (kind == ControlKind.inputScene) != (scene != "") || (kind == ControlKind.hostLayout) != (layout != "")
            || (kind == ControlKind.inputCounts) != (counts != nil) || (kind == ControlKind.desktop) != (active != nil)
            || (kind == ControlKind.captureClosed || kind == ControlKind.noPicture) != (reason != "")
            || (kind == ControlKind.keySource) != (source != "") {
            throw invalid("scene / layout / counts / active / reason / source are required for their kind and allowed only there (\(kind))")
        }
        switch kind {
        case ControlKind.inputScene, ControlKind.hostLayout, ControlKind.inputCounts, ControlKind.secureInputRefused,
             ControlKind.inputCountsRequest, ControlKind.desktop, ControlKind.captureClosed, ControlKind.keySource,
             ControlKind.noPicture:
            if hasVideoOrText || natural != nil || method != "" || methods != nil || mode != "" || modes != nil {
                throw invalid("\(kind) has extra fields")
            }
            if kind == ControlKind.inputScene && !Scene.isScene(scene) { throw invalid("invalid input_scene scene") }
            if kind == ControlKind.hostLayout && layout != HostLayout.us && layout != HostLayout.jp {
                throw invalid("invalid host_layout layout")
            }
            if kind == ControlKind.captureClosed && reason != CaptureClosed.external
                && reason != CaptureClosed.repeated {
                throw invalid("invalid capture_closed reason")
            }
            if kind == ControlKind.noPicture && !NoPicture.isReason(reason) {
                throw invalid("invalid no_picture reason")
            }
            if kind == ControlKind.keySource && source != KeySource.direct && source != KeySource.keyField {
                throw invalid("invalid key_source source")
            }
            return
        default:
            break
        }
        if (kind == ControlKind.scrollPref) != (natural != nil) {
            throw invalid("natural is required for scroll_pref and allowed only there (\(kind))")
        }
        if kind != ControlKind.setTextMethod && kind != ControlKind.textMethod && (method != "" || methods != nil) {
            throw invalid("\(kind) must not specify method / methods")
        }
        if kind != ControlKind.setCursorMode && kind != ControlKind.cursorMode && (mode != "" || modes != nil) {
            throw invalid("\(kind) must not specify mode / modes")
        }
        switch kind {
        case ControlKind.setCursorMode, ControlKind.cursorMode:
            if hasVideoOrText { throw invalid("\(kind) has extra fields") }
            try validateChoice(kind, mode, modes, withList: kind == ControlKind.cursorMode, maxList: 2,
                               known: CursorMode.isMode)
        case ControlKind.setTextMethod, ControlKind.textMethod:
            if hasVideoOrText { throw invalid("\(kind) has extra fields") }
            try validateChoice(kind, method, methods, withList: kind == ControlKind.textMethod, maxList: 3,
                               known: TextMethod.isMethod)
        case ControlKind.keyframeRequest, ControlKind.releaseAll, ControlKind.captureStart, ControlKind.captureStop,
             ControlKind.scrollPref, ControlKind.imeReverted:
            if hasVideoOrText { throw invalid("\(kind) has extra fields") }
        case ControlKind.setVideo, ControlKind.videoInfo:
            if text != "" { throw invalid("\(kind) must not specify text") }
            if encoder != "" && (kind != ControlKind.videoInfo || !isIdent(encoder, 32)) {
                throw invalid("invalid \(kind) encoder")
            }
            if width < 160 || width > 7680 || width % 2 != 0 || height < 120 || height > 4320 || height % 2 != 0 {
                throw invalid("invalid \(kind) resolution (\(width)x\(height))")
            }
            if fps < 1 || fps > 120 { throw invalid("invalid \(kind) fps (\(fps))") }
        case ControlKind.inputEcho:
            if width != 0 || height != 0 || fps != 0 || encoder != "" { throw invalid("input_echo has extra fields") }
            if text.isEmpty || text.utf8.count > IPC.maxEchoLen { throw invalid("invalid input_echo text") }
        default:
            throw invalid("unknown CONTROL kind \"\(kind)\"")
        }
    }

    func payload() throws -> [UInt8] {
        var w = JSONObjectWriter()
        w.string("type", kind)
        if width != 0 { w.int("width", Int64(width)) }
        if height != 0 { w.int("height", Int64(height)) }
        if fps != 0 { w.int("fps", Int64(fps)) }
        if text != "" { w.string("text", text) }
        if encoder != "" { w.string("encoder", encoder) }
        if method != "" { w.string("method", method) }
        if let m = methods, !m.isEmpty { w.strings("methods", m) }
        if let n = natural { w.bool("natural", n) }
        if mode != "" { w.string("mode", mode) }
        if let m = modes, !m.isEmpty { w.strings("modes", m) }
        if scene != "" { w.string("scene", scene) }
        if layout != "" { w.string("layout", layout) }
        if let c = counts { w.raw("counts", c.json()) }
        if let a = active { w.bool("active", a) }
        if reason != "" { w.string("reason", reason) }
        if source != "" { w.string("source", source) }
        let b = w.finish()
        if b.count > IPC.maxControlPayload { throw invalid("JSON is too large (\(b.count) bytes)") }
        return b
    }

    static func decode(_ p: [UInt8]) throws -> Control {
        if p.count > IPC.maxControlPayload { throw invalid("CONTROL is too large (\(p.count) bytes)") }
        let r = try readerFor(try parseJSON(p), [
            "type", "width", "height", "fps", "text", "encoder", "method", "methods", "natural", "mode", "modes",
            "scene", "layout", "counts", "active", "reason", "source",
        ])
        var c = try field {
            Control(kind: try r.string("type") ?? "", width: try r.int("width") ?? 0, height: try r.int("height") ?? 0,
                    fps: try r.int("fps") ?? 0, text: try r.string("text") ?? "",
                    encoder: try r.string("encoder") ?? "", method: try r.string("method") ?? "",
                    methods: try r.stringArray("methods"), natural: try r.bool("natural"),
                    mode: try r.string("mode") ?? "", modes: try r.stringArray("modes"),
                    scene: try r.string("scene") ?? "", layout: try r.string("layout") ?? "",
                    active: try r.bool("active"), reason: try r.string("reason") ?? "",
                    source: try r.string("source") ?? "")
        }
        if let cv = r.object("counts") {
            c.counts = try InputCounts.decode(cv)
        }
        try c.validate()
        return c
    }
}

/// Validates a pair of "requested / current value (v)" and "list of available values (list)". If withList is false
/// (the requesting side), list must not be given. If true, list has 1 to maxList entries without duplicates and
/// contains v.
func validateChoice(_ kind: String, _ v: String, _ list: [String]?, withList: Bool, maxList: Int,
                    known: (String) -> Bool) throws {
    if !known(v) { throw invalid("invalid \(kind) value") }
    if !withList {
        if list != nil { throw invalid("\(kind) must not specify a list") }
        return
    }
    guard let l = list, !l.isEmpty, l.count <= maxList else { throw invalid("invalid \(kind) list") }
    var seen = Set<String>()
    for m in l {
        if !known(m) || seen.contains(m) { throw invalid("invalid \(kind) list") }
        seen.insert(m)
    }
    if !seen.contains(v) { throw invalid("\(kind) value is not in the list") }
}

// MARK: - CURSOR_SHAPE / CURSOR_STATE

let pngSignature: [UInt8] = [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]

/// Reads only the PNG signature and the IHDR chunk header and returns the width and height.
public func pngSize(_ b: [UInt8]) -> (width: UInt32, height: UInt32)? {
    guard b.count >= 24, Array(b[0..<8]) == pngSignature, be32(b, 8) == 13,
          b[12] == 0x49, b[13] == 0x48, b[14] == 0x44, b[15] == 0x52 else { return nil }
    return (be32(b, 16), be32(b, 20))
}

public struct CursorShape: Equatable {
    public var id: UInt32
    public var width: UInt16
    public var height: UInt16
    public var hotX: UInt16
    public var hotY: UInt16
    /// Display size as a fraction of the video width and height.
    public var dispW: Float
    public var dispH: Float
    public var png: [UInt8]

    public init(id: UInt32, width: UInt16, height: UInt16, hotX: UInt16, hotY: UInt16, dispW: Float, dispH: Float,
                png: [UInt8]) {
        self.id = id
        self.width = width
        self.height = height
        self.hotX = hotX
        self.hotY = hotY
        self.dispW = dispW
        self.dispH = dispH
        self.png = png
    }

    static let headerSize = 4 + 2 * 4 + 4 * 2

    public func validate() throws {
        if id == 0 { throw invalid("CURSOR_SHAPE id 0 is not allowed") }
        if width < 1 || height < 1 || Int(width) > IPC.maxCursorSize || Int(height) > IPC.maxCursorSize {
            throw invalid("invalid CURSOR_SHAPE size")
        }
        if hotX > width || hotY > height { throw invalid("CURSOR_SHAPE hotspot is outside the image") }
        if !dispFloat(dispW) || !dispFloat(dispH) { throw invalid("invalid CURSOR_SHAPE display size") }
        if png.count > IPC.maxCursorPNG { throw invalid("CURSOR_SHAPE image is too large") }
        guard let s = pngSize(png) else { throw invalid("CURSOR_SHAPE image is not a PNG") }
        if s.width != UInt32(width) || s.height != UInt32(height) {
            throw invalid("CURSOR_SHAPE image size does not match")
        }
    }

    func payload() -> [UInt8] {
        var out: [UInt8] = []
        put32(&out, id)
        put16(&out, width)
        put16(&out, height)
        put16(&out, hotX)
        put16(&out, hotY)
        putFloat(&out, dispW)
        putFloat(&out, dispH)
        out.append(contentsOf: png)
        return out
    }

    static func decode(_ p: [UInt8]) throws -> CursorShape {
        if p.count < headerSize { throw invalid("CURSOR_SHAPE is too short (\(p.count) bytes)") }
        if p.count - headerSize > IPC.maxCursorPNG { throw invalid("CURSOR_SHAPE image is too large") }
        let s = CursorShape(id: be32(p, 0), width: be16(p, 4), height: be16(p, 6), hotX: be16(p, 8), hotY: be16(p, 10),
                            dispW: beFloat(p, 12), dispH: beFloat(p, 16), png: Array(p[headerSize...]))
        try s.validate()
        return s
    }
}

public struct CursorState: Equatable {
    public var visible: Bool
    public var hostMoved: Bool
    public var id: UInt32
    public var x: Float
    public var y: Float

    public init(visible: Bool, hostMoved: Bool, id: UInt32, x: Float, y: Float) {
        self.visible = visible
        self.hostMoved = hostMoved
        self.id = id
        self.x = x
        self.y = y
    }

    public func validate() throws {
        if visible != (id != 0) { throw invalid("CURSOR_STATE has an id only when visible") }
        if !unitFloat(x) || !unitFloat(y) { throw invalid("CURSOR_STATE coordinates are outside 0..1") }
    }

    func payload() -> [UInt8] {
        var out: [UInt8] = []
        var f: UInt8 = 0
        if visible { f |= 1 }
        if hostMoved { f |= 2 }
        out.append(f)
        put32(&out, id)
        putFloat(&out, x)
        putFloat(&out, y)
        return out
    }

    static func decode(_ p: [UInt8]) throws -> CursorState {
        if p.count != 13 { throw invalid("invalid CURSOR_STATE length (\(p.count) bytes)") }
        let f = p[0]
        if f & ~UInt8(3) != 0 { throw invalid("undefined CURSOR_STATE flags") }
        let s = CursorState(visible: f & 1 != 0, hostMoved: f & 2 != 0, id: be32(p, 1), x: beFloat(p, 5), y: beFloat(p, 9))
        try s.validate()
        return s
    }
}

// MARK: - CLIP_CONTROL / CLIP_DATA

public struct ClipItem: Equatable {
    public var size: Int64
    public var name: String

    public init(size: Int64, name: String = "") {
        self.size = size
        self.name = name
    }

    func json() -> [UInt8] {
        var w = JSONObjectWriter()
        w.int("size", size)
        if name != "" { w.string("name", name) }
        return w.finish()
    }

    static func decode(_ v: JSONValue) throws -> ClipItem {
        if case .null = v { return ClipItem(size: 0) }
        let r = try readerFor(v, ["size", "name"])
        return try field { ClipItem(size: try r.int64("size") ?? 0, name: try r.string("name") ?? "") }
    }
}

public struct ClipPolicy: Equatable {
    /// Kinds allowed client -> host. nil (absent) is invalid; empty means off.
    public var toHost: [String]?
    public var toClient: [String]?
    public var maxText: Int64
    public var maxImage: Int64
    public var maxFile: Int64
    public var maxFiles: Int
    public var maxTotal: Int64
    public var rate: Int64

    public init(toHost: [String]?, toClient: [String]?, maxText: Int64, maxImage: Int64, maxFile: Int64,
                maxFiles: Int, maxTotal: Int64, rate: Int64) {
        self.toHost = toHost
        self.toClient = toClient
        self.maxText = maxText
        self.maxImage = maxImage
        self.maxFile = maxFile
        self.maxFiles = maxFiles
        self.maxTotal = maxTotal
        self.rate = rate
    }

    /// Whether kind is allowed in the direction (toHost: client to host).
    public func allows(toHost: Bool, kind: String) -> Bool {
        ((toHost ? self.toHost : self.toClient) ?? []).contains(kind)
    }

    public func maxSize(kind: String) -> Int64 {
        switch kind {
        case Clip.text: return maxText
        case Clip.image: return maxImage
        default: return maxFile
        }
    }

    /// Checks an offer's items against the policy; returns a clip_reject reason or "".
    public func checkItems(kind: String, items: [ClipItem]) -> String {
        if kind == Clip.file && items.count > maxFiles { return "too_large" }
        var total: Int64 = 0
        for it in items {
            if it.size > maxSize(kind: kind) { return "too_large" }
            total += it.size
        }
        return total > maxTotal ? "too_large" : ""
    }

    public func validate() throws {
        for l in [toHost, toClient] {
            guard let list = l else { throw invalid("clip_policy lists must be present (empty means off)") }
            var seen = Set<String>()
            for k in list {
                if !Clip.isKind(k) || seen.contains(k) { throw invalid("invalid clip_policy kind") }
                seen.insert(k)
            }
        }
        if maxText < 1 || maxText > Clip.maxText || maxImage < 1 || maxImage > Clip.maxImage || maxFile < 1
            || maxFile > Clip.maxFile || maxFiles < 1 || maxFiles > Clip.maxItems || maxTotal < 1
            || maxTotal > Clip.maxTotal || rate < Clip.minRate || rate > Clip.maxRate {
            throw invalid("clip_policy limit out of range")
        }
    }

    func json() -> [UInt8] {
        var w = JSONObjectWriter()
        // Go writes a nil list as null; validate() rejects nil before anything is sent
        w.strings("to_host", toHost ?? [])
        w.strings("to_client", toClient ?? [])
        w.int("max_text", maxText)
        w.int("max_image", maxImage)
        w.int("max_file", maxFile)
        w.int("max_files", Int64(maxFiles))
        w.int("max_total", maxTotal)
        w.int("rate", rate)
        return w.finish()
    }

    static func decode(_ v: JSONValue) throws -> ClipPolicy {
        let r = try readerFor(v, ["to_host", "to_client", "max_text", "max_image", "max_file", "max_files", "max_total",
                                  "rate"])
        return try field {
            ClipPolicy(toHost: try r.stringArray("to_host"), toClient: try r.stringArray("to_client"),
                       maxText: try r.int64("max_text") ?? 0, maxImage: try r.int64("max_image") ?? 0,
                       maxFile: try r.int64("max_file") ?? 0, maxFiles: try r.int("max_files") ?? 0,
                       maxTotal: try r.int64("max_total") ?? 0, rate: try r.int64("rate") ?? 0)
        }
    }
}

/// Whether a file name may be carried in a message: 1 to 255 bytes of UTF-8 without control characters. It says
/// nothing about whether the name is safe on a file system.
public func validClipName(_ s: String) -> Bool {
    let n = s.utf8.count
    if n == 0 || n > Clip.maxNameBytes { return false }
    for r in s.unicodeScalars {
        let v = r.value
        if v < 0x20 || v == 0x7F || (v >= 0x80 && v < 0xA0) { return false }
    }
    return true
}

public struct ClipControl: Equatable {
    public var kind: String
    public var id: UInt32
    public var clipKind: String
    public var items: [ClipItem]?
    public var reason: String
    public var names: [String]?
    public var secret: Bool
    public var policy: ClipPolicy?

    public init(kind: String, id: UInt32 = 0, clipKind: String = "", items: [ClipItem]? = nil, reason: String = "",
                names: [String]? = nil, secret: Bool = false, policy: ClipPolicy? = nil) {
        self.kind = kind
        self.id = id
        self.clipKind = clipKind
        self.items = items
        self.reason = reason
        self.names = names
        self.secret = secret
        self.policy = policy
    }

    private enum Rule { case no, req, opt }
    private struct Fields {
        var id = Rule.no, kind = Rule.no, items = Rule.no, reason = Rule.no, names = Rule.no, secret = Rule.no,
            policy = Rule.no
    }

    private static let rules: [String: Fields] = {
        var m: [String: Fields] = [:]
        var f = Fields()
        f.policy = .req
        m[Clip.policy] = f
        f = Fields()
        f.id = .req; f.kind = .req; f.items = .req
        m[Clip.offer] = f
        f = Fields()
        f.kind = .opt; f.items = .opt; f.secret = .opt
        m[Clip.available] = f
        f = Fields()
        f.id = .req
        m[Clip.accept] = f
        m[Clip.end] = f
        f.names = .opt
        m[Clip.done] = f
        f = Fields()
        f.id = .req; f.reason = .req
        m[Clip.reject] = f
        m[Clip.abort] = f
        f = Fields()
        f.id = .req; f.kind = .req
        m[Clip.fetch] = f
        return m
    }()

    private static func ok(_ r: Rule, _ present: Bool) -> Bool { r == .opt || (r == .req) == present }

    public func validate() throws {
        guard let r = ClipControl.rules[kind] else { throw invalid("unknown CLIP_CONTROL type \"\(kind)\"") }
        if !ClipControl.ok(r.id, id != 0) || !ClipControl.ok(r.kind, clipKind != "") || !ClipControl.ok(r.items, items != nil)
            || !ClipControl.ok(r.reason, reason != "") || !ClipControl.ok(r.names, names != nil)
            || !ClipControl.ok(r.secret, secret) || !ClipControl.ok(r.policy, policy != nil) {
            throw invalid("\(kind) has missing or unrelated fields")
        }
        if id > Clip.maxID { throw invalid("clip id out of range") }
        switch kind {
        case Clip.policy:
            try policy?.validate()
        case Clip.offer:
            try validateItems()
        case Clip.available:
            if clipKind == "" {
                if items != nil { throw invalid("clip_available without a kind has no items") }
                return
            }
            try validateItems()
        case Clip.done:
            let n = names ?? []
            if n.count > Clip.maxItems { throw invalid("too many clip_done names") }
            for s in n where !validClipName(s) { throw invalid("invalid clip_done name") }
        case Clip.reject:
            if !Clip.rejectReasons.contains(reason) { throw invalid("invalid clip_reject reason") }
        case Clip.abort:
            if !Clip.abortReasons.contains(reason) { throw invalid("invalid clip_abort reason") }
        case Clip.fetch:
            if !Clip.isKind(clipKind) { throw invalid("invalid clip_fetch kind") }
        default:
            break
        }
    }

    private func validateItems() throws {
        if !Clip.isKind(clipKind) { throw invalid("invalid clip kind") }
        let it = items ?? []
        if it.isEmpty || it.count > Clip.maxItems { throw invalid("invalid number of clip items (\(it.count))") }
        if clipKind != Clip.file && it.count != 1 { throw invalid("\(clipKind) has exactly one item") }
        for i in it {
            if i.size < 0 || i.size > Clip.maxTotal || (i.size == 0 && clipKind != Clip.file) {
                throw invalid("invalid clip item size")
            }
            if (clipKind == Clip.file) != (i.name != "") || (i.name != "" && !validClipName(i.name)) {
                throw invalid("invalid clip item name")
            }
        }
    }

    func payload() throws -> [UInt8] {
        var w = JSONObjectWriter()
        w.string("type", kind)
        if id != 0 { w.uint("id", UInt64(id)) }
        if clipKind != "" { w.string("kind", clipKind) }
        if let it = items, !it.isEmpty {
            var arr: [UInt8] = [UInt8(ascii: "[")]
            for (n, i) in it.enumerated() {
                if n > 0 { arr.append(UInt8(ascii: ",")) }
                arr.append(contentsOf: i.json())
            }
            arr.append(UInt8(ascii: "]"))
            w.raw("items", arr)
        }
        if reason != "" { w.string("reason", reason) }
        if let n = names, !n.isEmpty { w.strings("names", n) }
        if secret { w.bool("secret", true) }
        if let p = policy { w.raw("policy", p.json()) }
        let b = w.finish()
        if b.count > Clip.maxControl { throw invalid("JSON is too large (\(b.count) bytes)") }
        return b
    }

    static func decode(_ p: [UInt8]) throws -> ClipControl {
        if p.count > Clip.maxControl { throw invalid("CLIP_CONTROL is too large (\(p.count) bytes)") }
        let r = try readerFor(try parseJSON(p), ["type", "id", "kind", "items", "reason", "names", "secret", "policy"])
        var c = try field {
            ClipControl(kind: try r.string("type") ?? "", id: try r.uint32("id") ?? 0, clipKind: try r.string("kind") ?? "",
                        reason: try r.string("reason") ?? "", names: try r.stringArray("names"),
                        secret: try r.bool("secret") ?? false)
        }
        if let arr = try field({ try r.array("items") }) {
            c.items = try arr.map { try ClipItem.decode($0) }
        }
        if let pv = r.object("policy") {
            c.policy = try ClipPolicy.decode(pv)
        }
        try c.validate()
        return c
    }
}

/// One chunk of clipboard content (CLIP_DATA; the same layout as a DataChannel chunk).
public struct ClipData: Equatable {
    public var id: UInt32
    public var item: UInt16
    public var offset: UInt64
    public var data: [UInt8]

    public init(id: UInt32, item: UInt16, offset: UInt64, data: [UInt8]) {
        self.id = id
        self.item = item
        self.offset = offset
        self.data = data
    }

    public func validate() throws {
        if id == 0 || id > Clip.maxID { throw invalid("clip id out of range") }
        if Int(item) >= Clip.maxItems { throw invalid("clip item index out of range") }
        if offset > UInt64(Clip.maxTotal) { throw invalid("clip offset out of range") }
        if data.isEmpty || data.count > Clip.maxChunk { throw invalid("invalid clip chunk length") }
    }

    func payload() -> [UInt8] {
        var out: [UInt8] = []
        out.reserveCapacity(Clip.dataHeaderSize + data.count)
        put32(&out, id)
        put16(&out, item)
        put64(&out, offset)
        out.append(contentsOf: data)
        return out
    }

    public static func parse(_ b: [UInt8]) throws -> ClipData {
        if b.count <= Clip.dataHeaderSize { throw invalid("clip chunk too short (\(b.count) bytes)") }
        let d = ClipData(id: be32(b, 0), item: be16(b, 4), offset: be64(b, 6), data: Array(b[Clip.dataHeaderSize...]))
        try d.validate()
        return d
    }
}

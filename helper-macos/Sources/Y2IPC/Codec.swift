// Encoding and decoding of whole messages (ipc/codec.go).

/// One IPC message.
public enum Message: Equatable {
    case hello(Hello)
    case videoFrame(VideoFrame)
    case motion(Motion)
    case key(Key)
    case text(TextInput)
    case control(Control)
    case button(Button)
    case wheel(Wheel)
    case cursorShape(CursorShape)
    case cursorState(CursorState)
    case clipControl(ClipControl)
    case clipData(ClipData)

    public var type: MessageType {
        switch self {
        case .hello: return .hello
        case .videoFrame: return .videoFrame
        case .motion: return .motion
        case .key: return .key
        case .text: return .text
        case .control: return .control
        case .button: return .button
        case .wheel: return .wheel
        case .cursorShape: return .cursorShape
        case .cursorState: return .cursorState
        case .clipControl: return .clipControl
        case .clipData: return .clipData
        }
    }

    /// A name for logs: the type, plus the kind for CONTROL and CLIP_CONTROL. Never any content.
    public var logName: String {
        switch self {
        case .control(let c): return "CONTROL/" + c.kind
        case .clipControl(let c): return "CLIP_CONTROL/" + c.kind
        default: return type.name
        }
    }

    /// The sequence number of input messages (BUTTON, WHEEL, KEY, TEXT); nil for the others.
    public var seq: UInt64? {
        switch self {
        case .key(let k): return k.seq
        case .text(let t): return t.seq
        case .button(let b): return b.seq
        case .wheel(let w): return w.seq
        default: return nil
        }
    }

    /// The message with its sequence number replaced (input messages only).
    func withSeq(_ n: UInt64) -> Message {
        switch self {
        case .key(var k):
            k.seq = n
            return .key(k)
        case .text(var t):
            t.seq = n
            return .text(t)
        case .button(var b):
            b.seq = n
            return .button(b)
        case .wheel(var w):
            w.seq = n
            return .wheel(w)
        default:
            return self
        }
    }

    public func validate() throws {
        switch self {
        case .hello(let m): try m.validate()
        case .videoFrame(let m): try m.validate()
        case .motion(let m): try m.validate()
        case .key(let m): try m.validate()
        case .text(let m): try m.validate()
        case .control(let m): try m.validate()
        case .button(let m): try m.validate()
        case .wheel(let m): try m.validate()
        case .cursorShape(let m): try m.validate()
        case .cursorState(let m): try m.validate()
        case .clipControl(let m): try m.validate()
        case .clipData(let m): try m.validate()
        }
    }

    func payload() throws -> [UInt8] {
        switch self {
        case .hello(let m): return try m.payload()
        case .videoFrame(let m): return m.payload()
        case .motion(let m): return m.payload()
        case .key(let m): return m.payload()
        case .text(let m): return m.payload()
        case .control(let m): return try m.payload()
        case .button(let m): return m.payload()
        case .wheel(let m): return m.payload()
        case .cursorShape(let m): return m.payload()
        case .cursorState(let m): return m.payload()
        case .clipControl(let m): return try m.payload()
        case .clipData(let m): return m.payload()
        }
    }
}

/// Validates a message and encodes it into one frame.
public func encodeMessage(_ m: Message) throws -> [UInt8] {
    try m.validate()
    let p = try m.payload()
    guard p.count + 1 <= Int(maxFrameLength) else { throw IPCError.frameTooLarge(UInt32(truncatingIfNeeded: p.count + 1)) }
    return try encodeFrame(type: m.type, payload: p)
}

/// Rebuilds a message from its type and payload and validates its content.
public func decodePayload(type t: MessageType, payload p: [UInt8]) throws -> Message {
    switch t {
    case .hello: return .hello(try Hello.decode(p))
    case .videoFrame: return .videoFrame(try VideoFrame.decode(p))
    case .motion: return .motion(try Motion.decode(p))
    case .key: return .key(try Key.decode(p))
    case .text: return .text(try TextInput.decode(p))
    case .control: return .control(try Control.decode(p))
    case .button: return .button(try Button.decode(p))
    case .wheel: return .wheel(try Wheel.decode(p))
    case .cursorShape: return .cursorShape(try CursorShape.decode(p))
    case .cursorState: return .cursorState(try CursorState.decode(p))
    case .clipControl: return .clipControl(try ClipControl.decode(p))
    case .clipData: return .clipData(try ClipData.parse(p))
    }
}

/// A byte stream (a connected socket, or a test double).
public protocol ByteStream: AnyObject {
    /// Reads exactly count bytes. Returns nil if the stream ended before the first byte; throws IPCError.truncated if
    /// it ended in the middle. count 0 returns an empty array.
    func readFull(_ count: Int) throws -> [UInt8]?
    /// Writes all bytes, or throws (then the stream is closed: a partial frame corrupts it).
    func writeAll(_ bytes: [UInt8]) throws
    /// Read timeout in seconds; nil for none.
    func setReadTimeout(_ seconds: Double?)
    /// Shuts the stream down (wakes a blocked reader). Safe to call more than once and from any thread.
    func close()
}

/// Reads frames from a stream and decodes them.
public final class FrameReader {
    private let stream: ByteStream

    public init(_ stream: ByteStream) { self.stream = stream }

    /// Reads the next message; nil at a clean end of the stream (EOF at a frame boundary).
    /// An oversized length or an unknown type is detected before the payload is read.
    public func readMessage() throws -> Message? {
        guard let hdr = try stream.readFull(frameHeaderSize) else { return nil }
        let n = be32(hdr, 0)
        if n == 0 { throw IPCError.emptyFrame }
        if n > maxFrameLength { throw IPCError.frameTooLarge(n) }
        guard let t = MessageType(rawValue: hdr[4]) else { throw IPCError.unknownType(hdr[4]) }
        guard let payload = try stream.readFull(Int(n) - 1) else { throw IPCError.truncated }
        return try decodePayload(type: t, payload: payload)
    }
}

/// Reports whether a sender with role may send m (ipc/conn.go allowed).
public func allowed(role: String, _ m: Message) throws {
    var ok = false
    switch (role, m) {
    case (_, .hello):
        throw IPCError.wrongDirection("HELLO is allowed only once, right after connecting")
    case (Role.helper, .videoFrame), (Role.helper, .cursorShape), (Role.helper, .cursorState),
         (Role.helper, .clipData):
        ok = true
    case (Role.helper, .control(let c)):
        ok = ControlKind.fromHelper.contains(c.kind)
    case (Role.helper, .clipControl(let c)):
        ok = c.kind != Clip.policy && c.kind != Clip.fetch
    case (Role.gateway, .motion), (Role.gateway, .button), (Role.gateway, .wheel), (Role.gateway, .key),
         (Role.gateway, .text), (Role.gateway, .clipData):
        ok = true
    case (Role.gateway, .control(let c)):
        ok = ControlKind.fromGateway.contains(c.kind)
    case (Role.gateway, .clipControl(let c)):
        ok = c.kind != Clip.available
    default:
        ok = false
    }
    if !ok {
        throw IPCError.wrongDirection("\(m.logName) cannot be sent by \(role)")
    }
}

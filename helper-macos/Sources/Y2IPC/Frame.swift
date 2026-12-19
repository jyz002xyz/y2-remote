// IPC v1 framing (docs/IPC.md section 2): a 4-byte big-endian length (type byte + payload), a 1-byte type, then the
// payload. A length of 0 or above MaxFrameLength, or an unknown type, closes the connection before the payload is read.

public enum FrameError: Error, Equatable {
    case badLength(UInt32)
    case unknownType(UInt8)
    case truncated
}

/// Message types of IPC v1 (docs/IPC.md section 4).
public enum MessageType: UInt8, CaseIterable {
    case hello = 0x01
    case videoFrame = 0x02
    case motion = 0x03
    case key = 0x04
    case text = 0x05
    case control = 0x06
    case button = 0x07
    case wheel = 0x08
    case cursorShape = 0x09
    case cursorState = 0x0A
}

/// The largest value of the length field: type byte plus payload (8 MiB).
public let maxFrameLength: UInt32 = 8 * 1024 * 1024

/// Builds one frame.
public func encodeFrame(type: MessageType, payload: [UInt8]) throws -> [UInt8] {
    let length = UInt64(payload.count) + 1
    guard length <= UInt64(maxFrameLength) else {
        throw FrameError.badLength(UInt32(truncatingIfNeeded: length))
    }
    let l = UInt32(length)
    var out: [UInt8] = [
        UInt8(truncatingIfNeeded: l >> 24), UInt8(truncatingIfNeeded: l >> 16),
        UInt8(truncatingIfNeeded: l >> 8), UInt8(truncatingIfNeeded: l), type.rawValue,
    ]
    out.append(contentsOf: payload)
    return out
}

/// Checks a frame header (its first 5 bytes) and returns the type and the payload length.
public func parseHeader(_ header: [UInt8]) throws -> (type: MessageType, payloadLength: Int) {
    guard header.count >= 5 else { throw FrameError.truncated }
    let l = (UInt32(header[0]) << 24) | (UInt32(header[1]) << 16) | (UInt32(header[2]) << 8) | UInt32(header[3])
    guard l >= 1, l <= maxFrameLength else { throw FrameError.badLength(l) }
    guard let t = MessageType(rawValue: header[4]) else { throw FrameError.unknownType(header[4]) }
    return (t, Int(l) - 1)
}

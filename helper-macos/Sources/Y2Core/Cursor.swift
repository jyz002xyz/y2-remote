// Cursor metadata helpers (docs/IPC.md sections 4.9 and 4.10): shape ids, the downscaling plan for large shapes and
// the display size as a fraction of the captured display.

import Y2IPC

/// A non-zero id derived from the shape's content (FNV-1a over the pixels, size and hotspot). The same content always
/// gives the same id.
public func cursorShapeID(pixels: [UInt8], width: Int, height: Int, hotX: Int, hotY: Int) -> UInt32 {
    var h: UInt32 = 2_166_136_261
    func mix(_ b: UInt8) {
        h ^= UInt32(b)
        h = h &* 16_777_619
    }
    for v in [width, height, hotX, hotY] {
        let u = UInt32(truncatingIfNeeded: v)
        mix(UInt8(truncatingIfNeeded: u >> 24))
        mix(UInt8(truncatingIfNeeded: u >> 16))
        mix(UInt8(truncatingIfNeeded: u >> 8))
        mix(UInt8(truncatingIfNeeded: u))
    }
    for b in pixels {
        mix(b)
    }
    return h == 0 ? 1 : h
}

/// The size to send a shape at: halved until both sides are at most IPC.maxCursorSize (the PNG size limit is checked
/// after encoding, and the helper halves again if needed). Never below 1.
public func cursorTargetSize(width: Int, height: Int, maxSide: Int = IPC.maxCursorSize) -> (width: Int, height: Int) {
    var w = max(width, 1)
    var h = max(height, 1)
    while w > maxSide || h > maxSide {
        w = max(w / 2, 1)
        h = max(h / 2, 1)
    }
    return (w, h)
}

/// The hotspot scaled to a new image size, kept inside the image (0 <= hot <= size, as IPC requires).
public func scaledHotspot(_ hot: Double, from: Int, to: Int) -> UInt16 {
    guard from > 0 else { return 0 }
    let v = (hot * Double(to) / Double(from)).rounded()
    return UInt16(min(max(v, 0), Double(to)))
}

/// The display size as a fraction of the captured display (greater than 0 and at most 1).
public func cursorDisplayFraction(points: Double, displayPoints: Double) -> Float {
    guard displayPoints > 0, points > 0 else { return Float.leastNonzeroMagnitude }
    return Float(min(points / displayPoints, 1))
}

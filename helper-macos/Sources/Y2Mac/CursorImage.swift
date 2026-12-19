// The host cursor for client-side drawing (docs/HELPER-MACOS.md section 4, docs/IPC.md sections 4.9 and 4.10):
// NSCursor.currentSystem gives the image and hotspot, CGEvent(source: nil).location the position.

import AppKit
import CoreGraphics
import Foundation
import ImageIO
import Y2Core
import Y2IPC

/// RGBA pixels (8 bits, premultiplied alpha, sRGB) of img drawn at width x height, and the image made from them.
public func renderRGBA(_ img: CGImage, width: Int, height: Int) -> (image: CGImage, pixels: [UInt8])? {
    guard width > 0, height > 0, let space = CGColorSpace(name: CGColorSpace.sRGB),
          let ctx = CGContext(data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: width * 4,
                              space: space, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { return nil }
    ctx.interpolationQuality = .high
    ctx.clear(CGRect(x: 0, y: 0, width: width, height: height))
    ctx.draw(img, in: CGRect(x: 0, y: 0, width: width, height: height))
    guard let out = ctx.makeImage(), let data = ctx.data else { return nil }
    let n = width * height * 4
    let pixels = Array(UnsafeBufferPointer(start: data.assumingMemoryBound(to: UInt8.self), count: n))
    return (out, pixels)
}

/// Encodes an image as PNG (ImageIO writes non-premultiplied RGBA, as CURSOR_SHAPE requires).
public func pngData(_ img: CGImage) -> [UInt8]? {
    let data = NSMutableData()
    guard let dest = CGImageDestinationCreateWithData(data as CFMutableData, "public.png" as CFString, 1, nil) else {
        return nil
    }
    CGImageDestinationAddImage(dest, img, nil)
    guard CGImageDestinationFinalize(dest) else { return nil }
    return [UInt8](data as Data)
}

/// Turns a cursor image into a CURSOR_SHAPE: halved until it is at most 256 pixels and its PNG at most 32 KiB.
/// pointsWidth/Height is the image size in points and displayPoints the captured display's size in points, for the
/// display fraction. Returns nil if the image cannot be encoded within the limits.
public func makeCursorShape(_ img: CGImage, hotX: Double, hotY: Double, pointsWidth: Double, pointsHeight: Double,
                            displayPoints: CGSize, id: UInt32) -> CursorShape? {
    var size = cursorTargetSize(width: img.width, height: img.height)
    while true {
        guard let r = renderRGBA(img, width: size.width, height: size.height), let png = pngData(r.image) else {
            return nil
        }
        if png.count <= IPC.maxCursorPNG {
            let s = CursorShape(id: id, width: UInt16(size.width), height: UInt16(size.height),
                                hotX: scaledHotspot(hotX, from: img.width, to: size.width),
                                hotY: scaledHotspot(hotY, from: img.height, to: size.height),
                                dispW: cursorDisplayFraction(points: pointsWidth, displayPoints: Double(displayPoints.width)),
                                dispH: cursorDisplayFraction(points: pointsHeight, displayPoints: Double(displayPoints.height)),
                                png: png)
            return (try? s.validate()) != nil ? s : nil
        }
        if size.width == 1 && size.height == 1 { return nil }
        size = (width: max(size.width / 2, 1), height: max(size.height / 2, 1))
    }
}

/// Reads the system cursor. AppKit: main thread only.
@MainActor
public final class CursorReader {
    private var lastID: UInt32 = 0
    private var lastShape: CursorShape?

    public init() {}

    /// The current cursor shape for a display of displayPoints (points), or nil if it cannot be read. The PNG is made
    /// only when the shape changed.
    public func currentShape(displayPoints: CGSize) -> CursorShape? {
        guard let cursor = NSCursor.currentSystem else { return nil }
        let image = cursor.image
        let hot = cursor.hotSpot
        guard image.size.width > 0, image.size.height > 0,
              let cg = image.cgImage(forProposedRect: nil, context: nil, hints: nil),
              let r = renderRGBA(cg, width: cg.width, height: cg.height) else { return nil }
        // The hotspot is in points; the image may have more pixels (Retina)
        let hx = Double(hot.x) * Double(cg.width) / Double(image.size.width)
        let hy = Double(hot.y) * Double(cg.height) / Double(image.size.height)
        let id = cursorShapeID(pixels: r.pixels, width: cg.width, height: cg.height, hotX: Int(hx), hotY: Int(hy))
        if id == lastID, let s = lastShape {
            return s
        }
        guard let s = makeCursorShape(cg, hotX: hx, hotY: hy, pointsWidth: Double(image.size.width),
                                      pointsHeight: Double(image.size.height), displayPoints: displayPoints, id: id)
        else { return nil }
        lastID = id
        lastShape = s
        return s
    }
}

/// The cursor position in global coordinates (points). Any thread.
public func cursorLocation() -> CGPoint? {
    CGEvent(source: nil)?.location
}

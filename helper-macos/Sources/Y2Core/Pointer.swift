// Pointer logic (docs/HELPER-MACOS.md section 5): coordinates, button changes, click counting for double clicks,
// pixel scrolling, and telling injected positions from host-side cursor movement (CURSOR_STATE). Pure functions and
// value types; the CGEvent side is in Y2Mac.

import CoreGraphics
import Foundation

/// Maps normalized video coordinates (0..1) to global display coordinates in points (CoreGraphics global space,
/// origin at the top-left of the main display). The result stays inside the display: 1.0 maps to the last point.
public func globalPoint(nx: Float, ny: Float, display: CGRect) -> CGPoint {
    let fx = min(max(Double(nx), 0), 1)
    let fy = min(max(Double(ny), 0), 1)
    let x = Double(display.minX) + fx * Double(display.width)
    let y = Double(display.minY) + fy * Double(display.height)
    return CGPoint(x: min(x, Double(display.maxX) - 1), y: min(y, Double(display.maxY) - 1))
}

/// The inverse of globalPoint: global points to normalized coordinates. inside is false when p is outside the
/// display (the coordinates are then clamped to 0..1).
public func normalizedPoint(_ p: CGPoint, display: CGRect) -> (x: Float, y: Float, inside: Bool) {
    guard display.width > 0, display.height > 0 else { return (0, 0, false) }
    let inside = p.x >= display.minX && p.x < display.maxX && p.y >= display.minY && p.y < display.maxY
    let x: Double = min(max(Double(p.x - display.minX) / Double(display.width), 0), 1)
    let y: Double = min(max(Double(p.y - display.minY) / Double(display.height), 0), 1)
    return (Float(x), Float(y), inside)
}

/// Mouse buttons in the order of the W3C buttons bits: 0 left, 1 right, 2 middle, 3 back, 4 forward. The value is also
/// the CGMouseButton number (left 0, right 1, center 2, then 3 and 4).
public struct ButtonChange: Equatable {
    public let button: Int
    public let down: Bool

    public init(button: Int, down: Bool) {
        self.button = button
        self.down = down
    }
}

/// The presses and releases that turn the held set `from` into `to`: releases first, then presses, each by button
/// number.
public func buttonChanges(from: UInt8, to: UInt8) -> [ButtonChange] {
    var out: [ButtonChange] = []
    for b in 0..<5 where from & (1 << b) != 0 && to & (1 << b) == 0 {
        out.append(ButtonChange(button: b, down: false))
    }
    for b in 0..<5 where from & (1 << b) == 0 && to & (1 << b) != 0 {
        out.append(ButtonChange(button: b, down: true))
    }
    return out
}

/// The lowest held button (its drag event type is used for motion while buttons are held), or nil.
public func primaryHeldButton(_ held: UInt8) -> Int? {
    for b in 0..<5 where held & (1 << b) != 0 {
        return b
    }
    return nil
}

/// Counts clicks for kCGMouseEventClickState: a press of the same button within the double-click interval and a few
/// points of the previous press continues the count.
public struct ClickCounter {
    public var interval: TimeInterval
    public var maxDistance: Double
    private var lastButton = -1
    private var lastTime: TimeInterval = -1_000_000
    private var lastPoint = CGPoint.zero
    private var count = 0

    public init(interval: TimeInterval = 0.5, maxDistance: Double = 4) {
        self.interval = interval
        self.maxDistance = maxDistance
    }

    /// A press: returns its click count (1, 2, 3, ...).
    public mutating func press(button: Int, at p: CGPoint, time: TimeInterval) -> Int {
        let dx = Double(p.x - lastPoint.x)
        let dy = Double(p.y - lastPoint.y)
        if button == lastButton && time - lastTime <= interval && (dx * dx + dy * dy).squareRoot() <= maxDistance {
            count += 1
        } else {
            count = 1
        }
        lastButton = button
        lastTime = time
        lastPoint = p
        return count
    }

    /// The click count for the release of button (the count of its last press).
    public func release(button: Int) -> Int {
        button == lastButton ? max(count, 1) : 1
    }

    public mutating func reset() {
        lastButton = -1
        count = 0
    }
}

/// Converts WHEEL amounts (120 per notch, positive right / down) into pixel scroll deltas for
/// CGEvent(scrollWheelEvent2Source:units: .pixel, ...). CoreGraphics counts positive wheel1 as up and positive wheel2 as
/// left, so the signs are inverted. Fractions are carried over to the next event.
public struct ScrollAccumulator {
    public var pixelsPerNotch: Double
    private var restX = 0.0
    private var restY = 0.0

    public init(pixelsPerNotch: Double = 10) {
        self.pixelsPerNotch = pixelsPerNotch
    }

    /// Returns (wheel1, wheel2): vertical and horizontal pixel deltas in CoreGraphics' signs.
    public mutating func pixels(dx: Int16, dy: Int16) -> (vertical: Int32, horizontal: Int32) {
        restY += -Double(dy) * pixelsPerNotch / 120
        restX += -Double(dx) * pixelsPerNotch / 120
        let v = restY.rounded(.towardZero)
        let h = restX.rounded(.towardZero)
        restY -= v
        restX -= h
        let lim = Double(Int32.max / 2)
        return (Int32(min(max(v, -lim), lim)), Int32(min(max(h, -lim), lim)))
    }
}

/// Remembers the positions the helper injected (normalized) and decides whether a cursor position came from the host
/// side (helper-linux's cursor.HostMoves): more than tolerance pixels away from every position injected within the
/// last second. Not thread-safe; the helper guards it with a lock.
public struct HostMoves {
    public static let tolerance = 3.0
    public static let window: TimeInterval = 1
    private static let capacity = 64
    private var points: [(x: Float, y: Float, t: TimeInterval)] = []

    public init() {}

    public mutating func injected(x: Float, y: Float, time: TimeInterval) {
        if points.count >= HostMoves.capacity {
            points.removeFirst(points.count - HostMoves.capacity + 1)
        }
        points.append((x: x, y: y, t: time))
    }

    /// Whether (x, y) (normalized) on a video of width x height pixels is away from every recent injection.
    /// True when nothing was injected recently.
    public func moved(x: Float, y: Float, width: Int, height: Int, time: TimeInterval) -> Bool {
        guard width > 0, height > 0 else { return true }
        for p in points where time - p.t <= HostMoves.window {
            let dx = Double(p.x - x) * Double(width)
            let dy = Double(p.y - y) * Double(height)
            if (dx * dx + dy * dy).squareRoot() <= HostMoves.tolerance { return false }
        }
        return true
    }
}

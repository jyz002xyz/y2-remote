// Video size decisions (docs/HELPER-MACOS.md section 3). Pure.

/// The encoded size for a display of pixelWidth x pixelHeight: scaled down (keeping the aspect ratio) so that the width
/// is at most maxWidth (0: no limit), even on both sides, and within IPC's limits (160x120 to 7680x4320).
public func videoSize(pixelWidth: Int, pixelHeight: Int, maxWidth: Int) -> (width: Int, height: Int) {
    var w = Double(max(pixelWidth, 1))
    var h = Double(max(pixelHeight, 1))
    let limitW = maxWidth > 0 ? min(Double(maxWidth), 7680) : 7680
    if w > limitW {
        h = h * limitW / w
        w = limitW
    }
    if h > 4320 {
        w = w * 4320 / h
        h = 4320
    }
    var wi = Int(w) & ~1
    var hi = Int(h) & ~1
    wi = min(max(wi, 160), 7680)
    hi = min(max(hi, 120), 4320)
    return (wi, hi)
}

/// Presentation time in microseconds from seconds, never going backwards: a time that is not after the previous one
/// becomes previous + 1.
public struct PTSClock {
    private var last: UInt64?

    public init() {}

    public mutating func micros(seconds: Double) -> UInt64 {
        var v: UInt64 = 0
        if seconds.isFinite && seconds > 0 {
            v = UInt64(min(seconds * 1_000_000, Double(UInt64.max / 2)))
        }
        if let l = last, v <= l {
            v = l + 1
        }
        last = v
        return v
    }
}

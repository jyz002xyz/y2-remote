// The limit on starting the screen sharing again after the user stopped it on the Mac (docs/IPC.md section 9.3; the
// same rule and values as helper-linux).

/// After `limit` stops within `window` seconds, starting is refused until `window` seconds after the last one.
public struct ExternalCloses {
    public static let limit = 3
    public static let window = 300.0

    private var times: [Double] = []
    private var until = -Double.infinity

    public init() {}

    /// Records a stop. Returns true if it reached the limit.
    public mutating func record(at now: Double) -> Bool {
        times = times.filter { now - $0 < ExternalCloses.window }
        times.append(now)
        guard times.count >= ExternalCloses.limit else { return false }
        until = now + ExternalCloses.window
        times = []
        return true
    }

    /// Whether starting is refused now.
    public func blocked(at now: Double) -> Bool { now < until }
}

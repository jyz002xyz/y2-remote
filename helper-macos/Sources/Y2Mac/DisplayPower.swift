// Keeping the display on while the screen is shared, and turning it on at the start (decision D21, docs/PLATFORMS.md;
// docs/HELPER-MACOS.md section 3). ScreenCaptureKit does not list a display that is off, and a running capture ends
// when its display goes off. No permission is needed. Locking the Mac is not held off.

import CoreGraphics
import Foundation
import IOKit.pwr_mgt

public final class DisplayPower {
    private let lock = NSLock()
    private var assertion: IOPMAssertionID = 0  // guarded by lock; 0: none

    public init() {}

    deinit { release() }

    public var held: Bool {
        lock.lock()
        defer { lock.unlock() }
        return assertion != 0
    }

    /// Keeps the display on (and so the Mac awake) until release(). Returns false if macOS refused.
    @discardableResult
    public func keepOn() -> Bool {
        lock.lock()
        defer { lock.unlock() }
        if assertion != 0 { return true }
        var id: IOPMAssertionID = 0
        let r = IOPMAssertionCreateWithName("PreventUserIdleDisplaySleep" as CFString,
                                            IOPMAssertionLevel(kIOPMAssertionLevelOn),
                                            "y2-remote is sharing the screen" as CFString, &id)
        guard r == kIOReturnSuccess else { return false }
        assertion = id
        return true
    }

    public func release() {
        lock.lock()
        defer { lock.unlock() }
        if assertion == 0 { return }
        IOPMAssertionRelease(assertion)
        assertion = 0
    }

    public static func isOff(_ id: CGDirectDisplayID) -> Bool { CGDisplayIsAsleep(id) != 0 }

    /// Turns the display on, as a key press on the Mac would, and waits for it (blocks for at most timeout seconds).
    /// Returns whether it is on; it stays off when the lid of a MacBook is closed.
    public static func wake(_ id: CGDirectDisplayID, timeout: Double = 5) -> Bool {
        var activity: IOPMAssertionID = 0
        IOPMAssertionDeclareUserActivity("y2-remote starts sharing the screen" as CFString, kIOPMUserActiveLocal,
                                         &activity)
        let end = ProcessInfo.processInfo.systemUptime + timeout
        while isOff(id) {
            if ProcessInfo.processInfo.systemUptime >= end { return false }
            Thread.sleep(forTimeInterval: 0.1)
        }
        return true
    }
}

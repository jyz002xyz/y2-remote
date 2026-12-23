// What the helper reads from the system: the lock state, Secure Event Input, the keyboard type (JIS or not), the
// scroll direction setting, displays and the TCC permissions (docs/HELPER-MACOS.md sections 3, 5 and 6,
// docs/SECURE-INPUT.md section 4). Everything here needs a real macOS session to give meaningful answers.

import ApplicationServices
import Carbon
import CoreGraphics
import Foundation
import Y2Core

public enum SystemState {
    /// The lock state of the login session. Not on the console (another user is in front, fast user switching) counts
    /// as locked; no session dictionary (not in a GUI session) is unknown.
    public static func lockState() -> LockState {
        guard let cf = CGSessionCopyCurrentDictionary() else { return .unknown }
        let d = cf as NSDictionary
        if let locked = d["CGSSessionScreenIsLocked"] as? NSNumber, locked.boolValue {
            return .locked
        }
        if let onConsole = d["kCGSSessionOnConsoleKey"] as? NSNumber, !onConsole.boolValue {
            return .locked
        }
        return .unlocked
    }

    /// Whether Secure Event Input is on (password fields turn it on). Note: it is system-wide; any application that
    /// enabled it (for example Terminal's Secure Keyboard Entry) also turns it on.
    public static func secureEventInput() -> Bool {
        IsSecureEventInputEnabled() == true
    }

    /// The current scene.
    public static func scene() -> String {
        inputScene(lock: lockState(), secureEventInput: secureEventInput())
    }

    /// The keyboard type of the last used keyboard (LMGetKbdType), set on injected key events so that the characters
    /// match the reported layout.
    public static func keyboardType() -> Int64 {
        Int64(LMGetKbdType())
    }

    /// The host layout reported in HELLO: "jp" when the keyboard type is JIS, otherwise "us"; and where it came from.
    public static func hostLayout() -> (layout: String, from: String) {
        let kb = LMGetKbdType()
        let t = KBGetLayoutType(Int16(kb))
        if Int(t) == Int(kKeyboardJIS) {
            return ("jp", "KBGetLayoutType(kbd \(kb)) jis")
        }
        if Int(t) == Int(kKeyboardISO) {
            return ("us", "KBGetLayoutType(kbd \(kb)) iso")
        }
        return ("us", "KBGetLayoutType(kbd \(kb)) ansi")
    }

    /// The "natural scrolling" setting (the global default com.apple.swipescrolldirection; true when unset, which is
    /// the macOS default).
    public static func naturalScrolling() -> Bool {
        (UserDefaults.standard.object(forKey: "com.apple.swipescrolldirection") as? Bool) ?? true
    }

    /// Screen Recording permission (TCC) without prompting.
    public static func hasScreenCapturePermission() -> Bool { CGPreflightScreenCaptureAccess() }

    /// Asks for the Screen Recording permission (shows the system prompt once per signature).
    @discardableResult
    public static func requestScreenCapturePermission() -> Bool { CGRequestScreenCaptureAccess() }

    /// The permission to control the Mac (TCC), which posting events needs, optionally showing the system prompt.
    /// System Settings lists it under a different name depending on the macOS version (inputPermissionPane).
    public static func hasInputPermission(prompt: Bool) -> Bool {
        let opts = ["AXTrustedCheckOptionPrompt": prompt] as CFDictionary
        return AXIsProcessTrustedWithOptions(opts)
    }

    /// The name of the pane in System Settings > Privacy & Security that holds hasInputPermission on this macOS.
    public static func inputPermissionPane() -> String {
        let v = ProcessInfo.processInfo.operatingSystemVersion
        return inputPermissionPaneName(major: v.majorVersion, minor: v.minorVersion)
    }

    /// The display to capture: the given ID if it exists, otherwise the main display.
    public static func displayID(preferred: UInt32?) -> CGDirectDisplayID {
        if let p = preferred {
            var count: UInt32 = 0
            if CGGetActiveDisplayList(0, nil, &count) == .success, count > 0 {
                var ids = [CGDirectDisplayID](repeating: 0, count: Int(count))
                if CGGetActiveDisplayList(count, &ids, &count) == .success, ids.contains(p) {
                    return p
                }
            }
        }
        return CGMainDisplayID()
    }

    /// The display's frame in global coordinates (points).
    public static func displayBounds(_ id: CGDirectDisplayID) -> CGRect { CGDisplayBounds(id) }

    /// The display's size in pixels.
    public static func displayPixels(_ id: CGDirectDisplayID) -> (width: Int, height: Int) {
        if let m = CGDisplayCopyDisplayMode(id) {
            return (m.pixelWidth, m.pixelHeight)
        }
        return (CGDisplayPixelsWide(id), CGDisplayPixelsHigh(id))
    }
}

// Input injection with CGEvent at the HID event tap (docs/HELPER-MACOS.md sections 5 and 6). Needs the Accessibility
// permission. The helper keeps the state of everything it pressed so that release_all and a lost IPC connection can
// release it (docs/IPC.md section 6).
//
// Not thread-safe: the helper calls it from the thread that receives IPC messages only.

import CoreGraphics
import Foundation
import Y2Core

public final class InputInjector {
    /// The captured display's frame in global coordinates (points).
    public var display: CGRect
    /// The keyboard type set on key events (LMGetKbdType), so that the characters match the reported layout.
    public var keyboardType: Int64?

    private let source: CGEventSource?
    private var mods = ModifierState()
    private var pressedKeys = Set<UInt16>()  // non-modifier keys
    private var buttons: UInt8 = 0
    private var clicks: ClickCounter
    private var scroll: ScrollAccumulator
    private var position = CGPoint.zero

    public init(display: CGRect, doubleClickInterval: TimeInterval, pixelsPerNotch: Double, keyboardType: Int64?) {
        self.display = display
        self.keyboardType = keyboardType
        clicks = ClickCounter(interval: doubleClickInterval, maxDistance: 4)
        scroll = ScrollAccumulator(pixelsPerNotch: pixelsPerNotch)
        source = CGEventSource(stateID: .hidSystemState)
        // Do not suppress the host's own mouse and keyboard after each injected event
        source?.localEventsSuppressionInterval = 0
    }

    private func post(_ e: CGEvent) {
        e.post(tap: .cghidEventTap)
    }

    // MARK: Pointer

    private static func mouseTypes(_ button: Int) -> (down: CGEventType, up: CGEventType, drag: CGEventType) {
        switch button {
        case 0: return (.leftMouseDown, .leftMouseUp, .leftMouseDragged)
        case 1: return (.rightMouseDown, .rightMouseUp, .rightMouseDragged)
        default: return (.otherMouseDown, .otherMouseUp, .otherMouseDragged)
        }
    }

    private static func cgButton(_ button: Int) -> CGMouseButton {
        switch button {
        case 0: return .left
        case 1: return .right
        default: return .center  // the real number is set in mouseEventButtonNumber
        }
    }

    private func mouseEvent(_ type: CGEventType, button: Int, at p: CGPoint) -> CGEvent? {
        guard let e = CGEvent(mouseEventSource: source, mouseType: type, mouseCursorPosition: p,
                              mouseButton: InputInjector.cgButton(button)) else { return nil }
        e.setIntegerValueField(.mouseEventButtonNumber, value: Int64(button))
        e.flags = CGEventFlags(rawValue: mods.flags())
        return e
    }

    /// Moves the pointer (normalized coordinates). While a button is held the move is a drag. Returns the position.
    @discardableResult
    public func motion(nx: Float, ny: Float) -> CGPoint {
        let p = globalPoint(nx: nx, ny: ny, display: display)
        position = p
        if let b = primaryHeldButton(buttons) {
            if let e = mouseEvent(InputInjector.mouseTypes(b).drag, button: b, at: p) { post(e) }
        } else if let e = mouseEvent(.mouseMoved, button: 0, at: p) {
            post(e)
        }
        return p
    }

    /// Sets the held buttons to `held` at the given position: moves there, then releases and presses the difference.
    public func button(nx: Float, ny: Float, held: UInt8) {
        let p = motion(nx: nx, ny: ny)
        let now = ProcessInfo.processInfo.systemUptime
        for c in buttonChanges(from: buttons, to: held) {
            let t = InputInjector.mouseTypes(c.button)
            let count = c.down ? clicks.press(button: c.button, at: p, time: now) : clicks.release(button: c.button)
            guard let e = mouseEvent(c.down ? t.down : t.up, button: c.button, at: p) else { continue }
            e.setIntegerValueField(.mouseEventClickState, value: Int64(count))
            post(e)
            if c.down {
                buttons |= UInt8(1 << c.button)
            } else {
                buttons &= ~UInt8(1 << c.button)
            }
        }
    }

    /// Scrolls at the given position (dx, dy: 120 per notch, positive right / down).
    public func wheel(nx: Float, ny: Float, dx: Int16, dy: Int16) {
        motion(nx: nx, ny: ny)
        let d = scroll.pixels(dx: dx, dy: dy)
        if d.vertical == 0 && d.horizontal == 0 { return }
        guard let e = CGEvent(scrollWheelEvent2Source: source, units: .pixel, wheelCount: 2, wheel1: d.vertical,
                              wheel2: d.horizontal, wheel3: 0) else { return }
        e.flags = CGEventFlags(rawValue: mods.flags())
        post(e)
    }

    // MARK: Keys

    private func keyEvent(_ vk: UInt16, down: Bool, flags: UInt64) -> CGEvent? {
        guard let e = CGEvent(keyboardEventSource: source, virtualKey: CGKeyCode(vk), keyDown: down) else { return nil }
        e.flags = CGEventFlags(rawValue: flags)
        if let kt = keyboardType {
            e.setIntegerValueField(.keyboardEventKeyboardType, value: kt)
        }
        return e
    }

    /// A physical key press or release (KEY). Modifier keys are posted as flagsChanged.
    public func key(vk: UInt16, down: Bool) {
        if mods.update(vk: vk, down: down) {
            guard let e = keyEvent(vk, down: down, flags: mods.flags()) else { return }
            e.type = .flagsChanged
            post(e)
            return
        }
        var again = false
        if down {
            again = !pressedKeys.insert(vk).inserted  // the client's key repeat
        } else {
            pressedKeys.remove(vk)
        }
        if let e = keyEvent(vk, down: down, flags: mods.flags(for: vk)) {
            if again { e.setIntegerValueField(.keyboardEventAutorepeat, value: 1) }
            post(e)
        }
    }

    /// Whether a non-modifier key is currently pressed by the helper.
    public func isPressed(vk: UInt16) -> Bool { pressedKeys.contains(vk) || mods.heldKeys.contains(vk) }

    /// Types one key with or without Shift and Option (secure input keystrokes and Return/Tab of committed text). Only
    /// these are held for it: modifiers the client holds are not applied, so that the character matches the table.
    public func tap(vk: UInt16, shift: Bool, option: Bool = false) {
        var held = EventFlag.nonCoalesced
        var pressed: [(vk: UInt16, before: UInt64)] = []
        for (on, mod, flag) in [(shift, VK.shift, EventFlag.shift | EventFlag.deviceLeftShift),
                                (option, VK.option, EventFlag.alternate | EventFlag.deviceLeftAlternate)] where on {
            pressed.append((vk: mod, before: held))
            held |= flag
            if let e = keyEvent(mod, down: true, flags: held) {
                e.type = .flagsChanged
                post(e)
            }
        }
        let f = held | ModifierState.keyFlags(vk)
        if let e = keyEvent(vk, down: true, flags: f) { post(e) }
        if let e = keyEvent(vk, down: false, flags: f) { post(e) }
        for m in pressed.reversed() {
            if let e = keyEvent(m.vk, down: false, flags: m.before) {
                e.type = .flagsChanged
                post(e)
            }
        }
    }

    /// Types up to 20 UTF-16 units as one key-down/key-up pair carrying a Unicode string (the keyevent method).
    public func typeUnicode(_ units: [UInt16]) {
        guard !units.isEmpty else { return }
        for down in [true, false] {
            guard let e = keyEvent(0, down: down, flags: EventFlag.nonCoalesced) else { continue }
            units.withUnsafeBufferPointer { buf in
                e.keyboardSetUnicodeString(stringLength: buf.count, unicodeString: buf.baseAddress)
            }
            post(e)
        }
    }

    /// Command-V (the clipboard method). Uses the ANSI V position, which is V on the US and JIS layouts.
    public func paste() {
        let cmd = EventFlag.nonCoalesced | EventFlag.command | EventFlag.deviceLeftCommand
        if let e = keyEvent(VK.command, down: true, flags: cmd) {
            e.type = .flagsChanged
            post(e)
        }
        if let e = keyEvent(VK.ansiV, down: true, flags: cmd) { post(e) }
        if let e = keyEvent(VK.ansiV, down: false, flags: cmd) { post(e) }
        if let e = keyEvent(VK.command, down: false, flags: EventFlag.nonCoalesced) {
            e.type = .flagsChanged
            post(e)
        }
    }

    /// Releases every key and button the helper pressed. Returns how many keys and buttons were released (no key
    /// names: they could reveal what was typed).
    @discardableResult
    public func releaseAll() -> (keys: Int, buttons: Int) {
        var nk = 0
        for vk in pressedKeys.sorted() {
            if let e = keyEvent(vk, down: false, flags: mods.flags(for: vk)) { post(e) }
            nk += 1
        }
        pressedKeys.removeAll()
        for vk in mods.heldKeys {
            _ = mods.update(vk: vk, down: false)
            if let e = keyEvent(vk, down: false, flags: mods.flags()) {
                e.type = .flagsChanged
                post(e)
            }
            nk += 1
        }
        var nb = 0
        for c in buttonChanges(from: buttons, to: 0) {
            if let e = mouseEvent(InputInjector.mouseTypes(c.button).up, button: c.button, at: position) {
                e.setIntegerValueField(.mouseEventClickState, value: Int64(clicks.release(button: c.button)))
                post(e)
            }
            nb += 1
        }
        buttons = 0
        clicks.reset()
        return (nk, nb)
    }
}

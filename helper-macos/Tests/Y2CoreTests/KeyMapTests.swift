import XCTest
@testable import Y2Core

final class KeyMapTests: XCTestCase {
    /// Every code of helper-linux/internal/keymap/keymap.go (the table the gateway's clients are written against).
    /// When a code is added there, add it here and either map it or list it in KeyMap.unsupported.
    static let linuxCodes = """
        KeyA KeyB KeyC KeyD KeyE KeyF KeyG KeyH KeyI KeyJ KeyK KeyL KeyM KeyN KeyO KeyP KeyQ KeyR KeyS KeyT KeyU KeyV \
        KeyW KeyX KeyY KeyZ Digit1 Digit2 Digit3 Digit4 Digit5 Digit6 Digit7 Digit8 Digit9 Digit0 Enter Escape \
        Backspace Tab Space Minus Equal BracketLeft BracketRight Backslash Semicolon Quote Backquote Comma Period Slash \
        CapsLock IntlBackslash F1 F2 F3 F4 F5 F6 F7 F8 F9 F10 F11 F12 F13 F14 F15 F16 F17 F18 F19 F20 F21 F22 F23 F24 \
        PrintScreen ScrollLock Pause Insert Home PageUp Delete End PageDown ArrowRight ArrowLeft ArrowDown ArrowUp \
        ContextMenu Power NumLock NumpadDivide NumpadMultiply NumpadSubtract NumpadAdd NumpadEnter NumpadDecimal \
        NumpadEqual NumpadComma Numpad1 Numpad2 Numpad3 Numpad4 Numpad5 Numpad6 Numpad7 Numpad8 Numpad9 Numpad0 \
        NumpadParenLeft NumpadParenRight ControlLeft ShiftLeft AltLeft MetaLeft ControlRight ShiftRight AltRight \
        MetaRight IntlRo IntlYen KanaMode Convert NonConvert Lang1 Lang2 Lang3 Lang4 Lang5 AudioVolumeMute \
        AudioVolumeDown AudioVolumeUp MediaTrackNext MediaPlayPause MediaTrackPrevious MediaStop BrowserBack \
        BrowserForward BrowserRefresh BrowserHome BrowserSearch BrowserFavorites BrowserStop Help Again Undo Copy Paste \
        Cut Find Open Props Sleep WakeUp Eject LaunchMail
        """.split(separator: " ").map(String.init)

    func testLinuxListIsComplete() {
        XCTAssertEqual(KeyMapTests.linuxCodes.count, 159)
        XCTAssertEqual(Set(KeyMapTests.linuxCodes).count, 159)
    }

    func testParityWithLinux() {
        for code in KeyMapTests.linuxCodes {
            let mapped = KeyMap.virtualKey(code) != nil
            let skipped = KeyMap.unsupported.contains(code)
            XCTAssertTrue(mapped != skipped, "\(code): mapped \(mapped), unsupported \(skipped)")
        }
        // Nothing beyond the Linux table, so both helpers accept the same codes
        let linux = Set(KeyMapTests.linuxCodes)
        for code in KeyMap.table.keys {
            XCTAssertTrue(linux.contains(code), "\(code) is not in the Linux table")
        }
        for code in KeyMap.unsupported {
            XCTAssertTrue(linux.contains(code), "\(code) is not in the Linux table")
        }
    }

    func testVirtualKeysAreUnique() {
        var seen: [UInt16: String] = [:]
        for (code, vk) in KeyMap.table.sorted(by: { $0.key < $1.key }) where KeyMap.aliases[code] == nil {
            if let other = seen[vk] {
                XCTFail("\(code) and \(other) share virtual key \(vk)")
            }
            seen[vk] = code
        }
        for (alias, target) in KeyMap.aliases {
            XCTAssertEqual(KeyMap.table[alias], KeyMap.table[target], alias)
        }
    }

    func testKnownValues() {
        // kVK_* values from HIToolbox Events.h
        let want: [String: UInt16] = [
            "KeyA": 0x00, "KeyZ": 0x06, "KeyQ": 0x0C, "Digit1": 0x12, "Digit0": 0x1D, "Enter": 0x24, "Tab": 0x30,
            "Space": 0x31, "Backquote": 0x32, "Backspace": 0x33, "Escape": 0x35, "MetaLeft": 0x37, "ShiftLeft": 0x38,
            "CapsLock": 0x39, "AltLeft": 0x3A, "ControlLeft": 0x3B, "ShiftRight": 0x3C, "AltRight": 0x3D,
            "ControlRight": 0x3E, "MetaRight": 0x36, "IntlBackslash": 0x0A, "F1": 0x7A, "F12": 0x6F, "F13": 0x69,
            "F20": 0x5A, "Delete": 0x75, "Insert": 0x72, "Home": 0x73, "End": 0x77, "PageUp": 0x74, "PageDown": 0x79,
            "ArrowLeft": 0x7B, "ArrowRight": 0x7C, "ArrowDown": 0x7D, "ArrowUp": 0x7E, "NumpadEnter": 0x4C,
            "NumLock": 0x47, "Numpad0": 0x52, "Numpad9": 0x5C, "NumpadEqual": 0x51,
            // JIS keys
            "IntlYen": 0x5D, "IntlRo": 0x5E, "NumpadComma": 0x5F, "Lang1": 0x68, "Lang2": 0x66, "KanaMode": 0x68,
            "AudioVolumeUp": 0x48, "AudioVolumeDown": 0x49, "AudioVolumeMute": 0x4A,
        ]
        for (code, vk) in want {
            XCTAssertEqual(KeyMap.virtualKey(code), vk, code)
        }
        XCTAssertNil(KeyMap.virtualKey("PrintScreen"))
        XCTAssertNil(KeyMap.virtualKey("NoSuchKey"))
    }

    func testLogNameMasksCharacterKeys() {
        XCTAssertEqual(KeyMap.logName("KeyA"), KeyMap.maskedKey)
        XCTAssertEqual(KeyMap.logName("Digit1"), KeyMap.maskedKey)
        XCTAssertEqual(KeyMap.logName("Semicolon"), KeyMap.maskedKey)
        XCTAssertEqual(KeyMap.logName("Numpad5"), KeyMap.maskedKey)
        XCTAssertEqual(KeyMap.logName("Space"), KeyMap.maskedKey)
        XCTAssertEqual(KeyMap.logName("Enter"), "Enter")
        XCTAssertEqual(KeyMap.logName("ShiftLeft"), "ShiftLeft")
        XCTAssertEqual(KeyMap.logName("F5"), "F5")
        XCTAssertEqual(KeyMap.logName("Fx"), KeyMap.maskedKey)
    }

    func testModifierState() {
        var m = ModifierState()
        XCTAssertFalse(m.update(vk: VK.ansiA, down: true))
        XCTAssertTrue(m.update(vk: VK.shift, down: true))
        XCTAssertTrue(m.update(vk: VK.rightCommand, down: true))
        let f = m.flags()
        XCTAssertEqual(f & EventFlag.shift, EventFlag.shift)
        XCTAssertEqual(f & EventFlag.command, EventFlag.command)
        XCTAssertEqual(f & EventFlag.deviceLeftShift, EventFlag.deviceLeftShift)
        XCTAssertEqual(f & EventFlag.deviceRightCommand, EventFlag.deviceRightCommand)
        XCTAssertEqual(f & EventFlag.control, 0)
        XCTAssertEqual(m.heldKeys, [VK.rightCommand, VK.shift].sorted())
        XCTAssertTrue(m.update(vk: VK.shift, down: false))
        XCTAssertEqual(m.flags() & EventFlag.shift, 0)

        // Caps Lock toggles on each press
        XCTAssertTrue(m.update(vk: VK.capsLock, down: true))
        XCTAssertTrue(m.update(vk: VK.capsLock, down: false))
        XCTAssertTrue(m.capsLock)
        XCTAssertEqual(m.flags() & EventFlag.alphaShift, EventFlag.alphaShift)
        _ = m.update(vk: VK.capsLock, down: true)
        XCTAssertFalse(m.capsLock)

        m.reset()
        XCTAssertEqual(m.heldKeys, [])
        XCTAssertEqual(m.flags(for: VK.leftArrow) & (EventFlag.numericPad | EventFlag.secondaryFn),
                       EventFlag.numericPad | EventFlag.secondaryFn)
        XCTAssertEqual(ModifierState.keyFlags(VK.ansiA), 0)
    }
}

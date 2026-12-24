// W3C KeyboardEvent.code -> macOS virtual key code (kVK_* in Carbon's HIToolbox/Events.h).
//
// Both describe the physical position of a key, so the table does not depend on the keyboard layout. The mapping
// follows Chromium's dom_code_data.inc (the mac column). The values are written out here instead of using the Carbon
// constants so that this module needs no Carbon import and can be unit-tested anywhere; KeyMapTests compares the table
// with the codes of the Linux table (helper-linux/internal/keymap/keymap.go).

public enum VK {
    public static let ansiA: UInt16 = 0x00
    public static let ansiS: UInt16 = 0x01
    public static let ansiD: UInt16 = 0x02
    public static let ansiF: UInt16 = 0x03
    public static let ansiH: UInt16 = 0x04
    public static let ansiG: UInt16 = 0x05
    public static let ansiZ: UInt16 = 0x06
    public static let ansiX: UInt16 = 0x07
    public static let ansiC: UInt16 = 0x08
    public static let ansiV: UInt16 = 0x09
    public static let isoSection: UInt16 = 0x0A
    public static let ansiB: UInt16 = 0x0B
    public static let ansiQ: UInt16 = 0x0C
    public static let ansiW: UInt16 = 0x0D
    public static let ansiE: UInt16 = 0x0E
    public static let ansiR: UInt16 = 0x0F
    public static let ansiY: UInt16 = 0x10
    public static let ansiT: UInt16 = 0x11
    public static let ansi1: UInt16 = 0x12
    public static let ansi2: UInt16 = 0x13
    public static let ansi3: UInt16 = 0x14
    public static let ansi4: UInt16 = 0x15
    public static let ansi6: UInt16 = 0x16
    public static let ansi5: UInt16 = 0x17
    public static let ansiEqual: UInt16 = 0x18
    public static let ansi9: UInt16 = 0x19
    public static let ansi7: UInt16 = 0x1A
    public static let ansiMinus: UInt16 = 0x1B
    public static let ansi8: UInt16 = 0x1C
    public static let ansi0: UInt16 = 0x1D
    public static let ansiRightBracket: UInt16 = 0x1E
    public static let ansiO: UInt16 = 0x1F
    public static let ansiU: UInt16 = 0x20
    public static let ansiLeftBracket: UInt16 = 0x21
    public static let ansiI: UInt16 = 0x22
    public static let ansiP: UInt16 = 0x23
    public static let returnKey: UInt16 = 0x24
    public static let ansiL: UInt16 = 0x25
    public static let ansiJ: UInt16 = 0x26
    public static let ansiQuote: UInt16 = 0x27
    public static let ansiK: UInt16 = 0x28
    public static let ansiSemicolon: UInt16 = 0x29
    public static let ansiBackslash: UInt16 = 0x2A
    public static let ansiComma: UInt16 = 0x2B
    public static let ansiSlash: UInt16 = 0x2C
    public static let ansiN: UInt16 = 0x2D
    public static let ansiM: UInt16 = 0x2E
    public static let ansiPeriod: UInt16 = 0x2F
    public static let tab: UInt16 = 0x30
    public static let space: UInt16 = 0x31
    public static let ansiGrave: UInt16 = 0x32
    public static let delete: UInt16 = 0x33  // Backspace
    public static let escape: UInt16 = 0x35
    public static let rightCommand: UInt16 = 0x36
    public static let command: UInt16 = 0x37
    public static let shift: UInt16 = 0x38
    public static let capsLock: UInt16 = 0x39
    public static let option: UInt16 = 0x3A
    public static let control: UInt16 = 0x3B
    public static let rightShift: UInt16 = 0x3C
    public static let rightOption: UInt16 = 0x3D
    public static let rightControl: UInt16 = 0x3E
    public static let function: UInt16 = 0x3F
    public static let f17: UInt16 = 0x40
    public static let keypadDecimal: UInt16 = 0x41
    public static let keypadMultiply: UInt16 = 0x43
    public static let keypadPlus: UInt16 = 0x45
    public static let keypadClear: UInt16 = 0x47
    public static let volumeUp: UInt16 = 0x48
    public static let volumeDown: UInt16 = 0x49
    public static let mute: UInt16 = 0x4A
    public static let keypadDivide: UInt16 = 0x4B
    public static let keypadEnter: UInt16 = 0x4C
    public static let keypadMinus: UInt16 = 0x4E
    public static let f18: UInt16 = 0x4F
    public static let f19: UInt16 = 0x50
    public static let keypadEquals: UInt16 = 0x51
    public static let keypad0: UInt16 = 0x52
    public static let keypad1: UInt16 = 0x53
    public static let keypad2: UInt16 = 0x54
    public static let keypad3: UInt16 = 0x55
    public static let keypad4: UInt16 = 0x56
    public static let keypad5: UInt16 = 0x57
    public static let keypad6: UInt16 = 0x58
    public static let keypad7: UInt16 = 0x59
    public static let f20: UInt16 = 0x5A
    public static let keypad8: UInt16 = 0x5B
    public static let keypad9: UInt16 = 0x5C
    public static let jisYen: UInt16 = 0x5D
    public static let jisUnderscore: UInt16 = 0x5E
    public static let jisKeypadComma: UInt16 = 0x5F
    public static let f5: UInt16 = 0x60
    public static let f6: UInt16 = 0x61
    public static let f7: UInt16 = 0x62
    public static let f3: UInt16 = 0x63
    public static let f8: UInt16 = 0x64
    public static let f9: UInt16 = 0x65
    public static let jisEisu: UInt16 = 0x66
    public static let f11: UInt16 = 0x67
    public static let jisKana: UInt16 = 0x68
    public static let f13: UInt16 = 0x69
    public static let f16: UInt16 = 0x6A
    public static let f14: UInt16 = 0x6B
    public static let f10: UInt16 = 0x6D
    public static let contextualMenu: UInt16 = 0x6E
    public static let f12: UInt16 = 0x6F
    public static let f15: UInt16 = 0x71
    public static let help: UInt16 = 0x72  // the Insert position on Apple extended keyboards
    public static let home: UInt16 = 0x73
    public static let pageUp: UInt16 = 0x74
    public static let forwardDelete: UInt16 = 0x75
    public static let f4: UInt16 = 0x76
    public static let end: UInt16 = 0x77
    public static let f2: UInt16 = 0x78
    public static let pageDown: UInt16 = 0x79
    public static let f1: UInt16 = 0x7A
    public static let leftArrow: UInt16 = 0x7B
    public static let rightArrow: UInt16 = 0x7C
    public static let downArrow: UInt16 = 0x7D
    public static let upArrow: UInt16 = 0x7E
}

public enum KeyMap {
    /// The macOS virtual key code for a W3C code, or nil if there is none (the helper logs and ignores the key).
    public static func virtualKey(_ code: String) -> UInt16? { table[code] }

    /// Codes that intentionally share a virtual key with another code (checked by the uniqueness test).
    public static let aliases: [String: String] = [
        "KanaMode": "Lang1",  // JIS PC keyboards: the Katakana/Hiragana key acts as the Mac "Kana" key
    ]

    public static let table: [String: UInt16] = [
        // Letters (positions; KeyA is the position of A on the US layout)
        "KeyA": VK.ansiA, "KeyB": VK.ansiB, "KeyC": VK.ansiC, "KeyD": VK.ansiD, "KeyE": VK.ansiE, "KeyF": VK.ansiF,
        "KeyG": VK.ansiG, "KeyH": VK.ansiH, "KeyI": VK.ansiI, "KeyJ": VK.ansiJ, "KeyK": VK.ansiK, "KeyL": VK.ansiL,
        "KeyM": VK.ansiM, "KeyN": VK.ansiN, "KeyO": VK.ansiO, "KeyP": VK.ansiP, "KeyQ": VK.ansiQ, "KeyR": VK.ansiR,
        "KeyS": VK.ansiS, "KeyT": VK.ansiT, "KeyU": VK.ansiU, "KeyV": VK.ansiV, "KeyW": VK.ansiW, "KeyX": VK.ansiX,
        "KeyY": VK.ansiY, "KeyZ": VK.ansiZ,

        // Digit row
        "Digit1": VK.ansi1, "Digit2": VK.ansi2, "Digit3": VK.ansi3, "Digit4": VK.ansi4, "Digit5": VK.ansi5,
        "Digit6": VK.ansi6, "Digit7": VK.ansi7, "Digit8": VK.ansi8, "Digit9": VK.ansi9, "Digit0": VK.ansi0,

        // Symbols and editing
        "Enter": VK.returnKey, "Escape": VK.escape, "Backspace": VK.delete, "Tab": VK.tab, "Space": VK.space,
        "Minus": VK.ansiMinus, "Equal": VK.ansiEqual, "BracketLeft": VK.ansiLeftBracket,
        "BracketRight": VK.ansiRightBracket, "Backslash": VK.ansiBackslash, "Semicolon": VK.ansiSemicolon,
        "Quote": VK.ansiQuote, "Backquote": VK.ansiGrave, "Comma": VK.ansiComma, "Period": VK.ansiPeriod,
        "Slash": VK.ansiSlash, "CapsLock": VK.capsLock, "IntlBackslash": VK.isoSection,

        // Function keys (macOS has F1 to F20)
        "F1": VK.f1, "F2": VK.f2, "F3": VK.f3, "F4": VK.f4, "F5": VK.f5, "F6": VK.f6, "F7": VK.f7, "F8": VK.f8,
        "F9": VK.f9, "F10": VK.f10, "F11": VK.f11, "F12": VK.f12, "F13": VK.f13, "F14": VK.f14, "F15": VK.f15,
        "F16": VK.f16, "F17": VK.f17, "F18": VK.f18, "F19": VK.f19, "F20": VK.f20,

        // Control and navigation
        "Insert": VK.help, "Home": VK.home, "PageUp": VK.pageUp, "Delete": VK.forwardDelete, "End": VK.end,
        "PageDown": VK.pageDown, "ArrowRight": VK.rightArrow, "ArrowLeft": VK.leftArrow, "ArrowDown": VK.downArrow,
        "ArrowUp": VK.upArrow, "ContextMenu": VK.contextualMenu,

        // Numpad (NumLock is the Clear key of Apple keypads)
        "NumLock": VK.keypadClear, "NumpadDivide": VK.keypadDivide, "NumpadMultiply": VK.keypadMultiply,
        "NumpadSubtract": VK.keypadMinus, "NumpadAdd": VK.keypadPlus, "NumpadEnter": VK.keypadEnter,
        "NumpadDecimal": VK.keypadDecimal, "NumpadEqual": VK.keypadEquals, "NumpadComma": VK.jisKeypadComma,
        "Numpad1": VK.keypad1, "Numpad2": VK.keypad2, "Numpad3": VK.keypad3, "Numpad4": VK.keypad4,
        "Numpad5": VK.keypad5, "Numpad6": VK.keypad6, "Numpad7": VK.keypad7, "Numpad8": VK.keypad8,
        "Numpad9": VK.keypad9, "Numpad0": VK.keypad0,

        // Modifiers (Meta is Command, Alt is Option, as the client sends them)
        "ControlLeft": VK.control, "ShiftLeft": VK.shift, "AltLeft": VK.option, "MetaLeft": VK.command,
        "ControlRight": VK.rightControl, "ShiftRight": VK.rightShift, "AltRight": VK.rightOption,
        "MetaRight": VK.rightCommand,

        // Japanese keys
        "IntlRo": VK.jisUnderscore, "IntlYen": VK.jisYen, "Lang1": VK.jisKana, "Lang2": VK.jisEisu,
        "KanaMode": VK.jisKana,

        // Media
        "AudioVolumeMute": VK.mute, "AudioVolumeDown": VK.volumeDown, "AudioVolumeUp": VK.volumeUp,
    ]

    /// Codes of the Linux table that have no macOS virtual key (no such key on Mac keyboards, or system-defined media
    /// and browser keys that are not keyboard events on macOS). The helper ignores them.
    public static let unsupported: Set<String> = [
        "F21", "F22", "F23", "F24", "PrintScreen", "ScrollLock", "Pause", "Power",
        "NumpadParenLeft", "NumpadParenRight", "Convert", "NonConvert", "Lang3", "Lang4", "Lang5",
        "MediaTrackNext", "MediaPlayPause", "MediaTrackPrevious", "MediaStop",
        "BrowserBack", "BrowserForward", "BrowserRefresh", "BrowserHome", "BrowserSearch", "BrowserFavorites",
        "BrowserStop", "Help", "Again", "Undo", "Copy", "Paste", "Cut", "Find", "Open", "Props",
        "Sleep", "WakeUp", "Eject", "LaunchMail",
    ]

    /// Keys whose names may appear in logs (they do not enter characters); every other key is logged as maskedKey,
    /// like helper-linux's keymap.LogName.
    public static func logName(_ code: String) -> String {
        if nonCharacter.contains(code) { return code }
        if code.hasPrefix("F"), let n = Int(code.dropFirst()), n >= 1, n <= 24 { return code }
        return maskedKey
    }

    public static let maskedKey = "(char-key)"

    static let nonCharacter: Set<String> = [
        "Enter", "Escape", "Backspace", "Tab", "CapsLock", "NumLock", "ScrollLock", "PrintScreen", "Pause",
        "Insert", "Home", "PageUp", "Delete", "End", "PageDown", "ArrowRight", "ArrowLeft", "ArrowDown", "ArrowUp",
        "ContextMenu", "Power", "NumpadEnter",
        "ControlLeft", "ShiftLeft", "AltLeft", "MetaLeft", "ControlRight", "ShiftRight", "AltRight", "MetaRight",
        "KanaMode", "Convert", "NonConvert", "Lang1", "Lang2",
        // not Backquote: it enters a character on layouts other than JIS
    ]
}

/// CGEventFlags bit values (CGEventTypes.h), written out so that this module needs no CoreGraphics types.
public enum EventFlag {
    public static let alphaShift: UInt64 = 0x0001_0000
    public static let shift: UInt64 = 0x0002_0000
    public static let control: UInt64 = 0x0004_0000
    public static let alternate: UInt64 = 0x0008_0000
    public static let command: UInt64 = 0x0010_0000
    public static let numericPad: UInt64 = 0x0020_0000
    public static let secondaryFn: UInt64 = 0x0080_0000
    /// NX_NONCOALSESCEDMASK: set on every event from a real device.
    public static let nonCoalesced: UInt64 = 0x0000_0100
    // Device-dependent left/right bits (IOLLEvent.h NX_DEVICE*KEYMASK)
    public static let deviceLeftControl: UInt64 = 0x0000_0001
    public static let deviceLeftShift: UInt64 = 0x0000_0002
    public static let deviceRightShift: UInt64 = 0x0000_0004
    public static let deviceLeftCommand: UInt64 = 0x0000_0008
    public static let deviceRightCommand: UInt64 = 0x0000_0010
    public static let deviceLeftAlternate: UInt64 = 0x0000_0020
    public static let deviceRightAlternate: UInt64 = 0x0000_0040
    public static let deviceRightControl: UInt64 = 0x0000_2000
}

/// Which modifier a virtual key is, and its flag bits.
public struct ModifierKey: Equatable {
    public let flag: UInt64
    public let deviceFlag: UInt64

    /// nil if vk is not a modifier key. Caps Lock is handled separately (it toggles).
    public static func of(_ vk: UInt16) -> ModifierKey? {
        switch vk {
        case VK.shift: return ModifierKey(flag: EventFlag.shift, deviceFlag: EventFlag.deviceLeftShift)
        case VK.rightShift: return ModifierKey(flag: EventFlag.shift, deviceFlag: EventFlag.deviceRightShift)
        case VK.control: return ModifierKey(flag: EventFlag.control, deviceFlag: EventFlag.deviceLeftControl)
        case VK.rightControl: return ModifierKey(flag: EventFlag.control, deviceFlag: EventFlag.deviceRightControl)
        case VK.option: return ModifierKey(flag: EventFlag.alternate, deviceFlag: EventFlag.deviceLeftAlternate)
        case VK.rightOption: return ModifierKey(flag: EventFlag.alternate, deviceFlag: EventFlag.deviceRightAlternate)
        case VK.command: return ModifierKey(flag: EventFlag.command, deviceFlag: EventFlag.deviceLeftCommand)
        case VK.rightCommand: return ModifierKey(flag: EventFlag.command, deviceFlag: EventFlag.deviceRightCommand)
        default: return nil
        }
    }
}

/// The modifier state the helper keeps for the events it posts (docs/HELPER-MACOS.md section 5: modifier keys are
/// posted as flagsChanged and every event carries the current flags).
public struct ModifierState: Equatable {
    private var held: Set<UInt16> = []
    public private(set) var capsLock = false

    public init() {}

    /// Updates the state for a key press or release. Returns true if vk is a modifier (post it as flagsChanged).
    public mutating func update(vk: UInt16, down: Bool) -> Bool {
        if vk == VK.capsLock {
            if down { capsLock.toggle() }
            return true
        }
        guard ModifierKey.of(vk) != nil else { return false }
        if down {
            held.insert(vk)
        } else {
            held.remove(vk)
        }
        return true
    }

    /// The modifier keys currently held (for release_all).
    public var heldKeys: [UInt16] { held.sorted() }

    public mutating func reset() {
        held.removeAll()
    }

    /// The flags for an event of key vk (nil for pointer events).
    public func flags(for vk: UInt16? = nil) -> UInt64 {
        var f = EventFlag.nonCoalesced
        for k in held {
            if let m = ModifierKey.of(k) {
                f |= m.flag | m.deviceFlag
            }
        }
        if capsLock { f |= EventFlag.alphaShift }
        if let v = vk { f |= ModifierState.keyFlags(v) }
        return f
    }

    /// Flags real keyboards set on some keys: numeric pad on keypad and arrow keys, secondary Fn on function,
    /// navigation and arrow keys.
    public static func keyFlags(_ vk: UInt16) -> UInt64 {
        switch vk {
        case VK.leftArrow, VK.rightArrow, VK.upArrow, VK.downArrow:
            return EventFlag.numericPad | EventFlag.secondaryFn
        case VK.home, VK.end, VK.pageUp, VK.pageDown, VK.forwardDelete, VK.help,
             VK.f1, VK.f2, VK.f3, VK.f4, VK.f5, VK.f6, VK.f7, VK.f8, VK.f9, VK.f10, VK.f11, VK.f12, VK.f13, VK.f14,
             VK.f15, VK.f16, VK.f17, VK.f18, VK.f19, VK.f20:
            return EventFlag.secondaryFn
        case VK.keypad0, VK.keypad1, VK.keypad2, VK.keypad3, VK.keypad4, VK.keypad5, VK.keypad6, VK.keypad7,
             VK.keypad8, VK.keypad9, VK.keypadDecimal, VK.keypadMultiply, VK.keypadPlus, VK.keypadClear,
             VK.keypadDivide, VK.keypadEnter, VK.keypadMinus, VK.keypadEquals, VK.jisKeypadComma:
            return EventFlag.numericPad
        default:
            return 0
        }
    }
}

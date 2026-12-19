// Secure input scenes on macOS (docs/SECURE-INPUT.md section 4, docs/HELPER-MACOS.md section 6) and the counting of
// injected input (CONTROL input_counts). Pure logic: the helper feeds in what the system reports.

import Y2IPC

/// The lock state of the login session (CGSessionCopyCurrentDictionary).
public enum LockState: Equatable {
    case unlocked
    case locked
    /// The session dictionary could not be read.
    case unknown
}

/// The scene from the lock state and Secure Event Input (IsSecureEventInputEnabled). The lock screen wins.
public func inputScene(lock: LockState, secureEventInput: Bool) -> String {
    switch lock {
    case .locked: return Scene.locked
    case .unknown: return Scene.unknown
    case .unlocked: return secureEventInput ? Scene.password : Scene.normal
    }
}

/// What the helper does with KEY and TEXT in a scene.
public enum InputRoute: Equatable {
    /// The normal path (the selected text method).
    case normal
    /// The normal path, but never through the clipboard (lock state unknown, SECURE-INPUT.md section 2).
    case normalWithoutClipboard
    /// Committed text is typed as keystrokes on the host layout (password fields).
    case keystrokes
    /// Not injected at all (macOS D5: the lock screen is not handled in the first version).
    case refuse
}

public func route(scene: String) -> InputRoute {
    switch scene {
    case Scene.locked: return .refuse
    case Scene.password: return .keystrokes
    case Scene.unknown: return .normalWithoutClipboard
    default: return .normal
    }
}

/// Whether input in this scene must never be counted or logged (only as secure_input_sends).
public func isSecureScene(_ scene: String) -> Bool { scene == Scene.locked || scene == Scene.password }

/// One step of typing a committed text as keystrokes.
public struct KeyPress: Equatable {
    public let vk: UInt16
    public let shift: Bool

    public init(vk: UInt16, shift: Bool) {
        self.vk = vk
        self.shift = shift
    }
}

/// Converts committed text into keystrokes for the host layout ("us" or "jp"). Newline and tab become Return and
/// Tab. Returns nil if any character cannot be typed on that layout: nothing of the text is typed then (the client is
/// told with secure_input_refused).
public func secureKeystrokes(_ text: String, layout: String, table: KeyChars) -> [KeyPress]? {
    var out: [KeyPress] = []
    for r in text.unicodeScalars {
        switch r.value {
        case 0x0A:
            out.append(KeyPress(vk: VK.returnKey, shift: false))
        case 0x09:
            out.append(KeyPress(vk: VK.tab, shift: false))
        default:
            guard let k = table.lookup(layout: layout, r), let vk = KeyMap.virtualKey(k.code) else { return nil }
            out.append(KeyPress(vk: vk, shift: k.shift))
        }
    }
    return out.isEmpty ? nil : out
}

/// Counts of injected input since the previous input_counts_request. Input in secure scenes is never counted as keys
/// or characters: each secure scene episode in which something was typed counts once as secure_input_sends.
///
/// Not thread-safe: the helper calls it under the lock that guards the scene.
public struct InputCounter {
    private var counts = InputCounts()
    private var episodeCounted = false

    public init() {}

    /// The scene changed. Leaving the secure scenes ends the episode.
    public mutating func sceneChanged(to scene: String) {
        if !isSecureScene(scene) {
            episodeCounted = false
        }
    }

    /// Something was typed in a secure scene (a key or a committed text).
    public mutating func secureInput() {
        if !episodeCounted {
            counts.secureInputSends += 1
            episodeCounted = true
        }
    }

    /// A key press in the normal scenes (releases are not counted, as on Linux).
    public mutating func key() {
        counts.keys += 1
    }

    /// A committed text in the normal scenes, by method.
    public mutating func text(method: String, characters: Int) {
        let n = UInt64(max(0, characters))
        if method == TextMethod.clipboard {
            counts.textClipboard += 1
            counts.textClipboardChars += n
        } else if method == TextMethod.keyEvent {
            counts.textKeyEvent += 1
            counts.textKeyEventChars += n
        } else {
            counts.textIBus += 1
            counts.textIBusChars += n
        }
    }

    /// Returns the counts and starts again from zero.
    public mutating func take() -> InputCounts {
        let c = counts
        counts = InputCounts()
        return c
    }
}

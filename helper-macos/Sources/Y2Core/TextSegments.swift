// Splitting committed text for the keyevent method (docs/HELPER-MACOS.md section 6, option A): each key event can
// carry at most 20 UTF-16 units (CGEventKeyboardSetUnicodeString). Newline and tab are sent as the Return and Tab keys
// so that applications treat them as keys.

/// One piece of committed text to inject.
public enum TextSegment: Equatable {
    /// UTF-16 units for one key-down/key-up pair (1 to maxUnits units; never splits a surrogate pair).
    case unicode([UInt16])
    /// A key press (Return or Tab).
    case key(UInt16)
}

/// The largest number of UTF-16 units one event carries.
public let maxUnicodeUnitsPerEvent = 20

/// Splits text into segments. Characters (grapheme clusters) are kept together when they fit in one event, so that
/// combining sequences and emoji with modifiers arrive in one piece; a longer cluster is split between scalars.
public func textSegments(_ text: String, maxUnits: Int = maxUnicodeUnitsPerEvent) -> [TextSegment] {
    var out: [TextSegment] = []
    var cur: [UInt16] = []
    func flush() {
        if !cur.isEmpty {
            out.append(.unicode(cur))
            cur = []
        }
    }
    for ch in text {
        if ch == "\n" || ch == "\r\n" {
            flush()
            out.append(.key(VK.returnKey))
            continue
        }
        if ch == "\t" {
            flush()
            out.append(.key(VK.tab))
            continue
        }
        let units = Array(String(ch).utf16)
        if units.count <= maxUnits {
            if cur.count + units.count > maxUnits { flush() }
            cur.append(contentsOf: units)
            continue
        }
        // A cluster longer than one event: split between scalars
        flush()
        for s in String(ch).unicodeScalars {
            let u = Array(String(Character(s)).utf16)
            if cur.count + u.count > maxUnits { flush() }
            cur.append(contentsOf: u)
        }
        flush()
    }
    flush()
    return out
}

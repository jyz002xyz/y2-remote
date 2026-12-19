// The table of characters that can be typed as keystrokes on a host keyboard layout (ipc/keychars/keychars.json, the
// single source shared with the web client's key-input field and helper-linux). The helper does not keep a copy: the
// app bundle carries the JSON file (helper-macos/scripts/make-app.sh copies it into Contents/Resources) and the tests
// read it from the repository.

import Foundation
import Y2IPC

/// One keystroke: the physical key (KeyboardEvent.code, US layout names) and whether Shift is held.
public struct KeyStroke: Equatable {
    public let code: String
    public let shift: Bool

    public init(code: String, shift: Bool) {
        self.code = code
        self.shift = shift
    }
}

public struct KeyCharsError: Error, Equatable, CustomStringConvertible {
    public let message: String
    public var description: String { "keychars: " + message }
}

public struct KeyChars {
    private let symbols: [String: [Unicode.Scalar: KeyStroke]]

    /// The known layouts, sorted.
    public var layouts: [String] { symbols.keys.sorted() }

    /// Parses and checks the table like ipc/keychars (known fields only, every key exactly one character that is not
    /// an ASCII letter or digit, a plausible code, lowercase layout names).
    public init(json: [UInt8]) throws {
        let root: JSONValue
        do {
            root = try StrictJSON.parse(json)
        } catch let e as JSONError {
            throw KeyCharsError(message: e.message)
        }
        guard case .object(let top) = root else { throw KeyCharsError(message: "not an object") }
        for k in top.keys where k != "comment" && k != "layouts" {
            throw KeyCharsError(message: "unknown field \"\(k)\"")
        }
        if let c = top["comment"] {
            guard case .array(let a) = c, a.allSatisfy({ if case .string = $0 { return true } else { return false } })
            else { throw KeyCharsError(message: "comment is not a list of strings") }
        }
        guard case .object(let layouts)? = top["layouts"], !layouts.isEmpty else {
            throw KeyCharsError(message: "no layouts")
        }
        var out: [String: [Unicode.Scalar: KeyStroke]] = [:]
        for (layout, v) in layouts {
            guard !layout.isEmpty, layout.unicodeScalars.allSatisfy({ $0.value >= 0x61 && $0.value <= 0x7A }) else {
                throw KeyCharsError(message: "invalid layout name \"\(layout)\"")
            }
            guard case .object(let entries) = v else { throw KeyCharsError(message: "\(layout) is not an object") }
            var t: [Unicode.Scalar: KeyStroke] = [:]
            for (ch, e) in entries {
                let scalars = Array(ch.unicodeScalars)
                guard scalars.count == 1 else { throw KeyCharsError(message: "\(layout): a key is not one character") }
                let r = scalars[0]
                if KeyChars.isLetterOrDigit(r) {
                    throw KeyCharsError(message: "\(layout): letters and digits are not listed")
                }
                guard case .object(let f) = e else { throw KeyCharsError(message: "\(layout): entry is not an object") }
                for k in f.keys where k != "code" && k != "shift" {
                    throw KeyCharsError(message: "\(layout): unknown field \"\(k)\"")
                }
                guard case .string(let code)? = f["code"], !code.isEmpty,
                      code.unicodeScalars.allSatisfy({ KeyChars.isLetterOrDigit($0) }) else {
                    throw KeyCharsError(message: "\(layout): invalid code")
                }
                var shift = false
                if let s = f["shift"] {
                    switch s {
                    case .bool(let b): shift = b
                    case .null: shift = false
                    default: throw KeyCharsError(message: "\(layout): shift is not a boolean")
                    }
                }
                t[r] = KeyStroke(code: code, shift: shift)
            }
            out[layout] = t
        }
        symbols = out
    }

    /// Loads the table from a file.
    public init(contentsOf url: URL) throws {
        let d = try Data(contentsOf: url)
        try self.init(json: [UInt8](d))
    }

    static func isLetterOrDigit(_ r: Unicode.Scalar) -> Bool {
        let v = r.value
        return (v >= 0x61 && v <= 0x7A) || (v >= 0x41 && v <= 0x5A) || (v >= 0x30 && v <= 0x39)
    }

    /// The keystroke that types r on layout, or nil if r cannot be typed there (kana, kanji, other symbols, control
    /// characters) or the layout is unknown.
    public func lookup(layout: String, _ r: Unicode.Scalar) -> KeyStroke? {
        guard let t = symbols[layout] else { return nil }
        let v = r.value
        switch v {
        case 0x61...0x7A:
            return KeyStroke(code: "Key" + String(Character(Unicode.Scalar(v - 0x20)!)), shift: false)
        case 0x41...0x5A:
            return KeyStroke(code: "Key" + String(Character(r)), shift: true)
        case 0x30...0x39:
            return KeyStroke(code: "Digit" + String(Character(r)), shift: false)
        default:
            return t[r]
        }
    }
}

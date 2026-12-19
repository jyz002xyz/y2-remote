// Strict JSON for IPC payloads (docs/IPC.md section 4: valid UTF-8, no unknown fields, no data after the value).
//
// Foundation's JSONSerialization and JSONDecoder are not used: they cannot tell 1 from 1.0, accept unknown fields and
// escape differently from Go. This parser keeps number literals as written so that integer fields can be read exactly
// like Go's encoding/json (no fraction, no exponent, no overflow), and the writer escapes strings exactly like Go's
// json.Marshal, so frames are byte-for-byte the same as the Go encoder's.

/// A parsed JSON value. Numbers keep their literal text.
public indirect enum JSONValue: Equatable {
    case null
    case bool(Bool)
    case number(String)
    case string(String)
    case array([JSONValue])
    case object([String: JSONValue])
}

public struct JSONError: Error, Equatable, CustomStringConvertible {
    public let message: String
    public init(_ message: String) { self.message = message }
    public var description: String { message }
}

/// Reports whether b is well-formed UTF-8 (no overlong forms, no surrogates, nothing above U+10FFFF).
public func isValidUTF8(_ b: [UInt8]) -> Bool {
    var i = 0
    let n = b.count
    while i < n {
        let c = b[i]
        if c < 0x80 {
            i += 1
            continue
        }
        var need = 0
        var cp: UInt32 = 0
        var minimum: UInt32 = 0
        if c & 0xE0 == 0xC0 {
            need = 1
            cp = UInt32(c & 0x1F)
            minimum = 0x80
        } else if c & 0xF0 == 0xE0 {
            need = 2
            cp = UInt32(c & 0x0F)
            minimum = 0x800
        } else if c & 0xF8 == 0xF0 {
            need = 3
            cp = UInt32(c & 0x07)
            minimum = 0x10000
        } else {
            return false
        }
        if i + need >= n {
            return false
        }
        for j in 1...need {
            let d = b[i + j]
            if d & 0xC0 != 0x80 {
                return false
            }
            cp = (cp << 6) | UInt32(d & 0x3F)
        }
        if cp < minimum || cp > 0x10FFFF || (cp >= 0xD800 && cp <= 0xDFFF) {
            return false
        }
        i += need + 1
    }
    return true
}

/// The strict parser.
public enum StrictJSON {
    /// Nesting limit (IPC messages nest at most three levels).
    public static let maxDepth = 16

    /// Parses exactly one JSON value; whitespace may surround it, nothing else may follow it.
    /// Duplicate object keys are rejected (Go's encoder never produces them).
    public static func parse(_ bytes: [UInt8]) throws -> JSONValue {
        guard isValidUTF8(bytes) else { throw JSONError("JSON is not valid UTF-8") }
        var p = Parser(b: bytes)
        p.skipSpace()
        let v = try p.value(depth: 0)
        p.skipSpace()
        guard p.i == bytes.count else { throw JSONError("extra data after JSON") }
        return v
    }

    private struct Parser {
        let b: [UInt8]
        var i = 0

        init(b: [UInt8]) { self.b = b }

        mutating func skipSpace() {
            while i < b.count, b[i] == 0x20 || b[i] == 0x09 || b[i] == 0x0A || b[i] == 0x0D {
                i += 1
            }
        }

        mutating func expectLiteral(_ s: String) throws {
            let lit = Array(s.utf8)
            guard i + lit.count <= b.count, Array(b[i..<(i + lit.count)]) == lit else {
                throw JSONError("invalid literal at offset \(i)")
            }
            i += lit.count
        }

        mutating func value(depth: Int) throws -> JSONValue {
            guard depth <= StrictJSON.maxDepth else { throw JSONError("JSON nested too deeply") }
            guard i < b.count else { throw JSONError("unexpected end of JSON") }
            switch b[i] {
            case UInt8(ascii: "{"):
                return try object(depth: depth)
            case UInt8(ascii: "["):
                return try array(depth: depth)
            case UInt8(ascii: "\""):
                return .string(try string())
            case UInt8(ascii: "t"):
                try expectLiteral("true")
                return .bool(true)
            case UInt8(ascii: "f"):
                try expectLiteral("false")
                return .bool(false)
            case UInt8(ascii: "n"):
                try expectLiteral("null")
                return .null
            default:
                return .number(try number())
            }
        }

        mutating func object(depth: Int) throws -> JSONValue {
            i += 1  // {
            var out: [String: JSONValue] = [:]
            skipSpace()
            if i < b.count, b[i] == UInt8(ascii: "}") {
                i += 1
                return .object(out)
            }
            while true {
                skipSpace()
                guard i < b.count, b[i] == UInt8(ascii: "\"") else { throw JSONError("expected an object key") }
                let k = try string()
                skipSpace()
                guard i < b.count, b[i] == UInt8(ascii: ":") else { throw JSONError("expected ':'") }
                i += 1
                skipSpace()
                let v = try value(depth: depth + 1)
                guard out[k] == nil else { throw JSONError("duplicate key \"\(k)\"") }
                out[k] = v
                skipSpace()
                guard i < b.count else { throw JSONError("unexpected end of JSON") }
                if b[i] == UInt8(ascii: ",") {
                    i += 1
                    continue
                }
                guard b[i] == UInt8(ascii: "}") else { throw JSONError("expected ',' or '}'") }
                i += 1
                return .object(out)
            }
        }

        mutating func array(depth: Int) throws -> JSONValue {
            i += 1  // [
            var out: [JSONValue] = []
            skipSpace()
            if i < b.count, b[i] == UInt8(ascii: "]") {
                i += 1
                return .array(out)
            }
            while true {
                skipSpace()
                out.append(try value(depth: depth + 1))
                skipSpace()
                guard i < b.count else { throw JSONError("unexpected end of JSON") }
                if b[i] == UInt8(ascii: ",") {
                    i += 1
                    continue
                }
                guard b[i] == UInt8(ascii: "]") else { throw JSONError("expected ',' or ']'") }
                i += 1
                return .array(out)
            }
        }

        mutating func hex4() throws -> UInt32 {
            guard i + 4 <= b.count else { throw JSONError("truncated \\u escape") }
            var v: UInt32 = 0
            for _ in 0..<4 {
                let c = b[i]
                var d: UInt32
                switch c {
                case UInt8(ascii: "0")...UInt8(ascii: "9"): d = UInt32(c - UInt8(ascii: "0"))
                case UInt8(ascii: "a")...UInt8(ascii: "f"): d = UInt32(c - UInt8(ascii: "a")) + 10
                case UInt8(ascii: "A")...UInt8(ascii: "F"): d = UInt32(c - UInt8(ascii: "A")) + 10
                default: throw JSONError("invalid \\u escape")
                }
                v = v * 16 + d
                i += 1
            }
            return v
        }

        static func appendScalar(_ v: UInt32, to out: inout [UInt8]) {
            let s = Unicode.Scalar(v) ?? Unicode.Scalar(0xFFFD as UInt32)!
            out.append(contentsOf: Array(String(Character(s)).utf8))
        }

        mutating func string() throws -> String {
            i += 1  // opening quote
            var out: [UInt8] = []
            while true {
                guard i < b.count else { throw JSONError("unterminated string") }
                let c = b[i]
                if c == UInt8(ascii: "\"") {
                    i += 1
                    break
                }
                if c < 0x20 {
                    throw JSONError("control character in string")
                }
                if c != UInt8(ascii: "\\") {
                    out.append(c)
                    i += 1
                    continue
                }
                i += 1
                guard i < b.count else { throw JSONError("unterminated escape") }
                let e = b[i]
                i += 1
                switch e {
                case UInt8(ascii: "\""): out.append(0x22)
                case UInt8(ascii: "\\"): out.append(0x5C)
                case UInt8(ascii: "/"): out.append(0x2F)
                case UInt8(ascii: "b"): out.append(0x08)
                case UInt8(ascii: "f"): out.append(0x0C)
                case UInt8(ascii: "n"): out.append(0x0A)
                case UInt8(ascii: "r"): out.append(0x0D)
                case UInt8(ascii: "t"): out.append(0x09)
                case UInt8(ascii: "u"):
                    let u = try hex4()
                    if u >= 0xD800 && u < 0xDC00 {
                        // A high surrogate must be followed by \u and a low surrogate; otherwise it becomes U+FFFD
                        // (the same as Go)
                        if i + 6 <= b.count, b[i] == UInt8(ascii: "\\"), b[i + 1] == UInt8(ascii: "u") {
                            let save = i
                            i += 2
                            let lo = try hex4()
                            if lo >= 0xDC00 && lo < 0xE000 {
                                Parser.appendScalar(0x10000 + ((u - 0xD800) << 10) + (lo - 0xDC00), to: &out)
                                continue
                            }
                            i = save
                        }
                        Parser.appendScalar(0xFFFD, to: &out)
                    } else if u >= 0xDC00 && u < 0xE000 {
                        Parser.appendScalar(0xFFFD, to: &out)
                    } else {
                        Parser.appendScalar(u, to: &out)
                    }
                default:
                    throw JSONError("invalid escape")
                }
            }
            return String(decoding: out, as: UTF8.self)
        }

        static func isDigit(_ c: UInt8) -> Bool { c >= UInt8(ascii: "0") && c <= UInt8(ascii: "9") }

        /// -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?
        mutating func number() throws -> String {
            let start = i
            if i < b.count, b[i] == UInt8(ascii: "-") { i += 1 }
            guard i < b.count, Parser.isDigit(b[i]) else { throw JSONError("invalid value at offset \(start)") }
            if b[i] == UInt8(ascii: "0") {
                i += 1
            } else {
                while i < b.count, Parser.isDigit(b[i]) { i += 1 }
            }
            if i < b.count, b[i] == UInt8(ascii: ".") {
                i += 1
                guard i < b.count, Parser.isDigit(b[i]) else { throw JSONError("invalid number") }
                while i < b.count, Parser.isDigit(b[i]) { i += 1 }
            }
            if i < b.count, b[i] == UInt8(ascii: "e") || b[i] == UInt8(ascii: "E") {
                i += 1
                if i < b.count, b[i] == UInt8(ascii: "+") || b[i] == UInt8(ascii: "-") { i += 1 }
                guard i < b.count, Parser.isDigit(b[i]) else { throw JSONError("invalid number") }
                while i < b.count, Parser.isDigit(b[i]) { i += 1 }
            }
            return String(decoding: b[start..<i], as: UTF8.self)
        }
    }
}

/// Reads the fields of one JSON object like Go's decoder with DisallowUnknownFields: unknown keys are errors, null
/// means "absent", and a value of the wrong type is an error.
public struct JSONObjectReader {
    public let fields: [String: JSONValue]

    public init(_ v: JSONValue, allowed: Set<String>) throws {
        guard case .object(let f) = v else { throw JSONError("expected a JSON object") }
        for k in f.keys where !allowed.contains(k) {
            throw JSONError("unknown field \"\(k)\"")
        }
        fields = f
    }

    private func present(_ k: String) -> JSONValue? {
        guard let v = fields[k] else { return nil }
        if case .null = v { return nil }
        return v
    }

    public func string(_ k: String) throws -> String? {
        guard let v = present(k) else { return nil }
        guard case .string(let s) = v else { throw JSONError("\(k) is not a string") }
        return s
    }

    public func bool(_ k: String) throws -> Bool? {
        guard let v = present(k) else { return nil }
        guard case .bool(let b) = v else { throw JSONError("\(k) is not a boolean") }
        return b
    }

    /// An integer literal without fraction or exponent (as Go decodes into int types).
    private func integerLiteral(_ k: String) throws -> String? {
        guard let v = present(k) else { return nil }
        guard case .number(let s) = v else { throw JSONError("\(k) is not a number") }
        guard !s.contains("."), !s.contains("e"), !s.contains("E") else { throw JSONError("\(k) is not an integer") }
        return s
    }

    public func int64(_ k: String) throws -> Int64? {
        guard let s = try integerLiteral(k) else { return nil }
        guard let n = Int64(s) else { throw JSONError("\(k) is out of range") }
        return n
    }

    public func int(_ k: String) throws -> Int? {
        guard let n = try int64(k) else { return nil }
        return Int(n)
    }

    public func uint64(_ k: String) throws -> UInt64? {
        guard let s = try integerLiteral(k) else { return nil }
        guard let n = UInt64(s) else { throw JSONError("\(k) is out of range") }
        return n
    }

    public func uint32(_ k: String) throws -> UInt32? {
        guard let n = try uint64(k) else { return nil }
        guard n <= UInt64(UInt32.max) else { throw JSONError("\(k) is out of range") }
        return UInt32(n)
    }

    public func array(_ k: String) throws -> [JSONValue]? {
        guard let v = present(k) else { return nil }
        guard case .array(let a) = v else { throw JSONError("\(k) is not an array") }
        return a
    }

    /// A string array. A null element becomes "" (as Go leaves the zero value).
    public func stringArray(_ k: String) throws -> [String]? {
        guard let a = try array(k) else { return nil }
        return try a.map { e -> String in
            switch e {
            case .null: return ""
            case .string(let s): return s
            default: throw JSONError("\(k) has a non-string element")
            }
        }
    }

    public func object(_ k: String) -> JSONValue? { present(k) }
}

/// Writes one JSON object with fields in the given order, escaping strings like Go's json.Marshal.
public struct JSONObjectWriter {
    private var out: [UInt8] = [UInt8(ascii: "{")]
    private var empty = true

    public init() {}

    private mutating func key(_ k: String) {
        if !empty { out.append(UInt8(ascii: ",")) }
        empty = false
        JSONObjectWriter.appendString(k, to: &out)
        out.append(UInt8(ascii: ":"))
    }

    public mutating func string(_ k: String, _ v: String) {
        key(k)
        JSONObjectWriter.appendString(v, to: &out)
    }

    public mutating func int(_ k: String, _ v: Int64) {
        key(k)
        out.append(contentsOf: Array(String(v).utf8))
    }

    public mutating func uint(_ k: String, _ v: UInt64) {
        key(k)
        out.append(contentsOf: Array(String(v).utf8))
    }

    public mutating func bool(_ k: String, _ v: Bool) {
        key(k)
        out.append(contentsOf: Array((v ? "true" : "false").utf8))
    }

    public mutating func strings(_ k: String, _ v: [String]) {
        key(k)
        out.append(UInt8(ascii: "["))
        for (n, s) in v.enumerated() {
            if n > 0 { out.append(UInt8(ascii: ",")) }
            JSONObjectWriter.appendString(s, to: &out)
        }
        out.append(UInt8(ascii: "]"))
    }

    /// Writes already-encoded JSON (an object or an array of objects) as the value of k.
    public mutating func raw(_ k: String, _ json: [UInt8]) {
        key(k)
        out.append(contentsOf: json)
    }

    public func finish() -> [UInt8] {
        var o = out
        o.append(UInt8(ascii: "}"))
        return o
    }

    private static let hexDigits: [UInt8] = Array("0123456789abcdef".utf8)

    /// Go's encodeState.string with escapeHTML: <, > and & become \u003c etc., U+2028 and U+2029 are escaped, control
    /// characters use \b \f \n \r \t or \u00XX.
    public static func appendString(_ s: String, to out: inout [UInt8]) {
        out.append(UInt8(ascii: "\""))
        for u in s.unicodeScalars {
            let v = u.value
            switch v {
            case 0x22:
                out.append(contentsOf: [0x5C, 0x22])
            case 0x5C:
                out.append(contentsOf: [0x5C, 0x5C])
            case 0x08:
                out.append(contentsOf: [0x5C, UInt8(ascii: "b")])
            case 0x0C:
                out.append(contentsOf: [0x5C, UInt8(ascii: "f")])
            case 0x0A:
                out.append(contentsOf: [0x5C, UInt8(ascii: "n")])
            case 0x0D:
                out.append(contentsOf: [0x5C, UInt8(ascii: "r")])
            case 0x09:
                out.append(contentsOf: [0x5C, UInt8(ascii: "t")])
            case 0x00..<0x20, 0x3C, 0x3E, 0x26:
                out.append(contentsOf: [0x5C, UInt8(ascii: "u"), UInt8(ascii: "0"), UInt8(ascii: "0"),
                                        hexDigits[Int(v >> 4)], hexDigits[Int(v & 0xF)]])
            case 0x2028, 0x2029:
                out.append(contentsOf: Array((v == 0x2028 ? "\\u2028" : "\\u2029").utf8))
            default:
                out.append(contentsOf: Array(String(Character(u)).utf8))
            }
        }
        out.append(UInt8(ascii: "\""))
    }
}

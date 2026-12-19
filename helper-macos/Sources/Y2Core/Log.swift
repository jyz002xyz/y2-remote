// A small structured logger in the format of Go's slog TextHandler (time=... level=INFO msg="..." key=value), so that
// the helper's logs read like the gateway's. Messages are English; values are for investigation only and must never
// contain input content, clipboard content, sizes or file names.

import Foundation

public final class Logger {
    public enum Level: Int, Comparable {
        case debug = -4
        case info = 0
        case warn = 4
        case error = 8

        public static func < (a: Level, b: Level) -> Bool { a.rawValue < b.rawValue }

        var name: String {
            switch self {
            case .debug: return "DEBUG"
            case .info: return "INFO"
            case .warn: return "WARN"
            case .error: return "ERROR"
            }
        }
    }

    public let minimum: Level
    private let lock = NSLock()
    private let sink: (String) -> Void
    private let formatter: ISO8601DateFormatter

    public init(minimum: Level = .info, sink: ((String) -> Void)? = nil) {
        self.minimum = minimum
        self.sink = sink ?? { FileHandle.standardError.write(Data($0.utf8)) }
        formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    }

    public func debug(_ msg: String, _ attrs: KeyValuePairs<String, Any> = [:]) { log(.debug, msg, attrs) }
    public func info(_ msg: String, _ attrs: KeyValuePairs<String, Any> = [:]) { log(.info, msg, attrs) }
    public func warn(_ msg: String, _ attrs: KeyValuePairs<String, Any> = [:]) { log(.warn, msg, attrs) }
    public func error(_ msg: String, _ attrs: KeyValuePairs<String, Any> = [:]) { log(.error, msg, attrs) }

    public func log(_ level: Level, _ msg: String, _ attrs: KeyValuePairs<String, Any>) {
        guard level >= minimum else { return }
        lock.lock()
        defer { lock.unlock() }
        var line = "time=\(formatter.string(from: Date())) level=\(level.name) msg=\(Logger.quote(msg))"
        for (k, v) in attrs {
            line += " \(k)=\(Logger.quote(String(describing: v)))"
        }
        sink(line + "\n")
    }

    /// Quotes a value when it is empty or contains spaces, quotes, '=' or control characters (like slog).
    static func quote(_ s: String) -> String {
        let needs = s.isEmpty || s.unicodeScalars.contains { $0.value <= 0x20 || $0 == "\"" || $0 == "=" || $0.value == 0x7F }
        guard needs else { return s }
        var out = "\""
        for u in s.unicodeScalars {
            switch u {
            case "\"": out += "\\\""
            case "\\": out += "\\\\"
            case "\n": out += "\\n"
            case "\r": out += "\\r"
            case "\t": out += "\\t"
            default:
                if u.value < 0x20 || u.value == 0x7F {
                    out += String(format: "\\x%02x", u.value)
                } else {
                    out.unicodeScalars.append(u)
                }
            }
        }
        return out + "\""
    }
}

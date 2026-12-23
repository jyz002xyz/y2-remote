// Command-line options of helper-macos. Flags are accepted with one or two dashes and as -flag value or -flag=value,
// like Go's flag package.

public struct HelperOptions: Equatable {
    /// IPC socket; empty means the default (<per-user temporary directory>/y2-remote/helper.sock).
    public var socket = ""
    /// The display to capture (CGDirectDisplayID); nil means the main display.
    public var display: UInt32?
    public var fps = 30
    /// Widths above this are scaled down (keeping the aspect ratio); 0 means no limit.
    public var maxWidth = 1920
    public var bitrateKbps = 4000
    /// Pixels (points on screen) scrolled per wheel notch (120). The client sends one notch per 100 pixels of the video,
    /// which are about 80 points on a Retina display captured 1920 wide: the content follows the finger.
    public var wheelPixels = 80.0
    /// auto (keyevent, with clipboard selectable), keyevent (never the clipboard) or clipboard.
    public var textMethod = "auto"
    /// The character table for secure input (ipc/keychars/keychars.json); empty means the copy in the app bundle.
    public var keychars = ""
    public var debug = false
    public var help = false

    public init() {}

    public static let usage = """
        usage: Y2RemoteHelper [flags]
          -socket PATH       IPC socket (default: <per-user temporary directory>/y2-remote/helper.sock)
          -display ID        display to capture (CGDirectDisplayID; default: the main display)
          -fps N             video frames per second, 1-60 (default 30)
          -max-width N       scale down wider displays to N pixels, 0 for no limit, otherwise 320-7680 (default 1920)
          -bitrate KBPS      H.264 target bit rate in kbit/s, 100-100000 (default 4000)
          -wheel-pixels N    pixels per wheel notch, 1-200 (default 80)
          -text-method M     auto, keyevent or clipboard (default auto: keyevent, clipboard selectable)
          -keychars PATH     character table for password fields (default: keychars.json in the app bundle)
          -debug             debug logs (input types and key names of non-character keys; never text)

        """

    public struct ParseError: Error, Equatable, CustomStringConvertible {
        public let message: String
        public var description: String { message }
    }

    public static func parse(_ args: [String]) throws -> HelperOptions {
        var o = HelperOptions()
        var i = 0
        func fail(_ s: String) -> ParseError { ParseError(message: s) }
        while i < args.count {
            var a = args[i]
            i += 1
            guard a.hasPrefix("-"), a != "-", a != "--" else { throw fail("unexpected argument \"\(a)\"") }
            a.removeFirst()
            if a.hasPrefix("-") { a.removeFirst() }
            var name = a
            var value: String?
            if let eq = a.firstIndex(of: "=") {
                name = String(a[a.startIndex..<eq])
                value = String(a[a.index(after: eq)...])
            }
            func next() throws -> String {
                if let v = value { return v }
                guard i < args.count else { throw fail("flag needs a value: -\(name)") }
                i += 1
                return args[i - 1]
            }
            func int(_ lo: Int, _ hi: Int) throws -> Int {
                let s = try next()
                guard let n = Int(s), n >= lo, n <= hi else { throw fail("invalid value for -\(name): \(s)") }
                return n
            }
            switch name {
            case "socket":
                o.socket = try next()
                if o.socket.isEmpty { throw fail("-socket must not be empty") }
            case "display":
                let s = try next()
                guard let n = UInt32(s) else { throw fail("invalid value for -display: \(s)") }
                o.display = n
            case "fps":
                o.fps = try int(1, 60)
            case "max-width":
                o.maxWidth = try int(0, 7680)
                if o.maxWidth != 0 && o.maxWidth < 320 { throw fail("-max-width must be 0 or 320-7680") }
            case "bitrate":
                o.bitrateKbps = try int(100, 100_000)
            case "wheel-pixels":
                o.wheelPixels = Double(try int(1, 200))
            case "text-method":
                let s = try next()
                guard ["auto", "keyevent", "clipboard"].contains(s) else {
                    throw fail("-text-method must be auto, keyevent or clipboard")
                }
                o.textMethod = s
            case "keychars":
                o.keychars = try next()
            case "debug":
                guard value == nil || value == "true" || value == "false" else { throw fail("invalid value for -debug") }
                o.debug = value != "false"
            case "h", "help":
                o.help = true
            default:
                throw fail("unknown flag -\(name)")
            }
        }
        return o
    }
}

import CoreGraphics
import Foundation
import XCTest
import Y2IPC
@testable import Y2Core

final class TextSegmentsTests: XCTestCase {
    private func units(_ segs: [TextSegment]) -> [UInt16] {
        segs.flatMap { s -> [UInt16] in
            if case .unicode(let u) = s { return u }
            return []
        }
    }

    func testShortText() {
        XCTAssertEqual(textSegments("こんにちは"), [.unicode(Array("こんにちは".utf16))])
        XCTAssertEqual(textSegments(""), [])
    }

    func testNewlineAndTabAreKeys() {
        XCTAssertEqual(textSegments("a\nb\tc"), [.unicode([0x61]), .key(VK.returnKey), .unicode([0x62]),
                                                  .key(VK.tab), .unicode([0x63])])
        XCTAssertEqual(textSegments("\n\n"), [.key(VK.returnKey), .key(VK.returnKey)])
    }

    func testSplitsAtTwentyUnits() {
        let s = String(repeating: "あ", count: 45)
        let segs = textSegments(s)
        XCTAssertEqual(segs.count, 3)
        XCTAssertEqual(segs.map { s -> Int in if case .unicode(let u) = s { return u.count } else { return -1 } },
                       [20, 20, 5])
        XCTAssertEqual(units(segs), Array(s.utf16))
    }

    func testNeverSplitsSurrogatePairs() {
        // 19 BMP characters then an emoji (2 units): the emoji moves to the next event
        let s = String(repeating: "a", count: 19) + "😀" + "b"
        let segs = textSegments(s)
        XCTAssertEqual(segs, [.unicode(Array(String(repeating: "a", count: 19).utf16)), .unicode(Array("😀b".utf16))])
        for seg in segs {
            guard case .unicode(let u) = seg, let last = u.last else { continue }
            XCTAssertFalse(UTF16.isLeadSurrogate(last), "an event ends with a lead surrogate")
        }
    }

    func testLongClusterIsSplitBetweenScalars() {
        // An emoji followed by many combining marks is one grapheme cluster of more than 20 units
        let family = "😀" + String(repeating: "\u{301}", count: 25)
        XCTAssertEqual(family.count, 1)
        XCTAssertGreaterThan(family.utf16.count, 20)
        let segs = textSegments("x" + family)
        XCTAssertEqual(units(segs), Array(("x" + family).utf16))
        XCTAssertEqual(segs.count, 3)
        for seg in segs {
            guard case .unicode(let u) = seg else { continue }
            XCTAssertLessThanOrEqual(u.count, maxUnicodeUnitsPerEvent)
            if let last = u.last { XCTAssertFalse(UTF16.isLeadSurrogate(last)) }
            if let first = u.first { XCTAssertFalse(UTF16.isTrailSurrogate(first)) }
        }
    }

    func testCombiningSequenceStaysTogether() {
        let s = String(repeating: "a", count: 18) + "e\u{301}\u{302}"  // 3 units in one cluster
        XCTAssertEqual(textSegments(s), [.unicode(Array(String(repeating: "a", count: 18).utf16)),
                                         .unicode(Array("e\u{301}\u{302}".utf16))])
    }
}

final class AnnexBTests: XCTestCase {
    let sps: [UInt8] = [0x67, 0x42, 0xC0, 0x1F]
    let pps: [UInt8] = [0x68, 0xCE, 0x3C, 0x80]

    func avcc(_ nals: [[UInt8]], size: Int = 4) -> [UInt8] {
        var out: [UInt8] = []
        for n in nals {
            for k in stride(from: size - 1, through: 0, by: -1) {
                out.append(UInt8((n.count >> (8 * k)) & 0xFF))
            }
            out += n
        }
        return out
    }

    func testKeyframeGetsParameterSets() throws {
        let idr: [UInt8] = [0x65, 0x88, 0x84, 0x00]
        let got = try avccToAnnexB(avcc([[0x09, 0xF0], idr]), nalLengthSize: 4, parameterSets: [sps, pps], keyframe: true)
        XCTAssertEqual(got, [0, 0, 0, 1] + sps + [0, 0, 0, 1] + pps + [0, 0, 0, 1] + idr)
        XCTAssertTrue(annexBContainsIDR(got))
        XCTAssertTrue(hasStartCode(got))
    }

    func testDeltaFrameHasNoParameterSets() throws {
        let p: [UInt8] = [0x41, 0x9A, 0x00]
        let got = try avccToAnnexB(avcc([p], size: 2), nalLengthSize: 2, parameterSets: [sps, pps], keyframe: false)
        XCTAssertEqual(got, [0, 0, 0, 1] + p)
        XCTAssertFalse(annexBContainsIDR(got))
    }

    func testParameterSetsNotDuplicated() throws {
        let idr: [UInt8] = [0x65, 0x01]
        let got = try avccToAnnexB(avcc([sps, pps, idr], size: 1), nalLengthSize: 1, parameterSets: [sps, pps],
                                   keyframe: true)
        XCTAssertEqual(got, [0, 0, 0, 1] + sps + [0, 0, 0, 1] + pps + [0, 0, 0, 1] + idr)
    }

    func testErrors() {
        XCTAssertThrowsError(try avccToAnnexB([0, 0, 0, 5, 0x65], nalLengthSize: 4, parameterSets: [], keyframe: false)) {
            XCTAssertEqual($0 as? AnnexBError, .truncated(offset: 4))
        }
        XCTAssertThrowsError(try avccToAnnexB([0, 0], nalLengthSize: 4, parameterSets: [], keyframe: false)) {
            XCTAssertEqual($0 as? AnnexBError, .truncated(offset: 0))
        }
        XCTAssertThrowsError(try avccToAnnexB([0, 0, 0, 0], nalLengthSize: 4, parameterSets: [], keyframe: false)) {
            XCTAssertEqual($0 as? AnnexBError, .emptyNAL(offset: 4))
        }
        XCTAssertThrowsError(try avccToAnnexB([0x01, 0x65], nalLengthSize: 3, parameterSets: [], keyframe: false)) {
            XCTAssertEqual($0 as? AnnexBError, .badLengthSize(3))
        }
        XCTAssertThrowsError(try avccToAnnexB([], nalLengthSize: 4, parameterSets: [], keyframe: false)) {
            XCTAssertEqual($0 as? AnnexBError, .empty)
        }
        XCTAssertThrowsError(try avccToAnnexB(avcc([[0x09, 0xF0]]), nalLengthSize: 4, parameterSets: [], keyframe: false)) {
            XCTAssertEqual($0 as? AnnexBError, .empty)
        }
    }

    func testIDRDetection() {
        XCTAssertTrue(annexBContainsIDR([0, 0, 1, 0x65]))
        XCTAssertTrue(annexBContainsIDR([0, 0, 0, 1, 0x67, 1, 0, 0, 1, 0x25]))  // nal_ref_idc 1
        XCTAssertFalse(annexBContainsIDR([0, 0, 1, 0x41, 0x65]))
        XCTAssertFalse(annexBContainsIDR([0, 0, 1]))
    }
}

final class PointerTests: XCTestCase {
    let display = CGRect(x: 0, y: 0, width: 1440, height: 900)

    func testGlobalPoint() {
        XCTAssertEqual(globalPoint(nx: 0, ny: 0, display: display), CGPoint(x: 0, y: 0))
        XCTAssertEqual(globalPoint(nx: 0.5, ny: 0.5, display: display), CGPoint(x: 720, y: 450))
        XCTAssertEqual(globalPoint(nx: 1, ny: 1, display: display), CGPoint(x: 1439, y: 899))
        XCTAssertEqual(globalPoint(nx: -1, ny: 2, display: display), CGPoint(x: 0, y: 899))
        // A secondary display left of the main one has negative coordinates
        let left = CGRect(x: -1920, y: -200, width: 1920, height: 1080)
        XCTAssertEqual(globalPoint(nx: 0.5, ny: 0, display: left), CGPoint(x: -960, y: -200))
    }

    func testNormalizedPoint() {
        let p = normalizedPoint(CGPoint(x: 360, y: 225), display: display)
        XCTAssertEqual(p.x, 0.25)
        XCTAssertEqual(p.y, 0.25)
        XCTAssertTrue(p.inside)
        let out = normalizedPoint(CGPoint(x: 2000, y: -5), display: display)
        XCTAssertEqual(out.x, 1)
        XCTAssertEqual(out.y, 0)
        XCTAssertFalse(out.inside)
        XCTAssertFalse(normalizedPoint(.zero, display: .zero).inside)
    }

    func testButtonChanges() {
        XCTAssertEqual(buttonChanges(from: 0, to: ButtonBits.left), [ButtonChange(button: 0, down: true)])
        XCTAssertEqual(buttonChanges(from: ButtonBits.left | ButtonBits.middle, to: ButtonBits.right),
                       [ButtonChange(button: 0, down: false), ButtonChange(button: 2, down: false),
                        ButtonChange(button: 1, down: true)])
        XCTAssertEqual(buttonChanges(from: ButtonBits.forward, to: ButtonBits.forward), [])
        XCTAssertEqual(primaryHeldButton(ButtonBits.right | ButtonBits.back), 1)
        XCTAssertNil(primaryHeldButton(0))
    }

    func testClickCounter() {
        var c = ClickCounter(interval: 0.5, maxDistance: 4)
        XCTAssertEqual(c.press(button: 0, at: CGPoint(x: 10, y: 10), time: 1.0), 1)
        XCTAssertEqual(c.release(button: 0), 1)
        XCTAssertEqual(c.press(button: 0, at: CGPoint(x: 12, y: 11), time: 1.3), 2)
        XCTAssertEqual(c.release(button: 0), 2)
        XCTAssertEqual(c.press(button: 0, at: CGPoint(x: 12, y: 11), time: 1.6), 3)
        // Too late, too far, another button: a new click
        XCTAssertEqual(c.press(button: 0, at: CGPoint(x: 12, y: 11), time: 2.2), 1)
        XCTAssertEqual(c.press(button: 0, at: CGPoint(x: 30, y: 11), time: 2.3), 1)
        XCTAssertEqual(c.press(button: 1, at: CGPoint(x: 30, y: 11), time: 2.4), 1)
        XCTAssertEqual(c.release(button: 0), 1)
        c.reset()
        XCTAssertEqual(c.press(button: 1, at: CGPoint(x: 30, y: 11), time: 2.5), 1)
    }

    func testScrollAccumulator() {
        var s = ScrollAccumulator(pixelsPerNotch: 10)
        // One notch down is 10 pixels, negative in CoreGraphics' signs
        XCTAssertTrue(s.pixels(dx: 0, dy: 120) == (vertical: -10, horizontal: 0))
        XCTAssertTrue(s.pixels(dx: 120, dy: -120) == (vertical: 10, horizontal: -10))
        // Fractions carry over: 4 x 30 = one notch
        var total: Int32 = 0
        for _ in 0..<4 { total += s.pixels(dx: 0, dy: 30).vertical }
        XCTAssertEqual(total, -10)
        var big = ScrollAccumulator(pixelsPerNotch: 200)
        XCTAssertEqual(big.pixels(dx: 0, dy: Int16.min).vertical, Int32(Double(Int16.min) * -200 / 120))
    }

    func testHostMoves() {
        var h = HostMoves()
        XCTAssertTrue(h.moved(x: 0.5, y: 0.5, width: 1000, height: 1000, time: 0))
        h.injected(x: 0.5, y: 0.5, time: 10)
        XCTAssertFalse(h.moved(x: 0.502, y: 0.5, width: 1000, height: 1000, time: 10.5))
        XCTAssertTrue(h.moved(x: 0.51, y: 0.5, width: 1000, height: 1000, time: 10.5))
        XCTAssertTrue(h.moved(x: 0.5, y: 0.5, width: 1000, height: 1000, time: 11.5), "older than the window")
        for i in 0..<100 { h.injected(x: Float(i) / 1000, y: 0, time: 20) }
        XCTAssertTrue(h.moved(x: 0.0, y: 0, width: 1000, height: 1000, time: 20), "oldest entries are dropped")
        XCTAssertFalse(h.moved(x: 0.099, y: 0, width: 1000, height: 1000, time: 20))
    }
}

final class CursorHelperTests: XCTestCase {
    func testShapeID() {
        let px = [UInt8](repeating: 0xFF, count: 16)
        let a = cursorShapeID(pixels: px, width: 2, height: 2, hotX: 0, hotY: 0)
        XCTAssertNotEqual(a, 0)
        XCTAssertEqual(a, cursorShapeID(pixels: px, width: 2, height: 2, hotX: 0, hotY: 0))
        XCTAssertNotEqual(a, cursorShapeID(pixels: px, width: 2, height: 2, hotX: 1, hotY: 0))
        XCTAssertNotEqual(a, cursorShapeID(pixels: px, width: 4, height: 1, hotX: 0, hotY: 0))
        var other = px
        other[3] = 0
        XCTAssertNotEqual(a, cursorShapeID(pixels: other, width: 2, height: 2, hotX: 0, hotY: 0))
        // FNV-1a 32-bit of the 16 header bytes only (all zero sizes)
        XCTAssertEqual(cursorShapeID(pixels: [], width: 0, height: 0, hotX: 0, hotY: 0), fnv([UInt8](repeating: 0, count: 16)))
    }

    private func fnv(_ b: [UInt8]) -> UInt32 {
        var h: UInt32 = 2_166_136_261
        for x in b {
            h ^= UInt32(x)
            h = h &* 16_777_619
        }
        return h
    }

    func testTargetSize() {
        XCTAssertTrue(cursorTargetSize(width: 32, height: 32) == (32, 32))
        XCTAssertTrue(cursorTargetSize(width: 512, height: 512) == (256, 256))
        XCTAssertTrue(cursorTargetSize(width: 1024, height: 300) == (256, 75))
        XCTAssertTrue(cursorTargetSize(width: 0, height: 0) == (1, 1))
        XCTAssertTrue(cursorTargetSize(width: 4096, height: 1, maxSide: 256) == (256, 1))
    }

    func testHotspotAndFraction() {
        XCTAssertEqual(scaledHotspot(10, from: 64, to: 32), 5)
        XCTAssertEqual(scaledHotspot(64, from: 64, to: 32), 32)
        XCTAssertEqual(scaledHotspot(100, from: 64, to: 32), 32)
        XCTAssertEqual(scaledHotspot(-3, from: 64, to: 32), 0)
        XCTAssertEqual(scaledHotspot(3, from: 0, to: 32), 0)
        XCTAssertEqual(cursorDisplayFraction(points: 24, displayPoints: 1440), Float(24.0 / 1440))
        XCTAssertEqual(cursorDisplayFraction(points: 5000, displayPoints: 1440), 1)
        XCTAssertGreaterThan(cursorDisplayFraction(points: 0, displayPoints: 1440), 0)
    }
}

final class ClipboardTypesTests: XCTestCase {
    func testClassify() {
        typealias P = PasteboardTypes
        XCTAssertEqual(classifyPasteboard(types: [P.utf8Text]), ClipboardSummary(kind: "text", secret: false, ownWrite: false))
        XCTAssertEqual(classifyPasteboard(types: [P.tiff, P.utf8Text]).kind, "image")
        XCTAssertEqual(classifyPasteboard(types: [P.png]).kind, "image")
        XCTAssertEqual(classifyPasteboard(types: [P.fileURL, P.utf8Text, P.tiff]).kind, "file")
        XCTAssertEqual(classifyPasteboard(types: ["com.example.private"]).kind, nil)
        XCTAssertEqual(classifyPasteboard(types: []), ClipboardSummary(kind: nil, secret: false, ownWrite: false))
        // Secret content hides even its kind
        XCTAssertEqual(classifyPasteboard(types: [P.utf8Text, P.concealed]),
                       ClipboardSummary(kind: nil, secret: true, ownWrite: false))
        XCTAssertEqual(classifyPasteboard(types: [P.png, P.transient]).kind, nil)
        XCTAssertEqual(classifyPasteboard(types: [P.utf8Text, P.y2Marker]),
                       ClipboardSummary(kind: "text", secret: false, ownWrite: true))
        XCTAssertEqual(classifyPasteboard(types: [P.utf8Text, P.autoGenerated]).kind, "text")
        // Copied on another device (Universal Clipboard)
        XCTAssertEqual(classifyPasteboard(types: [P.utf8Text, P.remoteClipboard]),
                       ClipboardSummary(kind: nil, secret: false, ownWrite: false))
    }
}

final class VideoTests: XCTestCase {
    func testVideoSize() {
        XCTAssertTrue(videoSize(pixelWidth: 2880, pixelHeight: 1800, maxWidth: 1920) == (1920, 1200))
        XCTAssertTrue(videoSize(pixelWidth: 1440, pixelHeight: 900, maxWidth: 1920) == (1440, 900))
        XCTAssertTrue(videoSize(pixelWidth: 3024, pixelHeight: 1964, maxWidth: 1920) == (1920, 1246))
        XCTAssertTrue(videoSize(pixelWidth: 5120, pixelHeight: 2880, maxWidth: 0) == (5120, 2880))
        XCTAssertTrue(videoSize(pixelWidth: 15360, pixelHeight: 8640, maxWidth: 0) == (7680, 4320))
        XCTAssertTrue(videoSize(pixelWidth: 1001, pixelHeight: 701, maxWidth: 0) == (1000, 700))
        XCTAssertTrue(videoSize(pixelWidth: 100, pixelHeight: 50, maxWidth: 0) == (160, 120))
        XCTAssertTrue(videoSize(pixelWidth: 1080, pixelHeight: 9000, maxWidth: 1920) == (518, 4320))
        for (w, h) in [(1366, 768), (3456, 2234), (2560, 1080), (7, 9)] {
            let s = videoSize(pixelWidth: w, pixelHeight: h, maxWidth: 1920)
            XCTAssertEqual(s.width % 2, 0)
            XCTAssertEqual(s.height % 2, 0)
            XCTAssertTrue((160...1920).contains(s.width) && (120...4320).contains(s.height), "\(w)x\(h) -> \(s)")
        }
    }

    func testPTSClock() {
        var c = PTSClock()
        XCTAssertEqual(c.micros(seconds: 1.5), 1_500_000)
        XCTAssertEqual(c.micros(seconds: 1.5), 1_500_001)
        XCTAssertEqual(c.micros(seconds: 1.0), 1_500_002)
        XCTAssertEqual(c.micros(seconds: 2.0), 2_000_000)
        XCTAssertEqual(c.micros(seconds: .nan), 2_000_001)
        var d = PTSClock()
        XCTAssertEqual(d.micros(seconds: -1), 0)
    }
}

final class OptionsTests: XCTestCase {
    func testDefaults() throws {
        let o = try HelperOptions.parse([])
        XCTAssertEqual(o, HelperOptions())
        XCTAssertEqual(o.fps, 30)
        XCTAssertEqual(o.maxWidth, 1920)
        XCTAssertEqual(o.textMethod, "auto")
    }

    func testParse() throws {
        let o = try HelperOptions.parse(["-socket", "/tmp/x.sock", "--fps=15", "-max-width", "0", "-bitrate=2500",
                                         "-wheel-pixels", "20", "-text-method", "clipboard", "-debug", "-display=2",
                                         "-keychars", "/tmp/k.json"])
        XCTAssertEqual(o.socket, "/tmp/x.sock")
        XCTAssertEqual(o.fps, 15)
        XCTAssertEqual(o.maxWidth, 0)
        XCTAssertEqual(o.bitrateKbps, 2500)
        XCTAssertEqual(o.wheelPixels, 20)
        XCTAssertEqual(o.textMethod, "clipboard")
        XCTAssertTrue(o.debug)
        XCTAssertEqual(o.display, 2)
        XCTAssertEqual(o.keychars, "/tmp/k.json")
        XCTAssertFalse(try HelperOptions.parse(["-debug=false"]).debug)
        XCTAssertTrue(try HelperOptions.parse(["-h"]).help)
    }

    func testRejects() {
        let bad: [[String]] = [
            ["-fps", "0"], ["-fps", "61"], ["-fps"], ["-fps", "x"], ["-max-width", "100"], ["-max-width", "8000"],
            ["-bitrate", "50"], ["-wheel-pixels", "0"], ["-text-method", "ibus"], ["-socket", ""], ["-display", "-1"],
            ["-debug=yes"], ["-unknown"], ["extra"], ["-"], ["--"],
        ]
        for args in bad {
            XCTAssertThrowsError(try HelperOptions.parse(args), "\(args)")
        }
    }
}

final class LoggerTests: XCTestCase {
    final class Lines {
        var all: [String] = []
    }

    func testFormat() {
        let lines = Lines()
        let log = Logger(minimum: .info, sink: { lines.all.append($0) })
        log.debug("hidden")
        log.info("capture started", ["width": 1920, "encoder": "videotoolbox_hw", "reason": "a b", "empty": ""])
        log.warn("x=y")
        XCTAssertEqual(lines.all.count, 2)
        let l = lines.all[0]
        XCTAssertTrue(l.hasPrefix("time="))
        XCTAssertTrue(l.hasSuffix(" level=INFO msg=\"capture started\" width=1920 encoder=videotoolbox_hw reason=\"a b\" empty=\"\"\n"),
                      l)
        XCTAssertTrue(lines.all[1].contains(" level=WARN msg=\"x=y\""))
    }

    func testQuote() {
        XCTAssertEqual(Logger.quote("plain"), "plain")
        XCTAssertEqual(Logger.quote(""), "\"\"")
        XCTAssertEqual(Logger.quote("a\"b"), "\"a\\\"b\"")
        XCTAssertEqual(Logger.quote("a\nb\u{1}"), "\"a\\nb\\x01\"")
        XCTAssertEqual(Logger.quote("日本"), "日本")
    }
}

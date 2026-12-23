// The system side, as far as it runs without permissions: VideoToolbox (no Screen Recording needed for synthetic
// frames), ImageIO, and a private named pasteboard. These tests never touch the general pasteboard and never post
// events.

import AppKit
import CoreMedia
import CoreVideo
import Foundation
import XCTest
import Y2Core
import Y2IPC
@testable import Y2Mac

final class Frames {
    private let lock = NSLock()
    private var list: [EncodedFrame] = []
    func add(_ f: EncodedFrame) {
        lock.lock()
        list.append(f)
        lock.unlock()
    }
    var all: [EncodedFrame] {
        lock.lock()
        defer { lock.unlock() }
        return list
    }
}

final class H264EncoderTests: XCTestCase {
    private func pixelBuffer(width: Int, height: Int, luma: UInt8) throws -> CVPixelBuffer {
        var pb: CVPixelBuffer?
        let attrs = [kCVPixelBufferIOSurfacePropertiesKey as String: [String: Any]()] as CFDictionary
        let st = CVPixelBufferCreate(kCFAllocatorDefault, width, height,
                                     kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange, attrs, &pb)
        guard st == kCVReturnSuccess, let buf = pb else { throw XCTSkip("CVPixelBufferCreate failed (\(st))") }
        CVPixelBufferLockBaseAddress(buf, [])
        for plane in 0..<CVPixelBufferGetPlaneCount(buf) {
            if let base = CVPixelBufferGetBaseAddressOfPlane(buf, plane) {
                let n = CVPixelBufferGetBytesPerRowOfPlane(buf, plane) * CVPixelBufferGetHeightOfPlane(buf, plane)
                memset(base, plane == 0 ? Int32(luma) : 128, n)
            }
        }
        CVPixelBufferUnlockBaseAddress(buf, [])
        return buf
    }

    func testEncodesAnnexBWithParameterSets() throws {
        let frames = Frames()
        let errors = Frames()
        let enc: H264Encoder
        do {
            enc = try H264Encoder(width: 320, height: 240, fps: 30, bitrateKbps: 500, output: { frames.add($0) },
                                  onError: { _ in errors.add(EncodedFrame(ptsMicros: 0, keyframe: false, data: [])) })
        } catch {
            throw XCTSkip("no H.264 encoder on this machine: \(error)")
        }
        defer { enc.invalidate() }
        XCTAssertTrue(enc.name == "videotoolbox_hw" || enc.name == "videotoolbox_sw" || enc.name == "videotoolbox")
        for i in 0..<5 {
            let pb = try pixelBuffer(width: 320, height: 240, luma: UInt8(16 + i * 40))
            try enc.encode(pb, pts: CMTime(value: CMTimeValue(i), timescale: 30))
        }
        enc.requestKeyframe()
        try enc.encode(try pixelBuffer(width: 320, height: 240, luma: 200), pts: CMTime(value: 5, timescale: 30))
        enc.flush()

        let out = frames.all
        XCTAssertEqual(errors.all.count, 0)
        XCTAssertGreaterThanOrEqual(out.count, 5)
        let first = try XCTUnwrap(out.first)
        XCTAssertTrue(first.keyframe, "the first frame is a keyframe")
        XCTAssertTrue(annexBContainsIDR(first.data))
        // Compare NAL unit types only: nal_ref_idc differs between encoders (0x67 and 0x27 are both an SPS)
        XCTAssertEqual(Array(first.data.prefix(4)), [0, 0, 0, 1])
        XCTAssertEqual(nalTypes(first.data).first, 7, "SPS first")
        XCTAssertTrue(nalTypes(first.data).contains(8), "PPS in the keyframe")
        for f in out {
            XCTAssertTrue(hasStartCode(f.data))
            XCTAssertNoThrow(try VideoFrame(ptsMicros: f.ptsMicros, keyframe: f.keyframe, data: f.data).validate())
            XCTAssertEqual(f.keyframe, annexBContainsIDR(f.data))
            if f.keyframe {
                XCTAssertEqual(nalTypes(f.data).first, 7, "SPS first in every keyframe")
            }
        }
        XCTAssertTrue(try XCTUnwrap(out.last).keyframe, "requested keyframe")
        // Presentation times are increasing
        XCTAssertEqual(out.map(\.ptsMicros), out.map(\.ptsMicros).sorted())
    }

    /// The NAL unit types of an Annex B byte stream, in order
    private func nalTypes(_ b: [UInt8]) -> [UInt8] {
        var types: [UInt8] = []
        var i = 0
        while i + 3 < b.count {
            if b[i] == 0 && b[i + 1] == 0 && b[i + 2] == 1 {
                types.append(nalType(b[i + 3]))
                i += 3
            } else {
                i += 1
            }
        }
        return types
    }
}

final class CursorImageTests: XCTestCase {
    private func image(width: Int, height: Int, noise: Bool) -> CGImage {
        let space = CGColorSpace(name: CGColorSpace.sRGB)!
        let ctx = CGContext(data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: width * 4,
                            space: space, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
        if noise, let d = ctx.data {
            let p = d.assumingMemoryBound(to: UInt8.self)
            var x: UInt32 = 12345
            for i in 0..<(width * height) {
                x = x &* 1_103_515_245 &+ 12345
                p[i * 4] = UInt8(truncatingIfNeeded: x >> 16)
                p[i * 4 + 1] = UInt8(truncatingIfNeeded: x >> 8)
                p[i * 4 + 2] = UInt8(truncatingIfNeeded: x >> 24)
                p[i * 4 + 3] = 255
            }
        } else {
            ctx.setFillColor(CGColor(red: 0, green: 0, blue: 0, alpha: 1))
            ctx.fill(CGRect(x: 0, y: 0, width: width / 2, height: height))
        }
        return ctx.makeImage()!
    }

    func testPNGAndRender() throws {
        let img = image(width: 32, height: 16, noise: false)
        let png = try XCTUnwrap(pngData(img))
        let size = try XCTUnwrap(pngSize(png))
        XCTAssertEqual(size.width, 32)
        XCTAssertEqual(size.height, 16)
        let r = try XCTUnwrap(renderRGBA(img, width: 8, height: 4))
        XCTAssertEqual(r.pixels.count, 8 * 4 * 4)
        XCTAssertEqual(r.image.width, 8)
        XCTAssertNil(renderRGBA(img, width: 0, height: 4))
    }

    func testMakeCursorShape() throws {
        let img = image(width: 48, height: 48, noise: false)
        let s = try XCTUnwrap(makeCursorShape(img, hotX: 12, hotY: 6, pointsWidth: 24, pointsHeight: 24,
                                              displayPoints: CGSize(width: 1440, height: 900), id: 9))
        XCTAssertEqual(s.width, 48)
        XCTAssertEqual(s.hotX, 12)
        XCTAssertEqual(s.dispW, Float(24.0 / 1440))
        XCTAssertNoThrow(try s.validate())
        XCTAssertNoThrow(try encodeMessage(.cursorShape(s)))
    }

    func testLargeNoisyCursorIsShrunkUnderTheLimits() throws {
        // 512x512 of noise does not compress: it must be halved until the PNG is at most 32 KiB
        let img = image(width: 512, height: 512, noise: true)
        let s = try XCTUnwrap(makeCursorShape(img, hotX: 256, hotY: 512, pointsWidth: 256, pointsHeight: 256,
                                              displayPoints: CGSize(width: 1440, height: 900), id: 3))
        XCTAssertLessThanOrEqual(Int(s.width), IPC.maxCursorSize)
        XCTAssertLessThanOrEqual(s.png.count, IPC.maxCursorPNG)
        XCTAssertLessThan(Int(s.width), 256, "noise at 256x256 is larger than 32 KiB")
        XCTAssertEqual(s.hotY, s.height)
        XCTAssertNoThrow(try s.validate())
    }
}

final class PasteboardTests: XCTestCase {
    private var pb: NSPasteboard!

    override func setUp() {
        // A private pasteboard: the user's clipboard is never read or changed
        pb = NSPasteboard.withUniqueName()
    }

    override func tearDown() {
        pb.releaseGlobally()
        pb = nil
    }

    func testTextRoundTripAndMarker() {
        let a = PasteboardAccess(pb)
        XCTAssertEqual(a.look()?.summary, ClipboardSummary(kind: nil, secret: false, ownWrite: false))
        XCTAssertTrue(a.put(text: Array("こんにちは".utf8)))
        XCTAssertEqual(pb.string(forType: .string), "こんにちは")
        XCTAssertEqual(a.look()?.summary, ClipboardSummary(kind: "text", secret: false, ownWrite: true))
        XCTAssertEqual(read(a, "text"), .data(Array("こんにちは".utf8)))
    }

    /// Reads the current content.
    private func read(_ a: PasteboardAccess, _ kind: String, limit: Int64 = 1 << 20) -> HostContent? {
        a.clipCount.flatMap { a.read(kind: kind, limit: limit, count: $0) }
    }

    func testCommittedTextIsSecret() {
        let a = PasteboardAccess(pb)
        XCTAssertTrue(a.writeCommitted("x"))
        XCTAssertEqual(pb.string(forType: .string), "x")
        XCTAssertEqual(a.look()?.summary, ClipboardSummary(kind: nil, secret: true, ownWrite: true))
    }

    func testReadLimitAndChange() {
        let a = PasteboardAccess(pb)
        pb.clearContents()
        pb.setString("12345", forType: .string)
        XCTAssertEqual(read(a, "text", limit: 4), .tooLarge)
        XCTAssertEqual(read(a, "text", limit: 5), .data(Array("12345".utf8)))
        XCTAssertEqual(read(a, "image"), .nothing)
        XCTAssertEqual(read(a, "file"), .nothing)
        let n = pb.changeCount
        pb.clearContents()
        XCTAssertNil(a.read(kind: "text", limit: 100, count: n), "changed since")
    }

    func testForeignContentIsNotOwn() {
        let a = PasteboardAccess(pb)
        pb.clearContents()
        pb.setString("other", forType: .string)
        XCTAssertEqual(a.look()?.summary, ClipboardSummary(kind: "text", secret: false, ownWrite: false))
        pb.clearContents()
        pb.setString("secret", forType: .string)
        pb.setData(Data(), forType: NSPasteboard.PasteboardType(PasteboardTypes.concealed))
        XCTAssertEqual(a.look()?.summary.secret, true)
    }

    func testPNG() throws {
        let a = PasteboardAccess(pb)
        let space = CGColorSpace(name: CGColorSpace.sRGB)!
        let ctx = CGContext(data: nil, width: 4, height: 3, bitsPerComponent: 8, bytesPerRow: 16, space: space,
                            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
        let png = try XCTUnwrap(pngData(ctx.makeImage()!))
        XCTAssertTrue(a.put(png: png))
        XCTAssertEqual(a.look()?.summary, ClipboardSummary(kind: "image", secret: false, ownWrite: true))
        XCTAssertEqual(read(a, "image"), .data(png))
        // An application that offers only TIFF
        let tiff = try XCTUnwrap(NSBitmapImageRep(data: Data(png))?.tiffRepresentation)
        pb.clearContents()
        pb.setData(tiff, forType: .tiff)
        XCTAssertEqual(a.look()?.summary.kind, "image")
        guard case .data(let converted) = read(a, "image") else { return XCTFail("not converted") }
        XCTAssertTrue(validPNG(converted))
    }

    func testFileURLs() throws {
        let a = PasteboardAccess(pb)
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("y2t-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: dir) }
        let f = dir.appendingPathComponent("a.txt")
        XCTAssertTrue(FileManager.default.createFile(atPath: f.path, contents: Data("x".utf8)))
        let g = dir.appendingPathComponent("写真 1.txt")
        XCTAssertTrue(FileManager.default.createFile(atPath: g.path, contents: Data("y".utf8)))
        XCTAssertTrue(a.put(files: [f.path, g.path]))
        XCTAssertEqual(a.look()?.summary, ClipboardSummary(kind: "file", secret: false, ownWrite: true))
        guard case .files(let paths) = read(a, "file") else { return XCTFail("no files") }
        XCTAssertEqual(paths.map { ($0 as NSString).lastPathComponent }, ["a.txt", "写真 1.txt"])
        XCTAssertEqual(paths.map { regularFileSize($0) }, [1, 1])
    }

    func testClearOnlyIfUnchanged() {
        let a = PasteboardAccess(pb)
        XCTAssertFalse(a.clearOwned(all: true), "nothing written")
        XCTAssertTrue(a.put(text: Array("mine".utf8)))
        XCTAssertFalse(a.clearOwned(all: false), "not committed text")
        XCTAssertTrue(a.clearOwned(all: true))
        XCTAssertNil(pb.string(forType: .string))
        XCTAssertTrue(a.writeCommitted("mine"))
        XCTAssertTrue(a.clearOwned(all: false))
        // Someone else copied after our write: never cleared (D12)
        XCTAssertTrue(a.put(text: Array("mine".utf8)))
        pb.clearContents()
        pb.setString("theirs", forType: .string)
        XCTAssertFalse(a.clearOwned(all: true))
        XCTAssertEqual(pb.string(forType: .string), "theirs")
    }
}

final class DisplayPowerTests: XCTestCase {
    func testKeepsTheDisplayOnUntilReleased() {
        let p = DisplayPower()
        XCTAssertFalse(p.held)
        XCTAssertTrue(p.keepOn())
        XCTAssertTrue(p.keepOn(), "a second call keeps the same assertion")
        XCTAssertTrue(p.held)
        p.release()
        p.release()
        XCTAssertFalse(p.held)
    }
}

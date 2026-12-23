// Clipboard sharing with a fake clipboard and a temporary folder: the same cases as ipc/clipshare and ipc/safefile.

import Foundation
import XCTest
import Y2IPC
@testable import Y2Core

private final class FakeHost: ClipHost {
    private let lock = NSLock()
    private var count = 1
    private var summary = ClipboardSummary(kind: nil, secret: false, ownWrite: false)
    private var content = HostContent.nothing
    private(set) var reads = 0
    private(set) var texts: [[UInt8]] = []
    private(set) var pngs: [[UInt8]] = []
    private(set) var files: [[String]] = []
    var onRead: (() -> Void)?

    func copy(_ kind: String?, _ c: HostContent, secret: Bool = false, own: Bool = false) {
        lock.lock()
        count += 1
        summary = ClipboardSummary(kind: kind, secret: secret, ownWrite: own)
        content = c
        lock.unlock()
    }

    var clipCount: Int? { count }
    func look() -> (count: Int, summary: ClipboardSummary)? { (count, summary) }
    func read(kind: String, limit: Int64, count n: Int) -> HostContent? {
        reads += 1
        onRead?()
        return n == count ? content : nil
    }
    func put(text: [UInt8]) -> Bool {
        texts.append(text)
        return true
    }
    func put(png: [UInt8]) -> Bool {
        pngs.append(png)
        return true
    }
    func put(files f: [String]) -> Bool {
        files.append(f)
        return true
    }
}

/// A 1x1 PNG.
private let onePixelPNG = [UInt8](Data(base64Encoded:
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=")!)

final class ClipShareTests: XCTestCase {
    private var host: FakeHost!
    private var clip: ClipShare!
    private var root = ""
    private var dir = ""
    private var time = 100.0
    private var free: UInt64 = 1 << 40
    private var sent: [Message] = []  // appended on the clip queue, read through take()
    private var policy = ClipPolicy(toHost: Clip.kinds, toClient: Clip.kinds, maxText: 1000, maxImage: 1000,
                                    maxFile: 100_000, maxFiles: 3, maxTotal: 150_000, rate: Clip.maxRate)

    override func setUpWithError() throws {
        root = FileManager.default.temporaryDirectory.appendingPathComponent("y2c-\(UUID().uuidString)").path
        try FileManager.default.createDirectory(atPath: root, withIntermediateDirectories: false)
        dir = root + "/y2-remote"
        host = FakeHost()
        make()
    }

    override func tearDown() {
        clip.close()
        try? FileManager.default.removeItem(atPath: root)
    }

    private func make(scene: String = Scene.normal) {
        clip = ClipShare(host: host, dir: dir, scene: scene, log: Logger(sink: { _ in }),
                         send: { [unowned self] m in self.sent.append(m) }, now: { [unowned self] in self.time },
                         freeBytes: { [unowned self] _ in self.free })
        clip.handle(.clipControl(ClipControl(kind: Clip.policy, policy: policy)))
        _ = take()
    }

    /// What was sent since the last call.
    private func take() -> [Message] {
        clip.sync {
            defer { sent = [] }
            return sent
        }
    }

    private func controls(_ m: [Message]) -> [ClipControl] {
        m.compactMap { if case .clipControl(let c) = $0 { return c } else { return nil } }
    }

    private func control(_ c: ClipControl) -> [ClipControl] {
        clip.handle(.clipControl(c))
        return controls(take())
    }

    private func offer(_ id: UInt32, _ kind: String, _ items: [ClipItem]) -> [ClipControl] {
        control(ClipControl(kind: Clip.offer, id: id, clipKind: kind, items: items))
    }

    private func data(_ id: UInt32, _ item: UInt16, _ offset: UInt64, _ b: [UInt8]) {
        clip.handle(.clipData(ClipData(id: id, item: item, offset: offset, data: b)))
    }

    private func reply(_ kind: String, _ id: UInt32, _ reason: String = "") -> [ClipControl] {
        [ClipControl(kind: kind, id: id, reason: reason)]
    }

    private func tick() -> [ClipControl] {
        clip.sync { clip.tick() }
        return controls(take())
    }

    private func names() -> [String] {
        ((try? FileManager.default.contentsOfDirectory(atPath: dir)) ?? []).sorted()
    }

    /// Runs a fetch to its end and returns the content per item.
    private func fetch(_ id: UInt32, _ kind: String) -> (offer: ClipControl?, data: [Int: [UInt8]], last: ClipControl?) {
        let o = control(ClipControl(kind: Clip.fetch, id: id, clipKind: kind))
        guard let first = o.first, first.kind == Clip.offer else { return (o.first, [:], nil) }
        clip.handle(.clipControl(ClipControl(kind: Clip.accept, id: id)))
        var all: [Message] = []
        for _ in 0..<500 {
            all += take()
            if let l = controls(all).last, l.kind == Clip.end || l.kind == Clip.abort { break }
            usleep(5000)
        }
        var got: [Int: [UInt8]] = [:]
        for m in all {
            guard case .clipData(let d) = m else { continue }
            XCTAssertEqual(Int(d.offset), got[Int(d.item)]?.count ?? 0)
            got[Int(d.item), default: []] += d.data
        }
        return (first, got, controls(all).last)
    }

    // MARK: To the host

    func testTextToHost() {
        let text = Array("日本語 🙂\n2 行目".utf8)
        XCTAssertEqual(offer(1, Clip.text, [ClipItem(size: Int64(text.count))]), reply(Clip.accept, 1))
        data(1, 0, 0, Array(text[..<5]))
        data(1, 0, 5, Array(text[5...]))
        XCTAssertEqual(control(ClipControl(kind: Clip.end, id: 1)), reply(Clip.done, 1))
        XCTAssertEqual(host.texts, [text])
    }

    func testInvalidContentIsRefused() {
        _ = offer(1, Clip.text, [ClipItem(size: 2)])
        data(1, 0, 0, [0xFF, 0xFE])
        XCTAssertEqual(control(ClipControl(kind: Clip.end, id: 1)), reply(Clip.abort, 1, "error"))
        _ = offer(2, Clip.image, [ClipItem(size: 4)])
        data(2, 0, 0, [1, 2, 3, 4])
        XCTAssertEqual(control(ClipControl(kind: Clip.end, id: 2)), reply(Clip.abort, 2, "error"))
        XCTAssertTrue(host.texts.isEmpty && host.pngs.isEmpty)
    }

    func testImageToHost() {
        XCTAssertTrue(validPNG(onePixelPNG))
        XCTAssertFalse(validPNG(Array(onePixelPNG.dropLast())))
        var broken = onePixelPNG
        broken[17] ^= 1  // the width no longer matches the checksum
        XCTAssertFalse(validPNG(broken))
        _ = offer(1, Clip.image, [ClipItem(size: Int64(onePixelPNG.count))])
        data(1, 0, 0, onePixelPNG)
        XCTAssertEqual(control(ClipControl(kind: Clip.end, id: 1)), reply(Clip.done, 1))
        XCTAssertEqual(host.pngs, [onePixelPNG])
    }

    func testFilesToHost() throws {
        let items = [ClipItem(size: 3, name: "写真.txt"), ClipItem(size: 0, name: "empty"),
                     ClipItem(size: 2, name: "../写真.txt")]
        for (id, want) in [(UInt32(1), ["写真.txt", "empty", "_._写真.txt"]),
                           (UInt32(2), ["写真 (2).txt", "empty (2)", "_._写真 (2).txt"])] {
            XCTAssertEqual(offer(id, Clip.file, items), reply(Clip.accept, id))
            data(id, 0, 0, [1, 2, 3])
            data(id, 2, 0, [4, 5])
            let done = control(ClipControl(kind: Clip.end, id: id))
            XCTAssertEqual(done.first?.kind, Clip.done)
            XCTAssertEqual(done.first?.names, want)
            let paths = try XCTUnwrap(host.files.last)
            XCTAssertEqual(paths.count, 3)
            XCTAssertEqual(try Data(contentsOf: URL(fileURLWithPath: paths[0])), Data([1, 2, 3]))
            for p in paths {
                var st = stat()
                XCTAssertEqual(lstat(p, &st), 0)
                XCTAssertEqual(st.st_mode & 0o7777, 0o600)
                XCTAssertGreaterThan(getxattr(p, "com.apple.quarantine", nil, 0, 0, 0), 0)
            }
        }
        var st = stat()
        XCTAssertEqual(lstat(dir, &st), 0)
        XCTAssertEqual(st.st_mode & 0o7777, 0o700)
        XCTAssertEqual(names().count, 6)
    }

    func testOfferRejections() {
        XCTAssertEqual(offer(1, Clip.text, [ClipItem(size: 1001)]), reply(Clip.reject, 1, "too_large"))
        let one = ClipItem(size: 1, name: "a")
        XCTAssertEqual(offer(2, Clip.file, [one, one, one, one]), reply(Clip.reject, 2, "too_large"))
        let big = ClipItem(size: 100_000, name: "a")
        XCTAssertEqual(offer(3, Clip.file, [big, big]), reply(Clip.reject, 3, "too_large"))
        free = ClipShare.minFree
        XCTAssertEqual(offer(4, Clip.file, [one]), reply(Clip.reject, 4, "no_space"))
        XCTAssertEqual(offer(5, Clip.text, [ClipItem(size: 1)]), reply(Clip.accept, 5))
        XCTAssertEqual(offer(6, Clip.text, [ClipItem(size: 1)]), reply(Clip.reject, 6, "busy"))
        policy.toHost = [Clip.image]
        // The running transfer is no longer allowed
        XCTAssertEqual(control(ClipControl(kind: Clip.policy, policy: policy)).first,
                       ClipControl(kind: Clip.abort, id: 5, reason: "canceled"))
        XCTAssertEqual(offer(7, Clip.text, [ClipItem(size: 1)]), reply(Clip.reject, 7, "disabled"))
    }

    func testBrokenTransfersLeaveNoFiles() {
        let items = [ClipItem(size: 3, name: "a"), ClipItem(size: 3, name: "b")]
        // A gap, too much data, an unfinished first file, the end too early
        for (id, reason, step) in [
            (UInt32(1), "error", { self.data(1, 0, 1, [1]) }),
            (UInt32(2), "too_large", { self.data(2, 0, 0, [1, 2, 3, 4]) }),
            (UInt32(3), "error", { self.data(3, 0, 0, [1]); self.data(3, 1, 0, [1]) }),
            (UInt32(4), "error", {
                self.data(4, 0, 0, [1, 2, 3])
                self.clip.handle(.clipControl(ClipControl(kind: Clip.end, id: 4)))
            }),
        ] as [(UInt32, String, () -> Void)] {
            XCTAssertEqual(offer(id, Clip.file, items), reply(Clip.accept, id))
            step()
            XCTAssertEqual(controls(take()), reply(Clip.abort, id, reason))
            XCTAssertEqual(names(), [])
        }
        // Aborted by the other side, and the end of the sharing
        _ = offer(5, Clip.file, items)
        data(5, 0, 0, [1])
        XCTAssertEqual(control(ClipControl(kind: Clip.abort, id: 5, reason: "disconnected")), [])
        XCTAssertEqual(names(), [])
        _ = offer(6, Clip.file, items)
        data(6, 0, 0, [1])
        clip.close()
        XCTAssertEqual(controls(take()), [])
        XCTAssertEqual(names(), [])
        XCTAssertTrue(host.files.isEmpty)
    }

    func testStallTimeout() {
        _ = offer(1, Clip.text, [ClipItem(size: 2)])
        time += 29
        data(1, 0, 0, [65])
        XCTAssertEqual(tick(), [])
        time += 29
        XCTAssertEqual(tick(), [])
        time += 2
        XCTAssertEqual(tick(), reply(Clip.abort, 1, "timeout"))
    }

    func testFolderThatIsALinkIsRefused() throws {
        try FileManager.default.createDirectory(atPath: root + "/other", withIntermediateDirectories: false)
        try FileManager.default.createSymbolicLink(atPath: dir, withDestinationPath: root + "/other")
        XCTAssertEqual(offer(1, Clip.file, [ClipItem(size: 1, name: "a")]), reply(Clip.reject, 1, "disabled"))
    }

    // MARK: Scenes

    func testLockedAndPassword() {
        host.copy(Clip.text, .data([65]))
        XCTAssertEqual(tick().first?.clipKind, Clip.text)
        _ = offer(1, Clip.text, [ClipItem(size: 1)])
        // A password field: a running transfer goes on, nothing new starts, nothing is read
        clip.setScene(Scene.password)
        XCTAssertEqual(controls(take()), [])
        XCTAssertEqual(offer(2, Clip.text, [ClipItem(size: 1)]), reply(Clip.reject, 2, "locked"))
        XCTAssertEqual(control(ClipControl(kind: Clip.fetch, id: 3, clipKind: Clip.text)), reply(Clip.reject, 3, "locked"))
        clip.setScene(Scene.locked)
        XCTAssertEqual(controls(take()), reply(Clip.abort, 1, "locked"))
        let reads = host.reads
        host.copy(Clip.text, .data([66]))
        XCTAssertEqual(tick(), [])
        XCTAssertEqual(host.reads, reads)
        // Unlocked: what the host holds now is announced
        clip.setScene(Scene.normal)
        XCTAssertEqual(controls(take()).first?.items, [ClipItem(size: 1)])
    }

    func testUnknownLockStateCountsAsLocked() {
        make(scene: Scene.unknown)
        host.copy(Clip.text, .data([65]))
        XCTAssertEqual(tick(), [])
        XCTAssertEqual(offer(1, Clip.text, [ClipItem(size: 1)]), reply(Clip.reject, 1, "locked"))
    }

    func testLockedWhileReading() {
        host.onRead = { [unowned self] in self.clip.setScene(Scene.locked) }
        host.copy(Clip.text, .data([65]))
        XCTAssertEqual(tick(), [])
    }

    // MARK: To the client

    func testTextToClient() {
        let text = [UInt8]("コピーした文字".utf8)
        host.copy(Clip.text, .data(text))
        XCTAssertEqual(tick(), [ClipControl(kind: Clip.available, clipKind: Clip.text,
                                            items: [ClipItem(size: Int64(text.count))])])
        XCTAssertEqual(tick(), [], "announced once")
        XCTAssertEqual(control(ClipControl(kind: Clip.fetch, id: 1, clipKind: Clip.image)), reply(Clip.reject, 1, "empty"))
        let r = fetch(2, Clip.text)
        XCTAssertEqual(r.data[0], text)
        XCTAssertEqual(r.last?.kind, Clip.end)
        XCTAssertEqual(control(ClipControl(kind: Clip.fetch, id: 3, clipKind: Clip.text)), reply(Clip.reject, 3, "busy"))
        XCTAssertEqual(control(ClipControl(kind: Clip.done, id: 2)), [])
        XCTAssertEqual(fetch(4, Clip.text).data[0], text)
    }

    func testSecretOwnAndDisabledContentIsNotRead() {
        host.copy(nil, .data([65]), secret: true)
        XCTAssertEqual(tick(), [ClipControl(kind: Clip.available, secret: true)])
        XCTAssertEqual(control(ClipControl(kind: Clip.fetch, id: 1, clipKind: Clip.text)), reply(Clip.reject, 1, "secret"))
        host.copy(Clip.text, .data([65]), own: true)
        XCTAssertEqual(tick(), [])
        XCTAssertEqual(control(ClipControl(kind: Clip.fetch, id: 2, clipKind: Clip.text)), reply(Clip.reject, 2, "empty"))
        policy.toClient = [Clip.image]
        _ = control(ClipControl(kind: Clip.policy, policy: policy))
        host.copy(Clip.text, .data([65]))
        XCTAssertEqual(tick(), [ClipControl(kind: Clip.available)])
        policy.toClient = []
        _ = control(ClipControl(kind: Clip.policy, policy: policy))
        host.copy(Clip.image, .data(onePixelPNG))
        XCTAssertEqual(tick(), [])
        XCTAssertEqual(host.reads, 0)
    }

    func testTooLargeForTheClient() {
        host.copy(Clip.text, .data([UInt8](repeating: 65, count: 1001)))
        XCTAssertEqual(tick(), [ClipControl(kind: Clip.available)])
        XCTAssertEqual(control(ClipControl(kind: Clip.fetch, id: 1, clipKind: Clip.text)),
                       reply(Clip.reject, 1, "too_large"))
    }

    func testChangedWhileReading() {
        host.onRead = { [unowned self] in
            self.host.onRead = nil
            self.host.copy(nil, .nothing, secret: true)
        }
        host.copy(Clip.text, .data([65]))
        XCTAssertEqual(tick(), [])
        XCTAssertEqual(tick(), [ClipControl(kind: Clip.available, secret: true)])
    }

    func testFilesToClient() throws {
        let a = [UInt8]((0..<50_000).map { UInt8(truncatingIfNeeded: $0 * 7) })
        let decomposed = "か\u{3099}.bin"  // Finder's form of が
        try Data(a).write(to: URL(fileURLWithPath: root + "/" + decomposed))
        try Data().write(to: URL(fileURLWithPath: root + "/empty"))
        try FileManager.default.createSymbolicLink(atPath: root + "/link", withDestinationPath: root + "/empty")
        try Data(count: 100_001).write(to: URL(fileURLWithPath: root + "/big"))
        host.copy(Clip.file, .files([root, root + "/link", root + "/" + decomposed, root + "/big", root + "/empty",
                                     root + "/missing"]))
        let items = [ClipItem(size: 50_000, name: "\u{304C}.bin"), ClipItem(size: 0, name: "empty")]
        let said = tick()
        XCTAssertEqual(said, [ClipControl(kind: Clip.available, clipKind: Clip.file, items: items)])
        XCTAssertEqual(said.first?.items?.first.map { Array($0.name.unicodeScalars).count }, 5, "composed")
        let r = fetch(1, Clip.file)
        XCTAssertEqual(r.offer?.items, items)
        XCTAssertEqual(r.data, [0: a])
        XCTAssertEqual(r.last?.kind, Clip.end)
    }

    func testFileThatShrinksWhileSending() throws {
        policy.rate = Clip.minRate
        make()
        let p = root + "/a"
        try Data(count: 100_000).write(to: URL(fileURLWithPath: p))
        host.copy(Clip.file, .files([p]))
        _ = tick()
        _ = control(ClipControl(kind: Clip.fetch, id: 1, clipKind: Clip.file))
        clip.handle(.clipControl(ClipControl(kind: Clip.accept, id: 1)))
        _ = take()
        XCTAssertEqual(truncate(p, 10), 0)
        var last: ClipControl?
        for _ in 0..<500 where last == nil {
            last = controls(take()).last
            usleep(5000)
        }
        XCTAssertEqual(last, ClipControl(kind: Clip.abort, id: 1, reason: "error"))
    }
}

final class SafeFilesTests: XCTestCase {
    func testSanitize() {
        for (name, want) in [
            ("report.pdf", "report.pdf"), ("../../etc/passwd", "_._.._etc_passwd"), ("..", "file"), (".", "file"),
            ("", "file"), ("   ", "file"), ("a/b\\c", "a_b_c"), (".bashrc", "_bashrc"),
            ("name\u{0}with\u{1}control\u{7F}\u{85}chars", "namewithcontrolchars"), ("trailing. . .", "trailing"),
            ("  spaced  ", "spaced"), ("CON", "_CON"), ("con.txt", "_con.txt"), ("Com1.tar.gz", "_Com1.tar.gz"),
            ("lpt9", "_lpt9"), ("CONSOLE.txt", "CONSOLE.txt"), ("evil\u{202E}gpj.exe", "evilgpj.exe"),
            ("zero\u{200B}width", "zerowidth"), ("日本語のファイル.txt", "日本語のファイル.txt"),
            // A combining mark after the dot or the slash does not hide it
            (".\u{301}x", "_\u{301}x"), ("a/\u{301}b", "a_\u{301}b"),
        ] {
            XCTAssertEqual(Array(sanitizeFileName(name).unicodeScalars), Array(want.unicodeScalars), name)
        }
        let long = sanitizeFileName(String(repeating: "あ", count: 100) + ".pdf")
        XCTAssertLessThanOrEqual(long.utf8.count, maxFileNameBytes)
        XCTAssertTrue(long.hasPrefix("ああ") && long.hasSuffix("あ.pdf"))
        XCTAssertLessThanOrEqual(sanitizeFileName("a." + String(repeating: "x", count: 300)).utf8.count, maxFileNameBytes)
    }

    func testNumbered() {
        XCTAssertEqual(numberedFileName("a.txt", 2), "a (2).txt")
        XCTAssertEqual(numberedFileName("a", 3), "a (3)")
        XCTAssertEqual(numberedFileName("a.tar.gz", 2), "a.tar (2).gz")
    }

    func testReceiveDir() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("y2s-\(UUID().uuidString)").path
        try FileManager.default.createDirectory(atPath: root, withIntermediateDirectories: false,
                                                attributes: [.posixPermissions: 0o755])
        defer { try? FileManager.default.removeItem(atPath: root) }
        let d = try ReceiveDir(root)
        var st = stat()
        XCTAssertEqual(stat(root, &st), 0)
        XCTAssertEqual(st.st_mode & 0o777, 0o700, "tightened")
        // A link with the wanted name is neither followed nor replaced
        try FileManager.default.createSymbolicLink(atPath: root + "/a.txt", withDestinationPath: "/nonexistent")
        let f = try d.createPartial()
        try writeAll(f.fd, [1, 2])
        close(f.fd)
        XCTAssertEqual(try d.commit(f.name, as: "a.txt"), "a (2).txt")
        XCTAssertThrowsError(try d.commit("x", as: "../x"))
        XCTAssertThrowsError(try openRegularFile(root + "/a.txt"))
        XCTAssertThrowsError(try openRegularFile(root))
        let r = try openRegularFile(root + "/a (2).txt")
        XCTAssertEqual(r.size, 2)
        XCTAssertEqual(readExactly(r.fd, offset: 1, count: 1), [2])
        XCTAssertNil(readExactly(r.fd, offset: 1, count: 2))
        close(r.fd)
        let left = try d.createPartial()
        close(left.fd)
        d.removePartials()
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: root).sorted(), ["a (2).txt", "a.txt"])
        XCTAssertGreaterThan(try XCTUnwrap(d.freeBytes()), 0)
    }
}

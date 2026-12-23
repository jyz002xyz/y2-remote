// The helper's side of clipboard sharing (docs/CLIPBOARD.md) for one screen sharing period: the Swift counterpart of
// ipc/clipshare (manager.go, receive.go, send.go), with the same checks and reasons.
//
// Everything runs on one private queue, never on the thread that injects input: reading the pasteboard or opening a
// file can block while macOS asks the user for permission, and the answer may have to be given through y2-remote
// itself. Nothing about the content (contents, sizes, names, kinds) is logged.

import Darwin
import Foundation
import Y2IPC

/// Content read from the host clipboard.
public enum HostContent: Equatable {
    /// UTF-8 text or a PNG image.
    case data([UInt8])
    case files([String])
    case tooLarge
    /// Nothing that can be shared (or the user or macOS refused access).
    case nothing
}

/// The host clipboard (PasteboardAccess; a fake in the tests).
public protocol ClipHost: AnyObject {
    /// Increases on every change; nil when the clipboard is busy.
    var clipCount: Int? { get }
    /// What the clipboard holds, from its types only; nil when it is busy.
    func look() -> (count: Int, summary: ClipboardSummary)?
    /// Reads the content of kind if the clipboard is still at count; nil when it changed or is busy.
    func read(kind: String, limit: Int64, count: Int) -> HostContent?
    /// Puts content from the client on the clipboard. False on failure.
    func put(text: [UInt8]) -> Bool
    func put(png: [UInt8]) -> Bool
    func put(files: [String]) -> Bool
}

public final class ClipShare {
    /// A transfer without progress for this long is aborted with "timeout" (seconds).
    public static let stallTimeout = 30.0
    /// The free space that must remain after receiving files.
    public static let minFree: UInt64 = 1 << 30

    private let host: ClipHost
    private let dir: String
    private let log: Logger
    private let send: (Message) -> Void
    private let now: () -> Double
    private let freeBytes: (ReceiveDir) -> UInt64?
    private let quarantine: (String) throws -> Void
    private let queue = DispatchQueue(label: "io.github.y2remote.clipboard", qos: .userInitiated)
    private var timer: DispatchSourceTimer?

    // Set at once from any thread, so that work already running on the queue sees a lock or the end of the sharing
    private let stateLock = NSLock()
    private var scene: String  // guarded by stateLock
    private var closed = false  // guarded by stateLock

    // The rest is used on the queue only
    private var policy: ClipPolicy?
    private var incoming: Incoming?
    private var outgoing: Outgoing?
    private var snapshot: Snapshot?
    /// The change count already announced (nil: look again).
    private var seen: Int?

    /// dir: where files from the client are saved (D14). now, freeBytes and quarantine are replaced by the tests.
    public init(host: ClipHost, dir: String, scene: String, log: Logger, send: @escaping (Message) -> Void,
                now: @escaping () -> Double = { ProcessInfo.processInfo.systemUptime },
                freeBytes: @escaping (ReceiveDir) -> UInt64? = { $0.freeBytes() },
                quarantine: @escaping (String) throws -> Void = { try quarantineFile($0, agent: "y2-remote") }) {
        self.host = host
        self.dir = dir
        self.scene = scene
        self.log = log
        self.send = send
        self.now = now
        self.freeBytes = freeBytes
        self.quarantine = quarantine
    }

    // MARK: From other threads

    /// Starts watching the host clipboard (macOS has no change notification).
    public func start(interval: Double = 0.25) {
        let t = DispatchSource.makeTimerSource(queue: queue)
        t.schedule(deadline: .now() + interval, repeating: interval)
        t.setEventHandler { [weak self] in self?.tick() }
        t.resume()
        timer = t
    }

    /// Handles CLIP_CONTROL and CLIP_DATA from the gateway, in order. Never blocks.
    public func handle(_ m: Message) {
        queue.async { [self] in
            switch m {
            case .clipControl(let c): control(c)
            case .clipData(let d): data(d)
            default: break
            }
        }
    }

    /// The input scene: outside the normal scene nothing new is exchanged; while the screen is locked (or the lock
    /// state is unknown) running transfers are aborted too.
    public func setScene(_ s: String) {
        stateLock.lock()
        let changed = scene != s
        scene = s
        stateLock.unlock()
        if !changed { return }
        queue.async { [self] in
            if isLocked {
                abortIncoming("locked", notify: true)
                abortOutgoing("locked", notify: true)
            }
            lookAgain()
        }
    }

    /// Ends the sharing: running transfers are dropped, partial files deleted. Waits a moment for that, but not for a
    /// question macOS is still showing. Nothing is sent.
    public func close(wait: Double = 2) {
        stateLock.lock()
        closed = true
        stateLock.unlock()
        let t = timer
        timer = nil
        t?.cancel()
        let done = DispatchSemaphore(value: 0)
        queue.async { [self] in
            abortIncoming("canceled", notify: false)
            abortOutgoing("canceled", notify: false)
            snapshot = nil
            done.signal()
        }
        if done.wait(timeout: .now() + wait) == .timedOut {
            log.warn("clipboard sharing is still waiting for macOS; not waiting for it")
        }
    }

    /// Runs f on the queue after everything handed over so far (tests).
    func sync<T>(_ f: () -> T) -> T { queue.sync(execute: f) }

    // MARK: State

    private var state: (scene: String, closed: Bool) {
        stateLock.lock()
        defer { stateLock.unlock() }
        return (scene, closed)
    }

    private var isLocked: Bool {
        let s = state.scene
        return s != Scene.normal && s != Scene.password
    }

    private var isPaused: Bool { state.scene != Scene.normal }

    private var canAnnounce: Bool {
        let s = state
        return !s.closed && s.scene == Scene.normal && !(policy?.toClient ?? []).isEmpty
    }

    private func reply(_ kind: String, _ id: UInt32, reason: String = "", names: [String]? = nil) {
        if state.closed { return }
        send(.clipControl(ClipControl(kind: kind, id: id, reason: reason, names: names)))
    }

    /// The reason to refuse a new transfer, or "".
    private func refusal(toHost: Bool, kind: String) -> String {
        guard !state.closed, let p = policy else { return "disabled" }
        if isPaused { return "locked" }
        return p.allows(toHost: toHost, kind: kind) ? "" : "disabled"
    }

    private func control(_ c: ClipControl) {
        switch c.kind {
        case Clip.policy:
            guard let p = c.policy else { return }
            policy = p
            if let i = incoming, !p.allows(toHost: true, kind: i.kind) { abortIncoming("canceled", notify: true) }
            if let o = outgoing, !p.allows(toHost: false, kind: o.kind) { abortOutgoing("canceled", notify: true) }
            lookAgain()
        case Clip.offer: offer(c)
        case Clip.end: end(c.id)
        case Clip.fetch: fetch(c)
        case Clip.accept:
            guard let o = outgoing, o.id == c.id, o.state == .offered else { return }
            o.state = .sending
            o.started = now()
            o.last = o.started
            pump(o)
        case Clip.done, Clip.reject:
            if outgoing?.id == c.id { outgoing = nil }
        case Clip.abort:
            if incoming?.id == c.id { abortIncoming(c.reason, notify: false) }
            if outgoing?.id == c.id { abortOutgoing(c.reason, notify: false) }
        default: break
        }
    }

    func tick() {
        let t = now()
        if let i = incoming, t - i.last > ClipShare.stallTimeout { abortIncoming("timeout", notify: true) }
        if let o = outgoing, t - o.last > ClipShare.stallTimeout { abortOutgoing("timeout", notify: true) }
        announce()
    }

    // MARK: Host clipboard -> client

    /// What the host clipboard held when it changed. Files are only named here: they are opened when the client
    /// fetches them, so that copying a file on the Mac does not make macOS ask about the folder it is in.
    private struct Snapshot {
        enum What { case secret, tooLarge, nothing, data([UInt8]), files([String]) }
        var kind = ""
        var what = What.nothing
        var items: [ClipItem] = []

        var announcement: ClipControl {
            switch what {
            case .secret: return ClipControl(kind: Clip.available, secret: true)
            case .tooLarge, .nothing: return ClipControl(kind: Clip.available)
            case .data, .files: return ClipControl(kind: Clip.available, clipKind: kind, items: items)
            }
        }
    }

    private func lookAgain() {
        seen = nil
        snapshot = nil
        announce()
    }

    /// Announces the content of the host clipboard if it changed and y2-remote did not write it.
    private func announce() {
        guard canAnnounce, let p = policy, let n = host.clipCount, n != seen else { return }
        snapshot = nil
        guard let l = host.look() else { return }  // busy: the next tick looks again
        if l.summary.ownWrite {
            seen = l.count
            return
        }
        guard let s = take(l.summary, count: l.count, policy: p) else { return }  // changed meanwhile: the next tick
        // Reading can take long (macOS may ask the user): the screen may be locked by now
        guard canAnnounce else { return }
        seen = l.count
        snapshot = s
        send(.clipControl(s.announcement))
    }

    private func take(_ sum: ClipboardSummary, count: Int, policy p: ClipPolicy) -> Snapshot? {
        if sum.secret { return Snapshot(what: .secret) }
        guard let kind = sum.kind, p.allows(toHost: false, kind: kind) else { return Snapshot() }
        guard let c = host.read(kind: kind, limit: p.maxSize(kind: kind), count: count) else { return nil }
        switch c {
        case .nothing: return Snapshot()
        case .tooLarge: return Snapshot(kind: kind, what: .tooLarge)
        case .data(let b):
            if Int64(b.count) > p.maxSize(kind: kind) { return Snapshot(kind: kind, what: .tooLarge) }
            if b.isEmpty || (kind == Clip.image && !validPNG(b)) { return Snapshot() }
            return Snapshot(kind: kind, what: .data(b), items: [ClipItem(size: Int64(b.count))])
        case .files(let paths):
            var s = Snapshot(kind: kind)
            var used: [String] = []
            var total: Int64 = 0
            for path in paths where used.count < p.maxFiles {
                // Folders, links, special files and files over the limits are left out
                guard let size = regularFileSize(path), size <= p.maxFile, total + size <= p.maxTotal else { continue }
                total += size
                used.append(path)
                s.items.append(ClipItem(size: size, name: clipName(path)))
            }
            if used.isEmpty { return Snapshot() }
            s.what = .files(used)
            return s
        }
    }

    private func clipName(_ path: String) -> String { sanitizeFileName((path as NSString).lastPathComponent) }

    private final class Outgoing {
        enum State { case offered, sending, sent }
        let id: UInt32
        let kind: String
        let rate: Int64
        var items: [ClipItem] = []
        var data: [UInt8] = []
        var files: [Int32] = []
        var state = State.offered
        var item = 0
        var offset: Int64 = 0
        var sent: Int64 = 0
        var started = 0.0
        var last: Double

        init(id: UInt32, kind: String, rate: Int64, last: Double) {
            self.id = id
            self.kind = kind
            self.rate = rate
            self.last = last
        }

        deinit { files.forEach { _ = Darwin.close($0) } }
    }

    private func fetch(_ c: ClipControl) {
        let r = refusal(toHost: false, kind: c.clipKind)
        if r != "" { return reply(Clip.reject, c.id, reason: r) }
        if outgoing != nil { return reply(Clip.reject, c.id, reason: "busy") }
        guard let s = snapshot, let p = policy else { return reply(Clip.reject, c.id, reason: "empty") }
        if case .secret = s.what { return reply(Clip.reject, c.id, reason: "secret") }
        if s.kind != c.clipKind { return reply(Clip.reject, c.id, reason: "empty") }
        let o = Outgoing(id: c.id, kind: s.kind, rate: p.rate, last: now())
        switch s.what {
        case .tooLarge: return reply(Clip.reject, c.id, reason: "too_large")
        case .secret, .nothing: return reply(Clip.reject, c.id, reason: "empty")
        case .data(let b):
            o.data = b
            o.items = s.items
        case .files(let paths):
            for path in paths {
                do {
                    let f = try openRegularFile(path)
                    o.files.append(f.fd)
                    o.items.append(ClipItem(size: f.size, name: clipName(path)))
                } catch {
                    log.warn("cannot open a file of the host clipboard", ["err": error])
                }
            }
            if o.files.isEmpty { return reply(Clip.reject, c.id, reason: "empty") }
        }
        if p.checkItems(kind: o.kind, items: o.items) != "" { return reply(Clip.reject, c.id, reason: "too_large") }
        // Opening may have waited for the user
        let again = refusal(toHost: false, kind: c.clipKind)
        if again != "" { return reply(Clip.reject, c.id, reason: again) }
        o.last = now()
        outgoing = o
        send(.clipControl(ClipControl(kind: Clip.offer, id: o.id, clipKind: o.kind, items: o.items)))
    }

    /// Sends the next chunk and schedules the one after it at the policy's rate.
    private func pump(_ o: Outgoing) {
        guard outgoing === o, o.state == .sending else { return }
        if state.closed || isLocked { return }  // the abort is already on its way to the queue
        while o.item < o.items.count, o.offset >= o.items[o.item].size {
            if !o.files.isEmpty {
                // The file must still have the announced size
                var st = stat()
                if fstat(o.files[o.item], &st) != 0 || Int64(st.st_size) != o.items[o.item].size {
                    return abortOutgoing("error", notify: true)
                }
            }
            o.item += 1
            o.offset = 0
        }
        if o.item >= o.items.count {
            o.state = .sent
            o.last = now()
            return reply(Clip.end, o.id)
        }
        let n = Int(min(Int64(Clip.maxChunk), o.items[o.item].size - o.offset))
        let chunk: [UInt8]
        if o.files.isEmpty {
            chunk = Array(o.data[Int(o.offset)..<Int(o.offset) + n])
        } else {
            guard let b = readExactly(o.files[o.item], offset: o.offset, count: n) else {
                return abortOutgoing("error", notify: true)
            }
            chunk = b
        }
        send(.clipData(ClipData(id: o.id, item: UInt16(o.item), offset: UInt64(o.offset), data: chunk)))
        o.offset += Int64(n)
        o.sent += Int64(n)
        o.last = now()
        let due = o.started + Double(o.sent) / Double(o.rate) - o.last
        if due > 0 {
            queue.asyncAfter(deadline: .now() + due) { [weak self] in self?.pump(o) }
        } else {
            queue.async { [weak self] in self?.pump(o) }
        }
    }

    private func abortOutgoing(_ reason: String, notify: Bool) {
        guard let o = outgoing else { return }
        outgoing = nil
        if notify { reply(Clip.abort, o.id, reason: reason) }
    }

    // MARK: Client -> host clipboard

    private final class Incoming {
        let id: UInt32
        let kind: String
        let items: [ClipItem]
        var last: Double
        var item = 0
        var offset: Int64 = 0
        var buffer: [UInt8] = []
        var dir: ReceiveDir?
        var file: Int32 = -1
        /// Partial file names not committed yet, and the names already committed (removed again on failure).
        var partials: [Int: String] = [:]
        var saved: [String] = []

        init(id: UInt32, kind: String, items: [ClipItem], last: Double) {
            self.id = id
            self.kind = kind
            self.items = items
            self.last = last
        }
    }

    private func offer(_ c: ClipControl) {
        let items = c.items ?? []
        let r = refusal(toHost: true, kind: c.clipKind)
        if r != "" { return reply(Clip.reject, c.id, reason: r) }
        guard let p = policy else { return }
        let tooLarge = p.checkItems(kind: c.clipKind, items: items)
        if tooLarge != "" { return reply(Clip.reject, c.id, reason: tooLarge) }
        if incoming != nil { return reply(Clip.reject, c.id, reason: "busy") }
        let i = Incoming(id: c.id, kind: c.clipKind, items: items, last: now())
        if c.clipKind == Clip.file {
            let d: ReceiveDir
            do {
                d = try ReceiveDir(dir)
            } catch {
                log.warn("cannot use the folder for files from the client", ["dir": dir, "err": error])
                return reply(Clip.reject, c.id, reason: "disabled")
            }
            let total = items.reduce(UInt64(0)) { $0 + UInt64($1.size) }
            guard let free = freeBytes(d), free >= total, free - total >= ClipShare.minFree else {
                return reply(Clip.reject, c.id, reason: "no_space")
            }
            d.removePartials()
            i.dir = d
        } else {
            i.buffer.reserveCapacity(Int(items[0].size))
        }
        // Opening the folder may have waited for the user
        let again = refusal(toHost: true, kind: c.clipKind)
        if again != "" { return reply(Clip.reject, c.id, reason: again) }
        i.last = now()
        incoming = i
        reply(Clip.accept, c.id)
    }

    /// Chunks must come item by item with contiguous offsets from 0 and never past the announced size.
    private func data(_ d: ClipData) {
        guard let i = incoming, i.id == d.id else { return }  // late chunks of an aborted transfer
        if state.closed || isLocked { return }
        let item = Int(d.item)
        if item < i.item || item >= i.items.count { return abortIncoming("error", notify: true) }
        while item > i.item {
            if i.offset != i.items[i.item].size || !finishItem(i) { return abortIncoming("error", notify: true) }
        }
        if d.offset != UInt64(i.offset) { return abortIncoming("error", notify: true) }
        if i.offset + Int64(d.data.count) > i.items[i.item].size { return abortIncoming("too_large", notify: true) }
        if i.dir == nil {
            i.buffer.append(contentsOf: d.data)
        } else {
            guard openItem(i) else { return abortIncoming("error", notify: true) }
            do {
                try writeAll(i.file, d.data)
            } catch {
                log.warn("cannot write a file received from the client", ["err": error])
                return abortIncoming("error", notify: true)
            }
        }
        i.offset += Int64(d.data.count)
        i.last = now()
    }

    /// Creates the partial file of the current item if there is none yet.
    private func openItem(_ i: Incoming) -> Bool {
        if i.file >= 0 { return true }
        guard let d = i.dir else { return false }
        do {
            let f = try d.createPartial()
            i.file = f.fd
            i.partials[i.item] = f.name
            return true
        } catch {
            log.warn("cannot create a file for receiving from the client", ["err": error])
            return false
        }
    }

    /// Completes the current item (a file is synced, closed and marked as coming from another device).
    private func finishItem(_ i: Incoming) -> Bool {
        if let d = i.dir {
            guard openItem(i), let name = i.partials[i.item] else { return false }
            let synced = fsync(i.file) == 0
            let closedOK = Darwin.close(i.file) == 0
            i.file = -1
            if !synced || !closedOK {
                log.warn("cannot save a file received from the client")
                return false
            }
            do {
                try quarantine(d.path + "/" + name)
            } catch {
                log.warn("cannot save a file received from the client", ["err": error])
                return false
            }
        }
        i.item += 1
        i.offset = 0
        return true
    }

    /// clip_end: checks that everything arrived, checks the content and commits it.
    private func end(_ id: UInt32) {
        guard let i = incoming, i.id == id else { return }
        if state.closed || isLocked { return }
        while i.item < i.items.count {
            if i.offset != i.items[i.item].size || !finishItem(i) { return abortIncoming("error", notify: true) }
        }
        var ok = false
        switch i.kind {
        case Clip.text:
            ok = validUTF8(i.buffer) && host.put(text: i.buffer)
        case Clip.image:
            ok = validPNG(i.buffer) && host.put(png: i.buffer)
        default:
            guard let d = i.dir else { break }
            do {
                for n in 0..<i.items.count {
                    guard let partial = i.partials[n] else { throw FileError("no partial file") }
                    let name = try d.commit(partial, as: sanitizeFileName(i.items[n].name))
                    i.partials[n] = nil
                    i.saved.append(name)
                }
                ok = host.put(files: i.saved.map { d.path + "/" + $0 })
            } catch {
                log.warn("cannot save a file received from the client", ["err": error])
            }
        }
        if !ok {
            log.warn("cannot put content from the client on the host clipboard")
            return abortIncoming("error", notify: true)
        }
        incoming = nil
        reply(Clip.done, id, names: i.saved.isEmpty ? nil : i.saved)
    }

    /// Drops the transfer from the client and deletes its files.
    private func abortIncoming(_ reason: String, notify: Bool) {
        guard let i = incoming else { return }
        incoming = nil
        if i.file >= 0 { _ = Darwin.close(i.file) }
        if let d = i.dir {
            i.partials.values.forEach(d.remove)
            i.saved.forEach(d.remove)
        }
        if notify { reply(Clip.abort, i.id, reason: reason) }
    }
}

/// Whether b is valid UTF-8 (NUL bytes included).
public func validUTF8(_ b: [UInt8]) -> Bool {
    var it = b.makeIterator()
    var d = UTF8()
    while true {
        switch d.decode(&it) {
        case .scalarValue: continue
        case .emptyInput: return true
        case .error: return false
        }
    }
}

/// Whether b looks like a complete PNG: the signature, a valid IHDR chunk (with its CRC) first and IEND at the end. The
/// image data is not decoded.
public func validPNG(_ b: [UInt8]) -> Bool {
    let signature: [UInt8] = [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]
    let end: [UInt8] = [0, 0, 0, 0, 0x49, 0x45, 0x4E, 0x44, 0xAE, 0x42, 0x60, 0x82]
    guard b.count >= 33 + end.count, b.starts(with: signature), b.suffix(end.count).elementsEqual(end),
          u32(b, 8) == 13, Array(b[12..<16]) == Array("IHDR".utf8) else { return false }
    let w = u32(b, 16)
    let h = u32(b, 20)
    if w == 0 || h == 0 || w > 0x7FFF_FFFF || h > 0x7FFF_FFFF { return false }
    let depths: [UInt8: [UInt8]] = [0: [1, 2, 4, 8, 16], 3: [1, 2, 4, 8], 2: [8, 16], 4: [8, 16], 6: [8, 16]]
    guard let allowed = depths[b[25]], allowed.contains(b[24]), b[26] == 0, b[27] == 0, b[28] <= 1 else { return false }
    return crc32(b[12..<29]) == u32(b, 29)
}

private func u32(_ b: [UInt8], _ o: Int) -> UInt32 {
    (UInt32(b[o]) << 24) | (UInt32(b[o + 1]) << 16) | (UInt32(b[o + 2]) << 8) | UInt32(b[o + 3])
}

private func crc32(_ b: ArraySlice<UInt8>) -> UInt32 {
    var c: UInt32 = 0xFFFF_FFFF
    for x in b {
        c ^= UInt32(x)
        for _ in 0..<8 { c = c & 1 == 1 ? (c >> 1) ^ 0xEDB8_8320 : c >> 1 }
    }
    return ~c
}

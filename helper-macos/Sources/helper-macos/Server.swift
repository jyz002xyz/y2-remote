// The IPC server: listens on the socket, accepts one gateway at a time (docs/IPC.md section 1) and runs a
// GatewaySession for it.

import Foundation
import Y2Core
import Y2IPC
import Y2Mac

/// ExternalCloses for use from any thread, with the system's uptime as the clock.
final class LockedExternalCloses {
    private let lock = NSLock()
    private var closes = ExternalCloses()

    func record() -> Bool {
        lock.lock()
        defer { lock.unlock() }
        return closes.record(at: ProcessInfo.processInfo.systemUptime)
    }

    var blocked: Bool {
        lock.lock()
        defer { lock.unlock() }
        return closes.blocked(at: ProcessInfo.processInfo.systemUptime)
    }
}

/// What every session shares.
final class HelperEnv {
    let options: HelperOptions
    let log: Logger
    /// The character table for password fields; nil if it could not be loaded (text there is then refused).
    let keychars: KeyChars?
    /// The detected host layout ("us" or "jp") and where it came from.
    let layout: String
    let layoutFrom: String
    let keyboardType: Int64
    let doubleClickInterval: TimeInterval
    let clipboard: ClipboardAccess
    /// How often the user stopped the screen sharing on the Mac; kept across gateway connections.
    let externalCloses = LockedExternalCloses()

    init(options: HelperOptions, log: Logger, keychars: KeyChars?, layout: String, layoutFrom: String,
         keyboardType: Int64, doubleClickInterval: TimeInterval, clipboard: ClipboardAccess) {
        self.options = options
        self.log = log
        self.keychars = keychars
        self.layout = layout
        self.layoutFrom = layoutFrom
        self.keyboardType = keyboardType
        self.doubleClickInterval = doubleClickInterval
        self.clipboard = clipboard
    }
}

final class HelperServer {
    private let env: HelperEnv
    private let path: String
    private var listener: UnixListener?
    private let lock = NSLock()
    private var session: GatewaySession?  // guarded by lock
    private var stopping = false  // guarded by lock

    init(env: HelperEnv, path: String) {
        self.env = env
        self.path = path
    }

    func start() throws {
        listener = try UnixListener.listen(path: path)
        Thread.detachNewThread { [self] in
            acceptLoop()
        }
    }

    private var isStopping: Bool {
        lock.lock()
        defer { lock.unlock() }
        return stopping
    }

    private func acceptLoop() {
        guard let l = listener else { return }
        while !isStopping {
            let s: UnixStream
            do {
                s = try l.accept()
            } catch {
                if isStopping { return }
                env.log.warn("connection rejected", ["err": error])
                Thread.sleep(forTimeInterval: 0.1)
                continue
            }
            lock.lock()
            if session != nil || stopping {
                lock.unlock()
                env.log.warn("a gateway is already connected; closing the new connection")
                s.close()
                continue
            }
            let gs = GatewaySession(stream: s, env: env)
            session = gs
            lock.unlock()
            Thread.detachNewThread { [self] in
                gs.serve()
                lock.lock()
                session = nil
                lock.unlock()
            }
        }
    }

    /// Stops accepting, ends the current session (which releases pressed input, stops capturing and clears the
    /// clipboard written for committed text) and calls done when finished or after a timeout. Does not block.
    func shutdown(done: @escaping () -> Void) {
        lock.lock()
        stopping = true
        let gs = session
        lock.unlock()
        listener?.close()
        gs?.close()
        DispatchQueue.global().async { [self] in
            for _ in 0..<50 {
                lock.lock()
                let busy = session != nil
                lock.unlock()
                if !busy { break }
                Thread.sleep(forTimeInterval: 0.1)
            }
            done()
        }
    }
}

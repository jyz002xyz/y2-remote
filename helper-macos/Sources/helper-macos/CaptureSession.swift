// One screen sharing period (capture_start to capture_stop): ScreenCaptureKit -> VideoToolbox -> VIDEO_FRAME, the
// input injector, and the cursor poller for client-side cursor drawing.

import CoreGraphics
import CoreMedia
import CoreVideo
import Foundation
import Y2Core
import Y2IPC
import Y2Mac

/// A mutable cell filled on another thread.
final class Cell<T> {
    var value: T
    init(_ v: T) { value = v }
}

final class CaptureSession {
    private let env: HelperEnv
    private var log: Logger { env.log }
    private let conn: IPCConnection
    private let capturer = ScreenCapturer()
    private let power = DisplayPower()
    private var encoder: H264Encoder?
    private var injector: InputInjector?
    private var bounds = CGRect.zero
    private var videoWidth = 0
    private var videoHeight = 0

    // Video sending: frames are sent in order on one queue; when the gateway falls behind, frames are dropped until
    // the next keyframe
    private let out = DispatchQueue(label: "io.github.y2remote.video-send")
    private let frameLock = NSLock()
    private var pendingFrames = 0  // guarded by frameLock
    private var dropping = false  // guarded by frameLock
    private var lastPixelBuffer: CVPixelBuffer?  // guarded by frameLock
    private var idleKeyframe = false  // guarded by frameLock

    // Cursor
    private var cursorModes = [CursorMode.embedded]
    private var cursorMode = CursorMode.embedded
    private let movesLock = NSLock()
    private var moves = HostMoves()  // guarded by movesLock
    private var poller: CursorPoller?

    /// Called when the user stopped the screen sharing on the Mac (on ScreenCaptureKit's queue; must not block).
    private let onUserStop: (CaptureSession) -> Void

    private init(env: HelperEnv, conn: IPCConnection, onUserStop: @escaping (CaptureSession) -> Void) {
        self.env = env
        self.conn = conn
        self.onUserStop = onUserStop
    }

    /// Starts capturing, encoding and injecting. Blocks until the capture runs (call on the receiving thread).
    static func start(env: HelperEnv, conn: IPCConnection,
                      onUserStop: @escaping (CaptureSession) -> Void) throws -> CaptureSession {
        let cs = CaptureSession(env: env, conn: conn, onUserStop: onUserStop)
        try cs.begin()
        return cs
    }

    private func begin() throws {
        if !SystemState.hasScreenCapturePermission() {
            log.warn("Screen Recording permission is not granted (System Settings > Privacy & Security)")
        }
        if !SystemState.hasInputPermission(prompt: false) {
            log.warn("the permission to control the Mac is not granted; input is not injected (System Settings > Privacy & Security)",
                     ["pane": SystemState.inputPermissionPane()])
        }
        // Keep the display on while sharing, and turn it on first: a display that is off cannot be captured (D21)
        if !power.keepOn() { log.warn("cannot keep the display on while sharing the screen") }
        let wanted = SystemState.displayID(preferred: env.options.display)
        let wasOff = DisplayPower.isOff(wanted)
        if wasOff {
            log.info("the display is off; turning it on", ["on": DisplayPower.wake(wanted)])
        }
        let displayID = SystemState.displayID(preferred: env.options.display)

        // Client-side cursor drawing if the system cursor can be read
        let probe = Cell<Bool>(false)
        let displayPoints = SystemState.displayBounds(displayID).size
        DispatchQueue.main.sync {
            MainActor.assumeIsolated {
                probe.value = CursorReader().currentShape(displayPoints: displayPoints) != nil
            }
        }
        if probe.value {
            cursorModes = [CursorMode.client, CursorMode.embedded]
        } else {
            log.warn("cannot read the system cursor; drawing the cursor into the video")
            cursorModes = [CursorMode.embedded]
        }
        cursorMode = cursorModes[0]

        let enc = Cell<H264Encoder?>(nil)
        capturer.onFrame = { [weak self] pb, pts in
            guard let self = self, let e = enc.value else { return }
            self.frameLock.lock()
            self.lastPixelBuffer = pb
            self.idleKeyframe = false
            self.frameLock.unlock()
            do {
                try e.encode(pb, pts: pts)
            } catch {
                self.log.warn("cannot encode a frame", ["err": error])
            }
        }
        capturer.onIdle = { [weak self] in
            guard let self = self, let e = enc.value else { return }
            self.frameLock.lock()
            let pb = self.idleKeyframe ? self.lastPixelBuffer : nil
            self.idleKeyframe = false
            self.frameLock.unlock()
            if let p = pb {
                // The screen is still: answer a keyframe request with the last frame
                try? e.encode(p, pts: CMClockGetTime(CMClockGetHostTimeClock()))
            }
        }
        capturer.onStop = { [weak self] s, byUser in
            guard let self = self else { return }
            if byUser {
                self.onUserStop(self)
                return
            }
            self.log.warn("screen capture stopped; closing the connection (the gateway reconnects)", ["err": s])
            self.conn.close()
        }

        // The encoder must exist before the first frame; the capture size is known only after start, so frames that
        // arrive before the encoder is set are dropped (enc.value is nil)
        let settings = ScreenCapturer.Settings(displayID: displayID, maxWidth: env.options.maxWidth,
                                               fps: env.options.fps,
                                               showsCursor: cursorMode == CursorMode.embedded)
        // A display that was just turned on can be missing from ScreenCaptureKit's list for a moment
        var tries = wasOff ? 10 : 1
        while true {
            do {
                try capturer.start(settings)
                break
            } catch CaptureError.noDisplay where tries > 1 {
                tries -= 1
                Thread.sleep(forTimeInterval: 0.3)
            }
        }
        bounds = capturer.bounds
        videoWidth = capturer.width
        videoHeight = capturer.height
        injector = InputInjector(display: bounds, doubleClickInterval: env.doubleClickInterval,
                                 pixelsPerNotch: env.options.wheelPixels, keyboardType: env.keyboardType)
        let e: H264Encoder
        do {
            e = try H264Encoder(width: videoWidth, height: videoHeight, fps: env.options.fps,
                                bitrateKbps: env.options.bitrateKbps,
                                output: { [weak self] f in self?.frameReady(f) },
                                onError: { [weak self] s in self?.log.warn("video encoder", ["err": s]) })
        } catch {
            capturer.stop()
            throw error
        }
        frameLock.lock()
        encoder = e
        frameLock.unlock()
        enc.value = e
        log.info("screen sharing session started", ["display": displayID, "size": "\(videoWidth)x\(videoHeight)",
                                                    "points": "\(Int(bounds.width))x\(Int(bounds.height))",
                                                    "encoder": e.name, "cursor_modes": cursorModes.joined(separator: ",")])
        send(.control(Control(kind: ControlKind.videoInfo, width: videoWidth, height: videoHeight,
                              fps: env.options.fps, encoder: e.name)))
        if cursorMode == CursorMode.client {
            startPoller()
        }
    }

    private func send(_ m: Message) {
        do {
            try conn.send(m)
        } catch {
            log.debug("cannot send", ["type": m.logName, "err": error])
        }
    }

    // MARK: Video

    private func frameReady(_ f: EncodedFrame) {
        frameLock.lock()
        if !f.keyframe && (dropping || pendingFrames >= 8) {
            dropping = true
            let e = encoder
            frameLock.unlock()
            e?.requestKeyframe()
            return
        }
        dropping = false
        pendingFrames += 1
        frameLock.unlock()
        out.async { [weak self] in
            guard let self = self else { return }
            self.send(.videoFrame(VideoFrame(ptsMicros: f.ptsMicros, keyframe: f.keyframe, data: f.data)))
            self.frameLock.lock()
            self.pendingFrames -= 1
            self.frameLock.unlock()
        }
    }

    func requestKeyframe() {
        frameLock.lock()
        let e = encoder
        idleKeyframe = true
        frameLock.unlock()
        e?.requestKeyframe()
    }

    // MARK: Input (called on the receiving thread only)

    private func injected(_ x: Float, _ y: Float) {
        movesLock.lock()
        moves.injected(x: x, y: y, time: ProcessInfo.processInfo.systemUptime)
        movesLock.unlock()
    }

    func motion(x: Float, y: Float) {
        injected(x, y)
        injector?.motion(nx: x, ny: y)
    }

    func button(x: Float, y: Float, buttons: UInt8) {
        injected(x, y)
        injector?.button(nx: x, ny: y, held: buttons)
    }

    func wheel(x: Float, y: Float, dx: Int16, dy: Int16) {
        injected(x, y)
        injector?.wheel(nx: x, ny: y, dx: dx, dy: dy)
    }

    func key(vk: UInt16, down: Bool) { injector?.key(vk: vk, down: down) }
    func isPressed(vk: UInt16) -> Bool { injector?.isPressed(vk: vk) ?? false }
    func tap(_ p: KeyPress) { injector?.tap(vk: p.vk, shift: p.shift, option: p.option) }
    func paste() { injector?.paste() }

    /// Types committed text as Unicode key events (Return and Tab as keys).
    func typeText(_ text: String) {
        guard let inj = injector else { return }
        for seg in textSegments(text) {
            switch seg {
            case .unicode(let u): inj.typeUnicode(u)
            case .key(let vk): inj.tap(vk: vk, shift: false)
            }
        }
    }

    func releaseAll() -> (keys: Int, buttons: Int) {
        injector?.releaseAll() ?? (keys: 0, buttons: 0)
    }

    // MARK: Cursor

    func sendCursorMode() {
        send(.control(Control(kind: ControlKind.cursorMode, mode: cursorMode, modes: cursorModes)))
    }

    func setCursorMode(_ mode: String) {
        guard cursorModes.contains(mode) else {
            log.info("unusable cursor drawing mode requested", ["want": mode])
            return
        }
        guard mode != cursorMode else { return }
        cursorMode = mode
        log.info("cursor drawing mode switched", ["mode": mode])
        capturer.setShowsCursor(mode == CursorMode.embedded)
        if mode == CursorMode.embedded {
            stopPoller()
            // Hidden (the position has no meaning, so the center)
            send(.cursorState(CursorState(visible: false, hostMoved: false, id: 0, x: 0.5, y: 0.5)))
        } else {
            startPoller()
        }
    }

    private func hostMoved(_ x: Float, _ y: Float) -> Bool {
        movesLock.lock()
        defer { movesLock.unlock() }
        return moves.moved(x: x, y: y, width: videoWidth, height: videoHeight,
                           time: ProcessInfo.processInfo.systemUptime)
    }

    private func startPoller() {
        stopPoller()
        let b = bounds
        let p = Cell<CursorPoller?>(nil)
        let sendFn: (Message) -> Void = { [weak self] m in self?.send(m) }
        let movedFn: (Float, Float) -> Bool = { [weak self] x, y in self?.hostMoved(x, y) ?? true }
        DispatchQueue.main.sync {
            MainActor.assumeIsolated {
                let cp = CursorPoller(bounds: b, send: sendFn, hostMoved: movedFn)
                cp.start()
                p.value = cp
            }
        }
        poller = p.value
    }

    private func stopPoller() {
        guard let p = poller else { return }
        poller = nil
        DispatchQueue.main.async {
            MainActor.assumeIsolated {
                p.stop()
            }
        }
    }

    // MARK: Stop

    /// Releases pressed input, stops the cursor poller, the capture and the encoder. Returns what was released.
    func stop() -> (keys: Int, buttons: Int) {
        let r = releaseAll()
        stopPoller()
        capturer.onFrame = nil
        capturer.onIdle = nil
        capturer.onStop = nil
        capturer.stop()
        frameLock.lock()
        let e = encoder
        encoder = nil
        lastPixelBuffer = nil
        frameLock.unlock()
        e?.invalidate()
        out.sync {}
        power.release()
        return r
    }
}

/// Polls the system cursor on the main thread and sends CURSOR_SHAPE (each id once per connection) and CURSOR_STATE
/// (only on change).
@MainActor
final class CursorPoller {
    private let reader = CursorReader()
    private let bounds: CGRect
    private let sendMessage: (Message) -> Void
    private let hostMoved: (Float, Float) -> Bool
    private var timer: Timer?
    private var sentShapes = Set<UInt32>()
    private var lastState: CursorState?

    init(bounds: CGRect, send: @escaping (Message) -> Void, hostMoved: @escaping (Float, Float) -> Bool) {
        self.bounds = bounds
        self.sendMessage = send
        self.hostMoved = hostMoved
    }

    func start() {
        timer?.invalidate()
        timer = Timer.scheduledTimer(withTimeInterval: 1.0 / 30, repeats: true) { [weak self] _ in
            MainActor.assumeIsolated {
                guard let s = self else { return }
                s.tick()
            }
        }
    }

    func stop() {
        timer?.invalidate()
        timer = nil
    }

    private func tick() {
        let shape = reader.currentShape(displayPoints: bounds.size)
        if let s = shape, !sentShapes.contains(s.id) {
            if sentShapes.count >= 1024 { sentShapes.removeAll() }
            sentShapes.insert(s.id)
            sendMessage(.cursorShape(s))
        }
        guard let loc = cursorLocation() else { return }
        let n = normalizedPoint(loc, display: bounds)
        let visible = n.inside && shape != nil
        let st = CursorState(visible: visible, hostMoved: visible && hostMoved(n.x, n.y),
                             id: visible ? (shape?.id ?? 0) : 0, x: n.x, y: n.y)
        if st != lastState {
            lastState = st
            sendMessage(.cursorState(st))
        }
    }
}

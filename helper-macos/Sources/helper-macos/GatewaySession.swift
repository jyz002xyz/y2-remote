// One gateway connection (the counterpart of helper-linux's serve): HELLO, then messages until the connection ends.
// Screen capture and input injection run only between capture_start and capture_stop (capture_on_demand).
//
// Threads: serve() receives and handles every message on its own thread, including input injection, so input is
// injected in order. The scene timer, the encoder and the cursor poller (main thread) only send.

import CoreGraphics
import Foundation
import Y2Core
import Y2IPC
import Y2Mac

final class GatewaySession {
    private let stream: UnixStream
    private let env: HelperEnv
    private var log: Logger { env.log }
    private var conn: IPCConnection?
    /// Held while a message is handled, and while the user's stop on the Mac ends the capture on another thread.
    private let captureLock = NSLock()
    private var capture: CaptureSession?  // guarded by captureLock
    private let closeLock = NSLock()
    private var closing = false

    // Committed text (set_text_method / text_method)
    private let methods: [String]
    private var method: String
    /// The layout from CONTROL host_layout (the gateway's host-layout setting); nil means the detected one.
    private var hostLayout: String?
    /// The KEY messages come from the key-input field (CONTROL key_source); used only on the receiving thread.
    private var keyField = false

    // Scene and counts
    private let sceneLock = NSLock()
    private var scene = Scene.normal  // guarded by sceneLock
    private var counter = InputCounter()  // guarded by sceneLock
    private var sceneTimer: DispatchSourceTimer?

    // Clipboard sharing
    private var clip: ClipShare?  // guarded by sceneLock; only while sharing the screen
    /// The last clip_policy, kept across screen sharing periods.
    private var clipPolicy: ClipControl?

    init(stream: UnixStream, env: HelperEnv) {
        self.stream = stream
        self.env = env
        switch env.options.textMethod {
        case "keyevent": methods = [TextMethod.keyEvent]
        case "clipboard": methods = [TextMethod.clipboard]
        default: methods = [TextMethod.keyEvent, TextMethod.clipboard]
        }
        method = methods[0]
    }

    /// Ends the connection (serve() then cleans up and returns).
    func close() {
        closeLock.lock()
        closing = true
        closeLock.unlock()
        stream.close()
    }

    private var isClosing: Bool {
        closeLock.lock()
        defer { closeLock.unlock() }
        return closing
    }

    private static let capabilities = [
        Capability.textInput, Capability.captureOnDemand, Capability.textMethodSelect, Capability.cursorMetadata,
        Capability.secureInput, Capability.inputCounts, Capability.captureRecreate, Capability.clipboard,
        Capability.clipboardFiles,
    ]

    func serve() {
        defer { stream.close() }
        let c: IPCConnection
        do {
            c = try IPCConnection.handshake(stream: stream, local: Hello(
                role: Role.helper, platform: Platform.macOS, capabilities: GatewaySession.capabilities,
                hostLayout: env.layout, hostLayoutFrom: env.layoutFrom))
        } catch {
            log.error("handshake failed; disconnecting", ["err": error])
            return
        }
        conn = c
        log.info("gateway connected (screen sharing does not start until a client connects)")
        defer { log.info("gateway connection ended") }
        defer {
            captureLock.lock()
            defer { captureLock.unlock() }
            if capture != nil {
                stopCapture(reason: isClosing ? "shutdown" : "ipc_disconnect")
            }
        }
        while true {
            let m: Message?
            do {
                m = try c.recv()
            } catch {
                if !isClosing {
                    log.error("received an invalid message; disconnecting", ["err": error])
                }
                break
            }
            guard let msg = m else { break }
            handle(msg)
        }
    }

    private func send(_ m: Message) {
        guard let c = conn else { return }
        do {
            try c.send(m)
        } catch {
            log.debug("cannot send", ["type": m.logName, "err": error])
        }
    }

    // MARK: Messages

    private func handle(_ m: Message) {
        captureLock.lock()
        defer { captureLock.unlock() }
        switch m {
        case .control(let c):
            handleControl(c)
        case .motion(let v):
            capture?.motion(x: v.x, y: v.y)
        case .button(let v):
            if env.options.debug { log.debug("BUTTON", ["seq": v.seq, "buttons": v.buttons]) }
            capture?.button(x: v.x, y: v.y, buttons: v.buttons)
        case .wheel(let v):
            if env.options.debug { log.debug("WHEEL", ["seq": v.seq, "dx": v.dx, "dy": v.dy]) }
            capture?.wheel(x: v.x, y: v.y, dx: v.dx, dy: v.dy)
        case .key(let k):
            handleKey(k)
        case .text(let t):
            handleText(t)
        case .clipControl(let c):
            if c.kind == Clip.policy { clipPolicy = c }
            currentClip?.handle(m)
        case .clipData:
            currentClip?.handle(m)
        default:
            break  // the other types cannot come from the gateway (rejected by recv)
        }
    }

    private func handleControl(_ c: Control) {
        switch c.kind {
        case ControlKind.captureStart:
            keyField = false  // key_source starts as direct in every screen sharing period
            guard capture == nil, let conn = conn else { return }
            if env.externalCloses.blocked {
                log.warn("screen sharing start refused (it was stopped on the Mac repeatedly)")
                send(.control(Control(kind: ControlKind.captureClosed, reason: CaptureClosed.repeated)))
                return
            }
            log.info("screen sharing start requested (a client connected)")
            do {
                let cp = try CaptureSession.start(env: env, conn: conn, onUserStop: { [weak self] cs in
                    DispatchQueue.global(qos: .userInitiated).async { self?.stoppedByUser(cs) }
                })
                capture = cp
                sendTextMethod()
                let natural = SystemState.naturalScrolling()
                log.info("host scroll direction", ["natural": natural])
                send(.control(Control(kind: ControlKind.scrollPref, natural: natural)))
                cp.sendCursorMode()
                startSceneTimer()
                startClipboard()
            } catch {
                log.error("cannot start the screen sharing session", ["err": error])
                if conn.remote.has(Capability.noPicture) {  // an older gateway does not know the message
                    let reason: String
                    if !SystemState.hasScreenCapturePermission() {
                        reason = NoPicture.permission
                    } else if DisplayPower.isOff(SystemState.displayID(preferred: env.options.display)) {
                        reason = NoPicture.displayOff
                    } else {
                        reason = NoPicture.failed
                    }
                    send(.control(Control(kind: ControlKind.noPicture, reason: reason)))
                }
            }
        case ControlKind.captureStop:
            if capture != nil {
                log.info("screen sharing stop requested (no client left)")
                stopCapture(reason: "capture_stop")
            }
        case ControlKind.setTextMethod:
            guard capture != nil else { return }
            log.info("text input method switch requested", ["method": c.method])
            setTextMethod(c.method)
            sendTextMethod()
        case ControlKind.setCursorMode:
            capture?.setCursorMode(c.mode)
            capture?.sendCursorMode()
        case ControlKind.hostLayout:
            hostLayout = c.layout
            log.info("host layout set by the gateway", ["layout": c.layout])
        case ControlKind.keySource:
            // sent on the same ordered stream as KEY: applies to the KEY messages that follow
            keyField = c.source == KeySource.keyField
        case ControlKind.inputCountsRequest:
            sceneLock.lock()
            let counts = counter.take()
            sceneLock.unlock()
            send(.control(Control(kind: ControlKind.inputCounts, counts: counts)))
        case ControlKind.releaseAll:
            if let r = capture?.releaseAll() {
                log.info("received release_all", ["released_keys": r.keys, "released_buttons": r.buttons])
            }
        case ControlKind.keyframeRequest:
            capture?.requestKeyframe()
        case ControlKind.setVideo:
            log.warn("set_video is not supported (set -fps and -max-width at startup)",
                     ["size": "\(c.width)x\(c.height)", "fps": c.fps])
        default:
            break
        }
    }

    // MARK: Text method

    private func sendTextMethod() {
        send(.control(Control(kind: ControlKind.textMethod, method: method, methods: methods)))
    }

    private func setTextMethod(_ m: String) {
        guard methods.contains(m) else {
            // In every new session the gateway asks for ibus, which macOS does not have
            log.info("requested text input method is not usable; keeping the current one",
                     ["requested": m, "method": method])
            return
        }
        method = m
        if m == TextMethod.clipboard {
            log.warn("text input method: clipboard (the clipboard content is overwritten on every paste)")
        } else {
            log.info("text input method: keyevent (the clipboard is not used)")
            clearClipboard(why: "switched back to keyevent", all: false)
        }
    }

    /// Clears the pasteboard if it still holds what y2-remote wrote (never anything else, D12): committed text, and
    /// with all also content from the client.
    private func clearClipboard(why: String, all: Bool) {
        if env.clipboard.clearOwned(all: all) {
            log.info("cleared the clipboard written by y2-remote", ["when": why])
        }
    }

    // MARK: Clipboard sharing

    private var currentClip: ClipShare? {
        sceneLock.lock()
        defer { sceneLock.unlock() }
        return clip
    }

    /// Starts clipboard sharing for this screen sharing period (after startSceneTimer, which reads the scene). The host
    /// clipboard is not read at any other time.
    private func startClipboard() {
        let dir = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Downloads/y2-remote").path
        sceneLock.lock()
        let cs = ClipShare(host: env.clipboard, dir: dir, scene: scene, log: log,
                           send: { [weak self] m in self?.send(m) })
        clip = cs
        sceneLock.unlock()
        log.info("clipboard sharing started", ["pasteboard_access": env.clipboard.accessBehavior])
        if let p = clipPolicy { cs.handle(.clipControl(p)) }
        cs.start()
    }

    private func stopClipboard() {
        sceneLock.lock()
        let cs = clip
        clip = nil
        sceneLock.unlock()
        cs?.close()
    }

    // MARK: Scenes

    /// Reads the scene from the system now and reports a change. Called before every KEY and TEXT, so the route
    /// and the counting always use the scene at the time of injection.
    private func currentScene() -> String {
        let s = SystemState.scene()
        sceneLock.lock()
        defer { sceneLock.unlock() }
        if s != scene {
            scene = s
            counter.sceneChanged(to: s)
            clip?.setScene(s)
            log.info("input scene changed", ["scene": s])
            send(.control(Control(kind: ControlKind.inputScene, scene: s)))
        }
        return s
    }

    private func startSceneTimer() {
        sceneLock.lock()
        scene = SystemState.scene()
        counter.sceneChanged(to: scene)
        send(.control(Control(kind: ControlKind.inputScene, scene: scene)))
        sceneLock.unlock()
        let t = DispatchSource.makeTimerSource(queue: DispatchQueue.global(qos: .userInitiated))
        t.schedule(deadline: .now() + 0.25, repeating: 0.25)
        t.setEventHandler { [weak self] in
            _ = self?.currentScene()
        }
        t.resume()
        sceneTimer = t
    }

    private func stopSceneTimer() {
        sceneTimer?.cancel()
        sceneTimer = nil
    }

    // MARK: Input

    private func handleKey(_ k: Key) {
        guard let cp = capture else { return }
        guard let vk = KeyMap.virtualKey(k.code) else {
            log.debug("key not in the macOS key table; ignored", ["code": KeyMap.logName(k.code)])
            return
        }
        let s = currentScene()
        switch route(scene: s) {
        case .refuse:
            // Locked: nothing is typed, but a key pressed before the lock is still released
            if !k.down && cp.isPressed(vk: vk) {
                cp.key(vk: vk, down: false)
            }
        case .keystrokes:
            // Nothing about keys in secure scenes is logged or counted except the episode
            cp.key(vk: vk, down: k.down)
            if k.down {
                sceneLock.lock()
                counter.secureInput()
                sceneLock.unlock()
            }
        case .normal, .normalWithoutClipboard:
            // Nothing is logged or counted about keys from the key-input field
            if env.options.debug && !keyField {
                log.debug("KEY", ["seq": k.seq, "code": KeyMap.logName(k.code), "down": k.down])
            }
            cp.key(vk: vk, down: k.down)
            if k.down && !keyField {
                sceneLock.lock()
                counter.key()
                sceneLock.unlock()
            }
        }
    }

    private func handleText(_ t: TextInput) {
        guard let cp = capture else { return }
        let s = currentScene()
        switch route(scene: s) {
        case .refuse:
            return
        case .keystrokes:
            let layout = hostLayout ?? env.layout
            guard let table = env.keychars, let presses = secureKeystrokes(t.text, layout: layout, table: table) else {
                send(.control(Control(kind: ControlKind.secureInputRefused)))
                return
            }
            for p in presses {
                cp.tap(p)
            }
            sceneLock.lock()
            counter.secureInput()
            sceneLock.unlock()
        case .normalWithoutClipboard:
            // Lock state unknown: never through the clipboard (a password must never end up there)
            if env.options.debug { log.debug("TEXT", ["seq": t.seq]) }
            cp.typeText(t.text)
            count(text: t.text, method: TextMethod.keyEvent)
        case .normal:
            if env.options.debug { log.debug("TEXT", ["seq": t.seq]) }
            if method == TextMethod.clipboard && env.clipboard.writeCommitted(t.text) {
                cp.paste()
                count(text: t.text, method: method)
            } else {
                // Also when the clipboard is busy (macOS is asking the user about it)
                cp.typeText(t.text)
                count(text: t.text, method: TextMethod.keyEvent)
            }
        }
    }

    private func count(text: String, method: String) {
        sceneLock.lock()
        counter.text(method: method, characters: text.unicodeScalars.count)
        sceneLock.unlock()
    }

    // MARK: Stop

    /// The user stopped the screen sharing on the Mac (D18): it stays stopped, and the gateway tells the client. The
    /// next capture_start (a client connects again) starts it again.
    private func stoppedByUser(_ cs: CaptureSession) {
        captureLock.lock()
        defer { captureLock.unlock() }
        guard capture === cs else { return }
        log.warn("screen sharing was stopped on the Mac")
        stopCapture(reason: "external")
        let limited = env.externalCloses.record()
        if limited {
            log.warn("screen sharing was stopped repeatedly; it does not start again for a while",
                     ["seconds": Int(ExternalCloses.window)])
        }
        send(.control(Control(kind: ControlKind.captureClosed,
                              reason: limited ? CaptureClosed.repeated : CaptureClosed.external)))
    }

    private func stopCapture(reason: String) {
        stopSceneTimer()
        if let cp = capture {
            let r = cp.stop()
            log.info("released all pressed inputs", ["reason": reason, "released_keys": r.keys,
                                                     "released_buttons": r.buttons])
        }
        capture = nil
        stopClipboard()
        clearClipboard(why: "stopping screen sharing", all: true)
        method = methods[0]
        log.info("screen sharing session stopped")
    }
}

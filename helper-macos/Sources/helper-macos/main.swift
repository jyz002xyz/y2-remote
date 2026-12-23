// helper-macos (Y2RemoteHelper.app): the macOS helper (design: docs/HELPER-MACOS.md).
//
// It listens on the IPC socket in the per-user temporary directory, accepts one gateway at a time, and only between
// capture_start and capture_stop captures the main display (ScreenCaptureKit), encodes it (VideoToolbox H.264) and
// injects input (CGEvent). Committed text is typed as Unicode key events (keyevent) or pasted (clipboard); in password
// fields (Secure Event Input) it is typed as keystrokes on the host layout; while the screen is locked input is refused
// (D5). It runs as an LSUIElement app (no Dock icon) so that TCC grants the permissions (screen
// recording, controlling the Mac) to the app.

import AppKit
import Foundation
import Y2Core
import Y2IPC
import Y2Mac

_ = signal(SIGPIPE, SIG_IGN)

func parseOptions() -> HelperOptions {
    do {
        return try HelperOptions.parse(Array(CommandLine.arguments.dropFirst()))
    } catch {
        FileHandle.standardError.write(Data("\(error)\n\n\(HelperOptions.usage)".utf8))
        exit(2)
    }
}

@MainActor
enum HelperApp {
    static var server: HelperServer?
    static var signalSources: [DispatchSourceSignal] = []

    static func run(_ o: HelperOptions) {
        if o.help {
            FileHandle.standardOutput.write(Data(HelperOptions.usage.utf8))
            exit(0)
        }
        let log = Logger(minimum: o.debug ? .debug : .info)
        let path: String
        do {
            if o.socket.isEmpty {
                path = try SocketPaths.defaultHelperSocket()
            } else {
                path = o.socket
            }
            try SocketPaths.checkLength(path)
        } catch {
            log.error("refusing to start", ["err": error])
            exit(1)
        }

        // The character table for password fields (ipc/keychars/keychars.json, copied into the bundle)
        var table: KeyChars?
        let url = o.keychars.isEmpty ? Bundle.main.url(forResource: "keychars", withExtension: "json")
            : URL(fileURLWithPath: o.keychars)
        if let u = url {
            do {
                table = try KeyChars(contentsOf: u)
            } catch {
                log.warn("cannot load the character table; text in password fields will be refused", ["err": error])
            }
        } else {
            log.warn("character table not found in the app bundle; text in password fields will be refused")
        }

        let layout = SystemState.hostLayout()
        log.info("host keyboard layout", ["layout": layout.layout, "from": layout.from])
        if !SystemState.hasScreenCapturePermission() {
            log.warn("Screen Recording permission is not granted; asking (System Settings > Privacy & Security)")
            _ = SystemState.requestScreenCapturePermission()
        }
        if !SystemState.hasInputPermission(prompt: true) {
            log.warn("the permission to control the Mac is not granted; asking (System Settings > Privacy & Security)",
                     ["pane": SystemState.inputPermissionPane()])
        }

        let env = HelperEnv(options: o, log: log, keychars: table, layout: layout.layout, layoutFrom: layout.from,
                            keyboardType: SystemState.keyboardType(), doubleClickInterval: NSEvent.doubleClickInterval,
                            clipboard: PasteboardAccess())
        let srv = HelperServer(env: env, path: path)
        do {
            try srv.start()
        } catch {
            log.error("cannot open the socket", ["err": error, "socket": path])
            exit(1)
        }
        server = srv
        log.info("listening", ["socket": path, "fps": o.fps, "max_width": o.maxWidth, "text_method": o.textMethod])

        for sig in [SIGTERM, SIGINT] {
            _ = signal(sig, SIG_IGN)
            let s = DispatchSource.makeSignalSource(signal: sig, queue: .main)
            s.setEventHandler {
                log.info("exiting on a signal")
                srv.shutdown {
                    DispatchQueue.main.async {
                        log.info("exited")
                        exit(0)
                    }
                }
            }
            s.resume()
            signalSources.append(s)
        }

        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)
        app.run()
    }
}

let options = parseOptions()
MainActor.assumeIsolated {
    HelperApp.run(options)
}

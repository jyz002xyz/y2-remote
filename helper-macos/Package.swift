// swift-tools-version:5.9
// helper-macos: the macOS helper (design: docs/HELPER-MACOS.md). Only system frameworks, no third-party packages.
//
// Targets:
//   Y2IPC        IPC v1 (docs/IPC.md): codec, strict JSON, connection rules, Unix socket transport. Foundation only
//   Y2Core       pure logic: key table, secure input, text splitting, AVCC to Annex-B, pointer and cursor helpers,
//                options, logging. Unit-tested without any permission
//   Y2Mac        the system side: ScreenCaptureKit, VideoToolbox, CGEvent, NSCursor, NSPasteboard
//   helper-macos the executable of Y2RemoteHelper.app (scripts/make-app.sh builds the bundle)
import PackageDescription

let package = Package(
    name: "helper-macos",
    platforms: [.macOS(.v14)],
    products: [
        .executable(name: "helper-macos", targets: ["helper-macos"]),
    ],
    targets: [
        .target(name: "Y2IPC"),
        .target(name: "Y2Core", dependencies: ["Y2IPC"]),
        .target(name: "Y2Mac", dependencies: ["Y2Core", "Y2IPC"]),
        .executableTarget(name: "helper-macos", dependencies: ["Y2IPC", "Y2Core", "Y2Mac"]),
        .testTarget(name: "Y2IPCTests", dependencies: ["Y2IPC"]),
        .testTarget(name: "Y2CoreTests", dependencies: ["Y2Core", "Y2IPC"]),
        .testTarget(name: "Y2MacTests", dependencies: ["Y2Mac", "Y2Core", "Y2IPC"]),
    ]
)

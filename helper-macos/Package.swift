// swift-tools-version:5.9
// helper-macos: the macOS helper (skeleton; design: docs/HELPER-MACOS.md). Only system frameworks, no third-party
// packages. For now it contains the IPC v1 frame header (docs/IPC.md section 2) and its tests, so that the macOS CI
// job builds and tests real code.
import PackageDescription

let package = Package(
    name: "helper-macos",
    platforms: [.macOS(.v14)],
    targets: [
        .target(name: "Y2IPC"),
        .executableTarget(name: "helper-macos", dependencies: ["Y2IPC"]),
        .testTarget(name: "Y2IPCTests", dependencies: ["Y2IPC"]),
    ]
)

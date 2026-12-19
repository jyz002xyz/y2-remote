// Mirrors the handshake, direction and sequence tests of ipc/codec_test.go over a real socket pair.

import Foundation
import XCTest
@testable import Y2IPC

final class Box<T> {
    var value: T
    init(_ v: T) { value = v }
}

final class ConnectionTests: XCTestCase {
    /// Runs the helper side of the handshake on another thread and the gateway side here.
    private func pair(helperHello: Hello = Hello(role: Role.helper, platform: Platform.mock,
                                                 capabilities: [Capability.textInput]))
        throws -> (gw: IPCConnection, helper: IPCConnection, gwStream: UnixStream, helperStream: UnixStream) {
        let (a, b) = try UnixStream.pair()
        let result = Box<Result<IPCConnection, Error>?>(nil)
        let done = DispatchSemaphore(value: 0)
        DispatchQueue.global().async {
            result.value = Result { try IPCConnection.handshake(stream: b, local: helperHello, timeout: 2) }
            done.signal()
        }
        let gw = try IPCConnection.handshake(stream: a, local: Hello(role: Role.gateway), timeout: 2)
        XCTAssertEqual(done.wait(timeout: .now() + 5), .success)
        let helper = try XCTUnwrap(result.value).get()
        return (gw, helper, a, b)
    }

    func testHandshakeAndDirection() throws {
        let p = try pair()
        XCTAssertEqual(p.gw.remote.platform, Platform.mock)
        XCTAssertTrue(p.gw.remote.has(Capability.textInput))
        XCTAssertEqual(p.helper.remote.role, Role.gateway)

        // The gateway cannot send VIDEO_FRAME; the helper cannot send set_video or release_all
        XCTAssertThrowsError(try p.gw.send(.videoFrame(VideoFrame(ptsMicros: 0, keyframe: false, data: [0, 0, 1, 9]))))
        XCTAssertThrowsError(try p.helper.send(.control(Control(kind: ControlKind.setVideo, width: 640, height: 480, fps: 30))))
        XCTAssertThrowsError(try p.helper.send(.control(Control(kind: ControlKind.releaseAll))))

        // send numbers input messages from 1 (the caller's number is overwritten); MOTION and CONTROL take none
        try p.gw.send(.key(Key(seq: 99, code: "KeyA", down: true)))
        try p.gw.send(.motion(Motion(x: 0.5, y: 0.5)))
        try p.gw.send(.control(Control(kind: ControlKind.releaseAll)))
        try p.gw.send(.button(Button(x: 0.5, y: 0.5, buttons: ButtonBits.left)))
        try p.gw.send(.text(TextInput(text: "あ")))
        var seqs: [UInt64] = []
        var kinds: [String] = []
        for _ in 0..<5 {
            let m = try XCTUnwrap(try p.helper.recv())
            kinds.append(m.type.name)
            if let s = m.seq { seqs.append(s) }
        }
        XCTAssertEqual(seqs, [1, 2, 3])
        XCTAssertEqual(kinds, ["KEY", "MOTION", "CONTROL", "BUTTON", "TEXT"])

        // The helper's messages reach the gateway
        try p.helper.send(.control(Control(kind: ControlKind.inputScene, scene: Scene.password)))
        XCTAssertEqual(try p.gw.recv(), .control(Control(kind: ControlKind.inputScene, scene: Scene.password)))

        // A wrong-direction message written past the sender's check is refused by the receiver
        try p.gwStream.writeAll(try encodeMessage(.videoFrame(VideoFrame(ptsMicros: 0, keyframe: false, data: [0, 0, 1, 9]))))
        XCTAssertThrowsError(try p.helper.recv()) { e in
            guard case .wrongDirection = e as? IPCError else { return XCTFail("\(e)") }
        }
    }

    func testSecondHelloIsRefused() throws {
        let p = try pair()
        try p.gwStream.writeAll(try encodeMessage(.hello(Hello(role: Role.gateway))))
        XCTAssertThrowsError(try p.helper.recv())
    }

    func testSequenceViolations() throws {
        let cases: [String: [UInt64]] = ["gap": [1, 3], "regression": [1, 2, 1], "duplicate": [1, 1], "starts with 2": [2]]
        for (name, seqs) in cases {
            let p = try pair()
            for n in seqs {
                try p.gwStream.writeAll(try encodeMessage(.key(Key(seq: n, code: "KeyA", down: false))))
            }
            var err: Error?
            for _ in seqs {
                do {
                    _ = try p.helper.recv()
                } catch {
                    err = error
                    break
                }
            }
            guard case .sequence = err as? IPCError else {
                XCTFail("\(name): expected a sequence error, got \(String(describing: err))")
                continue
            }
        }
    }

    private func handshakeAgainst(raw: [UInt8]) throws -> Error? {
        let (a, b) = try UnixStream.pair()
        try b.writeAll(raw)
        do {
            _ = try IPCConnection.handshake(stream: a, local: Hello(role: Role.gateway), timeout: 2)
            return nil
        } catch {
            return error
        }
    }

    func testHandshakeFailures() throws {
        let v99 = frame(0x01, Array(#"{"version":99,"role":"helper","platform":"mock","capabilities":[]}"#.utf8))
        let v0 = frame(0x01, Array(#"{"version":0,"role":"helper","platform":"mock","capabilities":[]}"#.utf8))
        let notHello = frame(0x05, [0, 0, 0, 0, 0, 0, 0, 1, 0x68, 0x69])
        let sameRole = frame(0x01, Array(#"{"version":1,"role":"gateway","platform":"","capabilities":[]}"#.utf8))
        for raw in [v99, v0, notHello, sameRole] {
            let e = try handshakeAgainst(raw: raw)
            guard case .handshake = e as? IPCError else {
                XCTFail("expected a handshake error, got \(String(describing: e))")
                continue
            }
        }
    }

    func testHandshakeTimeout() throws {
        let (a, b) = try UnixStream.pair()
        let start = Date()
        try withExtendedLifetime(b) {
            // The peer stays open but never sends HELLO
            XCTAssertThrowsError(try IPCConnection.handshake(stream: a, local: Hello(role: Role.gateway), timeout: 0.3))
        }
        XCTAssertLessThan(Date().timeIntervalSince(start), 2)
    }

    func testCleanEndAndTruncation() throws {
        let p = try pair()
        p.gwStream.close()
        XCTAssertNil(try p.helper.recv(), "EOF at a frame boundary is a clean end")

        let q = try pair()
        let f = try encodeMessage(.control(Control(kind: ControlKind.releaseAll)))
        try q.gwStream.writeAll(Array(f[0..<7]))
        q.gwStream.close()
        XCTAssertThrowsError(try q.helper.recv()) { e in XCTAssertEqual(e as? IPCError, .truncated) }
    }
}

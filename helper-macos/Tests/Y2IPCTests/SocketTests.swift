// The Unix socket transport (docs/IPC.md section 1, docs/HELPER-MACOS.md section 2). Every test works in its own
// directory under /tmp; the helper's real socket path is only computed, never created.

import Darwin
import Foundation
import XCTest
@testable import Y2IPC

final class SocketTests: XCTestCase {
    private var base = ""

    override func setUpWithError() throws {
        base = "/tmp/y2t-\(getpid())-\(UInt32.random(in: 0...UInt32.max))"
        XCTAssertEqual(mkdir(base, 0o700), 0)
    }

    override func tearDownWithError() throws {
        try? FileManager.default.removeItem(atPath: base)
    }

    private func mode(_ path: String) -> (type: mode_t, perm: mode_t) {
        var st = stat()
        XCTAssertEqual(lstat(path, &st), 0)
        return (st.st_mode & S_IFMT, st.st_mode & 0o777)
    }

    func testListenPermissionsAndPeerCheck() throws {
        let path = base + "/r/helper.sock"
        let l = try UnixListener.listen(path: path)
        defer { l.close() }
        XCTAssertEqual(mode(base + "/r").perm, 0o700)
        XCTAssertEqual(mode(path).type, S_IFSOCK)
        XCTAssertEqual(mode(path).perm, 0o600)

        let accepted = Box<Result<UnixStream, Error>?>(nil)
        let done = DispatchSemaphore(value: 0)
        DispatchQueue.global().async {
            accepted.value = Result { try l.accept() }
            done.signal()
        }
        let c = try UnixStream.connect(path: path)
        XCTAssertEqual(try c.peerUID(), getuid())
        XCTAssertEqual(done.wait(timeout: .now() + 5), .success)
        let s = try XCTUnwrap(accepted.value).get()
        XCTAssertEqual(try s.peerUID(), getuid())

        // Data flows both ways
        try c.writeAll([1, 2, 3])
        XCTAssertEqual(try s.readFull(3), [1, 2, 3])

        // A second listener on the same path refuses to start (the first one answers)
        XCTAssertThrowsError(try UnixListener.listen(path: path)) { e in
            XCTAssertEqual(e as? SocketError, .inUse(path))
        }
    }

    func testCloseRemovesTheSocket() throws {
        let path = base + "/r/helper.sock"
        let l = try UnixListener.listen(path: path)
        l.close()
        XCTAssertNotEqual(access(path, F_OK), 0)
    }

    func testStaleSocketIsReplaced() throws {
        let path = base + "/r/helper.sock"
        XCTAssertEqual(mkdir(base + "/r", 0o700), 0)
        // A socket file without a listener (a crashed helper leaves one)
        let fd = Darwin.socket(AF_UNIX, SOCK_STREAM, 0)
        var addr = try makeAddress(path)
        let r = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                Darwin.bind(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        XCTAssertEqual(r, 0)
        Darwin.close(fd)
        XCTAssertEqual(mode(path).type, S_IFSOCK)
        let l = try UnixListener.listen(path: path)
        l.close()
    }

    func testOtherFilesAreNeverRemoved() throws {
        let path = base + "/r/helper.sock"
        XCTAssertEqual(mkdir(base + "/r", 0o700), 0)
        XCTAssertTrue(FileManager.default.createFile(atPath: path, contents: Data("keep".utf8)))
        XCTAssertThrowsError(try UnixListener.listen(path: path)) { e in
            XCTAssertEqual(e as? SocketError, .notASocket(path))
        }
        XCTAssertEqual(try String(contentsOfFile: path, encoding: .utf8), "keep")
    }

    func testDirectoryRules() throws {
        // A looser directory is fixed to 0700
        XCTAssertEqual(mkdir(base + "/loose", 0o755), 0)
        XCTAssertEqual(chmod(base + "/loose", 0o755), 0)
        let l = try UnixListener.listen(path: base + "/loose/helper.sock")
        l.close()
        XCTAssertEqual(mode(base + "/loose").perm, 0o700)

        // A symbolic link is refused
        XCTAssertEqual(mkdir(base + "/real", 0o700), 0)
        XCTAssertEqual(symlink(base + "/real", base + "/link"), 0)
        XCTAssertThrowsError(try UnixListener.listen(path: base + "/link/helper.sock")) { e in
            XCTAssertEqual(e as? SocketError, .notADirectory(base + "/link"))
        }
    }

    func testPathLength() throws {
        let long = base + "/" + String(repeating: "x", count: 120) + "/helper.sock"
        XCTAssertThrowsError(try UnixListener.listen(path: long)) { e in
            XCTAssertEqual(e as? SocketError, .pathTooLong(long))
        }
        XCTAssertNoThrow(try SocketPaths.checkLength(String(repeating: "a", count: 103)))
        XCTAssertThrowsError(try SocketPaths.checkLength(String(repeating: "a", count: 104)))
    }

    func testDefaultPathIsInTheUserTempDir() throws {
        let dir = try SocketPaths.userTempDir()
        XCTAssertTrue(dir.hasPrefix("/"))
        let p = try SocketPaths.defaultHelperSocket()
        XCTAssertTrue(p.hasSuffix("/y2-remote/helper.sock"))
        XCTAssertTrue(p.hasPrefix(dir.hasSuffix("/") ? dir : dir + "/"))
        XCTAssertLessThan(p.utf8.count, SocketPaths.sunPathSize)
    }
}

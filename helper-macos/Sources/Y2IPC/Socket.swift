// The IPC transport on macOS (docs/HELPER-MACOS.md section 2, docs/IPC.md section 1): a Unix stream socket in the
// per-user temporary directory, directory 0700, socket 0600, stale sockets removed only if they are sockets, and the
// peer's UID checked with getpeereid().

import Darwin
import Foundation

public enum SocketError: Error, Equatable, CustomStringConvertible {
    case pathTooLong(String)
    case notADirectory(String)
    case notOwned(String)
    case notASocket(String)
    case inUse(String)
    case sys(String, Int32)

    public var description: String {
        switch self {
        case .pathTooLong(let p): return "socket path is too long for sun_path (104 bytes on macOS): \(p)"
        case .notADirectory(let p): return "\(p) is not a directory (symlinks are not allowed)"
        case .notOwned(let p): return "\(p) is not owned by the current user"
        case .notASocket(let p): return "\(p) is not a socket; not removing it"
        case .inUse(let p): return "another process is already listening on \(p)"
        case .sys(let what, let e): return "\(what): \(String(cString: strerror(e)))"
        }
    }
}

public enum SocketPaths {
    /// The size of sockaddr_un.sun_path on macOS, including the terminating NUL.
    public static let sunPathSize = 104

    /// The per-user temporary directory (confstr(_CS_DARWIN_USER_TEMP_DIR), under /var/folders/…/T/).
    public static func userTempDir() throws -> String {
        let n = confstr(_CS_DARWIN_USER_TEMP_DIR, nil, 0)
        guard n > 0 else { throw SocketError.sys("confstr(_CS_DARWIN_USER_TEMP_DIR)", errno) }
        var buf = [CChar](repeating: 0, count: n)
        guard confstr(_CS_DARWIN_USER_TEMP_DIR, &buf, buf.count) > 0 else {
            throw SocketError.sys("confstr(_CS_DARWIN_USER_TEMP_DIR)", errno)
        }
        return buf.withUnsafeBufferPointer { String(cString: $0.baseAddress!) }
    }

    /// <per-user temporary directory>/y2-remote/helper.sock
    public static func defaultHelperSocket() throws -> String {
        var d = try userTempDir()
        if !d.hasSuffix("/") { d += "/" }
        let p = d + "y2-remote/helper.sock"
        try checkLength(p)
        return p
    }

    /// The path plus its NUL must fit in sun_path.
    public static func checkLength(_ path: String) throws {
        if path.utf8.count >= sunPathSize { throw SocketError.pathTooLong(path) }
    }
}

func makeAddress(_ path: String) throws -> sockaddr_un {
    try SocketPaths.checkLength(path)
    var addr = sockaddr_un()
    addr.sun_family = sa_family_t(AF_UNIX)
    addr.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
    let bytes = Array(path.utf8)
    withUnsafeMutableBytes(of: &addr.sun_path) { raw in
        raw.copyBytes(from: bytes)
    }
    return addr
}

func setCloseOnExec(_ fd: Int32) {
    _ = fcntl(fd, F_SETFD, FD_CLOEXEC)
}

/// Prepares the socket directory: created 0700 if missing, must be a real directory (not a symlink) owned by us; a
/// looser mode is fixed to 0700. Only the last component is created (its parent must exist).
public func ensurePrivateDirectory(_ dir: String) throws {
    if mkdir(dir, 0o700) != 0 && errno != EEXIST {
        throw SocketError.sys("mkdir \(dir)", errno)
    }
    var st = stat()
    guard lstat(dir, &st) == 0 else { throw SocketError.sys("lstat \(dir)", errno) }
    guard (st.st_mode & S_IFMT) == S_IFDIR else { throw SocketError.notADirectory(dir) }
    guard st.st_uid == getuid() else { throw SocketError.notOwned(dir) }
    if (st.st_mode & 0o777) != 0o700 {
        guard chmod(dir, 0o700) == 0 else { throw SocketError.sys("chmod \(dir)", errno) }
    }
}

/// A listening Unix socket.
public final class UnixListener {
    public let path: String
    private let fd: Int32
    private let lock = NSLock()
    private var closed = false

    private init(path: String, fd: Int32) {
        self.path = path
        self.fd = fd
    }

    /// Creates the socket (directory 0700, socket 0600). An existing socket that answers is an error (another process
    /// is running); one that does not answer is removed. Other files are never removed.
    public static func listen(path: String) throws -> UnixListener {
        var addr = try makeAddress(path)
        let dir = (path as NSString).deletingLastPathComponent
        try ensurePrivateDirectory(dir)
        var st = stat()
        if lstat(path, &st) == 0 {
            guard (st.st_mode & S_IFMT) == S_IFSOCK else { throw SocketError.notASocket(path) }
            if let c = try? UnixStream.connect(path: path, checkPeer: false) {
                c.close()
                throw SocketError.inUse(path)
            }
            guard unlink(path) == 0 else { throw SocketError.sys("unlink \(path)", errno) }
        } else if errno != ENOENT {
            throw SocketError.sys("lstat \(path)", errno)
        }
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw SocketError.sys("socket", errno) }
        setCloseOnExec(fd)
        let old = umask(0o177)  // 0600 from the moment the socket is created
        let r = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                Darwin.bind(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        let bindErr = errno
        umask(old)
        guard r == 0 else {
            Darwin.close(fd)
            throw SocketError.sys("bind \(path)", bindErr)
        }
        guard chmod(path, 0o600) == 0, Darwin.listen(fd, 4) == 0 else {
            let e = errno
            Darwin.close(fd)
            unlink(path)
            throw SocketError.sys("listen \(path)", e)
        }
        return UnixListener(path: path, fd: fd)
    }

    /// Accepts one connection and checks that the peer has our UID (a mismatch closes it and throws
    /// IPCError.peerUID). Blocks.
    public func accept() throws -> UnixStream {
        while true {
            let c = Darwin.accept(fd, nil, nil)
            if c < 0 {
                if errno == EINTR { continue }
                throw SocketError.sys("accept", errno)
            }
            let s = UnixStream(fd: c)
            do {
                try s.checkPeerUID()
            } catch {
                s.close()
                throw error
            }
            return s
        }
    }

    /// Stops listening and removes the socket file (only if it is still a socket).
    public func close() {
        lock.lock()
        defer { lock.unlock() }
        if closed { return }
        closed = true
        shutdown(fd, SHUT_RDWR)
        Darwin.close(fd)
        var st = stat()
        if lstat(path, &st) == 0 && (st.st_mode & S_IFMT) == S_IFSOCK {
            unlink(path)
        }
    }
}

/// A connected Unix stream socket. SIGPIPE is disabled on it (SO_NOSIGPIPE) and writes time out after
/// IPC.writeTimeout seconds.
public final class UnixStream: ByteStream {
    private let fd: Int32
    private let lock = NSLock()
    private var shut = false

    init(fd: Int32) {
        self.fd = fd
        setCloseOnExec(fd)
        var one: Int32 = 1
        _ = setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout<Int32>.size))
        UnixStream.setTimeout(fd, SO_SNDTIMEO, IPC.writeTimeout)
    }

    deinit {
        Darwin.close(fd)
    }

    /// Connects to path. With checkPeer the listener must have our UID.
    public static func connect(path: String, checkPeer: Bool = true) throws -> UnixStream {
        var addr = try makeAddress(path)
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw SocketError.sys("socket", errno) }
        let s = UnixStream(fd: fd)
        let r = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                Darwin.connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard r == 0 else { throw SocketError.sys("connect \(path)", errno) }
        if checkPeer {
            try s.checkPeerUID()
        }
        return s
    }

    /// A connected pair (for tests).
    public static func pair() throws -> (UnixStream, UnixStream) {
        var fds: [Int32] = [0, 0]
        guard socketpair(AF_UNIX, SOCK_STREAM, 0, &fds) == 0 else { throw SocketError.sys("socketpair", errno) }
        return (UnixStream(fd: fds[0]), UnixStream(fd: fds[1]))
    }

    /// The UID of the peer process (getpeereid).
    public func peerUID() throws -> uid_t {
        var uid: uid_t = 0
        var gid: gid_t = 0
        guard getpeereid(fd, &uid, &gid) == 0 else { throw SocketError.sys("getpeereid", errno) }
        return uid
    }

    public func checkPeerUID() throws {
        let p = try peerUID()
        if p != getuid() {
            throw IPCError.peerUID(peer: UInt32(p), own: UInt32(getuid()))
        }
    }

    static func setTimeout(_ fd: Int32, _ opt: Int32, _ seconds: Double?) {
        var tv = timeval(tv_sec: 0, tv_usec: 0)
        if let s = seconds, s > 0 {
            tv.tv_sec = Int(s)
            tv.tv_usec = Int32((s - Double(Int(s))) * 1_000_000)
        }
        _ = setsockopt(fd, SOL_SOCKET, opt, &tv, socklen_t(MemoryLayout<timeval>.size))
    }

    public func setReadTimeout(_ seconds: Double?) {
        UnixStream.setTimeout(fd, SO_RCVTIMEO, seconds)
    }

    public func readFull(_ count: Int) throws -> [UInt8]? {
        if count == 0 { return [] }
        var buf = [UInt8](repeating: 0, count: count)
        var got = 0
        while got < count {
            let n = buf.withUnsafeMutableBytes { raw -> Int in
                read(fd, raw.baseAddress! + got, count - got)
            }
            if n > 0 {
                got += n
                continue
            }
            if n == 0 {
                if got == 0 { return nil }
                throw IPCError.truncated
            }
            let e = errno
            if e == EINTR { continue }
            if e == EAGAIN || e == EWOULDBLOCK { throw IPCError.io("read timed out") }
            throw IPCError.io("read: \(String(cString: strerror(e)))")
        }
        return buf
    }

    public func writeAll(_ bytes: [UInt8]) throws {
        var done = 0
        while done < bytes.count {
            let n = bytes.withUnsafeBytes { raw -> Int in
                write(fd, raw.baseAddress! + done, bytes.count - done)
            }
            if n > 0 {
                done += n
                continue
            }
            let e = errno
            if n < 0 && e == EINTR { continue }
            close()
            if e == EAGAIN || e == EWOULDBLOCK { throw IPCError.io("write timed out") }
            throw IPCError.io("write: \(String(cString: strerror(e)))")
        }
    }

    public func close() {
        lock.lock()
        defer { lock.unlock() }
        if shut { return }
        shut = true
        shutdown(fd, SHUT_RDWR)
    }
}

// Files exchanged through clipboard sharing (docs/CLIPBOARD.md section 6). The rules and their order are those of
// ipc/safefile (name.go, receive_unix.go); keep them the same.

import CoreServices
import Darwin
import Foundation

/// The longest name sanitizeFileName returns (UTF-8 bytes), leaving room for " (NNN)" within 255 bytes.
public let maxFileNameBytes = 200

/// The longest extension kept when a name is shortened.
private let maxExtensionBytes = 20

/// Windows device names. They are changed on every host so that files can be copied on to Windows machines unchanged.
private let reservedNames: Set<String> = {
    var s: Set<String> = ["CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"]
    for p in ["COM", "LPT"] {
        for d in ["0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "\u{B9}", "\u{B2}", "\u{B3}"] {
            s.insert(p + d)
        }
    }
    return s
}()

private typealias Scalars = [Unicode.Scalar]

private func string(_ s: Scalars) -> String {
    var v = String.UnicodeScalarView()
    v.append(contentsOf: s)
    return String(v)
}

private func byteCount(_ s: Scalars) -> Int { s.reduce(0) { $0 + UTF8.width($1) } }

/// A formatting character that is not shown but changes how a name is displayed.
private func isInvisible(_ v: UInt32) -> Bool {
    (v >= 0x200B && v <= 0x200F) || (v >= 0x202A && v <= 0x202E) || (v >= 0x2060 && v <= 0x2069) || v == 0xFEFF
        || v == 0x061C || v == 0x00AD
}

private func trimEnd(_ s: Scalars) -> Scalars {
    var out = s
    while let l = out.last, l == "." || l == " " { out.removeLast() }
    return out
}

/// The index of the dot that starts the extension; nil without an extension (a leading or trailing dot does not count).
private func extensionStart(_ s: Scalars) -> Int? {
    guard let i = s.lastIndex(of: "."), i > 0, i < s.count - 1 else { return nil }
    return i
}

private func shorten(_ s: Scalars, _ limit: Int) -> Scalars {
    if byteCount(s) <= limit { return s }
    var base = s
    var ext: Scalars = []
    if let i = extensionStart(s), byteCount(Scalars(s[i...])) <= maxExtensionBytes {
        base = Scalars(s[..<i])
        ext = Scalars(s[i...])
    }
    var out: Scalars = []
    var n = byteCount(ext)
    for c in base {
        n += UTF8.width(c)
        if n > limit { break }
        out.append(c)
    }
    return out + ext
}

/// Turns a file name from another device into a safe name for one file in one directory: no separators, control or
/// invisible characters, no leading dot, no trailing dots or spaces, no Windows device names, at most
/// maxFileNameBytes bytes, never empty. The name is normalized to NFC first (Finder's names are often decomposed,
/// which other systems show as separate marks).
public func sanitizeFileName(_ name: String) -> String {
    var s: Scalars = []
    // Scalars, not characters: a combining mark after "." or "/" must not hide it
    for c in name.precomposedStringWithCanonicalMapping.unicodeScalars {
        let v = c.value
        if c == "/" || c == "\\" {
            s.append("_")
        } else if v < 0x20 || (v >= 0x7F && v < 0xA0) || isInvisible(v) {
            continue
        } else {
            s.append(c)
        }
    }
    while let f = s.first, f.properties.isWhitespace { s.removeFirst() }
    while let l = s.last, l.properties.isWhitespace { s.removeLast() }
    s = trimEnd(s)
    if s.first == "." { s[0] = "_" }
    let base = string(trimEnd(Scalars(s.prefix(while: { $0 != "." }))))
    if reservedNames.contains(base.uppercased()) { s.insert("_", at: 0) }
    s = trimEnd(shorten(s, maxFileNameBytes))
    return s.isEmpty ? "file" : string(s)
}

/// The name to try for the n-th attempt (n >= 2): "name (n).ext".
public func numberedFileName(_ name: String, _ n: Int) -> String {
    let s = Scalars(name.unicodeScalars)
    guard let i = extensionStart(s) else { return "\(name) (\(n))" }
    return string(Scalars(s[..<i])) + " (\(n))" + string(Scalars(s[i...]))
}

/// An error without any file name, so that it can be logged.
public struct FileError: Error, Equatable, CustomStringConvertible {
    public let what: String
    public let code: Int32

    public init(_ what: String, _ code: Int32 = 0) {
        self.what = what
        self.code = code
    }

    public var description: String { code == 0 ? what : "\(what): \(String(cString: strerror(code)))" }
}

/// Opens path for reading only if it is a regular file (the last component is not a symbolic link; opening does not
/// block on pipes or devices). The caller closes the descriptor.
public func openRegularFile(_ path: String) throws -> (fd: Int32, size: Int64) {
    let fd = open(path, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC | O_NOCTTY)
    if fd < 0 { throw FileError("open", errno) }
    var st = stat()
    if fstat(fd, &st) != 0 {
        let e = errno
        close(fd)
        throw FileError("fstat", e)
    }
    if st.st_mode & S_IFMT != S_IFREG {
        close(fd)
        throw FileError("not a regular file")
    }
    return (fd, Int64(st.st_size))
}

/// The size of path if it is a regular file (not a symbolic link), without opening it.
public func regularFileSize(_ path: String) -> Int64? {
    var st = stat()
    guard lstat(path, &st) == 0, st.st_mode & S_IFMT == S_IFREG else { return nil }
    return Int64(st.st_size)
}

/// Writes all of data.
public func writeAll(_ fd: Int32, _ data: [UInt8]) throws {
    try data.withUnsafeBytes { p in
        var off = 0
        while off < p.count {
            let n = write(fd, p.baseAddress! + off, p.count - off)
            if n < 0 {
                if errno == EINTR { continue }
                throw FileError("write", errno)
            }
            off += n
        }
    }
}

/// Reads exactly count bytes at offset; nil if the file is shorter or cannot be read.
public func readExactly(_ fd: Int32, offset: Int64, count: Int) -> [UInt8]? {
    var out = [UInt8](repeating: 0, count: count)
    let ok = out.withUnsafeMutableBytes { p -> Bool in
        var got = 0
        while got < count {
            let n = pread(fd, p.baseAddress! + got, count - got, off_t(offset) + off_t(got))
            if n < 0 && errno == EINTR { continue }
            if n <= 0 { return false }
            got += n
        }
        return true
    }
    return ok ? out : nil
}

/// The folder files from the client are saved in. Files are created and renamed relative to the opened directory, so
/// swapping the path for a link after the check has no effect.
public final class ReceiveDir {
    /// Starts the names of files still being received (hidden, removed on abort).
    public static let partialPrefix = ".y2-remote-partial-"

    public let path: String
    private let fd: Int32

    /// Prepares path (created 0700 if missing; ours; a directory, not a symbolic link; the permissions of others are
    /// removed) and opens it. macOS may ask the user about access to the Downloads folder here; the call then blocks
    /// until the user answers.
    public init(_ path: String) throws {
        if mkdir(path, 0o700) != 0 && errno != EEXIST { throw FileError("mkdir", errno) }
        let d = open(path, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        if d < 0 { throw FileError("open the folder", errno) }
        var st = stat()
        var err: FileError?
        if fstat(d, &st) != 0 {
            err = FileError("fstat", errno)
        } else if st.st_mode & S_IFMT != S_IFDIR {
            err = FileError("not a directory")
        } else if st.st_uid != getuid() {
            err = FileError("the folder is not owned by the current user")
        } else if st.st_mode & 0o077 != 0 && fchmod(d, st.st_mode & 0o700) != 0 {
            err = FileError("fchmod", errno)
        }
        if let e = err {
            close(d)
            throw e
        }
        self.path = path
        fd = d
    }

    deinit { close(fd) }

    /// Creates a new, empty file (0600) with a random hidden name, exclusively. The caller closes the descriptor.
    public func createPartial() throws -> (fd: Int32, name: String) {
        for _ in 0..<10 {
            let name = ReceiveDir.partialPrefix + String(UInt64.random(in: 0...UInt64.max), radix: 16)
            let f = openat(fd, name, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, 0o600)
            if f < 0 {
                if errno == EEXIST { continue }
                throw FileError("create", errno)
            }
            if fchmod(f, 0o600) != 0 {
                let e = errno
                close(f)
                remove(name)
                throw FileError("fchmod", e)
            }
            return (f, name)
        }
        throw FileError("no free file name")
    }

    /// Renames the partial file to name without replacing anything ("name (2).ext", ... if it exists) and returns the
    /// name used. name must already be sanitized.
    public func commit(_ partial: String, as name: String) throws -> String {
        if name.isEmpty || name == "." || name == ".." || name.utf8.contains(UInt8(ascii: "/")) {
            throw FileError("invalid file name")
        }
        for n in 1...9999 {
            let cand = n == 1 ? name : numberedFileName(name, n)
            if renameatx_np(fd, partial, fd, cand, UInt32(RENAME_EXCL)) == 0 {
                _ = fsync(fd)
                return cand
            }
            if errno != EEXIST { throw FileError("rename", errno) }
        }
        throw FileError("no free file name")
    }

    public func remove(_ name: String) {
        _ = unlinkat(fd, name, 0)
    }

    /// Removes partial files left behind (for example by a crash).
    public func removePartials() {
        let names = (try? FileManager.default.contentsOfDirectory(atPath: path)) ?? []
        for n in names where n.hasPrefix(ReceiveDir.partialPrefix) {
            var st = stat()
            if fstatat(fd, n, &st, AT_SYMLINK_NOFOLLOW) == 0 && st.st_mode & S_IFMT == S_IFREG {
                remove(n)
            }
        }
    }

    /// The bytes available to us on the folder's file system.
    public func freeBytes() -> UInt64? {
        var st = statfs()
        guard fstatfs(fd, &st) == 0 else { return nil }
        return UInt64(st.f_bavail) * UInt64(st.f_bsize)
    }
}

/// Marks a received file as coming from another device (com.apple.quarantine), so that Gatekeeper checks programs
/// when they are opened. Throws if the mark is not there afterwards.
public func quarantineFile(_ path: String, agent: String) throws {
    var url = URL(fileURLWithPath: path)
    var v = URLResourceValues()
    v.quarantineProperties = [
        kLSQuarantineTypeKey as String: kLSQuarantineTypeOtherDownload as String,
        kLSQuarantineAgentNameKey as String: agent,
    ]
    do {
        try url.setResourceValues(v)
    } catch {
        throw FileError("cannot set the quarantine attribute")
    }
    if getxattr(path, "com.apple.quarantine", nil, 0, 0, XATTR_NOFOLLOW) <= 0 {
        throw FileError("cannot set the quarantine attribute")
    }
}

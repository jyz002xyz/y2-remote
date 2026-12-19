// An IPC connection after the HELLO exchange (ipc/conn.go): direction rules and sequence numbers of input messages
// (docs/IPC.md sections 3 and 5).

import Foundation

public final class IPCConnection {
    private let stream: ByteStream
    private let reader: FrameReader
    private let writeLock = NSLock()
    private var sendSeq: UInt64 = 0  // guarded by writeLock
    private var recvSeq: UInt64 = 0  // recv is called from one thread only

    public let local: Hello
    public let remote: Hello

    private init(stream: ByteStream, reader: FrameReader, local: Hello, remote: Hello) {
        self.stream = stream
        self.reader = reader
        self.local = local
        self.remote = remote
    }

    /// Sends the local HELLO, then receives and checks the peer's HELLO. A version mismatch, the same role, or a first
    /// message that is not HELLO is an error (the caller closes the stream).
    ///
    /// The local HELLO is written before reading: it is at most 4 KiB, which always fits in a socket buffer, so both
    /// sides can do the same without blocking each other.
    public static func handshake(stream: ByteStream, local: Hello, timeout: Double = IPC.handshakeTimeout) throws
        -> IPCConnection {
        var l = local
        l.version = IPC.protocolVersion
        try l.validate()
        let reader = FrameReader(stream)
        stream.setReadTimeout(timeout)
        defer { stream.setReadTimeout(nil) }
        do {
            try stream.writeAll(try encodeMessage(.hello(l)))
        } catch {
            throw IPCError.handshake("sending HELLO: \(error)")
        }
        let m: Message?
        do {
            m = try reader.readMessage()
        } catch {
            throw IPCError.handshake("\(error)")
        }
        guard let first = m else { throw IPCError.handshake("connection closed before HELLO") }
        guard case .hello(let h) = first else { throw IPCError.handshake("first message is not HELLO (\(first.type.name))") }
        if h.version != IPC.protocolVersion {
            throw IPCError.handshake("protocol version mismatch (peer \(h.version), self \(IPC.protocolVersion))")
        }
        if h.role == l.role { throw IPCError.handshake("peer has the same role as us (\(h.role))") }
        return IPCConnection(stream: stream, reader: reader, local: l, remote: h)
    }

    /// Sends m. Our role must be allowed to send it. Input messages get the next sequence number of this connection
    /// (their own number is overwritten). Safe to call from several threads. A write error closes the connection.
    public func send(_ m: Message) throws {
        try allowed(role: local.role, m)
        writeLock.lock()
        defer { writeLock.unlock() }
        var msg = m
        if m.seq != nil {
            msg = m.withSeq(sendSeq + 1)
        }
        let b = try encodeMessage(msg)
        do {
            try stream.writeAll(b)
        } catch {
            stream.close()
            throw error
        }
        if m.seq != nil {
            sendSeq += 1
        }
    }

    /// Receives the next message; nil at a clean end. A type the peer may not send, a second HELLO or a sequence
    /// number other than the previous + 1 is an error: close the connection. Call from one thread only.
    public func recv() throws -> Message? {
        guard let m = try reader.readMessage() else { return nil }
        try allowed(role: remote.role, m)
        if let s = m.seq {
            if s != recvSeq + 1 {
                throw IPCError.sequence("\(m.type.name): expected \(recvSeq + 1), got \(s)")
            }
            recvSeq += 1
        }
        return m
    }

    public func close() { stream.close() }
}

import XCTest
@testable import Y2IPC

final class FrameTests: XCTestCase {
    func testEncodeAndParse() throws {
        let frame = try encodeFrame(type: .control, payload: Array("{}".utf8))
        XCTAssertEqual(frame, [0, 0, 0, 3, 0x06, 0x7B, 0x7D])
        let h = try parseHeader(Array(frame.prefix(5)))
        XCTAssertEqual(h.type, .control)
        XCTAssertEqual(h.payloadLength, 2)
    }

    func testEmptyPayload() throws {
        let frame = try encodeFrame(type: .hello, payload: [])
        XCTAssertEqual(frame, [0, 0, 0, 1, 0x01])
        XCTAssertEqual(try parseHeader(frame).payloadLength, 0)
    }

    func testRejectsBadHeaders() {
        XCTAssertThrowsError(try parseHeader([0, 0, 0, 0, 0x01])) { XCTAssertEqual($0 as? FrameError, .badLength(0)) }
        XCTAssertThrowsError(try parseHeader([0, 0x80, 0, 1, 0x01])) {
            XCTAssertEqual($0 as? FrameError, .badLength(0x0080_0001))
        }
        XCTAssertThrowsError(try parseHeader([0, 0, 0, 1, 0x7F])) { XCTAssertEqual($0 as? FrameError, .unknownType(0x7F)) }
        XCTAssertThrowsError(try parseHeader([0, 0, 0, 1, 0x0D])) { XCTAssertEqual($0 as? FrameError, .unknownType(0x0D)) }
        XCTAssertThrowsError(try parseHeader([0, 0, 0])) { XCTAssertEqual($0 as? FrameError, .truncated) }
    }

    func testLargestFrame() throws {
        XCTAssertEqual(try parseHeader([0, 0x80, 0, 0, 0x02]).payloadLength, Int(maxFrameLength) - 1)
        XCTAssertThrowsError(try encodeFrame(type: .videoFrame, payload: [UInt8](repeating: 0, count: Int(maxFrameLength))))
    }

    func testTypeValues() {
        // The same values as ipc/protocol.go and docs/IPC.md section 4 (0x0B and 0x0C: clipboard)
        XCTAssertEqual(MessageType.allCases.map(\.rawValue), Array(1...12))
        XCTAssertEqual(MessageType.clipControl.name, "CLIP_CONTROL")
    }
}

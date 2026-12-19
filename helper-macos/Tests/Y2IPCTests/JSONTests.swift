import XCTest
@testable import Y2IPC

final class JSONTests: XCTestCase {
    private func parse(_ s: String) throws -> JSONValue { try StrictJSON.parse(Array(s.utf8)) }

    func testParsesValues() throws {
        XCTAssertEqual(try parse(#" {"a":[1,-0,2.5e3,true,false,null],"b":{"c":"d"}} "#),
                       .object(["a": .array([.number("1"), .number("-0"), .number("2.5e3"), .bool(true), .bool(false), .null]),
                                "b": .object(["c": .string("d")])]))
    }

    func testStringEscapes() throws {
        XCTAssertEqual(try parse(#""a\"\\\/\b\f\n\r\t\u3042\ud83d\ude00""#), .string("a\"\\/\u{8}\u{C}\n\r\tあ😀"))
        // Lone surrogates become U+FFFD, as in Go
        XCTAssertEqual(try parse(#""\ud800x""#), .string("\u{FFFD}x"))
        XCTAssertEqual(try parse(#""\udc00""#), .string("\u{FFFD}"))
    }

    func testRejects() {
        let bad = [
            "", "{", "{}{}", "{} x", "[1,]", "{\"a\":1,}", "01", "1.", ".5", "-", "1e", "+1", "tru", "nul",
            "\"a", "\"\u{01}\"", "\"\\x\"", "\"\\u12\"", "{\"a\" 1}", "{a:1}", "{\"a\":1,\"a\":2}",
        ]
        for s in bad {
            XCTAssertThrowsError(try parse(s), "accepted \(s.debugDescription)")
        }
        XCTAssertThrowsError(try StrictJSON.parse([0x22, 0xFF, 0x22]), "invalid UTF-8")
        let deep = String(repeating: "[", count: 40) + String(repeating: "]", count: 40)
        XCTAssertThrowsError(try parse(deep), "too deep")
    }

    func testUTF8Validation() {
        XCTAssertTrue(isValidUTF8(Array("aあ😀".utf8)))
        XCTAssertFalse(isValidUTF8([0xC0, 0x80]))  // overlong
        XCTAssertFalse(isValidUTF8([0xED, 0xA0, 0x80]))  // surrogate
        XCTAssertFalse(isValidUTF8([0xF4, 0x90, 0x80, 0x80]))  // above U+10FFFF
        XCTAssertFalse(isValidUTF8([0xE3, 0x81]))  // truncated
        XCTAssertFalse(isValidUTF8([0x80]))
    }

    func testObjectReader() throws {
        let v = try parse(#"{"n":42,"f":1.0,"e":1e2,"big":9223372036854775808,"s":"x","b":true,"z":null,"neg":-1}"#)
        XCTAssertThrowsError(try JSONObjectReader(v, allowed: ["n"]))  // unknown fields
        let r = try JSONObjectReader(v, allowed: ["n", "f", "e", "big", "s", "b", "z", "neg"])
        XCTAssertEqual(try r.int("n"), 42)
        XCTAssertThrowsError(try r.int("f"))  // Go rejects 1.0 for int fields
        XCTAssertThrowsError(try r.int("e"))
        XCTAssertThrowsError(try r.int64("big"))
        XCTAssertEqual(try r.uint64("big"), 9_223_372_036_854_775_808)
        XCTAssertThrowsError(try r.uint32("neg"))
        XCTAssertNil(try r.string("z"))  // null is absent
        XCTAssertNil(try r.string("missing"))
        XCTAssertThrowsError(try r.string("n"))
        XCTAssertEqual(try r.bool("b"), true)
    }

    func testWriterEscapesLikeGo() {
        var out: [UInt8] = []
        JSONObjectWriter.appendString("a<b>&\"\\\u{2028}\u{2029}\n\u{1}\u{8}\u{C}\u{7F}あ", to: &out)
        XCTAssertEqual(String(decoding: out, as: UTF8.self),
                       #""a\u003cb\u003e\u0026\"\\\u2028\u2029\n\u0001\b\f"# + "\u{7F}あ\"")
    }
}

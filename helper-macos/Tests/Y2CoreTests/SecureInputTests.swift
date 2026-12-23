// Secure input scenes, the shared character table (ipc/keychars/keychars.json, read from the repository) and the
// counting rules (docs/SECURE-INPUT.md).

import Foundation
import XCTest
import Y2IPC
@testable import Y2Core

/// The repository's ipc/keychars/keychars.json (the same file make-app.sh copies into the app bundle).
func repoKeyCharsURL() -> URL {
    URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()  // Y2CoreTests
        .deletingLastPathComponent()  // Tests
        .deletingLastPathComponent()  // helper-macos
        .deletingLastPathComponent()  // repository root
        .appendingPathComponent("ipc/keychars/keychars.json")
}

final class KeyCharsTests: XCTestCase {
    func loadTable() throws -> KeyChars { try KeyChars(contentsOf: repoKeyCharsURL()) }

    func testLoadsTheSharedTable() throws {
        let t = try loadTable()
        XCTAssertEqual(t.layouts, ["jp", "us"])
        // Every code in the table has a macOS virtual key, so every listed character can be typed
        for layout in t.layouts {
            for v in 0x20...0x7E {
                let r = Unicode.Scalar(UInt8(v))
                guard let k = t.lookup(layout: layout, r) else { continue }
                XCTAssertNotNil(KeyMap.virtualKey(k.code), "\(layout) \(r): \(k.code) has no virtual key")
            }
        }
    }

    func testPrintableASCIIIsComplete() throws {
        let t = try loadTable()
        for layout in ["jp", "us"] {
            for v in 0x20...0x7E {
                XCTAssertNotNil(t.lookup(layout: layout, Unicode.Scalar(UInt8(v))), "\(layout) 0x\(String(v, radix: 16))")
            }
        }
    }

    func testLookup() throws {
        let t = try loadTable()
        XCTAssertEqual(t.lookup(layout: "us", "a"), KeyStroke(code: "KeyA", shift: false))
        XCTAssertEqual(t.lookup(layout: "jp", "Q"), KeyStroke(code: "KeyQ", shift: true))
        XCTAssertEqual(t.lookup(layout: "jp", "7"), KeyStroke(code: "Digit7", shift: false))
        XCTAssertEqual(t.lookup(layout: "us", "@"), KeyStroke(code: "Digit2", shift: true))
        XCTAssertEqual(t.lookup(layout: "jp", "@"), KeyStroke(code: "BracketLeft", shift: false))
        XCTAssertEqual(t.lookup(layout: "jp", "="), KeyStroke(code: "Minus", shift: true))
        XCTAssertEqual(t.lookup(layout: "jp", "_"), KeyStroke(code: "IntlRo", shift: true))
        XCTAssertEqual(t.lookup(layout: "jp", "\\"), KeyStroke(code: "IntlRo", shift: false))
        XCTAssertEqual(t.lookup(layout: "jp", "|"), KeyStroke(code: "IntlYen", shift: true))
        XCTAssertEqual(t.lookup(layout: "us", "\""), KeyStroke(code: "Quote", shift: true))
        XCTAssertNil(t.lookup(layout: "us", "あ"))
        XCTAssertNil(t.lookup(layout: "jp", "¥"))
        XCTAssertNil(t.lookup(layout: "jp", "\u{7}"))
        XCTAssertNil(t.lookup(layout: "de", "a"))
    }

    func testRejectsBadTables() {
        let bad = [
            #"{}"#,
            #"{"layouts":{}}"#,
            #"{"layouts":{"us":{}},"extra":1}"#,
            #"{"layouts":{"US":{}}}"#,
            #"{"layouts":{"us":{"ab":{"code":"KeyA","shift":false}}}}"#,
            #"{"layouts":{"us":{"a":{"code":"KeyA","shift":false}}}}"#,
            #"{"layouts":{"us":{"!":{"code":"Digit1","shift":true,"alt":true}}}}"#,
            #"{"layouts":{"us":{"!":{"code":"","shift":true}}}}"#,
            #"{"layouts":{"us":{"!":{"code":"Digit 1","shift":true}}}}"#,
            #"{"layouts":{"us":{"!":{"code":"Digit1","shift":1}}}}"#,
            #"{"comment":[1],"layouts":{"us":{}}}"#,
            #"{"layouts":{"us":{"!":{"code":"Digit1"}}}"#,
        ]
        for s in bad {
            XCTAssertThrowsError(try KeyChars(json: Array(s.utf8)), s)
        }
        XCTAssertNoThrow(try KeyChars(json: Array(#"{"comment":["x"],"layouts":{"us":{"!":{"code":"Digit1"}}}}"#.utf8)))
    }
}

final class SecureInputTests: XCTestCase {
    func testScenes() {
        XCTAssertEqual(inputScene(lock: .unlocked, secureEventInput: false), Scene.normal)
        XCTAssertEqual(inputScene(lock: .unlocked, secureEventInput: true), Scene.password)
        XCTAssertEqual(inputScene(lock: .locked, secureEventInput: false), Scene.locked)
        XCTAssertEqual(inputScene(lock: .locked, secureEventInput: true), Scene.locked)
        XCTAssertEqual(inputScene(lock: .unknown, secureEventInput: false), Scene.unknown)
        XCTAssertEqual(inputScene(lock: .unknown, secureEventInput: true), Scene.unknown)
    }

    func testRoutes() {
        XCTAssertEqual(route(scene: Scene.normal), .normal)
        XCTAssertEqual(route(scene: Scene.password), .keystrokes)
        XCTAssertEqual(route(scene: Scene.locked), .refuse)  // D5: no lock screen input on macOS yet
        XCTAssertEqual(route(scene: Scene.unknown), .normalWithoutClipboard)
        XCTAssertTrue(isSecureScene(Scene.password))
        XCTAssertTrue(isSecureScene(Scene.locked))
        XCTAssertFalse(isSecureScene(Scene.unknown))
        XCTAssertFalse(isSecureScene(Scene.normal))
    }

    func testKeystrokesUS() throws {
        let t = try KeyChars(contentsOf: repoKeyCharsURL())
        let got = try XCTUnwrap(secureKeystrokes("aB1!@_\n\t", layout: "us", table: t))
        XCTAssertEqual(got, [
            KeyPress(vk: VK.ansiA, shift: false), KeyPress(vk: VK.ansiB, shift: true),
            KeyPress(vk: VK.ansi1, shift: false), KeyPress(vk: VK.ansi1, shift: true),
            KeyPress(vk: VK.ansi2, shift: true), KeyPress(vk: VK.ansiMinus, shift: true),
            KeyPress(vk: VK.returnKey, shift: false), KeyPress(vk: VK.tab, shift: false),
        ])
    }

    func testExternalCloses() {
        var c = ExternalCloses()
        XCTAssertFalse(c.blocked(at: 0))
        XCTAssertFalse(c.record(at: 10))
        XCTAssertFalse(c.record(at: 20))
        XCTAssertFalse(c.record(at: 311), "the first one is older than the window")
        XCTAssertFalse(c.blocked(at: 312))
        XCTAssertTrue(c.record(at: 315))
        XCTAssertTrue(c.blocked(at: 614))
        XCTAssertFalse(c.blocked(at: 615))
        XCTAssertFalse(c.record(at: 616), "counting starts again")
    }

    func testInputPermissionPaneName() {
        XCTAssertEqual(inputPermissionPaneName(major: 15, minor: 7), "Accessibility")
        XCTAssertEqual(inputPermissionPaneName(major: 26, minor: 6), "Accessibility")
        XCTAssertEqual(inputPermissionPaneName(major: 27, minor: 0), "Device Control and Data Access")
        XCTAssertEqual(inputPermissionPaneName(major: 27, minor: 3), "System & App Protection Override")
        XCTAssertEqual(inputPermissionPaneName(major: 28, minor: 0), "System & App Protection Override")
    }

    func testKeystrokesJIS() throws {
        let t = try KeyChars(contentsOf: repoKeyCharsURL())
        let got = try XCTUnwrap(secureKeystrokes("@=_\\|:~]", layout: "jp", table: t))
        XCTAssertEqual(got, [
            KeyPress(vk: VK.ansiLeftBracket, shift: false), KeyPress(vk: VK.ansiMinus, shift: true),
            KeyPress(vk: VK.jisUnderscore, shift: true), KeyPress(vk: VK.jisYen, shift: false, option: true),
            KeyPress(vk: VK.jisYen, shift: true), KeyPress(vk: VK.ansiQuote, shift: false),
            KeyPress(vk: VK.ansiEqual, shift: true), KeyPress(vk: VK.ansiBackslash, shift: false),
        ])
    }

    func testUntypableTextIsRefusedWhole() throws {
        let t = try KeyChars(contentsOf: repoKeyCharsURL())
        XCTAssertNil(secureKeystrokes("abcあ", layout: "jp", table: t))
        XCTAssertNil(secureKeystrokes("パスワード", layout: "jp", table: t))
        XCTAssertNil(secureKeystrokes("€", layout: "us", table: t))
        XCTAssertNil(secureKeystrokes("abc", layout: "de", table: t))
        XCTAssertNil(secureKeystrokes("", layout: "us", table: t))
    }

    func testCounterNeverCountsSecureInput() {
        var c = InputCounter()
        c.sceneChanged(to: Scene.normal)
        c.key()
        c.text(method: TextMethod.keyEvent, characters: 3)
        c.text(method: TextMethod.clipboard, characters: 5)
        c.sceneChanged(to: Scene.password)
        // Many keys and texts in one episode count once, with no keys or characters
        for _ in 0..<10 { c.secureInput() }
        XCTAssertEqual(c.take(), InputCounts(keys: 1, textClipboard: 1, textClipboardChars: 5, secureInputSends: 1,
                                             textKeyEvent: 1, textKeyEventChars: 3))
        XCTAssertEqual(c.take(), InputCounts())

        // Still the same episode after take(): not counted again
        c.secureInput()
        XCTAssertEqual(c.take(), InputCounts())
        // Moving between secure scenes keeps the episode
        c.sceneChanged(to: Scene.locked)
        c.secureInput()
        XCTAssertEqual(c.take(), InputCounts())
        // Leaving ends it; the next secure scene is a new episode
        c.sceneChanged(to: Scene.normal)
        c.sceneChanged(to: Scene.password)
        c.secureInput()
        XCTAssertEqual(c.take(), InputCounts(secureInputSends: 1))
    }
}

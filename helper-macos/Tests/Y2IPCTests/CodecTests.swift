// Mirrors ipc/codec_test.go and ipc/clip_test.go, plus golden frames computed by hand from the Go encoder's rules
// (big-endian fields, json.Marshal field order, omitempty and HTML escaping).

import XCTest
@testable import Y2IPC

/// An in-memory ByteStream.
final class MemoryStream: ByteStream {
    var data: [UInt8]
    var pos = 0
    var written: [UInt8] = []

    init(_ data: [UInt8] = []) { self.data = data }

    func readFull(_ count: Int) throws -> [UInt8]? {
        if count == 0 { return [] }
        if pos >= data.count { return nil }
        if pos + count > data.count {
            pos = data.count
            throw IPCError.truncated
        }
        defer { pos += count }
        return Array(data[pos..<(pos + count)])
    }

    func writeAll(_ bytes: [UInt8]) throws { written += bytes }
    func setReadTimeout(_ seconds: Double?) {}
    func close() {}
}

func frame(_ t: UInt8, _ p: [UInt8]) -> [UInt8] {
    let n = UInt32(p.count + 1)
    return [UInt8(n >> 24), UInt8((n >> 16) & 0xFF), UInt8((n >> 8) & 0xFF), UInt8(n & 0xFF), t] + p
}

func fakePNG(_ w: UInt32, _ h: UInt32, _ n: Int) -> [UInt8] {
    var b = [UInt8](repeating: 0, count: n)
    let sig: [UInt8] = [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A]
    for i in 0..<8 { b[i] = sig[i] }
    b[11] = 13
    b[12] = 0x49
    b[13] = 0x48
    b[14] = 0x44
    b[15] = 0x52
    for (i, v) in [w, h].enumerated() {
        b[16 + i * 4] = UInt8(v >> 24)
        b[17 + i * 4] = UInt8((v >> 16) & 0xFF)
        b[18 + i * 4] = UInt8((v >> 8) & 0xFF)
        b[19 + i * 4] = UInt8(v & 0xFF)
    }
    return b
}

func testShape(_ w: UInt16, _ h: UInt16) -> CursorShape {
    CursorShape(id: 7, width: w, height: h, hotX: 4, hotY: 4, dispW: 24.0 / 1280, dispH: 24.0 / 720,
                png: fakePNG(UInt32(w), UInt32(h), 100))
}

func testPolicy() -> ClipPolicy {
    ClipPolicy(toHost: ["text", "image", "file"], toClient: ["text", "image", "file"], maxText: 1 << 20,
               maxImage: 32 << 20, maxFile: 256 << 20, maxFiles: 20, maxTotal: 1 << 30, rate: 8 << 20)
}

func validMessages() -> [Message] {
    [
        .hello(Hello(role: Role.helper, platform: Platform.mock, capabilities: [Capability.textInput, Capability.inputEcho])),
        .hello(Hello(role: Role.gateway)),
        .hello(Hello(role: Role.helper, platform: Platform.linuxWayland, hostLayout: "jp",
                     hostLayoutFrom: "mru-sources ibus:anthy -> sources xkb:jp")),
        .hello(Hello(role: Role.helper, platform: Platform.windows, capabilities: [Capability.secureDesktop])),
        .videoFrame(VideoFrame(ptsMicros: 1_234_567, keyframe: true, data: [0, 0, 0, 1, 0x67, 1, 2, 3])),
        .videoFrame(VideoFrame(ptsMicros: UInt64.max, keyframe: false, data: [0, 0, 1, 0x41])),
        .motion(Motion(x: 0, y: 1)),
        .motion(Motion(x: 0.5, y: 0.25)),
        .button(Button(seq: 1, x: 0.1, y: 0.9, buttons: ButtonBits.left | ButtonBits.forward)),
        .button(Button(seq: 2, x: 1, y: 0, buttons: 0)),
        .wheel(Wheel(seq: 3, x: 0.5, y: 0.5, dx: -120, dy: 240)),
        .key(Key(seq: 4, code: "KeyA", down: true, mods: ModBits.shift | ModBits.meta)),
        .key(Key(seq: UInt64.max, code: "NumpadEnter", down: false)),
        // Japanese text and an emoji on purpose: TEXT must carry multi-byte UTF-8 unchanged
        .text(TextInput(seq: 6, text: "こんにちは\n世界\t🙂")),
        .control(Control(kind: ControlKind.releaseAll)),
        .control(Control(kind: ControlKind.captureStart)),
        .control(Control(kind: ControlKind.captureStop)),
        .control(Control(kind: ControlKind.imeReverted)),
        .control(Control(kind: ControlKind.setTextMethod, method: TextMethod.clipboard)),
        .control(Control(kind: ControlKind.setTextMethod, method: TextMethod.keyEvent)),
        .control(Control(kind: ControlKind.textMethod, method: TextMethod.ibus, methods: [TextMethod.ibus, TextMethod.clipboard])),
        .control(Control(kind: ControlKind.textMethod, method: TextMethod.clipboard, methods: [TextMethod.clipboard])),
        .control(Control(kind: ControlKind.textMethod, method: TextMethod.keyEvent,
                         methods: [TextMethod.keyEvent, TextMethod.clipboard, TextMethod.ibus])),
        .control(Control(kind: ControlKind.scrollPref, natural: false)),
        .control(Control(kind: ControlKind.scrollPref, natural: true)),
        .control(Control(kind: ControlKind.keyframeRequest)),
        .control(Control(kind: ControlKind.setVideo, width: 1920, height: 1080, fps: 60)),
        .control(Control(kind: ControlKind.videoInfo, width: 1280, height: 720, fps: 30)),
        .control(Control(kind: ControlKind.videoInfo, width: 1536, height: 960, fps: 30, encoder: "vah264lpenc")),
        .control(Control(kind: ControlKind.inputEcho, text: "KEY KeyA down")),
        .control(Control(kind: ControlKind.setCursorMode, mode: CursorMode.embedded)),
        .control(Control(kind: ControlKind.cursorMode, mode: CursorMode.client, modes: [CursorMode.client, CursorMode.embedded])),
        .control(Control(kind: ControlKind.cursorMode, mode: CursorMode.embedded, modes: [CursorMode.embedded])),
        .cursorShape(testShape(24, 24)),
        .cursorShape(CursorShape(id: UInt32.max, width: 256, height: 1, hotX: 256, hotY: 1, dispW: 1, dispH: 1,
                                 png: fakePNG(256, 1, IPC.maxCursorPNG))),
        .cursorState(CursorState(visible: true, hostMoved: false, id: 0xA294_CAD2, x: 0.25, y: 1)),
        .cursorState(CursorState(visible: true, hostMoved: true, id: 1, x: 0, y: 0)),
        .cursorState(CursorState(visible: false, hostMoved: false, id: 0, x: 0.5, y: 0.5)),
        .control(Control(kind: ControlKind.inputScene, scene: Scene.password)),
        .control(Control(kind: ControlKind.inputScene, scene: Scene.unknown)),
        .control(Control(kind: ControlKind.secureInputRefused)),
        .control(Control(kind: ControlKind.hostLayout, layout: HostLayout.jp)),
        .control(Control(kind: ControlKind.inputCountsRequest)),
        .control(Control(kind: ControlKind.keySource, source: KeySource.direct)),
        .control(Control(kind: ControlKind.keySource, source: KeySource.keyField)),
        .control(Control(kind: ControlKind.desktop, active: false)),
        .control(Control(kind: ControlKind.desktop, active: true)),
        .control(Control(kind: ControlKind.captureClosed, reason: CaptureClosed.external)),
        .control(Control(kind: ControlKind.captureClosed, reason: CaptureClosed.repeated)),
        .control(Control(kind: ControlKind.noPicture, reason: NoPicture.permission)),
        .control(Control(kind: ControlKind.noPicture, reason: NoPicture.displayOff)),
        .control(Control(kind: ControlKind.noPicture, reason: NoPicture.failed)),
        .control(Control(kind: ControlKind.inputCounts,
                         counts: InputCounts(keys: 3, textIBus: 1, textIBusChars: 5, secureInputSends: 1))),
        .clipControl(ClipControl(kind: Clip.policy, policy: testPolicy())),
        .clipControl(ClipControl(kind: Clip.policy, policy: ClipPolicy(toHost: [], toClient: ["text"], maxText: 1,
                                                                        maxImage: 1, maxFile: 1, maxFiles: 1,
                                                                        maxTotal: 1, rate: Clip.minRate))),
        .clipControl(ClipControl(kind: Clip.offer, id: 7, clipKind: Clip.text, items: [ClipItem(size: 12)])),
        .clipControl(ClipControl(kind: Clip.offer, id: Clip.maxID, clipKind: Clip.file,
                                 items: [ClipItem(size: 0, name: "empty.txt"), ClipItem(size: 3, name: "報告書.pdf")])),
        .clipControl(ClipControl(kind: Clip.accept, id: 7)),
        .clipControl(ClipControl(kind: Clip.reject, id: 7, reason: "too_large")),
        .clipControl(ClipControl(kind: Clip.end, id: 7)),
        .clipControl(ClipControl(kind: Clip.done, id: 7)),
        .clipControl(ClipControl(kind: Clip.done, id: 8, names: ["a (2).txt"])),
        .clipControl(ClipControl(kind: Clip.abort, id: 7, reason: "timeout")),
        .clipControl(ClipControl(kind: Clip.available)),
        .clipControl(ClipControl(kind: Clip.available, secret: true)),
        .clipControl(ClipControl(kind: Clip.available, clipKind: Clip.image, items: [ClipItem(size: 1 << 20)])),
        .clipControl(ClipControl(kind: Clip.fetch, id: 9, clipKind: Clip.file)),
        .clipData(ClipData(id: 7, item: 0, offset: 0, data: Array("hello".utf8))),
        .clipData(ClipData(id: Clip.maxID, item: UInt16(Clip.maxItems - 1), offset: UInt64(Clip.maxTotal),
                           data: [UInt8](repeating: 0, count: Clip.maxChunk))),
    ]
}

final class CodecTests: XCTestCase {
    func testRoundTrip() throws {
        var all: [UInt8] = []
        let msgs = validMessages()
        for m in msgs {
            all += try encodeMessage(m)
        }
        let rd = FrameReader(MemoryStream(all))
        for want in msgs {
            let got = try rd.readMessage()
            XCTAssertEqual(got, want)
        }
        XCTAssertNil(try rd.readMessage(), "the end is a clean EOF")
    }

    // MARK: Golden frames

    private func assertFrame(_ m: Message, _ want: [UInt8], file: StaticString = #filePath, line: UInt = #line) throws {
        XCTAssertEqual(try encodeMessage(m), want, file: file, line: line)
        XCTAssertEqual(try FrameReader(MemoryStream(want)).readMessage(), m, file: file, line: line)
    }

    private func assertJSON(_ m: Message, _ json: String, file: StaticString = #filePath, line: UInt = #line) throws {
        try assertFrame(m, frame(m.type.rawValue, Array(json.utf8)), file: file, line: line)
    }

    func testGoldenBinaryFrames() throws {
        // From ipc/codec_test.go TestEncodeLayout
        try assertFrame(.key(Key(seq: 0x0102, code: "KeyZ", down: true, mods: ModBits.ctrl)),
                        [0, 0, 0, 16, 0x04, 0, 0, 0, 0, 0, 0, 1, 2, 1, 2, 4, 0x4B, 0x65, 0x79, 0x5A])
        try assertFrame(.button(Button(seq: 7, x: 1, y: 0, buttons: ButtonBits.right)),
                        [0, 0, 0, 18, 0x07, 0, 0, 0, 0, 0, 0, 0, 7, 0x3F, 0x80, 0, 0, 0, 0, 0, 0, 2])
        try assertFrame(.motion(Motion(x: 0.5, y: 0.25)), [0, 0, 0, 9, 0x03, 0x3F, 0, 0, 0, 0x3E, 0x80, 0, 0])
        try assertFrame(.wheel(Wheel(seq: 3, x: 0.5, y: 0.5, dx: -120, dy: 240)),
                        [0, 0, 0, 21, 0x08, 0, 0, 0, 0, 0, 0, 0, 3, 0x3F, 0, 0, 0, 0x3F, 0, 0, 0, 0xFF, 0x88, 0x00, 0xF0])
        try assertFrame(.cursorState(CursorState(visible: true, hostMoved: false, id: 0xA294_CAD2, x: 0.25, y: 1)),
                        [0, 0, 0, 14, 0x0A, 1, 0xA2, 0x94, 0xCA, 0xD2, 0x3E, 0x80, 0, 0, 0x3F, 0x80, 0, 0])
        try assertFrame(.cursorState(CursorState(visible: false, hostMoved: true, id: 0, x: 0, y: 0)),
                        [0, 0, 0, 14, 0x0A, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0])
        try assertFrame(.clipData(ClipData(id: 3, item: 2, offset: 1 << 33, data: [1, 2, 3])),
                        [0, 0, 0, 18, 0x0C, 0, 0, 0, 3, 0, 2, 0, 0, 0, 2, 0, 0, 0, 0, 1, 2, 3])
        try assertFrame(.videoFrame(VideoFrame(ptsMicros: 1_234_567, keyframe: true, data: [0, 0, 0, 1, 0x67])),
                        [0, 0, 0, 15, 0x02, 0, 0, 0, 0, 0, 0x12, 0xD6, 0x87, 1, 0, 0, 0, 1, 0x67])
        try assertFrame(.text(TextInput(seq: 1, text: "あ")),
                        [0, 0, 0, 12, 0x05, 0, 0, 0, 0, 0, 0, 0, 1, 0xE3, 0x81, 0x82])
        let shape = CursorShape(id: 1, width: 1, height: 2, hotX: 1, hotY: 2, dispW: 1, dispH: 0.5, png: fakePNG(1, 2, 24))
        let enc = try encodeMessage(.cursorShape(shape))
        XCTAssertEqual(Array(enc[0..<25]), [0, 0, 0, 45, 0x09, 0, 0, 0, 1, 0, 1, 0, 2, 0, 1, 0, 2,
                                            0x3F, 0x80, 0, 0, 0x3F, 0, 0, 0])
    }

    func testGoldenJSONFrames() throws {
        try assertFrame(.control(Control(kind: ControlKind.releaseAll)),
                        [0, 0, 0, 23, 0x06] + Array(#"{"type":"release_all"}"#.utf8))
        try assertJSON(.hello(Hello(role: Role.helper, platform: Platform.macOS,
                                    capabilities: [Capability.textInput, Capability.secureInput],
                                    hostLayout: "jp", hostLayoutFrom: "KBGetLayoutType jis")),
                       #"{"version":1,"role":"helper","platform":"macos","capabilities":["text_input","secure_input"],"host_layout":"jp","host_layout_from":"KBGetLayoutType jis"}"#)
        // Go writes a nil capability list as null; an empty list is written here (both decode the same)
        try assertJSON(.hello(Hello(role: Role.gateway)), #"{"version":1,"role":"gateway","platform":"","capabilities":[]}"#)
        try assertJSON(.control(Control(kind: ControlKind.inputCounts,
                                        counts: InputCounts(keys: 3, textIBus: 1, textIBusChars: 5, secureInputSends: 1))),
                       #"{"type":"input_counts","counts":{"keys":3,"text_ibus":1,"text_ibus_chars":5,"text_clipboard":0,"text_clipboard_chars":0,"secure_input_sends":1}}"#)
        // text_keyevent and text_keyevent_chars appear only when non-zero (Go's omitempty)
        try assertJSON(.control(Control(kind: ControlKind.inputCounts,
                                        counts: InputCounts(keys: 2, textKeyEvent: 4, textKeyEventChars: 17))),
                       #"{"type":"input_counts","counts":{"keys":2,"text_ibus":0,"text_ibus_chars":0,"text_clipboard":0,"text_clipboard_chars":0,"secure_input_sends":0,"text_keyevent":4,"text_keyevent_chars":17}}"#)
        try assertJSON(.control(Control(kind: ControlKind.inputCounts, counts: InputCounts(textKeyEventChars: 1))),
                       #"{"type":"input_counts","counts":{"keys":0,"text_ibus":0,"text_ibus_chars":0,"text_clipboard":0,"text_clipboard_chars":0,"secure_input_sends":0,"text_keyevent_chars":1}}"#)
        try assertJSON(.control(Control(kind: ControlKind.keySource, source: KeySource.keyField)),
                       #"{"type":"key_source","source":"keyfield"}"#)
        try assertJSON(.control(Control(kind: ControlKind.inputEcho, text: "a<b>&\"\\\u{2028}")),
                       #"{"type":"input_echo","text":"a\u003cb\u003e\u0026\"\\\u2028"}"#)
        try assertJSON(.clipControl(ClipControl(kind: Clip.offer, id: 7, clipKind: Clip.file,
                                                items: [ClipItem(size: 0, name: "empty.txt"), ClipItem(size: 3, name: "報告書.pdf")])),
                       #"{"type":"clip_offer","id":7,"kind":"file","items":[{"size":0,"name":"empty.txt"},{"size":3,"name":"報告書.pdf"}]}"#)
        try assertJSON(.clipControl(ClipControl(kind: Clip.policy, policy: ClipPolicy(
            toHost: ["text", "image", "file"], toClient: [], maxText: 1 << 20, maxImage: 32 << 20, maxFile: 256 << 20,
            maxFiles: 20, maxTotal: 1 << 30, rate: 8 << 20))),
                       #"{"type":"clip_policy","policy":{"to_host":["text","image","file"],"to_client":[],"max_text":1048576,"max_image":33554432,"max_file":268435456,"max_files":20,"max_total":1073741824,"rate":8388608}}"#)
        try assertJSON(.control(Control(kind: ControlKind.scrollPref, natural: false)), #"{"type":"scroll_pref","natural":false}"#)
        try assertJSON(.control(Control(kind: ControlKind.desktop, active: false)), #"{"type":"desktop","active":false}"#)
        try assertJSON(.control(Control(kind: ControlKind.textMethod, method: TextMethod.keyEvent,
                                        methods: [TextMethod.keyEvent, TextMethod.clipboard])),
                       #"{"type":"text_method","method":"keyevent","methods":["keyevent","clipboard"]}"#)
        try assertJSON(.control(Control(kind: ControlKind.videoInfo, width: 1536, height: 960, fps: 30, encoder: "videotoolbox_hw")),
                       #"{"type":"video_info","width":1536,"height":960,"fps":30,"encoder":"videotoolbox_hw"}"#)
        try assertJSON(.clipControl(ClipControl(kind: Clip.available, secret: true)), #"{"type":"clip_available","secret":true}"#)
        try assertJSON(.clipControl(ClipControl(kind: Clip.done, id: 8, names: ["a (2).txt"])),
                       #"{"type":"clip_done","id":8,"names":["a (2).txt"]}"#)
    }

    // MARK: Invalid messages are refused before sending (TestEncodeRejectsInvalid)

    func testEncodeRejectsInvalid() {
        var bad: [Message] = [
            .motion(Motion(x: 1.5, y: 0)),
            .motion(Motion(x: Float.nan, y: 0)),
            .button(Button(seq: 1, x: -0.1, y: 0, buttons: 0)),
            .button(Button(seq: 1, x: 0, y: 0, buttons: 0x20)),
            .button(Button(seq: 0, x: 0.5, y: 0.5, buttons: 0)),
            .wheel(Wheel(seq: 1, x: 0, y: 0, dx: 0, dy: 0)),
            .key(Key(seq: 1, code: "", down: false)),
            .key(Key(seq: 1, code: "key a", down: false)),
            .key(Key(seq: 0, code: "KeyA", down: false)),
            .key(Key(seq: 1, code: "KeyA", down: false, mods: 0x20)),
            .text(TextInput(seq: 1, text: "")),
            .text(TextInput(seq: 1, text: String(repeating: "a", count: IPC.maxTextBytes + 1))),
            .text(TextInput(seq: 1, text: "a\u{1B}b")),
            .text(TextInput(seq: 1, text: "a\u{85}b")),
            .control(Control(kind: ControlKind.releaseAll, text: "x")),
            .control(Control(kind: "reboot")),
            .control(Control(kind: ControlKind.setVideo, width: 640, height: 480, fps: 30, encoder: "x264enc")),
            .control(Control(kind: ControlKind.videoInfo, width: 640, height: 480, fps: 30, encoder: "X264")),
            .control(Control(kind: ControlKind.keyframeRequest, encoder: "x264enc")),
            .control(Control(kind: ControlKind.inputEcho, text: "a", encoder: "x264enc")),
            .videoFrame(VideoFrame(ptsMicros: 0, keyframe: false, data: [1, 2, 3])),
            .hello(Hello(role: Role.helper, platform: "beos")),
            .hello(Hello(role: Role.gateway, hostLayout: "jp")),
            .hello(Hello(role: Role.gateway, platform: Platform.macOS)),
            .hello(Hello(role: Role.helper, platform: Platform.mock, hostLayout: "jp\n")),
            .hello(Hello(role: Role.helper, platform: Platform.mock,
                         hostLayoutFrom: String(repeating: "x", count: IPC.maxHostLayoutFrom + 1))),
            .hello(Hello(role: Role.helper, platform: Platform.mock, capabilities: ["A B"])),
            .hello(Hello(role: Role.helper, platform: Platform.mock,
                         capabilities: [String](repeating: "x", count: IPC.maxCapabilities + 1))),
            .control(Control(kind: ControlKind.setCursorMode, mode: "software")),
            .control(Control(kind: ControlKind.setCursorMode, mode: CursorMode.client, modes: [CursorMode.client])),
            .control(Control(kind: ControlKind.cursorMode, mode: CursorMode.client)),
            .control(Control(kind: ControlKind.cursorMode, mode: CursorMode.client, modes: [CursorMode.embedded])),
            .control(Control(kind: ControlKind.cursorMode, mode: CursorMode.client, modes: [CursorMode.client, CursorMode.client])),
            .control(Control(kind: ControlKind.cursorMode, width: 640, mode: CursorMode.client, modes: [CursorMode.client])),
            .control(Control(kind: ControlKind.releaseAll, mode: CursorMode.client)),
            .control(Control(kind: ControlKind.textMethod, method: TextMethod.ibus, methods: [TextMethod.ibus], mode: CursorMode.client)),
            .control(Control(kind: ControlKind.textMethod, method: TextMethod.ibus, methods: [])),
            .control(Control(kind: ControlKind.setTextMethod, method: TextMethod.ibus, methods: [])),
            .control(Control(kind: ControlKind.textMethod, method: "xim", methods: ["xim"])),
            .control(Control(kind: ControlKind.textMethod, method: TextMethod.keyEvent,
                             methods: [TextMethod.keyEvent, TextMethod.clipboard, TextMethod.ibus, TextMethod.keyEvent])),
            .control(Control(kind: ControlKind.desktop)),
            .control(Control(kind: ControlKind.desktop, text: "x", active: true)),
            .control(Control(kind: ControlKind.releaseAll, active: true)),
            .cursorState(CursorState(visible: true, hostMoved: false, id: 0, x: 0.5, y: 0.5)),
            .cursorState(CursorState(visible: false, hostMoved: false, id: 3, x: 0.5, y: 0.5)),
            .cursorState(CursorState(visible: true, hostMoved: false, id: 3, x: 1.01, y: 0.5)),
            .cursorState(CursorState(visible: true, hostMoved: false, id: 3, x: Float.nan, y: 0.5)),
        ]
        var s = testShape(24, 24)
        s.id = 0
        bad.append(.cursorShape(s))
        s = testShape(24, 24)
        s.width = 0
        bad.append(.cursorShape(s))
        bad.append(.cursorShape(testShape(257, 24)))
        s = testShape(24, 24)
        s.hotX = 25
        bad.append(.cursorShape(s))
        s = testShape(24, 24)
        s.dispW = 0
        bad.append(.cursorShape(s))
        s = testShape(24, 24)
        s.dispH = 1.5
        bad.append(.cursorShape(s))
        s = testShape(24, 24)
        s.dispW = Float.nan
        bad.append(.cursorShape(s))
        s = testShape(24, 24)
        s.png = fakePNG(24, 24, IPC.maxCursorPNG + 1)
        bad.append(.cursorShape(s))
        s = testShape(24, 24)
        s.png = fakePNG(24, 25, 100)
        bad.append(.cursorShape(s))
        s = testShape(24, 24)
        s.png = Array(s.png[0..<23])
        bad.append(.cursorShape(s))
        s = testShape(24, 24)
        s.png[0] = 0
        bad.append(.cursorShape(s))
        s = testShape(24, 24)
        s.png[12] = 0x58
        bad.append(.cursorShape(s))
        for m in bad {
            XCTAssertThrowsError(try encodeMessage(m), "accepted \(m)") { e in
                XCTAssertTrue((e as? IPCError)?.isInvalidPayload ?? false, "\(m): \(e)")
            }
        }
    }

    // MARK: Invalid frames are refused when read (TestReadRejects)

    private func readError(_ bytes: [UInt8]) -> IPCError? {
        do {
            _ = try FrameReader(MemoryStream(bytes)).readMessage()
            return nil
        } catch {
            return error as? IPCError
        }
    }

    private func isInvalid(_ e: IPCError?) -> Bool { e?.isInvalidPayload ?? false }

    func testReadRejects() throws {
        XCTAssertEqual(readError([0, 0x80, 0, 1, 0x02]), .frameTooLarge(0x0080_0001))
        XCTAssertEqual(readError([0, 0, 0, 0, 1]), .emptyFrame)
        XCTAssertEqual(readError(frame(0x7F, [1])), .unknownType(0x7F))
        XCTAssertEqual(readError(frame(0x00, [])), .unknownType(0))
        XCTAssertEqual(readError(frame(0x0D, [1])), .unknownType(0x0D))
        XCTAssertEqual(readError([0, 0, 0]), .truncated)
        XCTAssertEqual(readError(Array(frame(0x05, seq1() + Array("abcdef".utf8))[0..<12])), .truncated)
        XCTAssertEqual(readError([0, 0x80, 0, 0, 0x02, 0, 0, 0]), .truncated)

        var buttonBad = try encodeMessage(.button(Button(seq: 1, x: 0, y: 0, buttons: 0)))
        buttonBad[buttonBad.count - 1] = 0x80
        var seqZero = try encodeMessage(.button(Button(seq: 1, x: 0, y: 0, buttons: 0)))
        seqZero[12] = 0
        var motionBad = try encodeMessage(.motion(Motion(x: 0.5, y: 0.5)))
        motionBad[5] = 0x40
        let invalidFrames: [(String, [UInt8])] = [
            ("v0 POINTER length (13)", frame(0x03, [UInt8](repeating: 0, count: 13))),
            ("MOTION out of range", motionBad),
            ("BUTTON bad length", frame(0x07, [UInt8](repeating: 0, count: 16))),
            ("BUTTON undefined button", buttonBad),
            ("BUTTON sequence 0", seqZero),
            ("WHEEL zero amount", frame(0x08, seq1() + [0x3F, 0, 0, 0, 0x3F, 0, 0, 0, 0, 0, 0, 0])),
            ("KEY too short", frame(0x04, [0, 0, 0, 0, 0, 0, 0, 1, 1, 0])),
            ("KEY length mismatch", frame(0x04, seq1() + [1, 0, 9, 0x4B, 0x65, 0x79])),
            ("KEY undefined flag", frame(0x04, seq1() + [3, 0, 4, 0x4B, 0x65, 0x79, 0x41])),
            ("KEY non-ASCII code", frame(0x04, seq1() + [1, 0, 2, 0xC3, 0xA9])),
            ("v0-format KEY", frame(0x04, [1, 0, 4, 0x4B, 0x65, 0x79, 0x41])),
            ("TEXT invalid UTF-8", frame(0x05, seq1() + [0xFF, 0xFE])),
            ("TEXT control character", frame(0x05, seq1() + Array("a\u{1B}b".utf8))),
            ("TEXT empty", frame(0x05, seq1())),
            ("TEXT without sequence number", frame(0x05, Array("abc".utf8))),
            ("TEXT over limit", frame(0x05, seq1() + [UInt8](repeating: 0x61, count: IPC.maxTextBytes + 1))),
            ("VIDEO without start code", frame(0x02, [UInt8](repeating: 0, count: 9) + [0x65])),
            ("VIDEO undefined flag", frame(0x02, [UInt8](repeating: 0, count: 8) + [0x02, 0, 0, 1, 0x65])),
            ("CURSOR_STATE undefined flag", frame(0x0A, [4] + [UInt8](repeating: 0, count: 12))),
            ("CURSOR_SHAPE too short", frame(0x09, [UInt8](repeating: 0, count: 19))),
            ("CLIP_DATA no data", frame(0x0C, [0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0])),
        ]
        for (name, f) in invalidFrames {
            XCTAssertTrue(isInvalid(readError(f)), name)
        }

        let invalidJSON: [(UInt8, String)] = [
            (0x06, #"{"type":"release_all","width":1}"#),
            (0x06, #"{"type":"capture_start","encoder":"x264enc"}"#),
            (0x06, #"{"type":"capture_stop","fps":30}"#),
            (0x06, #"{"type":"set_text_method","method":"xim"}"#),
            (0x06, #"{"type":"set_text_method"}"#),
            (0x06, #"{"type":"set_text_method","method":"ibus","methods":["ibus"]}"#),
            (0x06, #"{"type":"set_text_method","method":"ibus","text":"x"}"#),
            (0x06, #"{"type":"text_method","method":"ibus"}"#),
            (0x06, #"{"type":"text_method","method":"ibus","methods":["clipboard"]}"#),
            (0x06, #"{"type":"scroll_pref"}"#),
            (0x06, #"{"type":"scroll_pref","natural":true,"text":"x"}"#),
            (0x06, #"{"type":"keyframe_request","natural":false}"#),
            (0x06, #"{"type":"text_method","method":"ibus","methods":["ibus","ibus"]}"#),
            (0x06, #"{"type":"text_method","method":"ibus","methods":["ibus","x"]}"#),
            (0x06, #"{"type":"release_all","method":"ibus"}"#),
            (0x06, #"{"type":"video_info","width":640,"height":480,"fps":30,"methods":["ibus"]}"#),
            (0x06, #"{"type":"shutdown"}"#),
            (0x06, #"{"type":"keyframe_request","x":1}"#),
            (0x06, #"{"type":"keyframe_request"}{}"#),
            (0x06, #"{"type":"set_video","width":99999,"height":720,"fps":30}"#),
            (0x06, #"{"type":"set_video","width":1280.0,"height":720,"fps":30}"#),
            (0x06, #"{"type":"desktop"}"#),
            (0x06, #"{"type":"desktop","active":1}"#),
            (0x06, #"{"type":"input_scene","scene":"screensaver"}"#),
            (0x06, #"{"type":"input_counts","counts":{"keys":1,"chars":2}}"#),
            (0x06, #"{"width":640}"#),
            (0x06, #"[]"#),
            (0x01, #"{"role":"helper","platform":"mock"}"#),
            (0x01, #"{"version":1,"role":"helper","platform":"mock","capabilities":["A B"]}"#),
            (0x01, #"{"version":1,"role":"helper","platform":"mock","extra":true}"#),
            (0x0B, #"{"type":"clip_offer","id":-1,"kind":"text","items":[{"size":1}]}"#),
            (0x0B, #"{"type":"clip_offer","id":4294967296,"kind":"text","items":[{"size":1}]}"#),
            (0x0B, #"{"type":"clip_offer","id":1,"kind":"text","items":[{"size":1,"mime":"x"}]}"#),
            (0x0B, #"{"type":"clip_available","items":[]}"#),
            (0x0B, #"{"type":"clip_policy","policy":{"to_host":null,"to_client":[],"max_text":1,"max_image":1,"max_file":1,"max_files":1,"max_total":1,"rate":262144}}"#),
        ]
        for (t, json) in invalidJSON {
            XCTAssertTrue(isInvalid(readError(frame(t, Array(json.utf8)))), json)
        }

        // null is the same as absent (Go leaves the zero value)
        XCTAssertEqual(try FrameReader(MemoryStream(frame(0x06, Array(#"{"type":"keyframe_request","natural":null}"#.utf8))))
            .readMessage(), .control(Control(kind: ControlKind.keyframeRequest)))
    }

    private func seq1() -> [UInt8] { [0, 0, 0, 0, 0, 0, 0, 1] }

    /// An oversized length is detected before reading the payload.
    func testTooLargeDetectedBeforeRead() {
        let s = MemoryStream([0xFF, 0xFF, 0xFF, 0xFF, 0x02] + [UInt8](repeating: 0, count: 100))
        XCTAssertThrowsError(try FrameReader(s).readMessage())
        XCTAssertEqual(s.pos, 5, "read past the header")
    }

    // MARK: Clipboard (ipc/clip_test.go)

    func testClipControlRejects() {
        let long = String(repeating: "a", count: Clip.maxNameBytes + 1)
        let bad: [ClipControl] = [
            ClipControl(kind: "clip_unknown", id: 1),
            ClipControl(kind: Clip.offer, clipKind: Clip.text, items: [ClipItem(size: 1)]),
            ClipControl(kind: Clip.offer, id: Clip.maxID + 1, clipKind: Clip.text, items: [ClipItem(size: 1)]),
            ClipControl(kind: Clip.offer, id: 1, clipKind: "html", items: [ClipItem(size: 1)]),
            ClipControl(kind: Clip.offer, id: 1, clipKind: Clip.text, items: [ClipItem(size: 1), ClipItem(size: 2)]),
            ClipControl(kind: Clip.offer, id: 1, clipKind: Clip.text, items: [ClipItem(size: 0)]),
            ClipControl(kind: Clip.offer, id: 1, clipKind: Clip.text, items: [ClipItem(size: 1, name: "a")]),
            ClipControl(kind: Clip.offer, id: 1, clipKind: Clip.file, items: [ClipItem(size: 1)]),
            ClipControl(kind: Clip.offer, id: 1, clipKind: Clip.file, items: [ClipItem(size: 1, name: "a\nb")]),
            ClipControl(kind: Clip.offer, id: 1, clipKind: Clip.file, items: [ClipItem(size: 1, name: long)]),
            ClipControl(kind: Clip.offer, id: 1, clipKind: Clip.file, items: [ClipItem(size: -1, name: "a")]),
            ClipControl(kind: Clip.offer, id: 1, clipKind: Clip.file,
                        items: [ClipItem](repeating: ClipItem(size: 0, name: "a"), count: Clip.maxItems + 1)),
            ClipControl(kind: Clip.offer, id: 1, clipKind: Clip.text, items: [ClipItem(size: 1)], reason: "busy"),
            ClipControl(kind: Clip.accept, id: 1, clipKind: Clip.text),
            ClipControl(kind: Clip.reject, id: 1, reason: "because"),
            ClipControl(kind: Clip.abort, id: 1, reason: "busy"),
            ClipControl(kind: Clip.available, id: 1),
            ClipControl(kind: Clip.available, items: [ClipItem(size: 1)]),
            ClipControl(kind: Clip.fetch, id: 1),
            ClipControl(kind: Clip.done, id: 1, names: [""]),
            ClipControl(kind: Clip.policy),
            ClipControl(kind: Clip.policy, policy: ClipPolicy(toHost: ["text"], toClient: nil, maxText: 1, maxImage: 1,
                                                              maxFile: 1, maxFiles: 1, maxTotal: 1, rate: Clip.minRate)),
        ]
        for (i, c) in bad.enumerated() {
            XCTAssertThrowsError(try c.validate(), "\(i) (\(c.kind)) accepted")
        }
        var p = testPolicy()
        p.rate = Clip.maxRate + 1
        XCTAssertThrowsError(try p.validate(), "rate above the maximum")
        p = testPolicy()
        p.toHost = ["text", "text"]
        XCTAssertThrowsError(try p.validate(), "duplicate kind")
    }

    func testClipPolicyChecks() {
        var p = testPolicy()
        p.toClient = ["text"]
        XCTAssertTrue(p.allows(toHost: true, kind: Clip.file))
        XCTAssertFalse(p.allows(toHost: false, kind: Clip.file))
        XCTAssertTrue(p.allows(toHost: false, kind: Clip.text))
        XCTAssertEqual(p.checkItems(kind: Clip.text, items: [ClipItem(size: 1 << 20)]), "")
        XCTAssertEqual(p.checkItems(kind: Clip.text, items: [ClipItem(size: (1 << 20) + 1)]), "too_large")
        XCTAssertEqual(p.checkItems(kind: Clip.file, items: [ClipItem](repeating: ClipItem(size: 0, name: "a"), count: 21)),
                       "too_large")
        p.maxTotal = 10
        XCTAssertEqual(p.checkItems(kind: Clip.file, items: [ClipItem(size: 6, name: "a"), ClipItem(size: 6, name: "b")]),
                       "too_large")
    }

    func testClipChunk() throws {
        let d = ClipData(id: 3, item: 2, offset: 1 << 33, data: [1, 2, 3])
        let b = d.payload()
        XCTAssertEqual(b.count, Clip.dataHeaderSize + 3)
        XCTAssertEqual(try ClipData.parse(b), d)
        for bad in [
            [UInt8](),
            [UInt8](repeating: 0, count: Clip.dataHeaderSize),
            ClipData(id: 0, item: 0, offset: 0, data: [1]).payload(),
            ClipData(id: 1, item: UInt16(Clip.maxItems), offset: 0, data: [1]).payload(),
            ClipData(id: 1, item: 0, offset: 0, data: [UInt8](repeating: 0, count: Clip.maxChunk + 1)).payload(),
            ClipData(id: 1, item: 0, offset: UInt64(Clip.maxTotal) + 1, data: [1]).payload(),
        ] {
            XCTAssertThrowsError(try ClipData.parse(bad), "accepted \(bad.count) bytes")
        }
    }

    func testDirections() {
        let cases: [(String, Message, Bool)] = [
            (Role.gateway, .clipControl(ClipControl(kind: Clip.policy, policy: testPolicy())), true),
            (Role.helper, .clipControl(ClipControl(kind: Clip.policy, policy: testPolicy())), false),
            (Role.gateway, .clipControl(ClipControl(kind: Clip.available)), false),
            (Role.helper, .clipControl(ClipControl(kind: Clip.available)), true),
            (Role.helper, .clipControl(ClipControl(kind: Clip.fetch, id: 1, clipKind: Clip.text)), false),
            (Role.gateway, .clipControl(ClipControl(kind: Clip.fetch, id: 1, clipKind: Clip.text)), true),
            (Role.helper, .clipData(ClipData(id: 1, item: 0, offset: 0, data: [1])), true),
            (Role.gateway, .clipData(ClipData(id: 1, item: 0, offset: 0, data: [1])), true),
            (Role.helper, .control(Control(kind: ControlKind.inputScene, scene: Scene.locked)), true),
            (Role.gateway, .control(Control(kind: ControlKind.inputScene, scene: Scene.locked)), false),
            (Role.gateway, .control(Control(kind: ControlKind.hostLayout, layout: HostLayout.us)), true),
            (Role.helper, .control(Control(kind: ControlKind.hostLayout, layout: HostLayout.us)), false),
            (Role.gateway, .control(Control(kind: ControlKind.inputCountsRequest)), true),
            (Role.gateway, .control(Control(kind: ControlKind.keySource, source: KeySource.keyField)), true),
            (Role.helper, .control(Control(kind: ControlKind.keySource, source: KeySource.keyField)), false),
            (Role.helper, .control(Control(kind: ControlKind.inputCounts, counts: InputCounts())), true),
            (Role.gateway, .control(Control(kind: ControlKind.inputCounts, counts: InputCounts())), false),
            (Role.helper, .control(Control(kind: ControlKind.desktop, active: false)), true),
            (Role.gateway, .control(Control(kind: ControlKind.desktop, active: false)), false),
            (Role.helper, .control(Control(kind: ControlKind.captureClosed, reason: CaptureClosed.external)), true),
            (Role.gateway, .control(Control(kind: ControlKind.captureClosed, reason: CaptureClosed.external)), false),
            (Role.helper, .control(Control(kind: ControlKind.noPicture, reason: NoPicture.failed)), true),
            (Role.gateway, .control(Control(kind: ControlKind.noPicture, reason: NoPicture.failed)), false),
            (Role.helper, .control(Control(kind: ControlKind.imeReverted)), true),
            (Role.gateway, .control(Control(kind: ControlKind.imeReverted)), false),
            (Role.helper, .control(Control(kind: ControlKind.setTextMethod, method: TextMethod.keyEvent)), false),
            (Role.gateway, .control(Control(kind: ControlKind.textMethod, method: TextMethod.keyEvent,
                                            methods: [TextMethod.keyEvent])), false),
            (Role.gateway, .videoFrame(VideoFrame(ptsMicros: 0, keyframe: false, data: [0, 0, 1, 9])), false),
            (Role.gateway, .cursorShape(testShape(24, 24)), false),
            (Role.helper, .control(Control(kind: ControlKind.setCursorMode, mode: CursorMode.client)), false),
            (Role.helper, .key(Key(seq: 1, code: "KeyA", down: true)), false),
            (Role.gateway, .hello(Hello(role: Role.gateway)), false),
        ]
        for (role, m, ok) in cases {
            var err: Error?
            do { try allowed(role: role, m) } catch { err = error }
            XCTAssertEqual(err == nil, ok, "\(role) sending \(m.logName)")
        }
        for k in [ControlKind.releaseAll, ControlKind.captureStart, ControlKind.captureStop] {
            XCTAssertThrowsError(try allowed(role: Role.helper, .control(Control(kind: k))))
        }
    }

    func testSecureInputControls() {
        let bad: [Control] = [
            Control(kind: ControlKind.inputScene),
            Control(kind: ControlKind.inputScene, scene: "screensaver"),
            Control(kind: ControlKind.hostLayout, layout: "de"),
            Control(kind: ControlKind.inputCounts),
            Control(kind: ControlKind.inputCountsRequest, counts: InputCounts()),
            Control(kind: ControlKind.secureInputRefused, text: "x"),
            Control(kind: ControlKind.keySource),
            Control(kind: ControlKind.keySource, source: "touch"),
            Control(kind: ControlKind.releaseAll, source: KeySource.direct),
            Control(kind: ControlKind.captureClosed),
            Control(kind: ControlKind.captureClosed, reason: "because"),
            Control(kind: ControlKind.noPicture),
            Control(kind: ControlKind.noPicture, reason: CaptureClosed.external),
            Control(kind: ControlKind.captureStart, reason: CaptureClosed.external),
            Control(kind: ControlKind.releaseAll, scene: Scene.normal),
            Control(kind: ControlKind.inputScene, scene: Scene.locked, layout: HostLayout.us),
            Control(kind: ControlKind.imeReverted, text: "x"),
            Control(kind: ControlKind.imeReverted, method: TextMethod.ibus),
        ]
        for (i, c) in bad.enumerated() {
            XCTAssertThrowsError(try c.validate(), "\(i) (\(c.kind)) accepted")
        }
    }
}

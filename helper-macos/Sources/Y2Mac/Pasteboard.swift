// Access to the host pasteboard (docs/CLIPBOARD.md section 5, docs/HELPER-MACOS.md section 6 option C). Only the
// access layer: the transfer state machine is shared with Linux later. Contents are never logged.

import AppKit
import Foundation
import Y2Core

/// What the helper needs from a clipboard. The real one is PasteboardAccess; tests use a named pasteboard.
public protocol ClipboardAccess: AnyObject {
    /// Increases on every change of the pasteboard (polled to notice changes).
    var changeCount: Int { get }
    /// The kind of content, whether it is secret, and whether y2-remote wrote it (types only, no content).
    func summary() -> ClipboardSummary
    func readText() -> String?
    /// PNG as is, or another image type converted to PNG.
    func readPNG() -> [UInt8]?
    func readFileURLs() -> [URL]
    /// Writes text marked as written by y2-remote; transient also marks it transient and concealed so that clipboard
    /// managers do not keep it (committed text). Returns the change count after the write.
    @discardableResult func writeText(_ s: String, transient: Bool) -> Int
    @discardableResult func writePNG(_ png: [UInt8]) -> Int
    @discardableResult func writeFileURLs(_ urls: [URL]) -> Int
    /// Clears the pasteboard only if nothing changed since our write with that change count (D12). Returns whether
    /// it cleared.
    @discardableResult func clearIfUnchanged(since changeCount: Int) -> Bool
}

public final class PasteboardAccess: ClipboardAccess {
    private let pb: NSPasteboard

    static let marker = NSPasteboard.PasteboardType(PasteboardTypes.y2Marker)
    static let concealed = NSPasteboard.PasteboardType(PasteboardTypes.concealed)
    static let transientType = NSPasteboard.PasteboardType(PasteboardTypes.transient)

    /// The general pasteboard by default; tests pass NSPasteboard.withUniqueName().
    public init(_ pasteboard: NSPasteboard = .general) {
        pb = pasteboard
    }

    public var changeCount: Int { pb.changeCount }

    public func summary() -> ClipboardSummary {
        classifyPasteboard(types: (pb.types ?? []).map { $0.rawValue })
    }

    public func readText() -> String? {
        pb.string(forType: .string)
    }

    public func readPNG() -> [UInt8]? {
        if let d = pb.data(forType: .png) {
            return [UInt8](d)
        }
        if let t = pb.data(forType: .tiff), let rep = NSBitmapImageRep(data: t),
           let png = rep.representation(using: .png, properties: [:]) {
            return [UInt8](png)
        }
        return nil
    }

    public func readFileURLs() -> [URL] {
        let objs = pb.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) ?? []
        return objs.compactMap { $0 as? URL }
    }

    private func mark() {
        pb.addTypes([PasteboardAccess.marker], owner: nil)
        pb.setData(Data("1".utf8), forType: PasteboardAccess.marker)
    }

    @discardableResult
    public func writeText(_ s: String, transient: Bool) -> Int {
        var types: [NSPasteboard.PasteboardType] = [.string, PasteboardAccess.marker]
        if transient {
            types += [PasteboardAccess.transientType, PasteboardAccess.concealed]
        }
        pb.declareTypes(types, owner: nil)
        pb.setString(s, forType: .string)
        pb.setData(Data("1".utf8), forType: PasteboardAccess.marker)
        if transient {
            pb.setData(Data(), forType: PasteboardAccess.transientType)
            pb.setData(Data(), forType: PasteboardAccess.concealed)
        }
        return pb.changeCount
    }

    @discardableResult
    public func writePNG(_ png: [UInt8]) -> Int {
        pb.declareTypes([.png, PasteboardAccess.marker], owner: nil)
        pb.setData(Data(png), forType: .png)
        pb.setData(Data("1".utf8), forType: PasteboardAccess.marker)
        return pb.changeCount
    }

    @discardableResult
    public func writeFileURLs(_ urls: [URL]) -> Int {
        pb.clearContents()
        pb.writeObjects(urls.map { $0 as NSURL })
        mark()
        return pb.changeCount
    }

    @discardableResult
    public func clearIfUnchanged(since changeCount: Int) -> Bool {
        guard pb.changeCount == changeCount else { return false }
        pb.clearContents()
        return true
    }
}

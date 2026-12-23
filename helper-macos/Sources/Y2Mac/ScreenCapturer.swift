// Screen capture with ScreenCaptureKit (docs/HELPER-MACOS.md section 3): one display, 420v (NV12) frames at the
// requested rate, the cursor drawn into the frames only in embedded mode. Needs the Screen Recording permission;
// nothing here can run on a CI runner.

import CoreGraphics
import CoreMedia
import CoreVideo
import Foundation
import ScreenCaptureKit
import Y2Core

public enum CaptureError: Error, CustomStringConvertible {
    case noDisplay
    case content(String)
    case start(String)

    public var description: String {
        switch self {
        case .noDisplay: return "the display to capture was not found"
        case .content(let s): return "cannot list the displays (Screen Recording permission?): \(s)"
        case .start(let s): return "cannot start the capture: \(s)"
        }
    }
}

/// A mutable cell for results handed back from completion handlers (avoids mutating captured variables).
final class ResultBox<T> {
    var value: T
    init(_ v: T) { value = v }
}

public final class ScreenCapturer: NSObject, SCStreamOutput, SCStreamDelegate {
    public struct Settings {
        public var displayID: CGDirectDisplayID
        public var maxWidth: Int
        public var fps: Int
        public var showsCursor: Bool

        public init(displayID: CGDirectDisplayID, maxWidth: Int, fps: Int, showsCursor: Bool) {
            self.displayID = displayID
            self.maxWidth = maxWidth
            self.fps = fps
            self.showsCursor = showsCursor
        }
    }

    /// A new frame (called on the capture queue).
    public var onFrame: ((CVPixelBuffer, CMTime) -> Void)?
    /// The screen did not change (no new frame); used to answer keyframe requests with the last frame.
    public var onIdle: (() -> Void)?
    /// The stream stopped by itself (an error, or the display went away), or the user stopped it on the Mac (true: the
    /// stop button of the screen sharing item in the menu bar).
    public var onStop: ((String, Bool) -> Void)?

    public private(set) var width = 0
    public private(set) var height = 0
    /// The captured display's frame in global coordinates (points).
    public private(set) var bounds = CGRect.zero

    private var scStream: SCStream?
    private var configuration: SCStreamConfiguration?
    private let queue = DispatchQueue(label: "io.github.y2remote.capture", qos: .userInteractive)

    public override init() {
        super.init()
    }

    /// Starts capturing; blocks until the stream runs or fails (do not call on the main thread).
    public func start(_ s: Settings, timeout: Double = 10) throws {
        let sem = DispatchSemaphore(value: 0)
        let listed = ResultBox<(SCShareableContent?, String?)>((nil, nil))
        SCShareableContent.getExcludingDesktopWindows(false, onScreenWindowsOnly: true) { c, err in
            listed.value = (c, err.map { "\($0)" })
            sem.signal()
        }
        if sem.wait(timeout: .now() + timeout) == .timedOut { throw CaptureError.content("timed out") }
        guard let c = listed.value.0 else { throw CaptureError.content(listed.value.1 ?? "no content") }
        guard let display = c.displays.first(where: { $0.displayID == s.displayID }) ?? c.displays.first else {
            throw CaptureError.noDisplay
        }
        let px = SystemState.displayPixels(display.displayID)
        let size = videoSize(pixelWidth: px.width, pixelHeight: px.height, maxWidth: s.maxWidth)

        let cfg = SCStreamConfiguration()
        cfg.width = size.width
        cfg.height = size.height
        cfg.minimumFrameInterval = CMTime(value: 1, timescale: CMTimeScale(max(s.fps, 1)))
        cfg.pixelFormat = kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
        cfg.showsCursor = s.showsCursor
        cfg.queueDepth = 5
        let filter = SCContentFilter(display: display, excludingWindows: [])
        let st = SCStream(filter: filter, configuration: cfg, delegate: self)
        do {
            try st.addStreamOutput(self, type: .screen, sampleHandlerQueue: queue)
        } catch {
            throw CaptureError.start("\(error)")
        }
        let started = ResultBox<String?>(nil)
        st.startCapture { err in
            started.value = err.map { "\($0)" }
            sem.signal()
        }
        if sem.wait(timeout: .now() + timeout) == .timedOut { throw CaptureError.start("timed out") }
        if let e = started.value { throw CaptureError.start(e) }
        scStream = st
        configuration = cfg
        width = size.width
        height = size.height
        bounds = SystemState.displayBounds(display.displayID)
    }

    /// Stops capturing (blocks for at most a few seconds).
    public func stop() {
        guard let st = scStream else { return }
        scStream = nil
        let sem = DispatchSemaphore(value: 0)
        st.stopCapture { _ in sem.signal() }
        _ = sem.wait(timeout: .now() + 3)
    }

    /// Draws the cursor into the frames (embedded mode) or not (client mode).
    public func setShowsCursor(_ on: Bool) {
        guard let st = scStream, let cfg = configuration else { return }
        cfg.showsCursor = on
        st.updateConfiguration(cfg) { _ in }
    }

    // MARK: SCStreamOutput

    public func stream(_ stream: SCStream, didOutputSampleBuffer sampleBuffer: CMSampleBuffer,
                       of type: SCStreamOutputType) {
        guard type == .screen, sampleBuffer.isValid else { return }
        guard let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false)
            as? [[SCStreamFrameInfo: Any]],
            let first = attachments.first,
            let raw = first[SCStreamFrameInfo.status] as? Int,
            let status = SCFrameStatus(rawValue: raw) else { return }
        switch status {
        case .complete:
            guard let pb = sampleBuffer.imageBuffer else { return }
            onFrame?(pb, sampleBuffer.presentationTimeStamp)
        case .idle:
            onIdle?()
        default:
            break
        }
    }

    // MARK: SCStreamDelegate

    public func stream(_ stream: SCStream, didStopWithError error: Error) {
        let e = error as NSError
        onStop?("\(error)", e.domain == SCStreamErrorDomain && e.code == SCStreamError.Code.userStopped.rawValue)
    }
}

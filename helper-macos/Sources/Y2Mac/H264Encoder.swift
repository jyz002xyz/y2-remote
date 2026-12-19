// H.264 encoding with VideoToolbox (docs/HELPER-MACOS.md section 3): Constrained Baseline, real time, no frame
// reordering, a keyframe every second and on request; the output is converted from AVCC to Annex-B with SPS/PPS in
// front of every IDR (Y2Core.avccToAnnexB).

import CoreMedia
import CoreVideo
import Foundation
import VideoToolbox
import Y2Core

public struct EncodedFrame {
    public let ptsMicros: UInt64
    public let keyframe: Bool
    /// One Annex-B access unit.
    public let data: [UInt8]
}

public enum EncoderError: Error, CustomStringConvertible {
    case create(OSStatus)
    case encode(OSStatus)

    public var description: String {
        switch self {
        case .create(let s): return "VTCompressionSessionCreate failed (\(s))"
        case .encode(let s): return "VTCompressionSessionEncodeFrame failed (\(s))"
        }
    }
}

public final class H264Encoder {
    public let width: Int
    public let height: Int
    public let fps: Int
    /// For CONTROL video_info: videotoolbox_hw or videotoolbox_sw.
    public private(set) var name = "videotoolbox"

    private var session: VTCompressionSession?
    private let lock = NSLock()
    private var forceKeyframe = true  // the first frame is a keyframe
    private var clock = PTSClock()
    private let output: (EncodedFrame) -> Void
    private let onError: (String) -> Void

    /// output is called on a VideoToolbox thread for every encoded frame; onError for frames that could not be used.
    public init(width: Int, height: Int, fps: Int, bitrateKbps: Int, output: @escaping (EncodedFrame) -> Void,
                onError: @escaping (String) -> Void = { _ in }) throws {
        self.width = width
        self.height = height
        self.fps = fps
        self.output = output
        self.onError = onError

        // Hardware when available, software otherwise (not "required")
        let spec = [kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder as String: true] as CFDictionary
        var s: VTCompressionSession?
        let st = VTCompressionSessionCreate(allocator: kCFAllocatorDefault, width: Int32(width), height: Int32(height),
                                            codecType: kCMVideoCodecType_H264, encoderSpecification: spec,
                                            imageBufferAttributes: nil, compressedDataAllocator: nil,
                                            outputCallback: nil, refcon: nil, compressionSessionOut: &s)
        guard st == noErr, let session = s else { throw EncoderError.create(st) }
        self.session = session

        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_RealTime, value: kCFBooleanTrue)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel,
                             value: kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AllowFrameReordering, value: kCFBooleanFalse)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AverageBitRate,
                             value: NSNumber(value: bitrateKbps * 1000))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ExpectedFrameRate, value: NSNumber(value: fps))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: fps))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameIntervalDuration,
                             value: NSNumber(value: 1.0))
        VTCompressionSessionPrepareToEncodeFrames(session)

        var hw: CFTypeRef?
        if VTSessionCopyProperty(session, key: kVTCompressionPropertyKey_UsingHardwareAcceleratedVideoEncoder,
                                 allocator: nil, valueOut: &hw) == noErr, let n = hw as? NSNumber {
            name = n.boolValue ? "videotoolbox_hw" : "videotoolbox_sw"
        }
    }

    deinit {
        invalidate()
    }

    /// The next frame is encoded as an IDR (CONTROL keyframe_request).
    public func requestKeyframe() {
        lock.lock()
        forceKeyframe = true
        lock.unlock()
    }

    /// Encodes one frame (a 420v pixel buffer of width x height).
    public func encode(_ pixelBuffer: CVPixelBuffer, pts: CMTime) throws {
        lock.lock()
        let force = forceKeyframe
        forceKeyframe = false
        let s = session
        lock.unlock()
        guard let session = s else { return }
        var props: CFDictionary?
        if force {
            props = [kVTEncodeFrameOptionKey_ForceKeyFrame as String: true] as CFDictionary
        }
        let st = VTCompressionSessionEncodeFrame(session, imageBuffer: pixelBuffer, presentationTimeStamp: pts,
                                                 duration: CMTime.invalid, frameProperties: props, infoFlagsOut: nil) {
            [weak self] status, _, sample in
            self?.handle(status: status, sample: sample)
        }
        if st != noErr {
            if force { requestKeyframe() }
            throw EncoderError.encode(st)
        }
    }

    /// Waits until every submitted frame has been output.
    public func flush() {
        lock.lock()
        let s = session
        lock.unlock()
        if let session = s {
            VTCompressionSessionCompleteFrames(session, untilPresentationTimeStamp: CMTime.invalid)
        }
    }

    public func invalidate() {
        lock.lock()
        let s = session
        session = nil
        lock.unlock()
        if let session = s {
            VTCompressionSessionCompleteFrames(session, untilPresentationTimeStamp: CMTime.invalid)
            VTCompressionSessionInvalidate(session)
        }
    }

    private func handle(status: OSStatus, sample: CMSampleBuffer?) {
        guard status == noErr, let sb = sample else {
            onError("encoder output error (\(status))")
            requestKeyframe()
            return
        }
        guard CMSampleBufferDataIsReady(sb), let block = CMSampleBufferGetDataBuffer(sb),
              let fmt = CMSampleBufferGetFormatDescription(sb) else { return }
        let keyframe = H264Encoder.isKeyframe(sb)
        let len = CMBlockBufferGetDataLength(block)
        guard len > 0 else { return }
        var avcc = [UInt8](repeating: 0, count: len)
        let copied = avcc.withUnsafeMutableBytes { raw -> OSStatus in
            CMBlockBufferCopyDataBytes(block, atOffset: 0, dataLength: len, destination: raw.baseAddress!)
        }
        guard copied == noErr else { return }
        let (sets, nalLen) = H264Encoder.parameterSets(fmt)
        do {
            let data = try avccToAnnexB(avcc, nalLengthSize: nalLen, parameterSets: keyframe ? sets : [],
                                        keyframe: keyframe)
            let seconds = CMTimeGetSeconds(CMSampleBufferGetPresentationTimeStamp(sb))
            lock.lock()
            let pts = clock.micros(seconds: seconds)
            lock.unlock()
            output(EncodedFrame(ptsMicros: pts, keyframe: keyframe, data: data))
        } catch {
            onError("cannot convert the encoder output to Annex-B (\(error))")
            requestKeyframe()
        }
    }

    /// A sample without kCMSampleAttachmentKey_NotSync (or with it false) is a sync sample (IDR).
    static func isKeyframe(_ sb: CMSampleBuffer) -> Bool {
        guard let cf = CMSampleBufferGetSampleAttachmentsArray(sb, createIfNecessary: false) else { return true }
        let arr = cf as NSArray
        guard let first = arr.firstObject as? NSDictionary else { return true }
        let notSync = (first[kCMSampleAttachmentKey_NotSync] as? NSNumber)?.boolValue ?? false
        return !notSync
    }

    /// SPS and PPS from the format description, and the NAL length size.
    static func parameterSets(_ fmt: CMFormatDescription) -> ([[UInt8]], Int) {
        var count = 0
        var nalLen: Int32 = 4
        let st = CMVideoFormatDescriptionGetH264ParameterSetAtIndex(
            fmt, parameterSetIndex: 0, parameterSetPointerOut: nil, parameterSetSizeOut: nil,
            parameterSetCountOut: &count, nalUnitHeaderLengthOut: &nalLen)
        guard st == noErr else { return ([], 4) }
        var sets: [[UInt8]] = []
        for i in 0..<count {
            var ptr: UnsafePointer<UInt8>?
            var size = 0
            if CMVideoFormatDescriptionGetH264ParameterSetAtIndex(
                fmt, parameterSetIndex: i, parameterSetPointerOut: &ptr, parameterSetSizeOut: &size,
                parameterSetCountOut: nil, nalUnitHeaderLengthOut: nil) == noErr, let p = ptr, size > 0 {
                sets.append(Array(UnsafeBufferPointer(start: p, count: size)))
            }
        }
        return (sets, Int(nalLen))
    }
}

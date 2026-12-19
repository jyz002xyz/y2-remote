// AVCC (length-prefixed NAL units, as VideoToolbox outputs them) to Annex-B (start codes), as IPC VIDEO_FRAME needs
// (docs/IPC.md section 4.2: an access unit with an IDR must also carry SPS and PPS).

public enum AnnexBError: Error, Equatable {
    case badLengthSize(Int)
    case truncated(offset: Int)
    case emptyNAL(offset: Int)
    case empty
}

let startCode: [UInt8] = [0, 0, 0, 1]

/// The NAL unit type (the low 5 bits of the first byte).
public func nalType(_ first: UInt8) -> UInt8 { first & 0x1F }

/// Converts one access unit. parameterSets (SPS, PPS) are put in front when keyframe is true. Access unit delimiters
/// (type 9) are dropped (the gateway strips them anyway), and parameter sets already in the data are not duplicated.
public func avccToAnnexB(_ data: [UInt8], nalLengthSize: Int, parameterSets: [[UInt8]], keyframe: Bool) throws
    -> [UInt8] {
    guard nalLengthSize == 1 || nalLengthSize == 2 || nalLengthSize == 4 else {
        throw AnnexBError.badLengthSize(nalLengthSize)
    }
    var nals: [ArraySlice<UInt8>] = []
    var i = 0
    while i < data.count {
        guard i + nalLengthSize <= data.count else { throw AnnexBError.truncated(offset: i) }
        var n = 0
        for k in 0..<nalLengthSize {
            n = (n << 8) | Int(data[i + k])
        }
        i += nalLengthSize
        guard n > 0 else { throw AnnexBError.emptyNAL(offset: i) }
        guard n <= data.count - i else { throw AnnexBError.truncated(offset: i) }
        nals.append(data[i..<(i + n)])
        i += n
    }
    var out: [UInt8] = []
    out.reserveCapacity(data.count + 64)
    let hasParams = nals.contains { nalType($0[$0.startIndex]) == 7 }
    if keyframe && !hasParams {
        for p in parameterSets where !p.isEmpty {
            out.append(contentsOf: startCode)
            out.append(contentsOf: p)
        }
    }
    for nal in nals where nalType(nal[nal.startIndex]) != 9 {
        out.append(contentsOf: startCode)
        out.append(contentsOf: nal)
    }
    if out.isEmpty { throw AnnexBError.empty }
    return out
}

/// Whether an Annex-B access unit contains an IDR slice (type 5). For tests and checks.
public func annexBContainsIDR(_ b: [UInt8]) -> Bool {
    var i = 0
    while i + 3 < b.count {
        if b[i] == 0 && b[i + 1] == 0 && b[i + 2] == 1 {
            if nalType(b[i + 3]) == 5 { return true }
            i += 3
        } else {
            i += 1
        }
    }
    return false
}

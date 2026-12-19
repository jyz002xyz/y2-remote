// Package h264 は H.264 Annex-B のバイト列をアクセスユニット（1 フレーム分）に分ける。
//
// エンコーダが AUD を出すかどうかに依存しないよう、次のどちらかを新しいアクセスユニットの始まりとみなす
// （ITU-T H.264 7.4.1.2.3 の「最初の VCL NAL の検出」を簡略化したもの）。
//   - 直前のアクセスユニットにスライスがあり、AUD（9）・SPS（7）・PPS（8）・SEI（6）が来た
//   - 直前のアクセスユニットにスライスがあり、first_mb_in_slice が 0 のスライス（1 または 5）が来た
//
// アクセスユニットは、次のアクセスユニットの始まりが見えた時点で確定する（1 フレーム分の遅れ）。
// 映像は一定の fps（videorate）で流すので、遅れは 1 フレームの間隔（30 fps なら 33 ms）に収まる。
package h264

// MaxAU を超えるアクセスユニットは異常として捨てる（IPC の上限 8 MiB より十分小さく）。
const MaxAU = 4 << 20

// Splitter は Push で受け取ったバイト列を、アクセスユニットごとに emit へ渡す。
type Splitter struct {
	buf      []byte
	scan     int  // 次にスタートコードを探し始める位置
	hasSlice bool // buf の先頭からのアクセスユニットに、スライスが含まれているか
	dropped  int
}

// Dropped は大きすぎて捨てたアクセスユニットの数。
func (s *Splitter) Dropped() int { return s.dropped }

// Push は data を追加し、確定したアクセスユニットを順に emit へ渡す（渡したスライスは呼び出し側が所有してよい）。
func (s *Splitter) Push(data []byte, emit func(au []byte)) {
	s.buf = append(s.buf, data...)
	for {
		i := startCode(s.buf, s.scan)
		if i < 0 || i+4 >= len(s.buf) {
			// NAL のヘッダと、スライスの最初の 1 バイト（first_mb_in_slice）が揃うまで待つ
			if i < 0 {
				s.scan = max(len(s.buf)-3, 0)
			} else {
				s.scan = i
			}
			break
		}
		start := i
		if start > 0 && s.buf[start-1] == 0 {
			start-- // 4 バイトのスタートコード
		}
		typ := s.buf[i+3] & 0x1f
		slice := typ == 1 || typ == 5
		boundary := false
		if s.hasSlice {
			switch {
			case typ == 9 || typ == 7 || typ == 8 || typ == 6:
				boundary = true
			case slice && s.buf[i+4]&0x80 != 0: // ue(v) の first_mb_in_slice が 0 なら先頭のビットが 1
				boundary = true
			}
		}
		if boundary && start > 0 {
			au := make([]byte, start)
			copy(au, s.buf[:start])
			if len(au) <= MaxAU {
				emit(au)
			} else {
				s.dropped++
			}
			s.buf = append(s.buf[:0], s.buf[start:]...)
			i -= start
			s.hasSlice = false
		}
		if slice {
			s.hasSlice = true
		}
		s.scan = i + 3
	}
	if len(s.buf) > MaxAU {
		s.buf, s.scan, s.hasSlice = s.buf[:0], 0, false
		s.dropped++
	}
}

// Flush は残っているアクセスユニット（ストリームの終わり）を渡す。
func (s *Splitter) Flush(emit func(au []byte)) {
	if s.hasSlice && len(s.buf) > 0 {
		au := make([]byte, len(s.buf))
		copy(au, s.buf)
		emit(au)
	}
	s.buf, s.scan, s.hasSlice = s.buf[:0], 0, false
}

// startCode は from 以降で最初の 00 00 01 の位置を返す。なければ -1。
func startCode(b []byte, from int) int {
	for i := from; i+2 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			return i
		}
	}
	return -1
}

// HasIDR はアクセスユニットに IDR スライス（NAL type 5）が含まれるかを返す。
func HasIDR(au []byte) bool {
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 {
			if au[i+3]&0x1f == 5 {
				return true
			}
			i += 2
		}
	}
	return false
}

// HasParameterSets はアクセスユニットに SPS（7）と PPS（8）が両方含まれるかを返す。
func HasParameterSets(au []byte) bool {
	var sps, pps bool
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 {
			switch au[i+3] & 0x1f {
			case 7:
				sps = true
			case 8:
				pps = true
			}
			i += 2
		}
	}
	return sps && pps
}

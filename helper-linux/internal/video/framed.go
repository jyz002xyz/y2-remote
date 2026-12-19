package video

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/h264"
)

// y2-capture の --framed の出力（2026-12-16 案 R）。1 アクセスユニットごとに、16 バイトの頭と中身が続く。
//
//	"Y2AU"（4 バイト）、長さ（u32、ビッグエンディアン）、PTS（u64、マイクロ秒、ビッグエンディアン。不明なら全ビット 1）
//
// fdsink のバイト列では、次のアクセスユニットの始まりが届くまで今のアクセスユニットの終わりが分からず、画面が止まると
// 最後のアクセスユニットが次の送り直しまで出せない。頭の長さを読めば、その場で確定する。
const (
	framedHeader  = 16
	framedPTSNone = ^uint64(0)
)

var framedMagic = [4]byte{'Y', '2', 'A', 'U'}

// ErrFramed は、--framed の出力が壊れていること（頭の印が違う、長さが 0 か上限を超える）。
var ErrFramed = errors.New("y2-capture の出力の形式が不正です")

// readFramed は 1 アクセスユニットを読む。pts は不明なら framedPTSNone。
// 終わり（io.EOF、途中で切れたら io.ErrUnexpectedEOF）と形式の誤り（ErrFramed）はエラーで返す。
func readFramed(r io.Reader, hdr []byte) (au []byte, pts uint64, err error) {
	if _, err := io.ReadFull(r, hdr[:framedHeader]); err != nil {
		return nil, 0, err
	}
	if [4]byte(hdr[:4]) != framedMagic {
		return nil, 0, fmt.Errorf("%w（頭の印 %x）", ErrFramed, hdr[:4])
	}
	n := binary.BigEndian.Uint32(hdr[4:8])
	if n == 0 || n > h264.MaxAU {
		return nil, 0, fmt.Errorf("%w（長さ %d）", ErrFramed, n)
	}
	pts = binary.BigEndian.Uint64(hdr[8:16])
	au = make([]byte, n)
	if _, err := io.ReadFull(r, au); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, 0, err
	}
	return au, pts, nil
}

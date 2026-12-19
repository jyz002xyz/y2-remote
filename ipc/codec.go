package ipc

import (
	"encoding/binary"
	"fmt"
	"io"
)

// Encode は Message を検証し、フレーム（長さ 4 バイト BE + type 1 バイト + payload）に符号化する。
func Encode(m Message) ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("%s を送信できません: %w", m.Type(), err)
	}
	buf := make([]byte, HeaderSize, 64)
	buf[4] = byte(m.Type())
	buf, err := m.appendPayload(buf)
	if err != nil {
		return nil, err
	}
	n := len(buf) - 4 // type + payload
	if n > MaxFrameLength {
		return nil, ErrFrameTooLarge
	}
	binary.BigEndian.PutUint32(buf[:4], uint32(n))
	return buf, nil
}

// WriteMessage は Message を 1 フレームとして w に書き込む。並行書き込みの排他は呼び出し側の責任。
func WriteMessage(w io.Writer, m Message) error {
	b, err := Encode(m)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// Reader はストリームからフレームを読み出して Message に復号する。
type Reader struct {
	r   io.Reader
	hdr [HeaderSize]byte
}

// NewReader は r を読む Reader を返す。
func NewReader(r io.Reader) *Reader { return &Reader{r: r} }

// ReadMessage は次の 1 メッセージを読む。
// 長さ超過・未知 type・不正な内容・途中切断はすべてエラーとなり、呼び出し側は接続を切断する。
// 長さ超過と未知 type は payload を読む前に検出する（巨大な確保をしない）。
// 戻り値の Message が参照するバイト列は呼び出しごとに新しく確保される。
func (rd *Reader) ReadMessage() (Message, error) {
	if _, err := io.ReadFull(rd.r, rd.hdr[:]); err != nil {
		if err == io.ErrUnexpectedEOF {
			return nil, fmt.Errorf("ipc: ヘッダの途中で切断されました: %w", err)
		}
		return nil, err // io.EOF はフレーム境界での正常終了
	}
	n := binary.BigEndian.Uint32(rd.hdr[:4])
	t := MsgType(rd.hdr[4])
	if n == 0 {
		return nil, ErrEmptyFrame
	}
	if n > MaxFrameLength {
		return nil, fmt.Errorf("%w (%d bytes)", ErrFrameTooLarge, n)
	}
	if t < typeMin || t > typeMax {
		return nil, fmt.Errorf("%w (0x%02x)", ErrUnknownType, uint8(t))
	}
	payload := make([]byte, n-1)
	if _, err := io.ReadFull(rd.r, payload); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("ipc: %s の payload の途中で切断されました: %w", t, err)
	}
	m, err := DecodePayload(t, payload)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", t, err)
	}
	return m, nil
}

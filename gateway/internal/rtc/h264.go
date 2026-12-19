package rtc

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// DefaultProfileLevelID は、実際のストリームの SPS がまだ分からないときに使う profile-level-id
// （Constrained Baseline / level 3.1）。
const DefaultProfileLevelID = "42e01f"

// h264Fmtp は SDP の H.264 の fmtp を返す。level-asymmetry-allowed=1 で、受信側の level の上限が低くても取り決められる。
func h264Fmtp(profileLevelID string) string {
	return "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=" + profileLevelID
}

// ProfileLevelID は Annex-B のアクセスユニットに含まれる SPS から、SDP の profile-level-id（16 進 6 桁）を求める。
// SPS がなければ ok=false。
//
// profile_idc と level_idc は SPS の値をそのまま使う。constraint のバイトは、Constrained Baseline
// （profile_idc=66 かつ constraint_set1）のときはブラウザが提示する形（0xe0）にそろえる。Pion は
// profile-level-id の先頭 2 バイト（profile_idc と constraint）の完全一致で照合するため、エンコーダによって
// 異なる constraint_set2〜5 の立ち方（x264 の 0xc0 など）で取り決めに失敗しないようにする。
func ProfileLevelID(au []byte) (string, bool) {
	for _, nal := range annexBNALs(au) {
		if len(nal) < 4 || nal[0]&0x1f != 7 {
			continue
		}
		b := unescapeRBSP(nal[1:], 3)
		if len(b) < 3 {
			continue
		}
		profile, constraint, level := b[0], b[1], b[2]
		if profile == 66 && constraint&0x40 != 0 {
			constraint = 0xe0
		}
		return hex.EncodeToString([]byte{profile, constraint, level}), true
	}
	return "", false
}

// LevelName は profile-level-id の level を「3.1」のような表記にする（ログ用）。
func LevelName(profileLevelID string) string {
	b, err := hex.DecodeString(profileLevelID)
	if err != nil || len(b) != 3 {
		return "?"
	}
	if b[2] == 9 {
		return "1b"
	}
	return fmt.Sprintf("%d.%d", b[2]/10, b[2]%10)
}

// annexBNALs は Annex-B のバイト列を NAL ユニット（スタートコードを除く）に分ける。
func annexBNALs(b []byte) [][]byte {
	var out [][]byte
	start := -1
	for i := 0; i+2 < len(b); {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			if start >= 0 {
				end := i
				if end > start && b[end-1] == 0 {
					end--
				}
				out = append(out, b[start:end])
			}
			i += 3
			start = i
			continue
		}
		i++
	}
	if start >= 0 && start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

// unescapeRBSP は emulation prevention（00 00 03）を取り除き、先頭の n バイトを返す。
func unescapeRBSP(b []byte, n int) []byte {
	out := make([]byte, 0, n)
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, c)
		if len(out) == n {
			break
		}
	}
	return out
}

var fmtpPLIDRE = regexp.MustCompile(`(?im)^(a=fmtp:\d+ [^\r\n]*profile-level-id=)([0-9a-f]{6})`)

// SetAnswerLevel は answer の H.264 の fmtp の profile-level-id の level を、実際のストリームのもの（plid）に書き換える。
// Pion は answer の fmtp に offer の値（ブラウザは 42e01f など）をそのまま写すため、そのままでは SDP の level と
// 実際のストリームの level が食い違う。profile と constraint（先頭 4 桁）が plid と一致する行だけを書き換える
// （level-asymmetry-allowed=1 のもとで、level は各方向で異なってよい。RFC 6184 8.2.2）。
func SetAnswerLevel(sdp, plid string) string {
	if len(plid) != 6 {
		return sdp
	}
	return fmtpPLIDRE.ReplaceAllStringFunc(sdp, func(m string) string {
		sub := fmtpPLIDRE.FindStringSubmatch(m)
		if !strings.EqualFold(sub[2][:4], plid[:4]) {
			return m
		}
		return sub[1] + sub[2][:4] + strings.ToLower(plid[4:])
	})
}

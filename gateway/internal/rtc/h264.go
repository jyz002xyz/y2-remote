package rtc

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// DefaultProfileLevelID is the profile-level-id used while the SPS of the actual stream is not yet known
// (Constrained Baseline / level 3.1).
const DefaultProfileLevelID = "42e01f"

// h264Fmtp returns the SDP fmtp for H.264. With level-asymmetry-allowed=1, negotiation succeeds even if the
// receiver's maximum level is lower.
func h264Fmtp(profileLevelID string) string {
	return "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=" + profileLevelID
}

// ProfileLevelID derives the SDP profile-level-id (6 hex digits) from the SPS contained in an Annex-B access
// unit. ok=false if there is no SPS.
//
// profile_idc and level_idc are taken from the SPS as is. For Constrained Baseline (profile_idc=66 with
// constraint_set1), the constraint byte is normalized to the form browsers offer (0xe0). Pion matches on an
// exact match of the first 2 bytes of profile-level-id (profile_idc and constraint), so this keeps negotiation
// from failing because of constraint_set2-5 flags that vary by encoder (such as x264's 0xc0).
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

// LevelName formats the level of a profile-level-id like "3.1" (for logs).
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

// annexBNALs splits an Annex-B byte stream into NAL units (without start codes).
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

// unescapeRBSP removes emulation prevention bytes (00 00 03) and returns the first n bytes.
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

// SetAnswerLevel rewrites the level in the profile-level-id of the answer's H.264 fmtp to that of the actual
// stream (plid). Pion copies the offer's value (browsers use 42e01f etc.) into the answer's fmtp as is, so
// otherwise the SDP level and the actual stream's level would disagree. Only lines whose profile and constraint
// (first 4 digits) match plid are rewritten (with level-asymmetry-allowed=1, the level may differ per direction;
// RFC 6184 8.2.2).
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

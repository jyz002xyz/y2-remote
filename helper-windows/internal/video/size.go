package video

// OutputSize returns the encoded size for a captured frame of w x h: scaled down to maxWidth (if > 0 and smaller)
// keeping the aspect ratio, and rounded down to even values (H.264 4:2:0). y2-wincap computes the same
// (y2w::OutputSize in capture-win/src/protocol.cpp; both are tested with the same cases).
func OutputSize(w, h, maxWidth int) (int, int) {
	if w < 2 || h < 2 {
		return 0, 0
	}
	if maxWidth > 0 && w > maxWidth {
		h = (h*maxWidth + w/2) / w
		w = maxWidth
	}
	return w &^ 1, max(h&^1, 2)
}

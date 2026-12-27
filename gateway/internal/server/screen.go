package server

import (
	"fmt"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// The size of the host's screen (docs/IPC.md section 9.6). A helper that shares a virtual monitor lets the client choose
// its size: with /ws?screen=WIDTHxHEIGHT, so that it is right from the first picture, and with CONTROL set_screen when
// the device is turned. A connection that does not ask gets the usual size.

// screenSize reads the screen parameter of /ws. Anything that cannot be asked for is the usual size (0 x 0).
func screenSize(v string) [2]int {
	var w, h int
	if n, err := fmt.Sscanf(v, "%dx%d", &w, &h); err != nil || n != 2 || fmt.Sprintf("%dx%d", w, h) != v || !ipc.IsScreenSize(w, h) {
		return [2]int{}
	}
	return [2]int{w, h}
}

// setScreen passes the size on to the helper. Only the current connection has a say: a message of the one that it
// replaced can still be on its way.
func (s *Server) setScreen(ss *session, size [2]int) {
	s.screenMu.Lock()
	defer s.screenMu.Unlock()
	s.mu.Lock()
	current := s.cur == ss
	s.mu.Unlock()
	if current && s.link != nil { // nil: test servers without a helper connection
		s.link.SetScreen(size[0], size[1])
	}
}

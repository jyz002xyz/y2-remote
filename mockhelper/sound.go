package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"os/exec"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// sendTone sends a 440 Hz tone as AUDIO_FRAME until ctx ends (-sound, CONTROL set_sound). ffmpeg writes Ogg with one
// Opus packet of 20 ms per page.
func sendTone(ctx context.Context, ffmpeg string, log *slog.Logger, send func(*ipc.AudioFrame) error) {
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-re", "-f", "lavfi", "-i",
		"sine=frequency=440:sample_rate=48000", "-ac", "2", "-c:a", "libopus", "-b:a", "64k", "-vbr", "off",
		"-frame_duration", "20", "-page_duration", "20000", "-flush_packets", "1", "-f", "ogg", "-")
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		log.Error("cannot make the tone", "err", err)
		return
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	r := bufio.NewReader(out)
	for n := uint64(0); ; n++ {
		p, err := readOggPacket(r)
		if err != nil {
			if ctx.Err() == nil {
				log.Error("the tone ended", "err", err)
			}
			return
		}
		if n < 2 { // OpusHead and OpusTags
			continue
		}
		if err := send(&ipc.AudioFrame{PTSMicros: (n - 2) * uint64(20*time.Millisecond/time.Microsecond), Data: p}); err != nil {
			return
		}
	}
}

// readOggPacket reads a page that holds one packet.
func readOggPacket(r io.Reader) ([]byte, error) {
	var h [27]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	segs := make([]byte, h[26])
	if _, err := io.ReadFull(r, segs); err != nil {
		return nil, err
	}
	n := 0
	for _, s := range segs {
		n += int(s)
	}
	p := make([]byte, n)
	_, err := io.ReadFull(r, p)
	return p, err
}

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/h264"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// runIPC connects to helper-linux in place of the gateway and only receives and measures video. It never sends input.
func runIPC(sock, dir string, secs int) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	nc, err := ipc.Dial(sock)
	if err != nil {
		return err
	}
	t0 := time.Now()
	c, err := ipc.Handshake(nc, ipc.Hello{Role: ipc.RoleGateway, Capabilities: []string{}}, 15*time.Second)
	if err != nil {
		return fmt.Errorf("handshake: %w", err)
	}
	defer c.Close()
	r := c.Remote()
	fmt.Printf("HELLO: platform=%s capabilities=%v (%.2f s after connecting)\n", r.Platform, r.Capabilities, time.Since(t0).Seconds())
	if r.Has(ipc.CapCaptureOnDemand) {
		if err := c.Send(&ipc.Control{Kind: ipc.CtrlCaptureStart}); err != nil {
			return err
		}
		t0 = time.Now()
		fmt.Println("sent capture_start (times below are measured from here)")
	}

	out := filepath.Join(dir, "ipc.h264")
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()

	var (
		frames, keys, bytes int
		keyTimes            []time.Duration
		firstFrame          time.Duration = -1
		reqAt               time.Duration = -1
		reqToIDR            []time.Duration
		ptsBack             int
		lastPTS             uint64
		noParam             int
	)
	start := time.Now()
	deadline := start.Add(time.Duration(secs) * time.Second)
	nextReq := 3 * time.Second // send keyframe requests every 2 seconds, starting after 3 seconds
	_ = nc.SetReadDeadline(deadline)
	for {
		el := time.Since(start)
		if reqAt < 0 && el >= nextReq && el < time.Duration(secs-1)*time.Second {
			if err := c.Send(&ipc.Control{Kind: ipc.CtrlKeyframeRequest}); err != nil {
				return err
			}
			reqAt = el
		}
		m, err := c.Recv()
		if err != nil {
			break
		}
		switch v := m.(type) {
		case *ipc.Control:
			if v.Kind == ipc.CtrlVideoInfo {
				fmt.Printf("video_info: %dx%d@%d encoder=%s (%.2f s)\n", v.Width, v.Height, v.FPS, v.Encoder, time.Since(start).Seconds())
			}
		case *ipc.VideoFrame:
			el := time.Since(start)
			if firstFrame < 0 {
				firstFrame = el
			}
			frames++
			bytes += len(v.Data)
			if frames > 1 && v.PTSMicros <= lastPTS {
				ptsBack++
			}
			lastPTS = v.PTSMicros
			if v.Keyframe {
				keys++
				keyTimes = append(keyTimes, el)
				if !h264.HasParameterSets(v.Data) {
					noParam++
				}
				if reqAt >= 0 {
					reqToIDR = append(reqToIDR, el-reqAt)
					reqAt = -1
					nextReq = el + 2*time.Second
				}
			}
			if _, err := f.Write(v.Data); err != nil {
				return err
			}
		}
	}
	dur := time.Since(start).Seconds()
	fmt.Printf("received: %d frames (%.1f fps), %d bytes (%.0f kbps), %.2f s until the first frame\n",
		frames, float64(frames)/dur, bytes, float64(bytes)*8/1000/dur, firstFrame.Seconds())
	var gaps []float64
	for i := 1; i < len(keyTimes); i++ {
		gaps = append(gaps, (keyTimes[i] - keyTimes[i-1]).Seconds())
	}
	sort.Float64s(gaps)
	fmt.Printf("IDR: %d, IDR without SPS/PPS %d, intervals (s) %v\n", keys, noParam, fmtSecs(gaps))
	var r2 []float64
	for _, d := range reqToIDR {
		r2 = append(r2, d.Seconds())
	}
	fmt.Printf("keyframe request to next IDR (s): %v\n", fmtSecs(r2))
	fmt.Printf("pts going backwards: %d\n", ptsBack)
	return nil
}

func fmtSecs(v []float64) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = fmt.Sprintf("%.2f", x)
	}
	return out
}

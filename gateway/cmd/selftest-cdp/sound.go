package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"time"
)

var checkSound bool // -sound

// soundStats is what the page knows about the sound and the picture (window.__y2SelftestSound).
type soundStats struct {
	Packets, Lost float64
	Energy        float64 // totalAudioEnergy
	Frames        float64 // video frames decoded
	Mark, Playing bool
	Hz            float64
}

// runSound checks the host's sound with a mock helper that has a tone (-sound): nothing arrives before the switch is on
// and after it is off, the tone can be heard while it is on, and the picture goes on.
func runSound(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- the sound of the host")
	stats := func() (s soundStats, err error) {
		v, err := evaluateAwait(ctx, cdp, `window.__y2SelftestSound()`)
		if err == nil {
			err = json.Unmarshal([]byte(v), &s)
		}
		return s, err
	}
	wait := func(d time.Duration) error {
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// until waits for what good asks for, for up to 10 seconds: on a slow machine the sound starts late
	until := func(good func(soundStats) bool) (s soundStats, ok bool, err error) {
		for end := time.Now().Add(10 * time.Second); ; {
			if s, err = stats(); err != nil || good(s) {
				return s, err == nil, err
			}
			if time.Now().After(end) {
				return s, false, nil
			}
			if err = wait(200 * time.Millisecond); err != nil {
				return s, false, err
			}
		}
	}
	// steady checks how fast the sound and the picture arrive once they do (50 packets and up to 30 frames a second). The
	// totals alone would also be reached with most of the sound missing, given time
	steady := func() error {
		a, err := stats()
		if err != nil {
			return err
		}
		begin := time.Now()
		if err := wait(2 * time.Second); err != nil {
			return err
		}
		b, err := stats()
		if err != nil {
			return err
		}
		secs := time.Since(begin).Seconds()
		packets, frames, lost := (b.Packets-a.Packets)/secs, (b.Frames-a.Frames)/secs, b.Lost-a.Lost
		if packets < 33 || frames < 10 || lost > 5 || !b.Mark || !b.Playing {
			return fmt.Errorf("[sound] %.0f packets and %.0f frames a second, %.0f lost; want at least 33 and 10, and at most 5: %+v, then %+v", packets, frames, lost, a, b)
		}
		fmt.Printf("  ✔ [sound] it arrives without gaps, and so does the picture (%.0f packets, %.0f frames a second)\n", packets, frames)
		return nil
	}
	click := func(id string) error { // as a person does: without a gesture the browser refuses to play
		_, err := cdp.call(ctx, "Runtime.evaluate", map[string]any{"expression": `document.getElementById('` + id + `').click()`, "userGesture": true})
		return err
	}
	state := func(on string) error {
		return expect(ctx, lines, []check{{"[sound] the host says that it is sent: " + on, regexp.MustCompile(`^SELFTEST sound_state ` + on + `$`)}})
	}
	if v, err := evaluate(ctx, cdp, `String(document.getElementById('snd-row').hidden || document.getElementById('snd-on').checked)`); err != nil || v != "false" {
		return fmt.Errorf("[sound] the switch should be there and off (%q, %v)", v, err)
	}
	s, err := stats()
	if err != nil {
		return err
	}
	if s.Packets != 0 || s.Mark {
		return fmt.Errorf("[sound] sound arrived although it was not switched on: %+v", s)
	}
	fmt.Println("  ✔ [sound] nothing arrives before it is switched on")

	if err := click("snd-on"); err != nil {
		return err
	}
	if err := state("true"); err != nil {
		return err
	}
	a, ok, err := until(func(a soundStats) bool {
		return a.Packets >= 100 && a.Energy > 0 && a.Mark && a.Playing && math.Abs(a.Hz-440) <= 30 && a.Frames > s.Frames+30
	})
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("[sound] the tone should be heard, with its mark and a moving picture: %+v (before: %+v)", a, s)
	}
	fmt.Printf("  ✔ [sound] a tone of %.0f Hz (%.0f packets, %.0f lost), and the picture goes on\n", a.Hz, a.Packets, a.Lost)
	if err := steady(); err != nil {
		return err
	}

	if err := click("st-sound"); err != nil {
		return err
	}
	if err := state("false"); err != nil {
		return err
	}
	if err := wait(500 * time.Millisecond); err != nil {
		return err
	}
	b, err := stats()
	if err != nil {
		return err
	}
	if err := wait(time.Second); err != nil {
		return err
	}
	c, err := stats()
	if err != nil {
		return err
	}
	if c.Packets != b.Packets || c.Mark || c.Playing {
		return fmt.Errorf("[sound] sound goes on after it was switched off: %+v, then %+v", b, c)
	}
	fmt.Println("  ✔ [sound] nothing arrives after it was switched off with the mark")

	// It goes on in the next connection of the same page, without another tap
	if err := click("snd-on"); err != nil {
		return err
	}
	if err := state("true"); err != nil {
		return err
	}
	if err := click("reconnect"); err != nil {
		return err
	}
	if err := state("true"); err != nil {
		return err
	}
	if s, ok, err = until(func(s soundStats) bool { return s.Packets >= 50 && s.Mark && s.Playing }); err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("[sound] it should go on after connecting again: %+v", s)
	}
	fmt.Println("  ✔ [sound] it goes on after connecting again")
	return steady()
}

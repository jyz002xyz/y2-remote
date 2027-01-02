// selftest-cdp drives headless Chrome through the DevTools Protocol and, with a virtual authenticator
// (WebAuthn.addVirtualAuthenticator), automatically checks
// "enroll -> log out -> log in -> receive video -> input round trip -> release_all". A development tool used by
// scripts/selftest-chrome.sh; it is not part of the gateway.
//
//	selftest-cdp -chrome <path> -url <url> [...]          check in the browser
//	selftest-cdp gencert -dir <dir> -name <name> [...]    create a self-signed certificate for the direct TLS check
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "gencert" {
		os.Exit(genCert(os.Args[2:]))
	}
	chrome := flag.String("chrome", "", "Chrome/Chromium executable")
	url := flag.String("url", "", "URL to open first (the enrollment URL with #selftest added)")
	touchURL := flag.String("touch-url", "", "URL to open next with iPhone-like touch emulation (#selftest-touch; empty to skip)")
	faults := flag.String("touch-faults", "", "Safari-like behaviours to inject for extra touch runs (comma-separated: "+faultNames()+")")
	timeout := flag.Duration("timeout", 40*time.Second, "overall time limit")
	linger := flag.Duration("linger", 0, "time to wait with the connection kept open after the checks (to check the gateway's shutdown)")
	expectLayout := flag.String("expect-layout", "", "check the host keyboard layout the client uses: \"LAYOUT SOURCE MISMATCH\" (e.g. \"jp helper false\")")
	expectKeyrow := flag.String("expect-keyrow", "", "check the key row the client builds for the helper's platform: \"OS LAYOUT MODS\" (e.g. \"macos us ControlLeft,AltLeft,MetaLeft,ShiftLeft\"; start the mock helper with -platform)")
	videoOnly := flag.Bool("video-only", false, "check only enrollment, login and video reception (sends no input at all; for helper-linux on a real desktop; use #selftest&video in the URL)")
	wantVideo := flag.String("want-video-info", "", "with -video-only, also check that the video info in the corner matches this regular expression (e.g. '^1536×960@30 (vah264lpenc|x264enc)$')")
	cursorToggle := flag.Bool("cursor-toggle", false, "with -video-only, also turn \"Draw the host cursor locally\" off and on again and check that the drawing mode goes back and forth without disconnecting (sends no input)")
	imeFlag := flag.Bool("ime", false, "also check Japanese input (input field position, composition text, notice) (start the mock helper with -ime-reverted; use with -text-methods ibus,clipboard)")
	flag.BoolVar(&idleNoInput, "idle-no-input", false, "with -idle, skip the activity during the warning (mouse move) and send no input at all (for the real helper-linux)")
	noVideo := flag.String("expect-no-video", "", "with -video-only, expect no picture instead of video reception and check the client's notice in the middle: screen (start the mock helper with -no-frames), permission, display_off or failed (also with -no-picture and that reason) or helper (start the gateway without a helper)")
	idleFlag := flag.Bool("idle", false, "check the idle disconnect (use with -video-only; start the gateway with a short -idle-timeout)")
	textMethods := flag.String("text-methods", "", "also check switching how committed text is entered: the list the helper (mock) announces (ibus,clipboard or clipboard; empty to skip)")
	flag.StringVar(&settingsCmd, "settings-cmd", "", "also check a settings change: command run after the video check (sh -c; changes the listen port with y2-remotectl)")
	flag.StringVar(&settingsURL, "settings-url", "", "login page URL on the new port, opened after -settings-cmd (/enroll#selftest&video; without a token it only logs in; /enroll is used because a URL that differs from / only in the hash does not reload the page)")
	flag.StringVar(&settingsWantDefaults, "settings-want-defaults", "lowlat=0 cursor=1 hud=1 lang=auto", "with -settings-cmd, the device defaults expected on the new port (the SELFTEST client_defaults line); a lang=en or lang=ja item also checks that the page is shown in that language")
	flag.StringVar(&browserLang, "lang", "", "browser UI language: en or ja (Chrome --lang/--accept-lang and the navigator.languages / Accept-Language override); also checks that the client shows that language. Empty: Chrome's default, not checked")
	flag.BoolVar(&langSwitch, "lang-switch", false, "also switch the HUD \"Language\" select to the other language and back to auto, and check that the texts change without reconnecting (needs -lang)")
	flag.StringVar(&webDir, "web-dir", "web", "directory of the web client (the Japanese texts expected on the page are read from <dir>/i18n/ja.js)")
	flag.BoolVar(&checkClipboard, "clipboard", false, "also check clipboard sharing with the mock helper (text, image, files both ways, downloads, the device restriction, notices in English and Japanese) and the secure input and capture_closed notices (not with -video-only)")
	flag.BoolVar(&clipByTap, "clipboard-by-tap", false, "also check that copies from the host need a tap (start the gateway with -helper-trust low)")
	flag.BoolVar(&checkFit, "fit-screen", false, "also check that the host's screen gets the shape of the device (start the mock helper with -fit-screen)")
	flag.BoolVar(&checkAutoKbd, "auto-keyboard", false, "also check the own keyboard that comes and goes by itself (start the mock helper with -text-fields)")
	flag.BoolVar(&checkPractice, "practice", false, "also do the exercises of the practice page (scripts/selftest-interrupt.sh practice)")
	flag.BoolVar(&checkReach, "reach", false, "also check that every control of the panel can be used on many screens (scripts/selftest-interrupt.sh reach)")
	flag.StringVar(&reachOnly, "reach-only", "", "with -reach, only the screens whose name matches this regular expression")
	flag.BoolVar(&checkSound, "sound", false, "also check the sound of the host (start the mock helper with -sound)")
	flag.StringVar(&terminalAllow, "terminal", "", "with -video-only, also check the terminal: the command that allows it to the passkey (sh -c; scripts/selftest-interrupt.sh terminal)")
	flag.StringVar(&clipServer, "clipboard-server", "", "also check a restricted server clipboard policy: the kinds the gateway allows, e.g. \"to_host=text to_client=\" (start the gateway with the matching -clipboard-to-host/-clipboard-to-client)")
	flag.BoolVar(&bigKeysOnly, "big-keys", false, "with -touch-url, check only the own keyboard's big keys there (instead of the key row, the notebook layout and the rest)")
	flag.StringVar(&interruptICE, "interrupt", "", "with -video-only, also check interruptions of the connection: the gateway's ICE address, reached through a relay (sends input; scripts/selftest-interrupt.sh)")
	flag.StringVar(&interruptMock, "interrupt-mock-log", "", "with -interrupt, the log of the mock helper")
	flag.BoolVar(&interruptWindows, "interrupt-windows", false, "with -interrupt, check instead the gestures' shortcuts for Windows, a password field, and touch gestures (the mock helper runs with -platform windows -input-scene normal -password-key F22)")
	flag.StringVar(&hudShots, "hud-shots", "", "directory for screenshots of the HUD tabs at each screen size of the fit check (created 0700, files 0600; empty: none)")
	flag.Var(&chromeArgs, "chrome-arg", "extra argument for Chrome (repeatable; e.g. name resolution and certificate handling for the direct TLS check)")
	flag.Parse()
	if *chrome == "" || *url == "" {
		fmt.Fprintln(os.Stderr, "usage: selftest-cdp -chrome <path> -url <url>")
		os.Exit(2)
	}
	switch browserLang {
	case "", "en", "ja":
	default:
		fmt.Fprintln(os.Stderr, "-lang must be en or ja")
		os.Exit(2)
	}
	if langSwitch && browserLang == "" {
		fmt.Fprintln(os.Stderr, "-lang-switch needs -lang")
		os.Exit(2)
	}
	var fs []string
	if *faults != "" {
		fs = strings.Split(*faults, ",")
		for _, f := range fs {
			if _, ok := faultScripts[f]; !ok {
				fmt.Fprintln(os.Stderr, "unknown fault:", f)
				os.Exit(2)
			}
		}
	}
	if *videoOnly {
		if *touchURL != "" || len(fs) > 0 {
			fmt.Fprintln(os.Stderr, "-touch-url and -touch-faults cannot be used with -video-only")
			os.Exit(2)
		}
		checks = videoChecks
		switch *noVideo {
		case "":
		case "screen", "helper", "permission", "display_off", "failed":
			if *wantVideo != "" || *cursorToggle || *idleFlag {
				fmt.Fprintln(os.Stderr, "-expect-no-video cannot be used with -want-video-info, -cursor-toggle or -idle")
				os.Exit(2)
			}
			// the same checks up to the connection, then the notice instead of the video (2026-12-20)
			checks = append(append([]check(nil), videoChecks[:len(videoChecks)-1]...),
				check{"[no picture] the notice in the middle (" + *noVideo + ")", regexp.MustCompile(`^SELFTEST no_video ` + *noVideo + `$`)})
		default:
			fmt.Fprintln(os.Stderr, "-expect-no-video must be screen, helper, permission, display_off or failed")
			os.Exit(2)
		}
		if *wantVideo != "" {
			re, err := regexp.Compile(*wantVideo)
			if err != nil {
				fmt.Fprintln(os.Stderr, "-want-video-info:", err)
				os.Exit(2)
			}
			checks = append(checks, check{"video info (resolution, fps, encoder)", regexp.MustCompile(`^SELFTEST video_info ` + strings.TrimPrefix(re.String(), "^"))})
		}
		if *cursorToggle {
			checks = append(checks, check{"[cursor] received the drawing mode (client, switchable)",
				regexp.MustCompile(`^SELFTEST cursor_mode client modes=client,embedded want=client$`)})
			afterVideo = cursorToggleChecks
		}
	}
	if *expectLayout != "" {
		// "LAYOUT SOURCE MISMATCH" as the client logs it after applying host_layout_info (2026-12-19)
		f := strings.Fields(*expectLayout)
		if len(f) != 3 {
			fmt.Fprintln(os.Stderr, "-expect-layout takes \"LAYOUT SOURCE MISMATCH\" (e.g. \"jp helper false\")")
			os.Exit(2)
		}
		checks = append(checks, check{"[layout] host keyboard layout " + *expectLayout,
			regexp.MustCompile(`^SELFTEST layout ` + regexp.QuoteMeta(f[0]) + ` source=` + regexp.QuoteMeta(f[1]) + ` mismatch=` + regexp.QuoteMeta(f[2]) + `$`)})
	}
	if *expectKeyrow != "" {
		// "OS LAYOUT MODS": the key row built for the helper's platform (start the mock helper with -platform)
		f := strings.Fields(*expectKeyrow)
		if len(f) != 3 {
			fmt.Fprintln(os.Stderr, "-expect-keyrow takes \"OS LAYOUT MODS\" (e.g. \"macos us ControlLeft,AltLeft,MetaLeft,ShiftLeft\")")
			os.Exit(2)
		}
		checks = append(checks, check{"[key row] built for the host's OS: " + *expectKeyrow,
			regexp.MustCompile(`^SELFTEST keyrow built os=` + regexp.QuoteMeta(f[0]) + ` layout=` + regexp.QuoteMeta(f[1]) + ` mods=` + regexp.QuoteMeta(f[2]) + `$`)})
	}
	switch *textMethods {
	case "":
	case "ibus,clipboard":
		checks = append(checks, textMethodChecks...)
		// The touch check is a new page (a new session), so the text method must be back to IBus
		touchChannels = append(touchChannels, check{"[touch] the text method is back to IBus in the new session",
			regexp.MustCompile(`^SELFTEST text_method ibus methods=ibus,clipboard button=enabled warning=hidden$`)})
	case "clipboard":
		checks = append(checks, check{"[text method] with a helper without IBus, the button is disabled and only the clipboard method and the warning are shown",
			regexp.MustCompile(`^SELFTEST text_method clipboard methods=clipboard button=disabled warning=visible$`)})
	default:
		fmt.Fprintln(os.Stderr, "-text-methods must be ibus,clipboard or clipboard")
		os.Exit(2)
	}
	if *imeFlag && (*videoOnly || *textMethods != "ibus,clipboard") {
		fmt.Fprintln(os.Stderr, "-ime is used with -text-methods ibus,clipboard and cannot be used with -video-only")
		os.Exit(2)
	}
	if *idleFlag && (!*videoOnly || *touchURL != "") {
		fmt.Fprintln(os.Stderr, "-idle is used with -video-only")
		os.Exit(2)
	}
	if (interruptICE == "") != (interruptMock == "") || (interruptICE != "" && !*videoOnly) {
		fmt.Fprintln(os.Stderr, "-interrupt and -interrupt-mock-log go together and are used with -video-only")
		os.Exit(2)
	}
	if (settingsCmd == "") != (settingsURL == "") || (settingsCmd != "" && !*videoOnly) {
		fmt.Fprintln(os.Stderr, "-settings-cmd and -settings-url go together and are used with -video-only")
		os.Exit(2)
	}
	if checkClipboard && *videoOnly {
		fmt.Fprintln(os.Stderr, "-clipboard cannot be used with -video-only (it sends input)")
		os.Exit(2)
	}
	if clipServer != "" {
		if _, _, err := parseClipServer(clipServer); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	checkIME, checkIdle = *imeFlag, *idleFlag
	if err := run(*chrome, *url, *touchURL, fs, *timeout, *linger); err != nil {
		fmt.Println("result: FAILED:", err)
		os.Exit(1)
	}
	msg := "enrollment, login, video reception, input round trip, release_all"
	if *videoOnly {
		msg = "enrollment, login, video reception (no input sent)"
		if *noVideo != "" {
			msg = "enrollment, login, no picture and the notice for it (" + *noVideo + ", no input sent)"
		}
		if checkIdle {
			msg = "enrollment, login, video reception, idle warning and disconnect (input: pointer moves only)"
			if idleNoInput {
				msg = "enrollment, login, video reception, idle warning and disconnect (no input sent)"
			}
		}
	}
	if interruptICE != "" {
		msg = "enrollment, login, video reception, interruptions of the connection"
	}
	if terminalAllow != "" {
		msg = "enrollment, login, video reception, the terminal"
	}
	if checkIME {
		msg += ", Japanese input (input field position, composition text, notice)"
	}
	if checkClipboard {
		msg += ", clipboard sharing (text, image, files both ways, downloads, device restriction, notices en/ja), secure input and capture_closed notices"
	}
	if clipServer != "" {
		msg += ", restricted server clipboard policy (" + clipServer + ")"
	}
	if settingsCmd != "" {
		msg += ", settings change (login on the new port without re-enrolling, device defaults, confirmed from the pending-confirmation banner)"
	}
	if *touchURL != "" {
		msg += ", touch round trip (tap and drag)"
		if len(fs) > 0 {
			msg += " (also with injected: " + strings.Join(fs, ", ") + ")"
		}
	}
	if browserLang != "" {
		msg += ", display language " + browserLang
		if langSwitch {
			msg += " (switched with the HUD select without reconnecting)"
		}
	}
	fmt.Printf("result: OK (checked: %s)\n", msg)
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, " ") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

var chromeArgs multiFlag

// checkIME and checkIdle are -ime and -idle (added 2026-12-19)
var checkIME, checkIdle, idleNoInput bool

type check struct {
	name string
	re   *regexp.Regexp
}

// forbidden lists lines that mean failure when they appear (checked in every phase).
// allowShiftUp is true only during the key-input field check (the field sends a Shift press and then releases it,
// so a ShiftLeft release arriving there is correct)
var allowShiftUp bool

var forbidden = []check{
	// With the iOS Japanese keyboard, only the release of a key pressed during composition (not sent) may arrive after
	// the composition ends (seen on a real device on 2026-12-14). The client sends a release only for keys whose
	// press it sent, so it must not reach the mock
	{"a ShiftLeft release whose press was not sent reached the mock", regexp.MustCompile(`^SELFTEST echo KEY ShiftLeft up`)},
}

// afterVideo lists items checked after checks, by calling __y2SelftestCursorToggle on the page (-cursor-toggle)
var afterVideo []check

var cursorToggleChecks = []check{
	{"[cursor] turning the setting off requested embedded", regexp.MustCompile(`^SELFTEST cursor request embedded$`)},
	{"[cursor] the helper switched to embedded", regexp.MustCompile(`^SELFTEST cursor_mode embedded modes=client,embedded want=embedded$`)},
	{"[cursor] turning it on again requested client", regexp.MustCompile(`^SELFTEST cursor request client$`)},
	{"[cursor] back to client on the same connection", regexp.MustCompile(`^SELFTEST cursor toggle ok same_connection=true$`)},
}

// videoChecks are the success conditions of -video-only. No input round trip (no input is sent)
var videoChecks = []check{
	{"passkey enrollment (admin)", regexp.MustCompile(`^SELFTEST registered admin=true`)},
	{"log out", regexp.MustCompile(`^SELFTEST logged out authenticated=false`)},
	{"log in with the passkey", regexp.MustCompile(`^SELFTEST login ok admin=true`)},
	{"WebRTC connection", regexp.MustCompile(`^SELFTEST state=connected`)},
	{"video reception (H.264)", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) .*codec=video/H264`)},
}

// Success conditions (SELFTEST lines on the console)
var checks = []check{
	{"passkey enrollment (admin)", regexp.MustCompile(`^SELFTEST registered admin=true`)},
	{"log out", regexp.MustCompile(`^SELFTEST logged out authenticated=false`)},
	{"log in with the passkey", regexp.MustCompile(`^SELFTEST login ok admin=true`)},
	{"WebRTC connection", regexp.MustCompile(`^SELFTEST state=connected`)},
	{"low-latency playback (on by default: playout-delay negotiated, jitterBufferTarget 0)", regexp.MustCompile(`^SELFTEST play lowlat=1 playout=1 jbt=0$`)},
	{"video reception (H.264)", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) .*codec=video/H264`)},
	{"input round trip (KEY)", regexp.MustCompile(`^SELFTEST echo KEY KeyA down mods=\[shift\]`)},
	{"input round trip (BUTTON)", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.250 y=0\.750 buttons=\[left\]`)},
	{"input round trip (TEXT)", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "日本語テキスト"`)},
	{"release_all (releases the pressed KeyB)", regexp.MustCompile(`^SELFTEST echo RELEASE_ALL keys=\[KeyB\] buttons=\[\]`)},
	// Host cursor (stage 2: relayed by the gateway. The mock declares cursor_metadata and starts with client. Added 2026-12-15)
	{"[cursor] the cursor channel opened", regexp.MustCompile(`^SELFTEST channel open cursor$`)},
	{"[cursor] received the drawing mode (cursor_mode client, switchable)", regexp.MustCompile(`^SELFTEST cursor_mode client modes=client,embedded want=client$`)},
	{"[cursor] received the shape (24x24 arrow, hotspot 2,2) on control", regexp.MustCompile(`^SELFTEST cursor_shape id=[1-9][0-9]* size=24x24 hot=2,2 png=[1-9][0-9]*$`)},
	{"[cursor] received the state on the cursor channel", regexp.MustCompile(`^SELFTEST cursor_state first id=[1-9][0-9]* known=(true|false)$`)},
	// Only the first one is reported, and it can come before its shape: they use two channels. That the shape is there and is
	// used for such a movement is what "drew it over the position" below checks
	{"[cursor] received a host-side movement (host) state", regexp.MustCompile(`^SELFTEST cursor_state host id=[1-9][0-9]* known=(true|false)$`)},
	{"[cursor] received the state of the injected position (not host)", regexp.MustCompile(`^SELFTEST cursor_state local id=[1-9][0-9]* x=0\.[0-9]{3} y=[01]\.[0-9]{3}$`)},
	// Stage 3: the client draws (added 2026-12-15)
	{"[cursor] drew it over the position of the host-side movement (mouse)", regexp.MustCompile(`^SELFTEST cursor render overlay kind=mouse pos=host$`)},
	{"[cursor] a local mouse move made the host shape the CSS cursor", regexp.MustCompile(`^SELFTEST cursor render css kind=mouse size=[1-9][0-9]*x[1-9][0-9]*$`)},
	{"[cursor] the CSS cursor works with image-set", regexp.MustCompile(`^SELFTEST cursor css applied=true$`)},
	{"[cursor] the overlay element is visible", regexp.MustCompile(`^SELFTEST cursor overlay visible=true$`)},
	{"[cursor] turning the setting off requested embedded", regexp.MustCompile(`^SELFTEST cursor request embedded$`)},
	{"[cursor] the helper switched to embedded", regexp.MustCompile(`^SELFTEST cursor_mode embedded modes=client,embedded want=embedded$`)},
	{"[cursor] with embedded, nothing is drawn locally", regexp.MustCompile(`^SELFTEST cursor off css=false overlay=false$`)},
	{"[cursor] turning the setting on again requested client", regexp.MustCompile(`^SELFTEST cursor request client$`)},
	{"[cursor] turning it on again went back to local drawing on the same connection", regexp.MustCompile(`^SELFTEST cursor restored css=true same_connection=true$`)},
}

// Success conditions for switching how committed text is entered (-text-methods ibus,clipboard).
// IBus by default with no warning -> the button switches to the clipboard method and shows the warning -> committed
// text arrives with the clipboard method
var textMethodChecks = []check{
	{"[text method] IBus by default (button enabled, no warning)", regexp.MustCompile(`^SELFTEST text_method ibus methods=ibus,clipboard button=enabled warning=hidden$`)},
	{"[text method] committed text before the switch arrived with IBus", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "日本語テキスト" method=ibus$`)},
	{"[text method] the button switched to the clipboard method and showed the warning", regexp.MustCompile(`^SELFTEST text_method clipboard methods=ibus,clipboard button=enabled warning=visible$`)},
	{"[text method] committed text after the switch arrived with the clipboard method", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "切り替え後" method=clipboard$`)},
}

// Success conditions for touch. Split into the preparation (channels open on the new page, then video arrives) and
// the round trips after the gestures. Check that the channels opened before waiting for video, so that lines from the
// previous page do not satisfy them
var touchChannels = []check{
	{"[touch] the input channel opened", regexp.MustCompile(`^SELFTEST channel open input`)},
	{"[touch] the motion channel opened", regexp.MustCompile(`^SELFTEST channel open motion`)},
	{"[touch] requested a new picture (keyframe) when connected", regexp.MustCompile(`^SELFTEST keyframe_request reason=connected$`)},
	{"[touch] received the host scroll direction (scroll_pref)", regexp.MustCompile(`^SELFTEST scroll_pref natural=true$`)},
	{"[reason] reported why it connected (connect_initial)", regexp.MustCompile(`^SELFTEST client_event connect_initial$`)},
}

var touchVideo = []check{
	{"[touch] video reception", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) .*size=1280x720`)},
}

var touchChecks = []check{
	{"[cursor] with touch, the host shape is drawn at the locally touched position", regexp.MustCompile(`^SELFTEST cursor render overlay kind=touch pos=local$`)},
	{"[touch] the tap press reached the mock and was echoed", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.500 y=0\.500 buttons=\[left\]`)},
	{"[touch] the tap release reached the mock and was echoed", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.500 y=0\.500 buttons=\[\]`)},
	{"[touch] the drag (scroll gesture) motion reached the mock and was echoed", regexp.MustCompile(`^SELFTEST echo MOTION x=0\.500 y=0\.[0-46-9][0-9]{2}`)},
	{"[touch] the drag press reached the mock", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.500 y=0\.6[0-9]{2} buttons=\[left\]`)},
	// The release at the lift position (top). If it became pointercancel on the way, no release arrives at this position
	{"[touch] the drag release reached the mock at the lift position", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.500 y=0\.3[0-9]{2} buttons=\[\]`)},
}

// Success conditions for text input (text typed directly into the input field during touch emulation)
var textChecks = []check{
	{"[text] Latin letters (Input.insertText -> beforeinput insertText) arrived as TEXT", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "abc"`)},
	{"[text] committed Japanese (Input.imeSetComposition -> commit) arrived as TEXT", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "日本語"`)},
	{"[text] Backspace without code arrived as KEY Backspace", regexp.MustCompile(`^SELFTEST echo KEY Backspace down`)},
	{"[text] Enter without code arrived as KEY Enter", regexp.MustCompile(`^SELFTEST echo KEY Enter down`)},
	{"[text] press and release of a key with code (like the iOS English keyboard) arrived as KEY", regexp.MustCompile(`^SELFTEST echo KEY KeyZ up`)},
	{"[text] a ShiftLeft release arriving after the composition, whose press was not sent, was not sent", regexp.MustCompile(`^SELFTEST kbd keyup ShiftLeft \(not sent: its keydown was not sent\)`)},
	{"[text] a commit in Safari's order (insertFromComposition before compositionend) arrived exactly once", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "かな"`)},
	{"[text] a commit in Safari's order (insertFromComposition after compositionend) arrived exactly once", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "カナ"`)},
	{"[text] \"@\" from the iPhone keyboard (code Digit2, no Shift) was sent as a character", regexp.MustCompile(`^SELFTEST kbd keydown Digit2 \(sent as a character\)$`)},
	{"[text] ... and arrived as TEXT \"@\" (not KEY Digit2)", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "@"`)},
	{"[text] ... and its release was not sent", regexp.MustCompile(`^SELFTEST kbd keyup Digit2 \(not sent: its keydown was not sent\)$`)},
}

// Success conditions for the field that sends text as keystrokes (for passwords; 2026-12-15). Submitting "aB@:_"
// arrives as key input for the host's Japanese layout (including Shift), not as TEXT. If it contains a character that
// cannot be typed, nothing is sent
var keyFieldChecks = []check{
	{"[keys] a lowercase letter arrived as KEY (KeyA)", regexp.MustCompile(`^SELFTEST echo KEY KeyA up`)},
	{"[keys] an uppercase letter arrived as KEY with Shift (KeyB)", regexp.MustCompile(`^SELFTEST echo KEY KeyB down mods=\[shift\]`)},
	{"[keys] @ arrived at its Japanese-layout position (BracketLeft) (-host-layout jp received through /api/session)", regexp.MustCompile(`^SELFTEST echo KEY BracketLeft down mods=\[\] `)},
	{"[keys] : arrived at its Japanese-layout position (Quote)", regexp.MustCompile(`^SELFTEST echo KEY Quote down mods=\[\] `)},
	{"[keys] _ arrived at its Japanese-layout position (IntlRo + Shift)", regexp.MustCompile(`^SELFTEST echo KEY IntlRo down mods=\[shift\]`)},
	{"[keys] Shift was released", regexp.MustCompile(`^SELFTEST echo KEY ShiftLeft up`)},
	{"[keys] Enter arrived last", regexp.MustCompile(`^SELFTEST echo KEY Enter up`)},
	{"[keys] the submit result is ok", regexp.MustCompile(`^SELFTEST keyfield ok`)},
}

var keyFieldInvalid = []check{
	{"[keys] text with a character that cannot be typed is not sent (bad)", regexp.MustCompile(`^SELFTEST keyfield bad`)},
}

// safariComposition reproduces WebKit's (Input Events Level 1) event sequence on commit with synthetic events.
// Chrome does not fire insertFromComposition on commit, so the DevTools Protocol IME commands cannot check it.
// before=true fires insertFromComposition before compositionend, false after it (neither may send twice)
func safariComposition(text string, before bool) string {
	return fmt.Sprintf(`(() => {
	  const s = document.getElementById('sink'), t = %q;
	  const ie = (type, inputType, data, isComposing) => s.dispatchEvent(new InputEvent(type, {inputType, data, isComposing, cancelable: type === 'beforeinput'}));
	  s.dispatchEvent(new CompositionEvent('compositionstart', {data: ''}));
	  ie('beforeinput', 'insertCompositionText', t, true);
	  ie('input', 'insertCompositionText', t, true);
	  const commit = () => { ie('beforeinput', 'deleteCompositionText', null, %[2]t); ie('beforeinput', 'insertFromComposition', t, %[2]t); ie('input', 'insertFromComposition', t, %[2]t); };
	  if (%[2]t) commit();
	  s.dispatchEvent(new CompositionEvent('compositionend', {data: t}));
	  if (!%[2]t) commit();
	  return 'ok';
	})()`, text, before)
}

// orphanKeyup reproduces, with synthetic events, the order seen with the iOS Japanese keyboard:
// a ShiftLeft press during composition (isComposing=true; not sent) -> commit -> the ShiftLeft release after the
// composition ended (isComposing=false)
const orphanKeyup = `(() => {
  const s = document.getElementById('sink'), t = 'じしょ';
  const k = (type, isComposing) => s.dispatchEvent(new KeyboardEvent(type, {key: 'Shift', code: 'ShiftLeft', keyCode: isComposing ? 229 : 16, isComposing, bubbles: true, cancelable: true}));
  s.dispatchEvent(new CompositionEvent('compositionstart', {data: ''}));
  k('keydown', true);
  s.dispatchEvent(new CompositionEvent('compositionend', {data: t}));
  k('keyup', false);
  return 'ok';
})()`

// The number of messages sent on the input channel for touch (2 taps + 2 drag), the physical keyboard without focus
// on the input field (2), text input (Latin 1, Japanese 1, Backspace 2, Enter 2, key with code 2, Safari-order commits 2,
// the commit in the orphan-release reproduction 1, "@" from the iPhone keyboard sent as a character 1 with its release
// not sent), and the release_all when the keyboard is closed (the input field loses focus) (1).
// Sending twice (e.g. a Japanese commit sent on both compositionend and beforeinput) or sending a release without a
// press makes it larger than this
const expectedInputs = 4 + 2 + 1 + 1 + 2 + 2 + 2 + 2 + 1 + 1 + 1

// Success conditions for a physical keyboard (e.g. an iPad Magic Keyboard) without focus on the input field
var docKeyChecks = []check{
	{"[physical keys] the KeyQ press without focus arrived as KEY", regexp.MustCompile(`^SELFTEST echo KEY KeyQ down`)},
	{"[physical keys] the KeyQ release without focus arrived as KEY", regexp.MustCompile(`^SELFTEST echo KEY KeyQ up`)},
}

// UA and screen like an iPhone (Safari)
const iPhoneUA = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"

// faultScripts are scripts injected into the page that reproduce behaviours possible in the real Safari (that do not
// happen in Chrome). Checking that input still arrives with them makes the input handling robust against browser
// differences.
var faultScripts = map[string]string{
	// setPointerCapture throws (WebKit may throw NotFoundError and others depending on the pointer state)
	"capture-throws": `Element.prototype.setPointerCapture = function () { throw new DOMException('injected exception', 'NotFoundError'); };`,
	// For investigation: disable focusing the input field (not part of the default test)
	"no-focus": `HTMLElement.prototype.focus = function () {};`,
	// buttons is 0 on a touch pointerdown (implementations differ in how they set buttons)
	"buttons-zero": `(() => { const d = Object.getOwnPropertyDescriptor(MouseEvent.prototype, 'buttons');
	  Object.defineProperty(PointerEvent.prototype, 'buttons', { configurable: true,
	    get() { return this.pointerType === 'touch' && this.type !== 'pointermove' ? 0 : d.get.call(this); } }); })();`,
}

func faultNames() string {
	return "capture-throws, buttons-zero, no-focus"
}

func run(chromePath, url, touchURL string, faults []string, timeout, linger time.Duration) error {
	// On Ctrl+C (SIGINT) or SIGTERM too, stop Chrome and remove the temporary profile before exiting
	sctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(sctx, timeout)
	defer cancel()
	return runChecks(ctx, chromePath, url, touchURL, faults, linger)
}

func runChecks(ctx context.Context, chromePath, url, touchURL string, faults []string, linger time.Duration) (err error) {

	// --password-store=basic: in a session that logged in automatically, Chrome would ask for a keyring password and wait
	args := []string{"--headless=new", "--disable-gpu", "--no-first-run",
		"--no-default-browser-check", "--password-store=basic", "--remote-debugging-port=0"}
	if os.Geteuid() == 0 {
		// As root, Chrome starts only without the sandbox (e.g. CI containers). Used only in tests
		args = append(args, "--no-sandbox")
	}
	args = append(args, chromeLangArgs()...)
	args = append(args, chromeArgs...)
	chrome, err := startChrome(ctx, chromePath, args)
	if err != nil {
		return err
	}
	defer chrome.stop() // stop Chrome's process group and remove the temporary profile (profile.go)
	profile := chrome.profile

	port, err := waitPort(ctx, filepath.Join(profile, "DevToolsActivePort"))
	if err != nil {
		return err
	}
	wsURL, err := pageTarget(ctx, port)
	if err != nil {
		return err
	}
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return fmt.Errorf("cannot connect to DevTools: %w", err)
	}
	defer c.CloseNow()
	c.SetReadLimit(64 << 20)
	cdp := &client{c: c, pending: map[int]chan json.RawMessage{}}
	lines := make(chan string, 1<<14) // a check that does not read them can go on for long (readLoop)
	go cdp.readLoop(ctx, lines)

	if err := emulateLanguage(ctx, cdp); err != nil {
		return err
	}
	if interruptICE != "" {
		if interruptNet, err = startRelay(interruptICE); err != nil {
			return err
		}
		if _, err := cdp.call(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": relayJS(interruptNet.port())}); err != nil {
			return err
		}
	}
	steps := []struct {
		method string
		params any
	}{
		{"Runtime.enable", nil},
		{"Page.enable", nil},
		{"WebAuthn.enable", map[string]any{"enableUI": false}},
		{"WebAuthn.addVirtualAuthenticator", map[string]any{"options": map[string]any{
			"protocol": "ctap2", "ctap2Version": "ctap2_1", "transport": "internal",
			"hasResidentKey": true, "hasUserVerification": true, "isUserVerified": true,
			"automaticPresenceSimulation": true,
		}}},
		{"Page.navigate", map[string]any{"url": url}},
	}
	for _, s := range steps {
		if _, err := cdp.call(ctx, s.method, s.params); err != nil {
			return fmt.Errorf("%s: %w", s.method, err)
		}
	}

	if err := expect(ctx, lines, checks); err != nil {
		return err
	}
	if len(afterVideo) > 0 {
		if _, err := evaluate(ctx, cdp, `window.__y2SelftestCursorToggle(), 'started'`); err != nil {
			return err
		}
		if err := expect(ctx, lines, afterVideo); err != nil {
			return err
		}
	}
	if browserLang != "" {
		if err := checkPageLang(ctx, cdp, browserLang, "[language] the page follows the browser language"); err != nil {
			return err
		}
		if langSwitch {
			if err := runLangSwitch(ctx, cdp, lines); err != nil {
				return err
			}
		}
	}
	if checkIME {
		if err := runIME(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if checkClipboard {
		if err := runClipboard(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if clipServer != "" {
		toHost, toClient, _ := parseClipServer(clipServer)
		if err := runClipboardServer(ctx, cdp, lines, toHost, toClient); err != nil {
			return err
		}
	}
	if clipByTap {
		if err := runClipboardByTap(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if checkFit {
		if err := runFit(ctx, cdp); err != nil {
			return err
		}
	}
	if checkAutoKbd {
		if err := runAutoKbd(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if checkSound {
		if err := runSound(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if checkReach {
		if err := runReach(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if checkPractice {
		if err := runPractice(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if terminalAllow != "" {
		if err := runTerminal(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if interruptICE != "" {
		if err := runInterrupt(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if checkIdle {
		if err := runIdle(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if settingsCmd != "" {
		if err := runSettings(ctx, cdp, lines); err != nil {
			return err
		}
	}
	defer func() {
		if linger <= 0 || err != nil {
			return
		}
		// Report that the checks are done and keep Chrome connected (the caller stops the gateway meanwhile)
		fmt.Println("SELFTEST-CDP checks done; keeping the connection open")
		end := time.After(linger)
		for {
			select {
			case <-end:
				return
			case l := <-lines:
				if strings.HasPrefix(l, "SELFTEST state=") || strings.Contains(l, "release_all") {
					fmt.Println("(waiting) " + l)
				}
			}
		}
	}()
	if touchURL == "" {
		return nil
	}
	// Before the touch run (it opens the page again and reconnects): a page with one of its files missing
	if err := runPartsMissing(ctx, cdp); err != nil {
		return err
	}
	if err := runTouch(ctx, cdp, lines, touchURL, ""); err != nil {
		return err
	}
	for i, f := range faults {
		u := strings.Replace(touchURL, "#", fmt.Sprintf("&fault%d#", i), 1)
		if !strings.Contains(touchURL, "?") {
			u = strings.Replace(touchURL, "#", fmt.Sprintf("?fault%d#", i), 1)
		}
		if err := runTouch(ctx, cdp, lines, u, f); err != nil {
			return fmt.Errorf("fault %s: %w", f, err)
		}
	}
	return nil
}

// runPartsMissing reopens the page with /layout.js blocked, as a gateway older than the web page leaves it out (it
// serves only the files on its own list; 2026-12-22, the page stayed black): the page must say that its files are
// missing and that the gateway is probably older, instead of staying black. The page is left as it is (the caller
// opens it again).
func runPartsMissing(ctx context.Context, cdp *client) error {
	fmt.Println("--- a page with one of its files missing (/layout.js blocked, as an older gateway leaves it out)")
	if _, err := cdp.call(ctx, "Network.enable", nil); err != nil {
		return err
	}
	if _, err := cdp.call(ctx, "Network.setBlockedURLs", map[string]any{"urls": []string{"*/layout.js"}}); err != nil {
		return err
	}
	defer func() {
		_, _ = cdp.call(ctx, "Network.setBlockedURLs", map[string]any{"urls": []string{}})
		_, _ = cdp.call(ctx, "Network.disable", nil)
	}()
	if _, err := cdp.call(ctx, "Page.reload", map[string]any{"ignoreCache": true}); err != nil {
		return err
	}
	var got string
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		v, err := evaluate(ctx, cdp, `(() => { const e = document.getElementById('parts-missing');
		  return JSON.stringify(e ? {text: e.textContent, shown: e.getClientRects().length > 0} : null); })()`)
		if err == nil && v != "null" && v != "" {
			got = v
			break
		}
	}
	var p struct {
		Text  string `json:"text"`
		Shown bool   `json:"shown"`
	}
	if got == "" || json.Unmarshal([]byte(got), &p) != nil || !p.Shown || !strings.Contains(p.Text, "Y2Layout") ||
		!(strings.Contains(p.Text, "The gateway is probably older") || strings.Contains(p.Text, "ゲートウェイがこの web ページより古い")) {
		return fmt.Errorf("[parts missing] the page did not say that its files are missing (got %s)", got)
	}
	fmt.Println("  ✔ [parts missing] with /layout.js missing, the page says so (not a black page): " + p.Text)
	return nil
}

// runTouch emulates an iPhone-like touch environment, reopens the page, taps the center of the video, then drags
// vertically, and checks the echoes from the mock.
func runTouch(ctx context.Context, cdp *client, lines <-chan string, url, fault string) error {
	fmt.Println("--- touch emulation (iPhone-like: 390x844, DPR 3, touch only)" + map[bool]string{true: ", fault: " + fault}[fault != ""])
	if fault != "" {
		r, err := cdp.call(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": faultScripts[fault]})
		if err != nil {
			return err
		}
		var v struct {
			Identifier string `json:"identifier"`
		}
		_ = json.Unmarshal(r, &v)
		defer cdp.call(ctx, "Page.removeScriptToEvaluateOnNewDocument", map[string]any{"identifier": v.Identifier})
	}
	ua := map[string]any{"userAgent": iPhoneUA, "platform": "iPhone"}
	if al := acceptLanguage(); al != "" {
		ua["acceptLanguage"] = al // keep the emulated browser language (this override replaces the earlier one)
	}
	steps := []struct {
		method string
		params any
	}{
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}},
		{"Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true, "maxTouchPoints": 5}},
		{"Emulation.setUserAgentOverride", ua},
		{"Page.navigate", map[string]any{"url": url}},
	}
	for _, s := range steps {
		if _, err := cdp.call(ctx, s.method, s.params); err != nil {
			return fmt.Errorf("%s: %w", s.method, err)
		}
	}
	if err := expect(ctx, lines, touchChannels); err != nil {
		return err
	}
	// A marker to check that reconnecting does not reload the page (a reload removes it)
	if _, err := evaluate(ctx, cdp, `window.__y2NoReload = true`); err != nil {
		return err
	}
	if err := expect(ctx, lines, touchVideo); err != nil {
		return err
	}
	// As on a real device, check that the page's environment is touch
	env, err := evaluate(ctx, cdp, `JSON.stringify({touch: navigator.maxTouchPoints, coarse: matchMedia('(pointer: coarse)').matches, ua: navigator.userAgent.includes('iPhone')})`)
	if err != nil {
		return err
	}
	fmt.Println("  page environment:", env)
	rectJSON, err := evaluate(ctx, cdp, `(() => { const v = document.getElementById('video'); const r = v.getBoundingClientRect();
	  const s = Math.min(r.width / v.videoWidth, r.height / v.videoHeight);
	  return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2, h: v.videoHeight * s}); })()`)
	if err != nil {
		return err
	}
	var c struct{ X, Y, H float64 }
	if err := json.Unmarshal([]byte(rectJSON), &c); err != nil {
		return fmt.Errorf("cannot get the video position: %s", rectJSON)
	}
	touch := func(typ string, pts ...[2]float64) error {
		tp := []map[string]any{}
		for _, p := range pts {
			tp = append(tp, map[string]any{"x": p[0], "y": p[1], "radiusX": 5, "radiusY": 5, "force": 1, "id": 1})
		}
		_, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": typ, "touchPoints": tp})
		return err
	}
	// Tap (center of the video)
	if err := touch("touchStart", [2]float64{c.X, c.Y}); err != nil {
		return err
	}
	time.Sleep(80 * time.Millisecond)
	if err := touch("touchEnd"); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	// Drag (scroll gesture): from the center, up by 30% of the video height
	if err := touch("touchStart", [2]float64{c.X, c.Y + c.H*0.15}); err != nil {
		return err
	}
	for i := 1; i <= 12; i++ {
		time.Sleep(25 * time.Millisecond)
		if err := touch("touchMove", [2]float64{c.X, c.Y + c.H*0.15 - c.H*0.3*float64(i)/12}); err != nil {
			return err
		}
	}
	time.Sleep(250 * time.Millisecond)
	if err := touch("touchEnd"); err != nil {
		return err
	}
	if err := expect(ctx, lines, touchChecks); err != nil {
		return err
	}
	// Tapping the video does not focus the input field (does not bring up the software keyboard. 2026-12-15)
	if active, err := evaluate(ctx, cdp, `document.activeElement && document.activeElement.id`); err != nil {
		return err
	} else if active == "sink" {
		return errors.New("tapping the video moved the focus to the input field (the keyboard would appear)")
	}
	fmt.Println("  ✔ [keyboard] tapping the video does not move the focus to the input field")
	// Keys of a physical keyboard (with code) are sent even without focus on the input field
	for _, typ := range []string{"keyDown", "keyUp"} {
		p := map[string]any{"type": typ, "key": "q", "code": "KeyQ", "windowsVirtualKeyCode": 81, "nativeVirtualKeyCode": 81}
		if typ == "keyDown" {
			p["text"], p["unmodifiedText"] = "q", "q"
		}
		if _, err := cdp.call(ctx, "Input.dispatchKeyEvent", p); err != nil {
			return err
		}
	}
	if err := expect(ctx, lines, docKeyChecks); err != nil {
		return err
	}
	// The "keyboard" button focuses the input field
	if err := tapElement(ctx, cdp, "kbd-toggle"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[keyboard] the button brought up the keyboard", regexp.MustCompile(`^SELFTEST keyboard open$`)}}); err != nil {
		return err
	}
	if err := runText(ctx, cdp, lines); err != nil {
		return err
	}
	// Pressing it again closes it (the input field loses focus)
	if err := tapElement(ctx, cdp, "kbd-toggle"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[keyboard] pressing it again closed the keyboard", regexp.MustCompile(`^SELFTEST keyboard closed$`)}}); err != nil {
		return err
	}
	if active, err := evaluate(ctx, cdp, `document.activeElement && document.activeElement.id`); err != nil {
		return err
	} else if active == "sink" {
		return errors.New("the input field still has the focus after closing the keyboard")
	}
	time.Sleep(400 * time.Millisecond) // the corner display is updated every 100 ms
	sent, err := evaluate(ctx, cdp, `document.getElementById('st-sent').textContent + ' / keys: ' + document.getElementById('st-kbd').textContent`)
	if err != nil {
		return err
	}
	fmt.Println("  corner display:", sent)
	if !strings.Contains(sent, fmt.Sprintf("input %d ", expectedInputs)) {
		return fmt.Errorf("the input send count is not %d (sent twice or lost): %s", expectedInputs, sent)
	}
	fmt.Printf("  ✔ [text] the input send count is %d (nothing sent twice)\n", expectedInputs)
	// M-15 C (2026-12-22): the Keys row shows the last three keyboard events, oldest first
	keys, err := evaluate(ctx, cdp, `document.getElementById('st-kbd').textContent`)
	if err != nil {
		return err
	}
	if parts := strings.Split(keys, " → "); len(parts) != 3 || slices.Contains(parts, "") {
		return fmt.Errorf("[Keys] the row does not show the last three keyboard events: %q", keys)
	}
	fmt.Printf("  ✔ [Keys] the row shows the last three keyboard events: %s\n", keys)
	// After checking the send count, check the key-input field, page visibility, finger tracking and reconnecting
	// (not included in the send count)
	if err := runKeyField(ctx, cdp, lines); err != nil {
		return err
	}
	// The checks from here on are for the full keyboard; runMacKeys goes back to the default
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestKeysDefault('full')`); err != nil {
		return err
	}
	if bigKeysOnly {
		return runBigKeys(ctx, cdp, lines)
	}
	if fault == "" {
		if err := runPageFit(ctx, cdp, lines); err != nil {
			return err
		}
		if err := runKeyrow(ctx, cdp, lines); err != nil {
			return err
		}
		if err := runNotebook(ctx, cdp, lines); err != nil {
			return err
		}
		if err := runGestureSave(ctx, cdp, lines); err != nil {
			return err
		}
	}
	if err := runLifecycle(ctx, cdp, lines); err != nil {
		return err
	}
	if fault != "" {
		return nil
	}
	if err := runGestureUse(ctx, cdp, lines); err != nil {
		return err
	}
	if err := runButtons(ctx, cdp, lines); err != nil {
		return err
	}
	return runHud(ctx, cdp, lines, url)
}

// setDetails sets the HUD details to open (if different, taps the "Details" button and checks that it was saved).
func setDetails(ctx context.Context, cdp *client, lines <-chan string, open bool) error {
	hidden, err := evaluate(ctx, cdp, `String(document.getElementById('hud-details').hidden)`)
	if err != nil {
		return err
	}
	want := map[bool]string{true: "open saved=1", false: "closed saved=0"}[open]
	if hidden == fmt.Sprint(!open) {
		fmt.Println("  (the HUD details are already " + map[bool]string{true: "open", false: "closed"}[open] + ")")
		return nil
	}
	if err := tapElement(ctx, cdp, "hud-more"); err != nil {
		return err
	}
	return expect(ctx, lines, []check{{"[HUD] the \"Details\" button: " + want, regexp.MustCompile(`^SELFTEST hud details=` + want + `$`)}})
}

// hudGeomJS returns the HUD placement, and which of the HUD and its controls overlap the video (the area without the
// object-fit margins).
const hudGeomJS = `(() => { const v = document.getElementById('video'), r = v.getBoundingClientRect();
  const s = Math.min(r.width / v.videoWidth, r.height / v.videoHeight), w = v.videoWidth * s, h = v.videoHeight * s;
  const vr = {l: r.left + (r.width - w) / 2, t: r.top + (r.height - h) / 2}; vr.r = vr.l + w; vr.b = vr.t + h;
  const hud = document.getElementById('hud'), hr = hud.getBoundingClientRect();
  const hit = (b) => b.width > 0 && b.height > 0 && b.left < vr.r - 0.5 && b.right > vr.l + 0.5 && b.top < vr.b - 0.5 && b.bottom > vr.t + 0.5;
  const ctrls = [...hud.querySelectorAll('button, input, a, label')].filter((e) => e.getClientRects().length > 0);
  const bar = document.getElementById('hud-bar').getBoundingClientRect();
  return JSON.stringify({layout: hud.dataset.layout, float: hud.classList.contains('details-float'),
    details: !document.getElementById('hud-details').hidden, saved: localStorage.getItem('y2-remote.hud.details'),
    win: [innerWidth, innerHeight], video: [vr.l, vr.t, w, h].map(Math.round), hud: [hr.left, hr.top, hr.width, hr.height].map(Math.round),
    bar: [bar.left, bar.top, bar.width, bar.height].map(Math.round), controls: ctrls.length,
    overlapping: ctrls.filter((e) => hit(e.getBoundingClientRect())).map((e) => e.id || e.tagName.toLowerCase()),
    hudOverlaps: hit(hr), barOverlaps: hit(bar)}); })()`

type hudGeom struct {
	Layout      string    `json:"layout"`
	Float       bool      `json:"float"`
	Details     bool      `json:"details"`
	Saved       string    `json:"saved"`
	Win         []float64 `json:"win"`
	Video       []float64 `json:"video"`
	Hud         []float64 `json:"hud"`
	Bar         []float64 `json:"bar"`
	Controls    int       `json:"controls"`
	Overlapping []string  `json:"overlapping"`
	HudOverlaps bool      `json:"hudOverlaps"`
	BarOverlaps bool      `json:"barOverlaps"`
}

func hudGeometry(ctx context.Context, cdp *client) (hudGeom, error) {
	var g hudGeom
	v, err := evaluate(ctx, cdp, hudGeomJS)
	if err != nil {
		return g, err
	}
	if err := json.Unmarshal([]byte(v), &g); err != nil {
		return g, fmt.Errorf("cannot get the HUD position: %s", v)
	}
	fmt.Printf("  HUD: screen %v, placement %s (details %v, floating %v, saved %q), video %v, HUD %v, bar %v, %d controls, controls overlapping the video %v\n",
		g.Win, g.Layout, g.Details, g.Float, g.Saved, g.Video, g.Hud, g.Bar, g.Controls, g.Overlapping)
	return g, nil
}

// setViewport changes the screen size and waits until the HUD placement becomes want (the SELFTEST hud line).
func setViewport(ctx context.Context, cdp *client, lines <-chan string, w, h int, want string) error {
	if _, err := cdp.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": 3, "mobile": true}); err != nil {
		return err
	}
	return expect(ctx, lines, []check{{fmt.Sprintf("[HUD] at %dx%d the placement became %s", w, h, want),
		regexp.MustCompile(`^SELFTEST hud layout=` + want + ` .*stage=`)}})
}

// runHud checks the HUD placement and opening, closing and saving the details (added 2026-12-15).
//  1. Portrait (390x844): placed in the margin below the video; with the details open or closed, the HUD does not
//     overlap the video
//  2. Saving the details state: reloading with them open starts open; closing them saves 0
//  3. Landscape (844x390): placed in the margin right of the video; the collapsed HUD does not overlap the video.
//     Opening the details overlays them on the video
//  4. When the margin is too small (640x360, 16:9 like the video): the bar is overlaid on the top right of the video.
//     Taps on the bar go to the HUD (not sent to the host); taps elsewhere reach the host
func runHud(ctx context.Context, cdp *client, lines <-chan string, url string) error {
	fmt.Println("--- HUD placement and details")
	// 1. Portrait, details open (they are open from the key-input check)
	if err := setDetails(ctx, cdp, lines, true); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	g, err := hudGeometry(ctx, cdp)
	if err != nil {
		return err
	}
	if g.Layout != "below" || g.Float || g.HudOverlaps {
		return fmt.Errorf("portrait with the details open: the HUD does not fit in the margin below the video: %+v", g)
	}
	fmt.Println("  ✔ [HUD] portrait with the details open: the whole HUD is in the margin below the video and does not overlap it")

	// 2. Saving: reloading starts with the details open
	if _, err := cdp.call(ctx, "Page.reload", nil); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[HUD] after reloading, started with the saved state (open)", regexp.MustCompile(`^SELFTEST hud details=open \(restored\)$`)}}); err != nil {
		return err
	}
	if err := expect(ctx, lines, append(append([]check{}, touchChannels...), touchVideo...)); err != nil {
		return err
	}
	if err := setDetails(ctx, cdp, lines, false); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if g, err = hudGeometry(ctx, cdp); err != nil {
		return err
	}
	if g.Layout != "below" || g.Details || g.Saved != "0" || g.HudOverlaps || len(g.Overlapping) > 0 || g.Bar[3] > 120 {
		return fmt.Errorf("the collapsed HUD in portrait is not as expected: %+v", g)
	}
	fmt.Println("  ✔ [HUD] portrait, collapsed: only the bar (at most 120 px high) is in the margin below the video and does not overlap it")

	// 3. Landscape
	if err := setViewport(ctx, cdp, lines, 844, 390, "side"); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if g, err = hudGeometry(ctx, cdp); err != nil {
		return err
	}
	if g.HudOverlaps || len(g.Overlapping) > 0 {
		return fmt.Errorf("landscape, collapsed: the HUD overlaps the video: %+v", g)
	}
	fmt.Println("  ✔ [HUD] landscape, collapsed: the bar is in the margin right of the video and does not overlap it")
	if err := setDetails(ctx, cdp, lines, true); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if g, err = hudGeometry(ctx, cdp); err != nil {
		return err
	}
	if g.Layout != "side" || !g.Float || !g.Details || g.BarOverlaps {
		return fmt.Errorf("landscape with the details open is not as expected: %+v", g)
	}
	fmt.Println("  ✔ [HUD] opening the details in landscape keeps the bar in the margin and overlays only the details on the video")
	if err := setDetails(ctx, cdp, lines, false); err != nil {
		return err
	}

	// 4. When the margin is too small
	if err := setViewport(ctx, cdp, lines, 640, 360, "overlay"); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if g, err = hudGeometry(ctx, cdp); err != nil {
		return err
	}
	if !g.BarOverlaps || g.Details || g.Bar[2] > 380 || g.Bar[3] > 120 {
		return fmt.Errorf("the bar when the margin is too small is not as expected: %+v", g)
	}
	fmt.Println("  ✔ [HUD] when the margin is too small, the collapsed bar (at most 380 px wide and 120 px high) is overlaid on the video")
	// A tap on a part of the bar without controls (the connection status text) goes to the HUD and is not sent to the host
	pos, err := evaluate(ctx, cdp, `(() => { const r = document.getElementById('st-conn').getBoundingClientRect();
	  return JSON.stringify({x: r.left + 4, y: r.top + r.height / 2}); })()`)
	if err != nil {
		return err
	}
	var p struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(pos), &p); err != nil {
		return fmt.Errorf("cannot get the bar position: %s", pos)
	}
	if err := tapAt(ctx, cdp, p.X, p.Y); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[HUD] a tap on the bar overlaid on the video goes to the HUD and is not sent to the host", reSentInput, 800*time.Millisecond); err != nil {
		return err
	}
	// A tap outside the bar (bottom left of the video) reaches the host
	x, y, err := videoPoint(ctx, cdp, 0.2, 0.8)
	if err != nil {
		return err
	}
	if err := tapAt(ctx, cdp, x, y); err != nil {
		return err
	}
	if err := waitEcho(ctx, lines, "[HUD] a tap on the video outside the bar reaches the host", 0.2, 0.8); err != nil {
		return err
	}

	// Back to portrait
	if err := setViewport(ctx, cdp, lines, 390, 844, "below"); err != nil {
		return err
	}
	if err := runHudFit(ctx, cdp, lines); err != nil {
		return err
	}
	if err := runHudMove(ctx, cdp, lines); err != nil {
		return err
	}
	return runLowLatency(ctx, cdp, lines)
}

// runLowLatency checks that toggling "Low latency" in the details reconnects, changes playout-delay and
// jitterBufferTarget, and is saved on the device (turned off and checked, then back on)
func runLowLatency(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- toggling low-latency playback")
	for _, c := range []struct {
		state, v, playout, jbt string
	}{{"off", "0", "0", "null"}, {"on", "1", "1", "0"}} {
		if _, err := evaluate(ctx, cdp, `document.getElementById('lowlat').click()`); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{
			{"[playback] turning low latency " + c.state + " reconnected", regexp.MustCompile(`^SELFTEST lowlat ` + c.v + `$`)},
			{"[playback] playout-delay and the wait of the new connection are as set (" + c.state + ")", regexp.MustCompile(`^SELFTEST play lowlat=` + c.v + ` playout=` + c.playout + ` jbt=` + c.jbt + `$`)},
			{"[playback] received video on the new connection", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) `)},
		}); err != nil {
			return err
		}
		v, err := evaluate(ctx, cdp, `localStorage.getItem('y2-remote.lowlatency')`)
		if err != nil {
			return err
		}
		if v != c.v {
			return fmt.Errorf("the low-latency setting is not saved on the device (%q)", v)
		}
		fmt.Println("  ✔ [playback] saved the setting on the device (" + c.v + ")")
	}
	return nil
}

// hudBox holds the HUD placement and rectangle (left, top, right, bottom), the saved positions and the alignment of
// #stage.
type hudBox struct {
	Layout    string  `json:"layout"`
	L         float64 `json:"l"`
	T         float64 `json:"t"`
	R         float64 `json:"r"`
	B         float64 `json:"b"`
	W         float64 `json:"w"`
	H         float64 `json:"h"`
	Portrait  string  `json:"portrait"`
	Landscape string  `json:"landscape"`
	Stage     string  `json:"stage"`
	Reset     bool    `json:"resetDisabled"`
	GripX     float64 `json:"gx"`
	GripY     float64 `json:"gy"`
}

func hudBoxNow(ctx context.Context, cdp *client) (hudBox, error) {
	var b hudBox
	v, err := evaluate(ctx, cdp, `(() => { const h = document.getElementById('hud'), r = h.getBoundingClientRect();
	  const g = document.getElementById('hud-grip').getBoundingClientRect(), st = document.getElementById('stage').style;
	  return JSON.stringify({layout: h.dataset.layout, l: r.left, t: r.top, r: r.right, b: r.bottom, w: innerWidth, h: innerHeight,
	    portrait: localStorage.getItem('y2-remote.hud.pos.portrait') || '', landscape: localStorage.getItem('y2-remote.hud.pos.landscape') || '',
	    stage: (st.right || '0') + '/' + (st.bottom || '0'), resetDisabled: document.getElementById('hud-reset').disabled,
	    gx: g.left + g.width / 2, gy: g.top + g.height / 2}); })()`)
	if err != nil {
		return b, err
	}
	if err := json.Unmarshal([]byte(v), &b); err != nil {
		return b, fmt.Errorf("cannot get the HUD position: %s", v)
	}
	fmt.Printf("  HUD: placement %s, rectangle (%.0f,%.0f)-(%.0f,%.0f), screen %.0fx%.0f, saved portrait=%q landscape=%q, video alignment %s\n",
		b.Layout, b.L, b.T, b.R, b.B, b.W, b.H, b.Portrait, b.Landscape, b.Stage)
	return b, nil
}

// dragGrip grabs the HUD grip with a finger, moves it in 10 steps so that the grip's center ends at (x, y), and lifts.
func dragGrip(ctx context.Context, cdp *client, x, y float64) error {
	b, err := hudBoxNow(ctx, cdp)
	if err != nil {
		return err
	}
	if err := touchEvent(ctx, cdp, "touchStart", [2]float64{b.GripX, b.GripY}); err != nil {
		return err
	}
	for i := 1; i <= 10; i++ {
		time.Sleep(20 * time.Millisecond)
		f := float64(i) / 10
		if err := touchEvent(ctx, cdp, "touchMove", [2]float64{b.GripX + (x-b.GripX)*f, b.GripY + (y-b.GripY)*f}); err != nil {
			return err
		}
	}
	time.Sleep(50 * time.Millisecond)
	if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	return nil
}

func near(a, b float64) bool { return math.Abs(a-b) <= 1.5 }

// runHudMove checks moving the HUD with its grip (added 2026-12-15). Starts from the automatic placement in portrait
// (390x844).
//  1. Dragging the grip moves the HUD with the finger (overlaid on the video) and sends no input to the host
//     meanwhile. The position is saved for portrait
//  2. Taps on the HUD overlaid on the video (except the grip) go to the HUD
//  3. Moving it near an edge (10 px) snaps it to the edge; moving it off screen does not push it outside
//  4. Reloading starts at the saved position, and it does not stick out when the screen gets smaller
//  5. The landscape position is saved separately from portrait; going back to portrait restores the portrait position
//  6. "Reset HUD position" removes both saved positions and returns to the automatic placement (below the video)
func runHudMove(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- moving the HUD (grip)")
	b0, err := hudBoxNow(ctx, cdp)
	if err != nil {
		return err
	}
	if b0.Layout != "below" || b0.Portrait != "" || !b0.Reset {
		return fmt.Errorf("precondition: should be the automatic placement with no saved position: %+v", b0)
	}
	// 0. Only tapping the grip (without moving) keeps the automatic placement and sends nothing to the host
	if err := tapAt(ctx, cdp, b0.GripX, b0.GripY); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[HUD move] only tapping the grip sends nothing to the host", reSentInput, 600*time.Millisecond); err != nil {
		return err
	}
	if b, err := hudBoxNow(ctx, cdp); err != nil {
		return err
	} else if b.Layout != "below" || b.Portrait != "" {
		return fmt.Errorf("only tapping the grip left the automatic placement: %+v", b)
	}
	fmt.Println("  ✔ [HUD move] only tapping the grip keeps the automatic placement")
	// 1. Move the grip's center to (60, 300) (the HUD is about 250 px wide, so it does not reach the right edge). The
	//    HUD's top left moves keeping its offset from the grip
	offX, offY := b0.GripX-b0.L, b0.GripY-b0.T
	if err := dragGrip(ctx, cdp, 60, 300); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[HUD move] no input is sent to the host while dragging the grip", reSentInput, 800*time.Millisecond); err != nil {
		return err
	}
	b, err := hudBoxNow(ctx, cdp)
	if err != nil {
		return err
	}
	if b.Layout != "free" || !near(b.L, 60-offX) || !near(b.T, 300-offY) || b.Portrait == "" || b.Stage != "0/0" || b.Reset {
		return fmt.Errorf("the HUD after dragging the grip is not as expected (top left should be %.0f,%.0f): %+v", 60-offX, 300-offY, b)
	}
	fmt.Println("  ✔ [HUD move] dragging the grip moves the HUD with the finger, saved as the portrait position (the video uses the whole screen)")
	// 2. A tap on the HUD overlaid on the video, except the grip (the connection status text)
	if err := tapElement(ctx, cdp, "st-conn"); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[HUD move] a tap on the HUD overlaid on the video goes to the HUD and is not sent to the host", reSentInput, 800*time.Millisecond); err != nil {
		return err
	}
	// 3. Near the left edge (the HUD's left at 10 px) -> snaps to the left edge
	if err := dragGrip(ctx, cdp, 10+offX, 400+offY); err != nil {
		return err
	}
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.L != 0 || !near(b.T, 400) {
		return fmt.Errorf("moving it near the edge does not snap it to the edge: %+v", b)
	}
	fmt.Println("  ✔ [HUD move] moving it within 10 px of an edge snaps it to the edge")
	// Off screen (far beyond the bottom right) -> fits in the bottom right corner
	if err := dragGrip(ctx, cdp, 2000, 3000); err != nil {
		return err
	}
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if !near(b.R, b.W) || !near(b.B, b.H) || b.L < 0 || b.T < 0 {
		return fmt.Errorf("moving it off screen pushed the HUD outside: %+v", b)
	}
	fmt.Println("  ✔ [HUD move] moving it off screen keeps the HUD on screen (in the bottom right corner)")
	corner := b
	// 4. Reload -> starts at the saved position
	if _, err := cdp.call(ctx, "Page.reload", nil); err != nil {
		return err
	}
	if err := expect(ctx, lines, append([]check{{"[HUD move] after reloading, started at the saved position (layout=free)", regexp.MustCompile(`^SELFTEST hud layout=free `)}},
		append(append([]check{}, touchChannels...), touchVideo...)...)); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.Layout != "free" || !near(b.L, corner.L) || !near(b.T, corner.T) {
		return fmt.Errorf("the position after reloading differs from the saved position: %+v (before %+v)", b, corner)
	}
	fmt.Println("  ✔ [HUD move] after reloading, it is at the same position (bottom right corner)")
	if err := setViewport(ctx, cdp, lines, 390, 600, "free"); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if !near(b.R, 390) || !near(b.B, 600) {
		return fmt.Errorf("after the screen got smaller, the HUD sticks out or left the corner: %+v", b)
	}
	fmt.Println("  ✔ [HUD move] when the screen got smaller, it was moved so that it does not stick out (bottom right corner)")
	// 5. Landscape: nothing saved, so the automatic placement (right margin). Moving it saves it for landscape
	if err := setViewport(ctx, cdp, lines, 844, 390, "side"); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if err := dragGrip(ctx, cdp, 300, 100); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[HUD move] no input is sent to the host while dragging in landscape either", reSentInput, 800*time.Millisecond); err != nil {
		return err
	}
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.Layout != "free" || b.Landscape == "" || b.Landscape == b.Portrait || b.R > b.W+0.5 || b.B > b.H+0.5 {
		return fmt.Errorf("moving in landscape is not as expected: %+v", b)
	}
	fmt.Println("  ✔ [HUD move] the landscape position is saved separately from portrait")
	if err := setViewport(ctx, cdp, lines, 390, 844, "free"); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if !near(b.R, 390) || !near(b.B, 844) {
		return fmt.Errorf("after going back to portrait, it did not return to the portrait position (bottom right corner): %+v", b)
	}
	fmt.Println("  ✔ [HUD move] going back to portrait returns it to the saved portrait position")
	// Opening the details makes the HUD bigger but it does not stick out
	if err := setDetails(ctx, cdp, lines, true); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.T < 0 || b.B > b.H+0.5 || b.R > b.W+0.5 || b.Reset {
		return fmt.Errorf("after opening the details, the HUD sticks out: %+v", b)
	}
	fmt.Println("  ✔ [HUD move] opening the details makes the HUD bigger but it stays on screen")
	// 6. Back to automatic ("Reset HUD position" is in the Settings tab)
	if err := openHudTab(ctx, cdp, "settings"); err != nil {
		return err
	}
	if err := tapElement(ctx, cdp, "hud-reset"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[HUD move] \"Reset HUD position\" removed the saved portrait and landscape positions", regexp.MustCompile(`^SELFTEST hud pos reset portrait=ok landscape=ok$`)},
	}); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.Layout != "below" || b.Portrait != "" || b.Landscape != "" || !b.Reset {
		return fmt.Errorf("the state after resetting to automatic is not as expected: %+v", b)
	}
	fmt.Println("  ✔ [HUD move] back to the automatic placement (below the video)")
	return setDetails(ctx, cdp, lines, false)
}

// tapElement taps the center of an element with touch.
func tapElement(ctx context.Context, cdp *client, id string) error {
	js := fmt.Sprintf(`(() => { const r = document.getElementById(%q).getBoundingClientRect();
	  return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2}); })()`, id)
	v, err := evaluate(ctx, cdp, js)
	if err != nil {
		return err
	}
	var p struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return fmt.Errorf("cannot get the position of %s: %s", id, v)
	}
	return tapAt(ctx, cdp, p.X, p.Y)
}

// doubleTap taps at a and then at b, 60 ms down and 60 ms up, without waiting for the page in between: it takes two taps
// for one double tap only when they come within 300 ms (touch.js DOUBLE_TAP_MS, softkeys.js DOUBLE_MS).
func doubleTap(ctx context.Context, cdp *client, a, b [2]float64) error {
	var waits []func() (json.RawMessage, error)
	for _, p := range [][2]float64{a, b} {
		for _, ev := range []map[string]any{
			{"type": "touchStart", "touchPoints": touchPoints(p)}, {"type": "touchEnd", "touchPoints": touchPoints()},
		} {
			wait, err := cdp.send(ctx, "Input.dispatchTouchEvent", ev)
			if err != nil {
				return err
			}
			waits = append(waits, wait)
			time.Sleep(60 * time.Millisecond)
		}
	}
	for _, wait := range waits {
		if _, err := wait(); err != nil {
			return err
		}
	}
	return nil
}

func tapAt(ctx context.Context, cdp *client, x, y float64) error {
	pt := []map[string]any{{"x": x, "y": y, "radiusX": 5, "radiusY": 5, "force": 1, "id": 1}}
	start := time.Now()
	// The finger is lifted without waiting for the page to handle the touch: on a busy machine that can take longer than
	// a key's repeat or a long press, and the tap would be none
	down, err := cdp.send(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchStart", "touchPoints": pt})
	if err != nil {
		return err
	}
	time.Sleep(80 * time.Millisecond)
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchEnd", "touchPoints": []any{}}); err != nil {
		return err
	}
	if _, err := down(); err != nil {
		return err
	}
	if took := time.Since(start); took > 350*time.Millisecond { // explains a check that fails next
		fmt.Printf("  (the page took %v to handle this tap)\n", took.Round(time.Millisecond))
	}
	time.Sleep(150 * time.Millisecond)
	return nil
}

// videoPoint returns the screen position of the normalized video coordinates (nx, ny) (excluding the
// object-fit: contain margins).
func videoPoint(ctx context.Context, cdp *client, nx, ny float64) (float64, float64, error) {
	js := fmt.Sprintf(`(() => { const v = document.getElementById('video'); const r = v.getBoundingClientRect();
	  const s = Math.min(r.width / v.videoWidth, r.height / v.videoHeight), w = v.videoWidth * s, h = v.videoHeight * s;
	  return JSON.stringify({x: r.left + (r.width - w) / 2 + w * %[1]v, y: r.top + (r.height - h) / 2 + h * %[2]v}); })()`, nx, ny)
	v, err := evaluate(ctx, cdp, js)
	if err != nil {
		return 0, 0, err
	}
	var p struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return 0, 0, fmt.Errorf("cannot get the video position: %s", v)
	}
	return p.X, p.Y, nil
}

// setVisibility reproduces the page being hidden or shown again with a synthetic event
// (headless Chrome cannot produce a visibilitychange from switching apps).
func setVisibility(ctx context.Context, cdp *client, state string) error {
	_, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => {
	  Object.defineProperty(document, 'visibilityState', {configurable: true, get: () => %[1]q});
	  Object.defineProperty(document, 'hidden', {configurable: true, get: () => %[1]q === 'hidden'});
	  document.dispatchEvent(new Event('visibilitychange'));
	  return 'ok'; })()`, state))
	return err
}

// runLifecycle reproduces and checks what can happen when switching apps on an iPhone.
//  1. With a lost pointerup (a tracked finger left behind), the next tap works
//  2. When the page is hidden with a finger down, the press is released (release_all); when shown again, the video
//     plays again and a new picture is requested
//  3. The "Reconnect" button reconnects without reloading the page, and taps after it arrive
//  4. The key-input field has the attributes of a password field that exclude it from conversion learning,
//     autocorrection and auto-capitalization
func runLifecycle(ctx context.Context, cdp *client, lines <-chan string) error {
	// 1. Create a finger whose pointerup was lost (pointerId 99) with synthetic events, then make a real tap
	x, y, err := videoPoint(ctx, cdp, 0.2, 0.2)
	if err != nil {
		return err
	}
	// Touch sends the press when the finger moves (drag), so move it 40 px with a synthetic pointermove
	if _, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const v = document.getElementById('video');
	  const o = {pointerId: 99, pointerType: 'touch', isPrimary: true, bubbles: true, cancelable: true};
	  v.dispatchEvent(new PointerEvent('pointerdown', {...o, clientX: %[1]v, clientY: %[2]v}));
	  v.dispatchEvent(new PointerEvent('pointermove', {...o, clientX: %[1]v, clientY: %[2]v + 40}));
	  return 'ok'; })()`, x, y)); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[finger] the press of the lost finger arrived (precondition)", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.200 buttons=\[left\]`)}}); err != nil {
		return err
	}
	x, y, err = videoPoint(ctx, cdp, 0.3, 0.3)
	if err != nil {
		return err
	}
	if err := tapAt(ctx, cdp, x, y); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[finger] the next tap reset the tracking of the old finger", regexp.MustCompile(`^SELFTEST pointer reset reason=stale pointer$`)},
		{"[finger] the left button left pressed was released with release_all", regexp.MustCompile(`^SELFTEST echo RELEASE_ALL .*buttons=\[left\]`)},
		{"[finger] the press of the next tap arrived", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.300 y=0\.300 buttons=\[left\]`)},
		{"[finger] the release of the next tap arrived", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.300 y=0\.300 buttons=\[\]`)},
	}); err != nil {
		return err
	}

	// 2. Hidden with a finger down -> shown again
	x, y, err = videoPoint(ctx, cdp, 0.4, 0.4)
	if err != nil {
		return err
	}
	pt := []map[string]any{{"x": x, "y": y, "radiusX": 5, "radiusY": 5, "force": 1, "id": 1}}
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchStart", "touchPoints": pt}); err != nil {
		return err
	}
	// Move the finger to make it a drag (the press is sent)
	pt2 := []map[string]any{{"x": x, "y": y + 40, "radiusX": 5, "radiusY": 5, "force": 1, "id": 1}}
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchMove", "touchPoints": pt2}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[visibility] the press of the finger arrived (precondition)", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.400 y=0\.400 buttons=\[left\]`)}}); err != nil {
		return err
	}
	if err := setVisibility(ctx, cdp, "hidden"); err != nil {
		return err
	}
	// Reproduce Safari stopping the video while the page is hidden
	if _, err := evaluate(ctx, cdp, `document.getElementById('video').pause()`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[visibility] being hidden reset the finger tracking", regexp.MustCompile(`^SELFTEST pointer reset reason=visibilitychange hidden$`)},
		{"[visibility] being hidden released the pressed left button with release_all", regexp.MustCompile(`^SELFTEST echo RELEASE_ALL .*buttons=\[left\]`)},
		{"[reason] reported being hidden (page_hidden)", regexp.MustCompile(`^SELFTEST client_event page_hidden$`)},
	}); err != nil {
		return err
	}
	// The finger was lifted while hidden (that pointerup belongs to an untracked finger, so nothing is sent)
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchEnd", "touchPoints": []any{}}); err != nil {
		return err
	}
	if err := setVisibility(ctx, cdp, "visible"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[visibility] being shown again reset the finger tracking", regexp.MustCompile(`^SELFTEST pointer reset reason=visibilitychange visible$`)},
		{"[visibility] being shown again requested a new picture (keyframe)", regexp.MustCompile(`^SELFTEST keyframe_request reason=visibilitychange visible$`)},
		{"[reason] reported being shown again (page_visible)", regexp.MustCompile(`^SELFTEST client_event page_visible$`)},
	}); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if paused, err := evaluate(ctx, cdp, `document.getElementById('video').paused`); err != nil {
		return err
	} else if paused != "false" {
		return errors.New("the video is still paused after the page was shown again")
	}
	fmt.Println("  ✔ [visibility] played the paused video again")

	// 3. Reconnect
	// Right after a drag (finger moved and lifted), headless Chrome sometimes does not fire click for the next tap
	// (it does after a pause; presumably treated as a tap that stops inertial scrolling). The real device check is
	// done on an iPhone
	time.Sleep(3 * time.Second)
	// "Reconnect" is in the Status tab of the HUD panel
	if err := openHudTab(ctx, cdp, "status"); err != nil {
		return err
	}
	// The web version (2026-12-22): the page shows the version it was loaded with. On this reconnect the server is
	// taken to report another one (the web files were updated while the page stayed open): a notice asks for a reload
	loaded, err := evaluate(ctx, cdp, `window.__y2SelftestWebVersion('0badf00d')`)
	if err != nil {
		return err
	}
	shown, err := evaluate(ctx, cdp, `document.getElementById('st-web').textContent`)
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(loaded) || shown != loaded {
		return fmt.Errorf("[web version] the page was loaded with %q and shows %q", loaded, shown)
	}
	fmt.Printf("  ✔ [web version] the Status tab shows the version the page was loaded with (%s)\n", loaded)
	if err := tapElement(ctx, cdp, "reconnect"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[reconnect] pressed the button", regexp.MustCompile(`^SELFTEST reconnect$`)}}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[reason] reported the disconnect reason (close_reconnect)", regexp.MustCompile(`^SELFTEST client_event close_reconnect$`)},
	}); err != nil {
		return err
	}
	// Rarely (seen once in CI), the ICE checks of the connection made right after closing the previous one never
	// succeed and the connection fails after about 30 seconds; the client then retries by itself (connect_retry)
	// and connects at once. That recovery is accepted here, but reported, so the reconnect is still checked
	got, err := expectLines(ctx, lines, []check{
		{"[reason] reported why it connected (connect_reconnect, or connect_retry after a failed attempt)",
			regexp.MustCompile(`^SELFTEST client_event connect_(reconnect|retry)$`)},
		{"[reconnect] the input channel opened again", regexp.MustCompile(`^SELFTEST channel open input`)},
		{"[reconnect] WebRTC connected again", regexp.MustCompile(`^SELFTEST state=connected`)},
		{"[reconnect] requested a new picture (keyframe)", regexp.MustCompile(`^SELFTEST keyframe_request reason=connected$`)},
		{"[web version] the newer files on the server were noticed on reconnecting", regexp.MustCompile(`^SELFTEST web version changed loaded=` + loaded + ` server=0badf00d$`)},
	})
	if err != nil {
		return err
	}
	if strings.HasSuffix(got[0], "connect_retry") {
		fmt.Println("  ! [reconnect] the first attempt failed and the client's automatic retry connected (connect_retry)")
	}
	note, err := evaluate(ctx, cdp, `(() => { const t = document.getElementById('toast'); return (t.hidden ? '' : t.textContent) + ' | ' + document.getElementById('st-web').textContent; })()`)
	if err != nil {
		return err
	}
	if !strings.Contains(note, "Reload the page") && !strings.Contains(note, "再読み込みして") || !strings.Contains(note, "0badf00d") {
		return fmt.Errorf("[web version] no reload notice or no server version in the Status tab: %q", note)
	}
	fmt.Printf("  ✔ [web version] the notice and the Status tab: %s\n", note)
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestWebVersion('')`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[reconnect] received video", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) `)}}); err != nil {
		return err
	}
	if reloaded, err := evaluate(ctx, cdp, `performance.getEntriesByType('navigation').length + ':' + (window.__y2NoReload === true)`); err != nil {
		return err
	} else if reloaded != "1:true" {
		return fmt.Errorf("reconnecting reloaded the page (%s)", reloaded)
	}
	fmt.Println("  ✔ [reconnect] the page was not reloaded")
	x, y, err = videoPoint(ctx, cdp, 0.6, 0.6)
	if err != nil {
		return err
	}
	if err := tapAt(ctx, cdp, x, y); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[reconnect] the press of a tap after reconnecting arrived", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.600 y=0\.600 buttons=\[left\]`)},
		{"[reconnect] the release of a tap after reconnecting arrived", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.600 y=0\.600 buttons=\[\]`)},
	}); err != nil {
		return err
	}

	// 4. Attributes of the key-input field
	attrs, err := evaluate(ctx, cdp, `(() => { const e = document.getElementById('kf-input');
	  return ['type', 'autocomplete', 'autocapitalize', 'autocorrect', 'spellcheck', 'writingsuggestions'].map((a) => a + '=' + e.getAttribute(a)).join(' '); })()`)
	if err != nil {
		return err
	}
	if attrs != "type=password autocomplete=off autocapitalize=off autocorrect=off spellcheck=false writingsuggestions=false" {
		return fmt.Errorf("the attributes of the key-input field are not as expected: %s", attrs)
	}
	fmt.Println("  ✔ [keys] field attributes:", attrs)
	return runGestures(ctx, cdp, lines)
}

// touchPoints builds CDP touchPoints (ids from 1).
func touchPoints(pts ...[2]float64) []map[string]any {
	tp := []map[string]any{}
	for i, p := range pts {
		tp = append(tp, map[string]any{"x": p[0], "y": p[1], "radiusX": 5, "radiusY": 5, "force": 1, "id": i + 1})
	}
	return tp
}

func touchEvent(ctx context.Context, cdp *client, typ string, pts ...[2]float64) error {
	_, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": typ, "touchPoints": touchPoints(pts...)})
	return err
}

// gesture puts fingers at pts, moves each finger by (ddx, ddy) in steps steps, and lifts them (spread is the final
// factor of the spread from the center).
func gesture(ctx context.Context, cdp *client, pts [][2]float64, ddx, ddy, spread float64, steps int) error {
	if err := touchEvent(ctx, cdp, "touchStart", pts...); err != nil {
		return err
	}
	var cx, cy float64
	for _, p := range pts {
		cx += p[0] / float64(len(pts))
		cy += p[1] / float64(len(pts))
	}
	for i := 1; i <= steps; i++ {
		f := float64(i) / float64(steps)
		k := 1 + (spread-1)*f
		cur := make([][2]float64, len(pts))
		for j, p := range pts {
			cur[j] = [2]float64{cx + (p[0]-cx)*k + ddx*f, cy + (p[1]-cy)*k + ddy*f}
		}
		time.Sleep(20 * time.Millisecond)
		if err := touchEvent(ctx, cdp, "touchMove", cur...); err != nil {
			return err
		}
	}
	time.Sleep(50 * time.Millisecond)
	if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	return nil
}

// expectCount waits until a line matching re has appeared n times.
func expectCount(ctx context.Context, lines <-chan string, name string, re *regexp.Regexp, n int) error {
	got := 0
	for got < n {
		select {
		case <-ctx.Done():
			return fmt.Errorf("not confirmed in time: %s (%d/%d times)", name, got, n)
		case l := <-lines:
			fmt.Println(l)
			if re.MatchString(l) {
				got++
			}
		}
	}
	fmt.Printf("  ✔ %s\n", name)
	return nil
}

// expectNone checks that no line matching re appears during d.
func expectNone(ctx context.Context, lines <-chan string, name string, re *regexp.Regexp, d time.Duration) error {
	end := time.After(d)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-end:
			fmt.Printf("  ✔ %s\n", name)
			return nil
		case l := <-lines:
			fmt.Println(l)
			if re.MatchString(l) {
				return fmt.Errorf("%s was expected, but something was sent: %s", name, l)
			}
		}
	}
}

var (
	reSentInput = regexp.MustCompile(`^SELFTEST sent input `)
	reZoom      = regexp.MustCompile(`^SELFTEST zoom s=([0-9.]+) tx=(-?[0-9.]+) ty=(-?[0-9.]+)$`)
	reEchoBtn   = regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=([0-9.]+) y=([0-9.]+) buttons=\[left\]`)
)

// waitZoom waits for zoom state lines (SELFTEST zoom) and returns the last values (waits a little and updates them
// if more lines follow).
func waitZoom(ctx context.Context, lines <-chan string) (s, tx, ty float64, err error) {
	got := false
	for {
		var timeout <-chan time.Time
		if got {
			timeout = time.After(300 * time.Millisecond)
		}
		select {
		case <-ctx.Done():
			return 0, 0, 0, errors.New("the zoom state did not arrive")
		case <-timeout:
			return s, tx, ty, nil
		case l := <-lines:
			fmt.Println(l)
			if reSentInput.MatchString(l) {
				return 0, 0, 0, fmt.Errorf("something was sent to the host while zooming or panning: %s", l)
			}
			if m := reZoom.FindStringSubmatch(l); m != nil {
				s, _ = strconv.ParseFloat(m[1], 64)
				tx, _ = strconv.ParseFloat(m[2], 64)
				ty, _ = strconv.ParseFloat(m[3], 64)
				got = true
			}
		}
	}
}

// runGestures checks the various touch gestures (added 2026-12-15). The mock reports natural=true in scroll_pref.
func runGestures(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("  --- touch gestures")
	if g, err := evaluate(ctx, cdp, `(() => { const h = document.getElementById('hud').getBoundingClientRect(), v = document.getElementById('video'), r = v.getBoundingClientRect();
	  const s = Math.min(r.width / v.videoWidth, r.height / v.videoHeight);
	  return 'HUD ' + [h.left, h.top, h.right, h.bottom].map(Math.round) + ' video ' + [r.left + (r.width - v.videoWidth * s) / 2, r.top + (r.height - v.videoHeight * s) / 2, v.videoWidth * s, v.videoHeight * s].map(Math.round); })()`); err == nil {
		fmt.Println("  layout (left, top, right, bottom / video left, top, width, height):", g)
	}
	pt := func(nx, ny float64) [2]float64 {
		x, y, err := videoPoint(ctx, cdp, nx, ny)
		if err != nil {
			return [2]float64{-1, -1}
		}
		return [2]float64{x, y}
	}

	// Fingers are placed on the left and lower parts of the video, away from the HUD controls (top right)
	// Double tap: two left button presses at the same position
	p := pt(0.25, 0.5)
	if err := doubleTap(ctx, cdp, p, [2]float64{p[0] + 6, p[1] + 4}); err != nil { // sent at the first position even if slightly off
		return err
	}
	if err := expectCount(ctx, lines, "[gesture] double tap: two left clicks arrived at the same position (the first one)",
		regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.250 y=0\.500 buttons=\[left\]`), 2); err != nil {
		return err
	}

	// Long press: right click
	p = pt(0.2, 0.8)
	if err := touchEvent(ctx, cdp, "touchStart", p); err != nil {
		return err
	}
	time.Sleep(700 * time.Millisecond)
	if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[gesture] long press: the right button press arrived", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.800 buttons=\[right\]`)},
		{"[gesture] long press: the right button release arrived", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.800 buttons=\[\]`)},
	}); err != nil {
		return err
	}

	// A drag on a busy page that hears of the move only after the timer of the long press: a drag, no right click. (Events of
	// the page's own, as it cannot be told from outside in which order the page gets them)
	p = pt(0.2, 0.3)
	q := pt(0.2, 0.4)
	if _, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const v = document.getElementById('video');
	  const say = (t, x, y) => v.dispatchEvent(new PointerEvent(t, { pointerType: 'touch', pointerId: 77, isPrimary: true, bubbles: true, cancelable: true, clientX: x, clientY: y }));
	  const t0 = performance.now();
	  say('pointerdown', %[1]v, %[2]v);
	  setTimeout(() => {
	    while (performance.now() < t0 + 600) { /* busy */ }
	    setTimeout(() => { say('pointermove', %[3]v, %[4]v); setTimeout(() => say('pointerup', %[3]v, %[4]v), 50); }, 30);
	  }, 100);
	  return 'ok'; })()`, p[0], p[1], q[0], q[1])); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[gesture] a drag on a busy page: the left button was pressed where the finger touched", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.300 buttons=\[left\]`)},
		{"[gesture] a drag on a busy page: and let go where it lifted", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.400 buttons=\[\]`)},
	}); err != nil {
		return err
	}

	// Two-finger tap: right click at the fingers' center
	if err := gesture(ctx, cdp, [][2]float64{pt(0.15, 0.4), pt(0.35, 0.4)}, 0, 0, 1, 1); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[gesture] two-finger tap: a right click arrived at the center", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.250 y=0\.400 buttons=\[right\]`)},
	}); err != nil {
		return err
	}

	// Three-finger tap: middle click
	if err := gesture(ctx, cdp, [][2]float64{pt(0.1, 0.7), pt(0.3, 0.7), pt(0.2, 0.7)}, 0, 0, 1, 1); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[gesture] three-finger tap: a middle click arrived at the center", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.700 buttons=\[middle\]`)},
	}); err != nil {
		return err
	}

	// Two-finger drag: moving up scrolls down with natural scrolling (natural=true) (wheel dy > 0).
	// Moving left scrolls right (dx > 0)
	a, b := pt(0.15, 0.95), pt(0.35, 0.95)
	if err := gesture(ctx, cdp, [][2]float64{a, b}, 0, -(a[1] - pt(0.15, 0.65)[1]), 1, 12); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[gesture] two fingers up: a downward scroll (dy > 0) arrived", regexp.MustCompile(`^SELFTEST echo WHEEL #\d+ x=0\.250 y=0\.(6[5-9]|[7-9][0-9])[0-9] delta=\(0,[1-9][0-9]*\)`)},
	}); err != nil {
		return err
	}
	if err := gesture(ctx, cdp, [][2]float64{pt(0.4, 0.75), pt(0.4, 0.9)}, -(pt(0.4, 0.75)[0] - pt(0.1, 0.75)[0]), 0, 1, 12); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[gesture] two fingers left: a rightward scroll (dx > 0) arrived", regexp.MustCompile(`^SELFTEST echo WHEEL #\d+ x=0\.[1-4][0-9]{2} y=0\.825 delta=\([1-9][0-9]*,-?[0-9]+\)`)},
	}); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[gesture] no click or drag is sent after scrolling",
		regexp.MustCompile(`^SELFTEST sent input button`), 300*time.Millisecond); err != nil {
		return err
	}

	// Pinch: zoom in (nothing is sent to the host). Remember the video position before zooming, and compare with the
	// coordinates of a tap while zoomed, computed independently
	geo, err := evaluate(ctx, cdp, `(() => { const v = document.getElementById('video'); const r = v.getBoundingClientRect();
	  const s = Math.min(r.width / v.videoWidth, r.height / v.videoHeight), w = v.videoWidth * s, h = v.videoHeight * s;
	  return JSON.stringify({l: r.left, t: r.top, cx: r.left + (r.width - w) / 2, cy: r.top + (r.height - h) / 2, cw: w, ch: h}); })()`)
	if err != nil {
		return err
	}
	var g struct{ L, T, Cx, Cy, Cw, Ch float64 }
	if err := json.Unmarshal([]byte(geo), &g); err != nil {
		return fmt.Errorf("cannot get the video position: %s", geo)
	}
	c := pt(0.25, 0.75)
	if err := gesture(ctx, cdp, [][2]float64{{c[0] - 40, c[1]}, {c[0] + 40, c[1]}}, 0, 0, 2.5, 10); err != nil {
		return err
	}
	zs, ztx, zty, err := waitZoom(ctx, lines)
	if err != nil {
		return err
	}
	if zs < 2 {
		return fmt.Errorf("the pinch did not zoom in (s=%.3f)", zs)
	}
	fmt.Printf("  ✔ [zoom] the pinch zoomed in (s=%.3f tx=%.1f ty=%.1f); nothing sent to the host\n", zs, ztx, zty)
	// A tap while zoomed: screen point S corresponds to the unzoomed element point L = origin + (S - origin - t) / s
	sx, sy := c[0]+30, c[1]-20
	ex := (g.L + (sx-g.L-ztx)/zs - g.Cx) / g.Cw
	ey := (g.T + (sy-g.T-zty)/zs - g.Cy) / g.Ch
	if err := tapAt(ctx, cdp, sx, sy); err != nil {
		return err
	}
	if err := waitEcho(ctx, lines, "[zoom] the coordinates of a tap while zoomed reflect the zoom and the view position", ex, ey); err != nil {
		return err
	}

	// Three-finger drag: pan the view (while zoomed). Nothing is sent to the host
	if err := gesture(ctx, cdp, [][2]float64{{c[0] - 40, c[1]}, {c[0] + 40, c[1]}, {c[0], c[1] + 40}}, 60, 30, 1, 8); err != nil {
		return err
	}
	_, ptx, pty, err := waitZoom(ctx, lines)
	if err != nil {
		return err
	}
	if ptx == ztx && pty == zty {
		return errors.New("the three-finger drag did not move the view")
	}
	fmt.Printf("  ✔ [zoom] the three-finger drag moved the view (tx %.1f->%.1f, ty %.1f->%.1f); nothing sent to the host\n", ztx, ptx, zty, pty)

	// The reset zoom button
	if err := tapElement(ctx, cdp, "zoom-reset"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[zoom] \"Reset zoom\" went back to 1x", regexp.MustCompile(`^SELFTEST zoom s=1\.000 tx=0\.0 ty=0\.0$`)}}); err != nil {
		return err
	}
	if hidden, err := evaluate(ctx, cdp, `document.getElementById('zoom-reset').hidden`); err != nil {
		return err
	} else if hidden != "true" {
		return errors.New("the \"Reset zoom\" button is still shown after resetting the zoom")
	}

	// The number of fingers changes: when a second finger touches during a one-finger drag, the left button is
	// released and nothing is sent afterwards
	d1 := pt(0.3, 0.6)
	if err := touchEvent(ctx, cdp, "touchStart", d1); err != nil {
		return err
	}
	if err := touchEvent(ctx, cdp, "touchMove", [2]float64{d1[0], d1[1] - 30}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[fingers] the press of the one-finger drag arrived (precondition)", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.300 y=0\.600 buttons=\[left\]`)}}); err != nil {
		return err
	}
	if err := touchEvent(ctx, cdp, "touchStart", [2]float64{d1[0], d1[1] - 30}, pt(0.6, 0.9)); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[fingers] the left button was released when the second finger touched", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.300 y=0\.[45][0-9]{2} buttons=\[\]`)}}); err != nil {
		return err
	}
	for i := 1; i <= 6; i++ {
		if err := touchEvent(ctx, cdp, "touchMove", [2]float64{d1[0], d1[1] - 30 - float64(i)*15}, [2]float64{pt(0.6, 0.9)[0], pt(0.6, 0.9)[1] - float64(i)*15}); err != nil {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[fingers] the following two-finger movement sends neither scroll nor click", reSentInput, 400*time.Millisecond); err != nil {
		return err
	}

	// Finally, a normal tap works (no input left pressed)
	p = pt(0.8, 0.8)
	if err := tapAt(ctx, cdp, p[0], p[1]); err != nil {
		return err
	}
	return expect(ctx, lines, []check{
		{"[fingers] the press of the following tap arrived", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.800 y=0\.800 buttons=\[left\]`)},
		{"[fingers] the release of the following tap arrived", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.800 y=0\.800 buttons=\[\]`)},
	})
}

// waitEcho waits for the echo of a left button press and checks that its coordinates match (ex, ey) within 0.003.
func waitEcho(ctx context.Context, lines <-chan string, name string, ex, ey float64) error {
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("not confirmed in time: %s", name)
		case l := <-lines:
			fmt.Println(l)
			m := reEchoBtn.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			x, _ := strconv.ParseFloat(m[1], 64)
			y, _ := strconv.ParseFloat(m[2], 64)
			if math.Abs(x-ex) > 0.003 || math.Abs(y-ey) > 0.003 {
				return fmt.Errorf("%s: arrived at (%.3f, %.3f), expected (%.3f, %.3f)", name, x, y, ex, ey)
			}
			fmt.Printf("  ✔ %s (arrived (%.3f, %.3f), computed (%.3f, %.3f))\n", name, x, y, ex, ey)
			return nil
		}
	}
}

// runText types text, with the focus moved to the input field by the button, along paths close to a software
// keyboard. Latin letters use Input.insertText (insertion without keydown: like the iOS software keyboard, only
// beforeinput/input arrive); Japanese puts composition text with Input.imeSetComposition and commits it with
// Input.insertText. Backspace and Enter are sent as key events with an empty code (like the iOS software keyboard).
func runText(ctx context.Context, cdp *client, lines <-chan string) error {
	active, err := evaluate(ctx, cdp, `document.activeElement && document.activeElement.id`)
	if err != nil {
		return err
	}
	if active != "sink" {
		return fmt.Errorf("the focus did not move to the input field after the \"keyboard\" button (activeElement=%s)", active)
	}
	type step struct {
		method string
		params map[string]any
	}
	key := func(typ, k string, vk int, text string) step {
		p := map[string]any{"type": typ, "key": k, "code": "", "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk}
		if text != "" {
			p["text"] = text
			p["unmodifiedText"] = text
		}
		return step{"Input.dispatchKeyEvent", p}
	}
	steps := []step{
		{"Input.insertText", map[string]any{"text": "abc"}},
		{"Input.imeSetComposition", map[string]any{"text": "にほんご", "selectionStart": 4, "selectionEnd": 4}},
		{"Input.imeSetComposition", map[string]any{"text": "日本語", "selectionStart": 3, "selectionEnd": 3}},
		{"Input.insertText", map[string]any{"text": "日本語"}},
		key("rawKeyDown", "Backspace", 8, ""),
		key("keyUp", "Backspace", 8, ""),
		key("keyDown", "Enter", 13, "\r"),
		key("keyUp", "Enter", 13, ""),
		// A key with code (on a real device on 2026-12-14, the iOS English keyboard set code). Both press and
		// release are sent as KEY and the default text input is suppressed (no double send with TEXT)
		{"Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "z", "code": "KeyZ", "text": "z", "unmodifiedText": "z", "windowsVirtualKeyCode": 90, "nativeVirtualKeyCode": 90}},
		{"Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": "z", "code": "KeyZ", "windowsVirtualKeyCode": 90, "nativeVirtualKeyCode": 90}},
		// The iPhone software keyboard sends "@" as code Digit2 without Shift (seen on a real device 2026-12-19). That
		// position is not "@" on the host's layout, so it is sent as the character (TEXT), and its release is not sent
		{"Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": "@", "code": "Digit2", "text": "@", "unmodifiedText": "@", "windowsVirtualKeyCode": 50, "nativeVirtualKeyCode": 50}},
		{"Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": "@", "code": "Digit2", "windowsVirtualKeyCode": 50, "nativeVirtualKeyCode": 50}},
	}
	for _, st := range steps {
		if _, err := cdp.call(ctx, st.method, st.params); err != nil {
			return fmt.Errorf("%s: %w", st.method, err)
		}
		time.Sleep(60 * time.Millisecond)
	}
	for _, c := range []struct {
		text   string
		before bool
	}{{"かな", true}, {"カナ", false}} {
		if _, err := evaluate(ctx, cdp, safariComposition(c.text, c.before)); err != nil {
			return err
		}
		time.Sleep(60 * time.Millisecond)
	}
	if _, err := evaluate(ctx, cdp, orphanKeyup); err != nil {
		return err
	}
	return expect(ctx, lines, textChecks)
}

// runKeyField types text into the field that sends it as keystrokes and submits it, and checks that it arrives only
// as KEY, that the field is empty after submitting, and that nothing is sent when it contains a character that cannot
// be typed. The text is put in with Input.insertText (like a software keyboard)
func runKeyField(ctx context.Context, cdp *client, lines <-chan string) error {
	// The key-input field is in the Input tab of the HUD panel. Open the panel with the "…" button if closed
	if err := setDetails(ctx, cdp, lines, true); err != nil {
		return err
	}
	if err := selectTab(ctx, cdp, "input"); err != nil {
		return err
	}
	submit := func(text string) error {
		if _, err := evaluate(ctx, cdp, `document.getElementById('kf-input').focus()`); err != nil {
			return err
		}
		if _, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": text}); err != nil {
			return err
		}
		v, err := evaluate(ctx, cdp, `document.getElementById('kf-input').value.length`)
		if err != nil {
			return err
		}
		if v != fmt.Sprint(len([]rune(text))) {
			return fmt.Errorf("the text did not get into the key-input field (length %s)", v)
		}
		_, err = evaluate(ctx, cdp, `document.getElementById('kf').requestSubmit()`)
		return err
	}
	cleared := func() error {
		v, err := evaluate(ctx, cdp, `document.getElementById('kf-input').value`)
		if err != nil {
			return err
		}
		if v != "" {
			return errors.New("the key-input field was not cleared after submitting")
		}
		fmt.Println("  ✔ [keys] the field was cleared after submitting")
		return nil
	}
	allowShiftUp = true
	defer func() { allowShiftUp = false }()
	// Send the text with a character that cannot be typed first (sending a valid input last puts the gateway, for the
	// following TERM check, in the state where it sends release_all after a press)
	if err := submit("xあ"); err != nil {
		return err
	}
	if err := cleared(); err != nil {
		return err
	}
	if err := expect(ctx, lines, keyFieldInvalid); err != nil {
		return err
	}
	if err := submit("aB@:_"); err != nil {
		return err
	}
	if err := cleared(); err != nil {
		return err
	}
	return expect(ctx, lines, keyFieldChecks)
}

func evaluate(ctx context.Context, cdp *client, expr string) (string, error) {
	return evaluateOpts(ctx, cdp, expr, false)
}

// evaluateAwait is evaluate for an expression that returns a Promise (waits for its value).
func evaluateAwait(ctx context.Context, cdp *client, expr string) (string, error) {
	return evaluateOpts(ctx, cdp, expr, true)
}

func evaluateOpts(ctx context.Context, cdp *client, expr string, await bool) (string, error) {
	r, err := cdp.call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": await})
	if err != nil {
		return "", err
	}
	var v struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		ExceptionDetails any `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(r, &v); err != nil {
		return "", err
	}
	if v.ExceptionDetails != nil {
		return "", fmt.Errorf("evaluation failed: %v", v.ExceptionDetails)
	}
	return fmt.Sprint(v.Result.Value), nil
}

// expect reads console lines and waits until all conditions are met.
func expect(ctx context.Context, lines <-chan string, cs []check) error {
	_, err := expectLines(ctx, lines, cs)
	return err
}

// expectLines is expect that also returns the line that met each condition.
func expectLines(ctx context.Context, lines <-chan string, cs []check) ([]string, error) {
	matched := make([]string, len(cs))
	done := make([]bool, len(cs))
	remaining := len(cs)
	for remaining > 0 {
		select {
		case <-ctx.Done():
			var missing []string
			for i, ok := range done {
				if !ok {
					missing = append(missing, cs[i].name)
				}
			}
			return nil, fmt.Errorf("not confirmed in time: %s", strings.Join(missing, "; "))
		case l := <-lines:
			fmt.Println(l)
			if strings.HasPrefix(l, "SELFTEST auth failed") {
				return nil, errors.New(l)
			}
			for _, f := range forbidden {
				if allowShiftUp && strings.Contains(f.name, "ShiftLeft") {
					continue
				}
				if f.re.MatchString(l) {
					return nil, fmt.Errorf("%s: %s", f.name, l)
				}
			}
			for i, ch := range cs {
				if !done[i] && ch.re.MatchString(l) {
					done[i] = true
					remaining--
					matched[i] = l
					fmt.Printf("  ✔ %s\n", ch.name)
				}
			}
		}
	}
	return matched, nil
}

func waitPort(ctx context.Context, path string) (int, error) {
	for {
		if b, err := os.ReadFile(path); err == nil {
			first, _, _ := strings.Cut(string(b), "\n")
			if p, err := strconv.Atoi(strings.TrimSpace(first)); err == nil {
				return p, nil
			}
		}
		select {
		case <-ctx.Done():
			return 0, errors.New("cannot find Chrome's DevTools port")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func pageTarget(ctx context.Context, port int) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d/json/list", port), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var targets []struct {
		Type string `json:"type"`
		WS   string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return "", err
	}
	for _, t := range targets {
		if t.Type == "page" && t.WS != "" {
			return t.WS, nil
		}
	}
	return "", errors.New("no page target")
}

type client struct {
	c       *websocket.Conn
	mu      sync.Mutex
	nextID  int
	pending map[int]chan json.RawMessage
	fingers []func() (json.RawMessage, error) // fingers put down whose answers are not read yet (call)
}

type cdpMsg struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// call sends a command and waits for its result. A finger that goes down is not waited for: a real one does not wait for
// the page either, and on a busy machine three fingers put down "at once" can come more than the 100 ms of a gesture
// apart. The answer is read with the next command of another kind, so that what is asked about the page then includes
// it. Moves are waited for: Chrome makes one of those that the page has not handled yet, and a short slide that comes as
// one move does not move the pointer (its first part only tells that it is a slide).
func (cl *client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	const touch = "Input.dispatchTouchEvent"
	lift := false
	if p, ok := params.(map[string]any); ok && method == touch {
		if p["type"] == "touchStart" {
			wait, err := cl.send(ctx, method, params)
			if err == nil {
				cl.mu.Lock()
				cl.fingers = append(cl.fingers, wait)
				cl.mu.Unlock()
			}
			return nil, err
		}
		lift = true
	}
	if !lift {
		if err := cl.settle(); err != nil {
			return nil, err
		}
	}
	wait, err := cl.send(ctx, method, params)
	if err != nil {
		return nil, err
	}
	if err := cl.settle(); err != nil {
		return nil, err
	}
	return wait()
}

// settle waits until the page has handled the fingers that call did not wait for.
func (cl *client) settle() error {
	cl.mu.Lock()
	waits := cl.fingers
	cl.fingers = nil
	cl.mu.Unlock()
	for _, wait := range waits {
		if _, err := wait(); err != nil {
			return err
		}
	}
	return nil
}

// send sends a command; wait returns its result.
func (cl *client) send(ctx context.Context, method string, params any) (wait func() (json.RawMessage, error), err error) {
	cl.mu.Lock()
	cl.nextID++
	id := cl.nextID
	ch := make(chan json.RawMessage, 1)
	cl.pending[id] = ch
	cl.mu.Unlock()
	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	b, _ := json.Marshal(msg)
	if err := cl.c.Write(ctx, websocket.MessageText, b); err != nil {
		return nil, err
	}
	return func() (json.RawMessage, error) {
		select {
		case r := <-ch:
			var m cdpMsg
			_ = json.Unmarshal(r, &m)
			if m.Error != nil {
				return nil, errors.New(m.Error.Message)
			}
			return m.Result, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, nil
}

// readLoop passes the answers to their callers and the page's console lines to lines. When lines is full it waits, and no
// answer arrives either: the check that runs then ends with "context deadline exceeded" although the page is well. So it
// says when many are waiting.
func (cl *client) readLoop(ctx context.Context, lines chan<- string) {
	many := 256
	for {
		if len(lines) >= many {
			fmt.Printf("  (%d console lines are waiting to be read; room for %d)\n", len(lines), cap(lines))
			many *= 2
		}
		_, b, err := cl.c.Read(ctx)
		if err != nil {
			return
		}
		var m cdpMsg
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		if m.ID != 0 {
			cl.mu.Lock()
			ch := cl.pending[m.ID]
			delete(cl.pending, m.ID)
			cl.mu.Unlock()
			if ch != nil {
				ch <- b
			}
			continue
		}
		switch m.Method {
		case "Runtime.consoleAPICalled":
			var p struct {
				Args []struct {
					Value any `json:"value"`
				} `json:"args"`
			}
			_ = json.Unmarshal(m.Params, &p)
			var parts []string
			for _, a := range p.Args {
				parts = append(parts, fmt.Sprint(a.Value))
			}
			lines <- strings.Join(parts, " ")
		case "Runtime.exceptionThrown":
			lines <- "exception: " + string(m.Params)
		}
	}
}

// genCert creates a self-signed certificate (fullchain.pem) and key (privkey.pem) in dir for the direct TLS check.
// As in the production convention, files are replaced by rename from temporary files in the same directory, key
// first, then certificate (with -stage key / -stage cert, the state in the middle of an update can be created too).
// Prints the SHA-256 of the public key (base64; for Chrome's --ignore-certificate-errors-spki-list and curl's
// --pinnedpubkey) on standard output.
func genCert(args []string) int {
	fs := flag.NewFlagSet("gencert", flag.ExitOnError)
	dir := fs.String("dir", "", "output directory")
	name := fs.String("name", "", "certificate name (wildcards allowed, e.g. *.rd.y2-selftest.test)")
	serial := fs.Int64("serial", 1, "serial number (to tell certificates apart in the update check)")
	stage := fs.String("stage", "", "empty: both key and certificate; key: only the key (creates a new pair and keeps the certificate for -stage cert); cert: only place the remaining certificate")
	_ = fs.Parse(args)
	if *dir == "" || *name == "" {
		fs.Usage()
		return 2
	}
	pending := filepath.Join(*dir, ".pending-cert.pem")
	if *stage == "cert" {
		if err := os.Rename(pending, filepath.Join(*dir, "fullchain.pem")); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	certPEM, keyPEM, spki, err := makeSelfSigned(*name, *serial)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	place := func(path string, data []byte, mode os.FileMode) error {
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, data, mode); err != nil {
			return err
		}
		return os.Rename(tmp, path)
	}
	if err := place(filepath.Join(*dir, "privkey.pem"), keyPEM, 0o640); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	certPath := filepath.Join(*dir, "fullchain.pem")
	if *stage == "key" {
		certPath = pending
	}
	if err := place(certPath, certPEM, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(spki)
	return 0
}

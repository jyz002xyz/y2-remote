package main

// For input injection tests: a dedicated window (Chrome kiosk mode = fullscreen) that records and shows the events it
// receives. Since it is fullscreen, the pointer hits this window wherever it is. Focus and the record are read through
// the DevTools Protocol.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

const testPage = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>y2-remote input test window</title>
<style>
html,body{margin:0;height:100%;background:#102030;color:#eee;font:14px sans-serif;overflow:hidden}
#ta{position:absolute;left:0;top:0;width:60%;height:100%;box-sizing:border-box;font-size:22px;background:#fff;color:#000}
#side{position:absolute;left:60%;top:0;width:40%;height:100%;overflow-y:scroll;box-sizing:border-box;padding:8px}
#log{white-space:pre-wrap;font:12px monospace}
#pad{height:3000px}
h1{font-size:16px;color:#fc6}
</style></head><body>
<textarea id="ta" placeholder="for y2-remote input tests (input goes nowhere but this window)"></textarea>
<div id="side"><h1>y2-remote input test window (closes automatically after the test)</h1><div id="log"></div><div id="pad"></div></div>
<script>
'use strict';
window.__log = [];
const logEl = document.getElementById('log');
function rec(s){ const t=(performance.now()/1000).toFixed(3); window.__log.push(t+' '+s); logEl.textContent = window.__log.slice(-60).join('\n'); }
const nx = (x) => (x / window.innerWidth).toFixed(3), ny = (y) => (y / window.innerHeight).toFixed(3);
for (const t of ['keydown','keyup']) addEventListener(t, (e) => rec(t+' code='+e.code+' key='+JSON.stringify(e.key)+(e.repeat?' repeat':'')+' mods='+(e.shiftKey?'S':'')+(e.ctrlKey?'C':'')+(e.altKey?'A':'')+(e.metaKey?'M':'')), true);
for (const t of ['pointerdown','pointerup']) addEventListener(t, (e) => rec(t+' button='+e.button+' x='+nx(e.clientX)+' y='+ny(e.clientY)), true);
addEventListener('wheel', (e) => rec('wheel dx='+e.deltaX.toFixed(1)+' dy='+e.deltaY.toFixed(1)+' mode='+e.deltaMode), {capture:true, passive:true});
addEventListener('contextmenu', (e) => { e.preventDefault(); rec('contextmenu'); }, true);
addEventListener('auxclick', (e) => { e.preventDefault(); rec('auxclick button='+e.button); }, true);
addEventListener('paste', (e) => rec('paste '+JSON.stringify(e.clipboardData.getData('text/plain'))), true);
addEventListener('compositionend', (e) => rec('compositionend '+JSON.stringify(e.data)), true);
addEventListener('focus', () => rec('window focus'));
addEventListener('blur', () => rec('window blur'));
let lastMove = 0;
addEventListener('pointermove', (e) => { const n=performance.now(); if (n-lastMove>100){ lastMove=n; rec('pointermove x='+nx(e.clientX)+' y='+ny(e.clientY)); } }, true);
rec('ready size='+innerWidth+'x'+innerHeight+' screen='+screen.width+'x'+screen.height+' focus='+document.hasFocus());
</script></body></html>`

// testwinOpen opens the test window and keeps it until SIGTERM. It creates profile/ and test.html in dir.
func testwinOpen(dir, chrome string, waylandIME bool) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	page := filepath.Join(dir, "test.html")
	if err := os.WriteFile(page, []byte(testPage), 0o600); err != nil {
		return err
	}
	profile := filepath.Join(dir, "profile")
	_ = os.RemoveAll(profile)
	args := []string{"--user-data-dir=" + profile, "--remote-debugging-port=0", "--no-first-run",
		"--no-default-browser-check", "--disable-sync", "--password-store=basic", "--ozone-platform=wayland",
		"--kiosk", "file://" + page}
	if waylandIME {
		args = append(args[:len(args)-1], "--enable-wayland-ime", "--wayland-text-input-version=3", args[len(args)-1])
	}
	cmd := exec.Command(chrome, args...)
	// It is started from SSH, so show it on the desktop's Wayland display
	cmd.Env = append(os.Environ(), "WAYLAND_DISPLAY=wayland-0", "XDG_SESSION_TYPE=wayland")
	cmd.Stdout, cmd.Stderr = nil, nil
	if err := cmd.Start(); err != nil {
		return err
	}
	fmt.Println("opened the test window pid", cmd.Process.Pid)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-sig:
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	case err := <-done:
		fmt.Println("the test window was closed", err)
	}
	_ = os.RemoveAll(profile)
	fmt.Println("closed the test window")
	return nil
}

// cdpEval evaluates an expression in the test window's page and returns the result (JSON).
func cdpEval(ctx context.Context, dir, expr string) (json.RawMessage, error) {
	var port int
	for {
		b, err := os.ReadFile(filepath.Join(dir, "profile", "DevToolsActivePort"))
		if err == nil {
			first, _, _ := strings.Cut(string(b), "\n")
			if p, err := strconv.Atoi(strings.TrimSpace(first)); err == nil {
				port = p
				break
			}
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("cannot find the test window's DevTools port")
		case <-time.After(100 * time.Millisecond):
		}
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d/json/list", port), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var targets []struct {
		Type, URL string
		WS        string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return nil, err
	}
	ws := ""
	for _, t := range targets {
		if t.Type == "page" && strings.HasSuffix(t.URL, "/test.html") {
			ws = t.WS
		}
	}
	if ws == "" {
		return nil, errors.New("test page not found")
	}
	c, _, err := websocket.Dial(ctx, ws, nil)
	if err != nil {
		return nil, err
	}
	defer c.CloseNow()
	c.SetReadLimit(16 << 20)
	msg, _ := json.Marshal(map[string]any{"id": 1, "method": "Runtime.evaluate",
		"params": map[string]any{"expression": expr, "returnByValue": true}})
	if err := c.Write(ctx, websocket.MessageText, msg); err != nil {
		return nil, err
	}
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			return nil, err
		}
		var r struct {
			ID     int `json:"id"`
			Result struct {
				Result struct {
					Value json.RawMessage `json:"value"`
				} `json:"result"`
			} `json:"result"`
		}
		if json.Unmarshal(b, &r) == nil && r.ID == 1 {
			return r.Result.Result.Value, nil
		}
	}
}

// focused reports whether the test window has keyboard focus.
func focused(dir string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	v, err := cdpEval(ctx, dir, "document.hasFocus() && document.visibilityState === 'visible'")
	if err != nil {
		return false, err
	}
	return string(v) == "true", nil
}

// testwinLog shows the test window's record and the content of the text field.
func testwinLog(dir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	v, err := cdpEval(ctx, dir, "JSON.stringify({focus: document.hasFocus(), log: window.__log, text: document.getElementById('ta').value})")
	if err != nil {
		return err
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return err
	}
	var r struct {
		Focus bool     `json:"focus"`
		Log   []string `json:"log"`
		Text  string   `json:"text"`
	}
	if err := json.Unmarshal([]byte(s), &r); err != nil {
		return err
	}
	fmt.Printf("focus: %v\nrecord (%d entries):\n", r.Focus, len(r.Log))
	for _, l := range r.Log {
		fmt.Println("  " + l)
	}
	fmt.Printf("text field content: %q\n", r.Text)
	return nil
}

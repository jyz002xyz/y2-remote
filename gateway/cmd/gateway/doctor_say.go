package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/jyz002xyz/y2-remote/gateway/internal/lang"
)

// catalogs maps a language to the translations of what doctor and networks print (messages_ja.go; see internal/lang).
var catalogs = lang.Catalogs{"ja": messagesJA}

// report prints findings, one per line, each followed by what to do about it.
type report struct {
	lang.Printer
	w      io.Writer
	failed bool

	// With json, the findings are collected for flush instead (for the setup guide of y2-remote-settings)
	json  bool
	found []finding
}

// finding is one finding of doctor --json. The texts are in the user's language, for people only.
type finding struct {
	ID    string   `json:"id,omitempty"` // port_in_use
	State string   `json:"state"`        // ok, note, fail
	Text  string   `json:"text"`
	Hints []string `json:"hints,omitempty"`
	Run   []string `json:"run,omitempty"` // commands for the owner to look at and run
}

func newReport(w io.Writer) *report {
	return &report{Printer: lang.Printer{Lang: lang.Env(), Catalogs: catalogs}, w: w}
}

func (r *report) say(state, mark, text string) {
	if r.json {
		r.found = append(r.found, finding{State: state, Text: text})
		return
	}
	fmt.Fprintln(r.w, mark+text)
}

func (r *report) sayOK(key string, args ...any)   { r.say("ok", "[ok]   ", r.Tf(key, args...)) }
func (r *report) sayWarn(key string, args ...any) { r.say("note", "[note] ", r.Tf(key, args...)) }
func (r *report) sayFail(key string, args ...any) {
	r.say("fail", "[NG]   ", r.Tf(key, args...))
	r.failed = true
}

// sayHint adds what to do about the last finding.
func (r *report) sayHint(key string, args ...any) {
	text := r.Tf(key, args...)
	if r.json {
		f := &r.found[len(r.found)-1]
		f.Hints = append(f.Hints, text)
		return
	}
	fmt.Fprintln(r.w, "       "+text)
}

// sayRun adds a command for the last finding.
func (r *report) sayRun(cmd string) {
	if r.json {
		f := &r.found[len(r.found)-1]
		f.Run = append(f.Run, cmd)
		return
	}
	fmt.Fprintln(r.w, "         "+cmd)
}

// mark names the last finding, for programs that treat it in a way of their own.
func (r *report) mark(id string) {
	if r.json {
		r.found[len(r.found)-1].ID = id
	}
}

// flush prints what was collected with json.
func (r *report) flush() {
	if r.json {
		_ = json.NewEncoder(r.w).Encode(map[string]any{"findings": r.found})
	}
}

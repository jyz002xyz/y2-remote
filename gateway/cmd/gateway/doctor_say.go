package main

import (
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
}

func newReport(w io.Writer) *report {
	return &report{Printer: lang.Printer{Lang: lang.Env(), Catalogs: catalogs}, w: w}
}

func (r *report) sayOK(key string, args ...any)   { fmt.Fprintln(r.w, "[ok]   "+r.Tf(key, args...)) }
func (r *report) sayWarn(key string, args ...any) { fmt.Fprintln(r.w, "[note] "+r.Tf(key, args...)) }
func (r *report) sayHint(key string, args ...any) { fmt.Fprintln(r.w, "       "+r.Tf(key, args...)) }
func (r *report) sayFail(key string, args ...any) {
	fmt.Fprintln(r.w, "[NG]   "+r.Tf(key, args...))
	r.failed = true
}

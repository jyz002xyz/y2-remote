package rtc

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
)

// The channel of a terminal on the host (docs/TERMINAL.md). It exists only when the server sets Hooks.OnTerminal;
// otherwise its label is an unknown one. Binary messages are the bytes of the terminal, text messages are JSON about
// it. What they mean is up to the server (server/terminal.go).

// LabelTerminal is the label of the channel. Reliable, ordered.
const LabelTerminal = "terminal"

const (
	maxTermMessage = 16 << 10
	// termQueue is how much input may wait while the program in the terminal does not read it. More ends the terminal:
	// not reading the channel any more would hold up the other channels too
	termQueue = 256 << 10
	// termBuffered is how much output may wait to be sent. Then the program in the terminal waits
	termBuffered = 128 << 10
)

// ErrTermClosed is returned when the channel is closed.
var ErrTermClosed = errors.New("terminal channel closed")

// TermMessage is a message from the client.
type TermMessage struct {
	Data []byte
	Text bool // JSON about the terminal
}

// TermChannel is the terminal's channel of one client.
type TermChannel struct {
	dc   *webrtc.DataChannel
	low  chan struct{}
	done chan struct{}
	once sync.Once

	mu     sync.Mutex
	queue  []TermMessage
	queued int
	more   chan struct{}
}

func newTermChannel(dc *webrtc.DataChannel) *TermChannel {
	t := &TermChannel{dc: dc, low: make(chan struct{}, 1), done: make(chan struct{}), more: make(chan struct{}, 1)}
	if dc != nil {
		dc.SetBufferedAmountLowThreshold(termBuffered / 2)
		dc.OnBufferedAmountLow(func() { wake(t.low) })
		dc.OnClose(t.end)
	}
	return t
}

func wake(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (t *TermChannel) end() { t.once.Do(func() { close(t.done) }) }

func (t *TermChannel) ended() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// Close closes the channel.
func (t *TermChannel) Close() {
	t.end()
	if t.dc != nil {
		_ = t.dc.Close()
	}
}

// Done is closed when nothing goes through the channel any more.
func (t *TermChannel) Done() <-chan struct{} { return t.done }

// push queues a message from the client.
func (t *TermChannel) push(m TermMessage) error {
	if len(m.Data) > maxTermMessage {
		return errors.New("message too large")
	}
	t.mu.Lock()
	// Every message counts for something, so that empty ones cannot pile up either
	n := len(m.Data) + 64
	if t.queued+n > termQueue {
		t.mu.Unlock()
		t.end()
		return errors.New("too much input is waiting; closing the terminal")
	}
	t.queued += n
	t.queue = append(t.queue, m)
	t.mu.Unlock()
	wake(t.more)
	return nil
}

// Next returns the next message from the client, waiting for it.
func (t *TermChannel) Next() (TermMessage, error) {
	for {
		select {
		case <-t.done:
			return TermMessage{}, ErrTermClosed
		default:
		}
		t.mu.Lock()
		if len(t.queue) > 0 {
			m := t.queue[0]
			t.queue = t.queue[1:]
			t.queued -= len(m.Data) + 64
			t.mu.Unlock()
			return m, nil
		}
		t.mu.Unlock()
		select {
		case <-t.done:
		case <-t.more:
		}
	}
}

// Send sends a message to the client, after waiting until less than termBuffered is waiting to be sent.
func (t *TermChannel) Send(m TermMessage) error {
	for {
		select {
		case <-t.done:
			return ErrTermClosed
		default:
		}
		if t.dc.BufferedAmount() < termBuffered {
			break
		}
		select {
		case <-t.done:
		case <-t.low:
		case <-time.After(time.Second): // in case the notice came before it was waited for
		}
	}
	if m.Text {
		return t.dc.SendText(string(m.Data))
	}
	return t.dc.Send(m.Data)
}

// closeTerminal ends the exchange of the terminal, if there is one.
func (p *Peer) closeTerminal() {
	p.mu.Lock()
	t := p.term
	p.mu.Unlock()
	if t != nil {
		t.end()
	}
}

// openTerminal gives the channel to the server.
func (p *Peer) openTerminal(dc *webrtc.DataChannel) {
	t := newTermChannel(dc)
	p.mu.Lock()
	halted := p.halted
	p.term = t
	p.hold.noTerm() // the channel is new
	p.mu.Unlock()
	if halted {
		t.end()
		return
	}
	dc.OnOpen(func() { go p.hooks.OnTerminal(t) })
}

func (p *Peer) handleTerminal(msg webrtc.DataChannelMessage) error {
	var answer struct {
		Type string `json:"type"`
		ID   uint64 `json:"id"`
	}
	resume := msg.IsString && len(msg.Data) <= 100 && json.Unmarshal(msg.Data, &answer) == nil && answer.Type == "resume"
	p.mu.Lock()
	t := p.term
	if resume { // nothing after it is from before the interruption (hold.go)
		resumed, dropped := p.hold.answerTerm(answer.ID)
		p.mu.Unlock()
		if resumed && dropped {
			p.SendControl(map[string]any{"type": "terminal_dropped"})
		}
		return nil
	}
	if !msg.IsString && p.hold.termHeld {
		p.hold.termDropped = true
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	if !msg.IsString { // typing in the terminal is activity
		now := time.Now()
		p.lastInput.Store(&now)
	}
	return t.push(TermMessage{Data: msg.Data, Text: msg.IsString})
}

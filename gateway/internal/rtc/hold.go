package rtc

import (
	"time"

	"github.com/pion/webrtc/v4"
)

// The input channel retransmits until its messages arrive. After an interruption the browser may therefore deliver
// input that was typed or clicked before it noticed that the connection was gone, aimed at a picture that has changed
// since. So the gateway stops passing input on when it notices an interruption, and once the connection is back it
// asks the page to mark, on the input channel itself, where the old input ends: the channel is ordered, so everything
// before the page's answer was sent before the question. No clock is compared.
//
// The gateway asks, not the page: when only one direction was interrupted, only the gateway may have noticed.

// resumeTimeout is how long the page may take to answer. Without an answer the connection is closed; the page then
// connects again, and a new connection never starts with its input held.
const resumeTimeout = 5 * time.Second

// inputHold is the state of one connection. It is held only while the connection is interrupted (WebRTC then either
// comes back or fails) or while a question with a running timer is open, so input cannot stay held for ever.
type inputHold struct {
	supported bool   // the page can answer; the input of a page that cannot is never held
	held      bool   // input is discarded
	asked     bool   // question id is waiting for its answer
	id        uint64 // the last question
	dropped   bool   // input was discarded since it is held. Not how much: that could tell the length of a password

	// The terminal has a channel of its own, on which the page answers the same question too: the order of the messages
	// of two channels is not known
	termHeld, termAsked, termDropped bool
}

// lost notes an interruption. A question that was open is void: input may have piled up again. terminal: there is one.
func (h *inputHold) lost(terminal bool) {
	if h.supported {
		h.held, h.asked = true, false
		h.termHeld, h.termAsked = terminal, false
	}
}

// back notes that the connection works. ask is true if question id has to be sent now.
func (h *inputHold) back() (id uint64, ask bool) {
	if !h.held || h.asked {
		return 0, false
	}
	h.asked, h.termAsked = true, h.termHeld
	h.id++
	return h.id, true
}

// answer notes the page's answer. resumed is true if input passes again, dropped if some was discarded.
func (h *inputHold) answer(id uint64) (resumed, dropped bool) {
	if !h.waiting(id) {
		return false, false
	}
	dropped = h.dropped
	h.held, h.asked, h.dropped = false, false, false
	return true, dropped
}

// waiting reports whether question id is still without an answer.
func (h *inputHold) waiting(id uint64) bool { return h.held && h.asked && h.id == id }

// answerTerm notes the page's answer on the terminal's channel, as answer does.
func (h *inputHold) answerTerm(id uint64) (resumed, dropped bool) {
	if !h.waitingTerm(id) {
		return false, false
	}
	dropped = h.termDropped
	h.noTerm()
	return true, dropped
}

func (h *inputHold) waitingTerm(id uint64) bool { return h.termHeld && h.termAsked && h.id == id }

// noTerm: nothing old can come through the terminal's channel (any more).
func (h *inputHold) noTerm() { h.termHeld, h.termAsked, h.termDropped = false, false, false }

// AllowInputHold tells that the page answers input_hold. Call it before HandleOffer.
func (p *Peer) AllowInputHold() {
	p.mu.Lock()
	p.hold.supported = true
	p.mu.Unlock()
}

// followState holds input or asks for its resumption. Pion calls the handler of every state change in a goroutine of
// its own, so the changes can be seen in another order: an interruption always counts, and whether the connection
// works is read from its current state.
func (p *Peer) followState(s webrtc.PeerConnectionState, now func() webrtc.PeerConnectionState) {
	if s == webrtc.PeerConnectionStateDisconnected {
		p.mu.Lock()
		if p.channels[LabelInput] != nil { // without the channel, nothing can have piled up in it
			p.hold.lost(p.term != nil && !p.term.ended())
		}
		p.mu.Unlock()
	}
	if now() != webrtc.PeerConnectionStateConnected {
		return
	}
	p.mu.Lock()
	id, ask := p.hold.back()
	p.mu.Unlock()
	if !ask {
		return
	}
	// The timer runs whether or not the question could be sent
	time.AfterFunc(p.resumeTimeout, func() { p.resumeExpired(id) })
	p.SendControl(map[string]any{"type": "input_hold", "id": id})
}

func (p *Peer) resumeExpired(id uint64) {
	p.mu.Lock()
	expired := !p.halted && (p.hold.waiting(id) || p.hold.waitingTerm(id) && !p.term.ended())
	p.mu.Unlock()
	if !expired {
		return
	}
	p.log.Warn("the page did not confirm where its old input ends; closing the connection")
	if p.hooks.OnResumeTimeout != nil {
		p.hooks.OnResumeTimeout()
		return
	}
	p.Close()
}

// resume handles the page's answer, which has a sequence number like all input.
func (p *Peer) resume(seq, id uint64) error {
	p.mu.Lock()
	err := p.checkSeqLocked(seq)
	resumed, dropped := false, false
	if err == nil {
		resumed, dropped = p.hold.answer(id)
	}
	p.mu.Unlock()
	if resumed {
		p.log.Info("input resumed after an interruption", "old_input_dropped", dropped)
		if dropped {
			p.SendControl(map[string]any{"type": "input_dropped"})
		}
	}
	return err
}

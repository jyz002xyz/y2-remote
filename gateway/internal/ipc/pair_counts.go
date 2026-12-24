package ipc

import (
	"sync"

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

// pairCounts makes one input_counts reply out of the replies of the two helpers of a Pair. Both take input during a
// connection (which one depends on the desktop), so a request goes to both and the server gets the sum. Each helper
// answers in order, and the server gets one reply per request, also in order.
type pairCounts struct {
	reply func(proto.InputCounts)

	mu         sync.Mutex
	open       []*countRound
	delivering bool
}

type countRound struct {
	waiting [2]bool // replies still to come
	sum     proto.InputCounts
	drop    bool // the server no longer expects it
}

// request sends a request with send (called for each side; an error means the side will not answer). It fails if
// neither side took it.
func (p *pairCounts) request(send func(s side) error) error {
	p.mu.Lock() // so that no reply comes before the round is there
	defer p.mu.Unlock()
	r := &countRound{}
	var first error
	for _, s := range []side{sideUser, sideSecure} {
		if err := send(s); err == nil {
			r.waiting[s] = true
		} else if first == nil {
			first = err
		}
	}
	if !r.waiting[sideUser] && !r.waiting[sideSecure] {
		return first
	}
	p.open = append(p.open, r)
	return nil
}

// answered adds a reply of side s to the oldest request it has not answered.
func (p *pairCounts) answered(s side, c proto.InputCounts) {
	p.mu.Lock()
	for _, r := range p.open {
		if r.waiting[s] {
			r.waiting[s] = false
			r.sum = addCounts(r.sum, c)
			break
		}
	}
	p.finish()
}

// gone: side s disconnected and will not answer.
func (p *pairCounts) gone(s side) {
	p.mu.Lock()
	for _, r := range p.open {
		r.waiting[s] = false
	}
	p.finish()
}

// forget: the server forgot its requests (it was told that the helper is disconnected).
func (p *pairCounts) forget() {
	p.mu.Lock()
	for _, r := range p.open {
		r.drop = true
	}
	p.mu.Unlock()
}

// finish passes on the complete rounds in order. It is called with mu held and releases it: reply runs without it,
// because the server calls request while it holds the lock that reply takes.
func (p *pairCounts) finish() {
	defer p.mu.Unlock()
	if p.delivering {
		return // the other goroutine sees the new state when reply returns
	}
	p.delivering = true
	for len(p.open) > 0 && !p.open[0].waiting[sideUser] && !p.open[0].waiting[sideSecure] {
		r := p.open[0]
		p.open = p.open[1:]
		if !r.drop {
			p.mu.Unlock()
			p.reply(r.sum)
			p.mu.Lock()
		}
	}
	p.delivering = false
}

func addCounts(a, b proto.InputCounts) proto.InputCounts {
	a.Keys += b.Keys
	a.TextIBus += b.TextIBus
	a.TextIBusChars += b.TextIBusChars
	a.TextClipboard += b.TextClipboard
	a.TextClipboardChars += b.TextClipboardChars
	a.SecureInputSends += b.SecureInputSends
	a.TextKeyEvent += b.TextKeyEvent
	a.TextKeyEventChars += b.TextKeyEventChars
	return a
}

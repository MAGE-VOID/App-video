package media

import (
	"sync"

	"github.com/pion/rtp"
)

type RTPRewriter struct {
	mu        sync.Mutex
	step      uint32
	started   bool
	resetNext bool
	srcBase   uint32
	outBase   uint32
	lastTS    uint32
	lastSeq   uint16
}

func NewRTPRewriter(step uint32) *RTPRewriter {
	return &RTPRewriter{step: step, resetNext: true}
}

func (r *RTPRewriter) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resetNext = true
}

func (r *RTPRewriter) Rewrite(packet *rtp.Packet) *rtp.Packet {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := *packet
	out.Payload = append([]byte(nil), packet.Payload...)

	if !r.started {
		r.started = true
		r.resetNext = false
		r.srcBase = packet.Timestamp
		r.outBase = packet.Timestamp
		r.lastSeq = packet.SequenceNumber
	} else {
		r.lastSeq++
	}

	if r.resetNext {
		r.resetNext = false
		r.srcBase = packet.Timestamp
		r.outBase = r.lastTS + r.step
	}

	out.SequenceNumber = r.lastSeq
	out.Timestamp = r.outBase + (packet.Timestamp - r.srcBase)
	r.lastTS = out.Timestamp
	return &out
}

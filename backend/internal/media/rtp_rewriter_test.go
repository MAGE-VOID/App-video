package media

import (
	"testing"

	"github.com/pion/rtp"
)

func TestRTPRewriterKeepsTimestampsMonotonicAfterReset(t *testing.T) {
	rewriter := NewRTPRewriter(3000)

	first := rewriter.Rewrite(&rtp.Packet{Header: rtp.Header{SequenceNumber: 10, Timestamp: 90000}})
	second := rewriter.Rewrite(&rtp.Packet{Header: rtp.Header{SequenceNumber: 11, Timestamp: 93000}})
	rewriter.Reset()
	third := rewriter.Rewrite(&rtp.Packet{Header: rtp.Header{SequenceNumber: 1, Timestamp: 0}})

	if second.Timestamp <= first.Timestamp {
		t.Fatalf("expected second timestamp to advance")
	}
	if third.Timestamp <= second.Timestamp {
		t.Fatalf("expected reset timestamp to stay monotonic: second=%d third=%d", second.Timestamp, third.Timestamp)
	}
	if third.SequenceNumber != second.SequenceNumber+1 {
		t.Fatalf("expected sequence continuity: second=%d third=%d", second.SequenceNumber, third.SequenceNumber)
	}
}

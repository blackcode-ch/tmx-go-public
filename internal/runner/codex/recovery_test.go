package codex

import "testing"

func TestRecoveryRejectsMissingOrDifferentThread(t *testing.T) {
	for _, msg := range []wireMsg{{Error: &wireError{Message: "missing"}}, {Result: []byte(`{"thread":{"id":"different"}}`)}} {
		p := parser{resumeID: "original", requireResume: true, threadReqID: "resume", queued: []string{"pending"}}
		msg.ID = []byte(`"resume"`)
		var o out
		p.response(&o, msg)
		if !o.close || p.ready || len(o.replies) != 0 || len(p.queued) != 1 {
			t.Fatalf("recovery accepted invalid thread: %+v", o)
		}
	}
}

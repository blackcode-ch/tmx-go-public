package uploads

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/config"
)

func TestUploadSessionSurvivesConcurrentRetryAndRestart(t *testing.T) {
	paths := config.Paths{Home: t.TempDir()}
	s := New(paths)
	st, created, err := s.CreateSession("recipient", "sender", "request-abc", "meta.json", "", 6)
	if err != nil || !created || st.ID == "" || st.Offset != 0 || st.Size != 6 {
		t.Fatalf("create: %+v, %v, %v", st, created, err)
	}
	for i := 0; i < 2; i++ {
		replay, created, err := s.CreateSession("recipient", "sender", "request-abc", "meta.json", "", 6)
		if err != nil || created || replay != st {
			t.Fatalf("create replay: %+v, %v, %v", replay, created, err)
		}
	}
	if _, _, err := s.CreateSession("recipient", "sender", "request-abc", "abc", "", 6); !errors.Is(err, ErrSessionConflict) {
		t.Fatalf("conflicting request_id: %v", err)
	}
	if _, err := s.Session("recipient", "other", st.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another sender gained session access: %v", err)
	}
	if _, err := s.FinalizeSession("other", "sender", st.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another recipient gained session access: %v", err)
	}

	type result struct {
		status Session
		err    error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			current, err := s.AppendSession("recipient", "sender", st.ID, 0, []byte("abc"))
			results <- result{current, err}
		}()
	}
	success, conflict := 0, 0
	for range 2 {
		got := <-results
		if got.status.Offset != 3 {
			t.Fatalf("retry reported offset %d", got.status.Offset)
		}
		switch {
		case got.err == nil:
			success++
		case errors.Is(got.err, ErrSessionOffset):
			conflict++
		default:
			t.Fatal(got.err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("successes=%d, conflicts=%d", success, conflict)
	}
	s = New(paths)
	if current, err := s.FinalizeSession("recipient", "sender", st.ID); !errors.Is(err, ErrSessionPending) || current.Offset != 3 {
		t.Fatalf("incomplete after restart: %+v, %v", current, err)
	}
	if current, err := s.AppendSession("recipient", "sender", st.ID, 3, []byte("def")); err != nil || current.Offset != 6 {
		t.Fatalf("resume: %+v, %v", current, err)
	}
	done, err := s.FinalizeSession("recipient", "sender", st.ID)
	if err != nil || done.Attachment == nil || done.Attachment.Name != "attachment-meta.json" || done.Attachment.UploaderID != "sender" {
		t.Fatalf("finalize: %+v, %v", done, err)
	}
	s = New(paths)
	again, err := s.FinalizeSession("recipient", "sender", st.ID)
	if err != nil || again.Attachment == nil || *again.Attachment != *done.Attachment {
		t.Fatalf("finalize replay after restart: %+v, %v", again, err)
	}
	if _, data, err := s.Read(again.Attachment.ID); err != nil || string(data) != "abcdef" {
		t.Fatalf("published bytes: %q, %v", data, err)
	}
	s.expireSessions(context.Background(), time.Now().Add(sessionTTL+time.Minute))
	if _, err := s.Session("recipient", "sender", st.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session still available: %v", err)
	}
	if _, data, err := s.Read(again.Attachment.ID); err != nil || string(data) != "abcdef" {
		t.Fatalf("expiry removed the attachment: %q, %v", data, err)
	}
	if newer, created, err := s.CreateSession("recipient", "sender", "request-abc", "meta.json", "", 6); err != nil || !created || newer.ID == st.ID {
		t.Fatalf("recreated session: %+v, %v, %v", newer, created, err)
	}
}

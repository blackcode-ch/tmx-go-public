package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/blackcode-ch/tmx-go/internal/api/apitest"
	"github.com/blackcode-ch/tmx-go/internal/model"
)

func TestResumableMailAttachmentHTTP(t *testing.T) {
	d := apitest.New(t)
	recipient := mkWorker(t, d)
	owner := client{t: t, base: d.URL, token: d.OwnerToken}
	create := map[string]any{"request_id": "089b237c-167e-4608-af52-935425aa6358", "name": "../sample.txt", "type": "text/plain", "size": 6}
	path := "/api/agents/" + recipient + "/upload-sessions"
	type status struct {
		ID         string `json:"id"`
		Offset     int64  `json:"offset"`
		Size       int64  `json:"size"`
		ExpiresAt  int64  `json:"expires_at"`
		Attachment *upload
	}
	var st status
	if code := owner.do("POST", path, create, &st); code != 201 || st.ID == "" || st.Offset != 0 || st.Size != 6 || st.ExpiresAt <= model.Now() {
		t.Fatalf("create: %d, %+v", code, st)
	}
	var replay status
	if code := owner.do("POST", path, create, &replay); code != 200 || replay.ID != st.ID {
		t.Fatalf("create replay: %d, %+v", code, replay)
	}
	head := client{t: t, base: d.URL, token: d.AgentToken(t, "head")}
	session := path + "/" + st.ID
	if code := head.do("GET", session, nil, nil); code != 404 {
		t.Fatalf("owner session visible to a local agent: %d", code)
	}
	wrongTarget := "/api/agents/" + d.Fleet.HeadID() + "/upload-sessions/" + st.ID
	if code := owner.do("POST", wrongTarget+"/finalize", nil, nil); code != 404 {
		t.Fatalf("session usable against wrong recipient: %d", code)
	}
	chunk := func(offset int64, body []byte) (int, status) {
		t.Helper()
		req, err := http.NewRequest("PATCH", d.URL+session, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+d.OwnerToken)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var got status
		if err := json.NewDecoder(res.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, got
	}
	if code, got := chunk(0, []byte("abc")); code != 200 || got.Offset != 3 {
		t.Fatalf("first chunk: %d, %+v", code, got)
	}
	if code, got := chunk(0, []byte("abc")); code != 409 || got.Offset != 3 || got.ID != st.ID {
		t.Fatalf("lost response replay: %d, %+v", code, got)
	}
	if code, _ := chunk(3, make([]byte, (1<<20)+1)); code != 413 {
		t.Fatalf("oversized chunk: %d", code)
	}
	if code := owner.do("GET", session, nil, &replay); code != 200 || replay.Offset != 3 {
		t.Fatalf("authoritative offset: %d, %+v", code, replay)
	}
	if code, got := chunk(3, []byte("def")); code != 200 || got.Offset != 6 {
		t.Fatalf("second chunk: %d, %+v", code, got)
	}
	var done status
	if code := owner.do("POST", session+"/finalize", nil, &done); code != 200 || done.Attachment == nil ||
		done.Attachment.Name != "sample.txt" || done.Attachment.Size != 6 {
		t.Fatalf("finalize: %d, %+v", code, done)
	}
	if code := owner.do("POST", session+"/finalize", nil, &replay); code != 200 || replay.Attachment == nil || replay.Attachment.ID != done.Attachment.ID {
		t.Fatalf("finalize replay: %d, %+v", code, replay)
	}
	var mail model.Message
	if code := owner.do("POST", "/api/agents/"+recipient+"/mail", map[string]any{"uploads": []string{done.Attachment.ID}}, &mail); code != 200 ||
		!strings.Contains(mail.Body, done.Attachment.Path) {
		t.Fatalf("attach finalized upload: %d, %+v", code, mail)
	}
}

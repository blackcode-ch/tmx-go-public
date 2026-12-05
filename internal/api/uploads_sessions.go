package api

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/blackcode-ch/tmx-go/internal/uploads"
)

const uploadOffsetHeader = "Upload-Offset"

type uploadSessionView struct {
	ID         string      `json:"id"`
	Offset     int64       `json:"offset"`
	Size       int64       `json:"size"`
	ExpiresAt  int64       `json:"expires_at"`
	Attachment *uploadView `json:"attachment,omitempty"`
	Error      string      `json:"error,omitempty"`
}

func (s *Server) uploadSessionRoutes(mux *http.ServeMux) {
	const path = "/api/agents/{id}/upload-sessions"
	mux.HandleFunc("POST "+path, s.createUploadSession)
	mux.HandleFunc("GET "+path+"/{session}", s.getUploadSession)
	mux.HandleFunc("PATCH "+path+"/{session}", s.appendUploadSession)
	mux.HandleFunc("POST "+path+"/{session}/finalize", s.finalizeUploadSession)
}

func (s *Server) uploadSessionCaller(w http.ResponseWriter, r *http.Request) (agentID, uploaderID string, ok bool) {
	c, ok := sessionMailCaller(w, r)
	if !ok {
		return "", "", false
	}
	if s.uploads == nil {
		writeError(w, http.StatusNotImplemented, "uploads are not available")
		return "", "", false
	}
	agentID, err := s.f.MailAttachmentRecipient(c, r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return "", "", false
	}
	return agentID, c.AgentID, true
}

func (s *Server) createUploadSession(w http.ResponseWriter, r *http.Request) {
	agent, uploader, ok := s.uploadSessionCaller(w, r)
	if !ok {
		return
	}
	var req struct {
		RequestID string `json:"request_id"`
		Name      string `json:"name"`
		Type      string `json:"type"`
		Size      int64  `json:"size"`
	}
	raw, ok := readUploadSessionBody(w, r, 4<<10, "upload session metadata is limited to 4 KiB")
	if !ok {
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid upload session metadata")
		return
	}
	st, created, err := s.uploads.CreateSession(agent, uploader, req.RequestID, req.Name, req.Type, req.Size)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	s.writeUploadSession(w, status, st, err)
}

func (s *Server) getUploadSession(w http.ResponseWriter, r *http.Request) {
	agent, uploader, ok := s.uploadSessionCaller(w, r)
	if !ok {
		return
	}
	st, err := s.uploads.Session(agent, uploader, r.PathValue("session"))
	s.writeUploadSession(w, http.StatusOK, st, err)
}

func (s *Server) appendUploadSession(w http.ResponseWriter, r *http.Request) {
	agent, uploader, ok := s.uploadSessionCaller(w, r)
	if !ok {
		return
	}
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/octet-stream" {
		writeError(w, http.StatusUnsupportedMediaType, "upload chunks require application/octet-stream")
		return
	}
	values := r.Header.Values(uploadOffsetHeader)
	if len(values) != 1 || values[0] == "" || strings.Trim(values[0], "0123456789") != "" {
		writeError(w, http.StatusBadRequest, "Upload-Offset must be a decimal byte offset")
		return
	}
	offset, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Upload-Offset must be a decimal byte offset")
		return
	}
	chunk, ok := readUploadSessionBody(w, r, uploads.MaxSessionChunkBytes, "upload chunks are limited to 1 MiB")
	if !ok {
		return
	}
	st, err := s.uploads.AppendSession(agent, uploader, r.PathValue("session"), offset, chunk)
	s.writeUploadSession(w, http.StatusOK, st, err)
}

func readUploadSessionBody(w http.ResponseWriter, r *http.Request, limit int64, overflowMessage string) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var max *http.MaxBytesError
		if errors.As(err, &max) {
			writeError(w, http.StatusRequestEntityTooLarge, overflowMessage)
		} else {
			writeError(w, http.StatusBadRequest, "could not read the upload request")
		}
		return nil, false
	}
	return body, true
}

func (s *Server) finalizeUploadSession(w http.ResponseWriter, r *http.Request) {
	agent, uploader, ok := s.uploadSessionCaller(w, r)
	if !ok {
		return
	}
	st, err := s.uploads.FinalizeSession(agent, uploader, r.PathValue("session"))
	s.writeUploadSession(w, http.StatusOK, st, err)
}

func (s *Server) writeUploadSession(w http.ResponseWriter, status int, session uploads.Session, err error) {
	v := uploadSessionView{ID: session.ID, Offset: session.Offset, Size: session.Size, ExpiresAt: session.ExpiresAt}
	if session.Attachment != nil {
		attachment := view(*session.Attachment)
		v.Attachment = &attachment
	}
	switch {
	case err == nil:
	case errors.Is(err, uploads.ErrSessionOffset), errors.Is(err, uploads.ErrSessionPending):
		status, v.Error = http.StatusConflict, err.Error()
	case errors.Is(err, uploads.ErrSessionConflict):
		writeError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, uploads.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, uploads.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, err.Error())
		return
	case errors.Is(err, uploads.ErrEmpty), errors.Is(err, uploads.ErrSessionRequest):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	default:
		s.log.Error("resumable upload failed", "err", err)
		writeError(w, http.StatusInternalServerError, "could not store the upload session")
		return
	}
	writeJSON(w, status, v)
}

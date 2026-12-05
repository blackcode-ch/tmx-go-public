package api

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/blackcode-ch/tmx-go/internal/contentpack"
	"github.com/blackcode-ch/tmx-go/internal/peers"
)

func (s *Server) importContentPack(w http.ResponseWriter, r *http.Request) {
	if s.contentPack == nil {
		writeError(w, http.StatusServiceUnavailable, "no content pack signer is pinned")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, contentpack.MaxEnvelopeBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "content pack exceeds size limit")
			return
		}
		writeError(w, http.StatusBadRequest, "could not read content pack")
		return
	}
	if err := s.contentPack.Apply(raw); err != nil {
		var diskError *os.PathError
		if errors.As(err, &diskError) {
			s.log.Error("save signed content pack", "err", err)
			writeError(w, http.StatusInternalServerError, "could not save content pack")
			return
		}
		writeError(w, http.StatusBadRequest, "content pack was invalid or its revision was not newer")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) peerContentPack(w http.ResponseWriter, r *http.Request) {
	from := strings.ToLower(strings.TrimSpace(r.Header.Get(peers.HeaderOnBehalf)))
	if peerOf(r).name == "" || (from != "" && from != "daemon") {
		writeError(w, http.StatusForbidden, "content packs are for authenticated peer daemons")
		return
	}
	var envelope []byte
	if s.contentPack != nil {
		envelope = s.contentPack.Envelope()
	}
	if len(envelope) == 0 {
		writeError(w, http.StatusNotFound, "no accepted content pack")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(envelope)
}

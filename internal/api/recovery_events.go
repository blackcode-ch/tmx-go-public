package api

import (
	"net/http"
	"strconv"
)

func (s *Server) recoveryEvents(w http.ResponseWriter, r *http.Request) {
	var after uint64
	if value := r.URL.Query().Get("after"); value != "" {
		var err error
		after, err = strconv.ParseUint(value, 10, 63)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid recovery event cursor")
			return
		}
	}
	records, err := s.f.RecoveryEvents(r.PathValue("id"), after)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, records)
}

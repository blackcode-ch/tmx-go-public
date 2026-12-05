package uploads

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/model"
)

const (
	MaxSessionChunkBytes = 1 << 20
	sessionTTL           = 24 * time.Hour
	sessionMeta          = "session.json"
	sessionData          = "data.part"
	sessionMetaLimit     = 8 << 10
)

var (
	ErrSessionRequest  = errors.New("invalid upload session request")
	ErrSessionConflict = errors.New("request_id already belongs to a different attachment")
	ErrSessionOffset   = errors.New("upload offset or chunk length conflicts with the current session")
	ErrSessionPending  = errors.New("upload is incomplete")
)

type Session struct {
	ID         string
	Offset     int64
	Size       int64
	ExpiresAt  int64
	Attachment *File
}

type sessionRecord struct {
	ID, AgentID, UploaderID, Name, Type string
	Size, CreatedAt, ExpiresAt          int64
}

// Session keys make create retries idempotent within a single uploader/recipient pair.
// The random suffix is also the eventual attachment ID. An expired/recreated request
// gets a new suffix, so a late PATCH cannot modify its replacement.
func sessionKey(agentID, uploaderID, requestID string) string {
	digest := sha256.Sum256([]byte(agentID + "\x00" + uploaderID + "\x00" + requestID))
	return hex.EncodeToString(digest[:16])
}

func parseSessionID(id string) (key, fileID string, ok bool) {
	key, fileID, ok = strings.Cut(id, ".")
	if !ok || len(key) != 32 || !validID(fileID) {
		return "", "", false
	}
	_, err := hex.DecodeString(key)
	return key, fileID, err == nil && key == strings.ToLower(key)
}

func (s *Store) sessionsRoot(create bool) (*os.Root, error) {
	const folder = "upload-sessions"
	home, err := os.OpenRoot(filepath.Dir(s.root))
	if err != nil {
		return nil, err
	}
	defer home.Close()
	if create {
		if err := home.Mkdir(folder, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return openRealDir(home, folder)
}

func readSessionRecord(dir *os.Root) (sessionRecord, error) {
	var rec sessionRecord
	f, err := dir.Open(sessionMeta)
	if err != nil {
		return rec, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, sessionMetaLimit+1))
	if err != nil {
		return rec, err
	}
	if len(b) > sessionMetaLimit || json.Unmarshal(b, &rec) != nil || rec.ExpiresAt <= rec.CreatedAt ||
		rec.Size <= 0 || rec.Size > MaxFileBytes || !validID(rec.AgentID) ||
		(rec.UploaderID != "" && !validID(rec.UploaderID)) || rec.Name != sessionName(rec.Name) {
		return rec, ErrSessionRequest
	}
	if _, _, ok := parseSessionID(rec.ID); !ok {
		return rec, ErrSessionRequest
	}
	return rec, nil
}

func sessionName(name string) string {
	name = CleanName(name)
	if strings.EqualFold(name, metaFile) {
		// The normal attachment format reserves this name for its metadata.
		return "attachment-" + name
	}
	return name
}

// CreateSession reserves an ID for one uploader, recipient and request ID.
func (s *Store) CreateSession(agentID, uploaderID, requestID, name, typ string, size int64) (Session, bool, error) {
	if !validID(agentID) || (uploaderID != "" && !validID(uploaderID)) || !validID(requestID) || len(typ) > 255 {
		return Session{}, false, ErrSessionRequest
	}
	if size <= 0 {
		return Session{}, false, ErrEmpty
	}
	if size > MaxFileBytes {
		return Session{}, false, ErrTooLarge
	}
	name, typ = sessionName(name), strings.TrimSpace(strings.ToLower(typ))
	key := sessionKey(agentID, uploaderID, requestID)
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	root, err := s.sessionsRoot(true)
	if err != nil {
		return Session{}, false, err
	}
	defer root.Close()

	if old, err := openRealDir(root, key); err == nil {
		rec, readErr := readSessionRecord(old)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			old.Close()
			return Session{}, false, readErr
		}
		if readErr == nil && rec.ExpiresAt > model.Now() {
			defer old.Close()
			if rec.AgentID != agentID || rec.UploaderID != uploaderID || !strings.HasPrefix(rec.ID, key+".") ||
				rec.Name != name || rec.Type != typ || rec.Size != size {
				return Session{}, false, ErrSessionConflict
			}
			st, err := s.sessionStatus(old, rec)
			return st, false, err
		}
		old.Close()
		// This is either an expired session, or a create that stopped before
		// publishing metadata. Its old ID will never be issued again.
		if err := root.RemoveAll(key); err != nil {
			return Session{}, false, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Session{}, false, err
	}
	if err := root.Mkdir(key, 0700); err != nil {
		return Session{}, false, err
	}
	dir, err := openRealDir(root, key)
	if err != nil {
		return Session{}, false, err
	}
	defer dir.Close()
	now := model.Now()
	rec := sessionRecord{ID: key + "." + model.NewID(), AgentID: agentID, UploaderID: uploaderID,
		Name: name, Type: typ, Size: size, CreatedAt: now, ExpiresAt: now + sessionTTL.Milliseconds()}
	b, err := json.Marshal(rec)
	if err != nil {
		return Session{}, false, err
	}
	const temp = "session.new"
	if err := writeSessionFile(dir, temp, bytes.NewReader(b)); err != nil {
		return Session{}, false, err
	}
	if err := dir.Rename(temp, sessionMeta); err != nil {
		return Session{}, false, err
	}
	return Session{ID: rec.ID, Size: rec.Size, ExpiresAt: rec.ExpiresAt}, true, nil
}

func (s *Store) openSession(agentID, uploaderID, id string) (*os.Root, sessionRecord, error) {
	key, _, ok := parseSessionID(id)
	if !ok {
		return nil, sessionRecord{}, ErrNotFound
	}
	root, err := s.sessionsRoot(false)
	if err != nil {
		return nil, sessionRecord{}, sessionError(err)
	}
	defer root.Close()
	dir, err := openRealDir(root, key)
	if err != nil {
		return nil, sessionRecord{}, sessionError(err)
	}
	rec, err := readSessionRecord(dir)
	if err != nil || rec.ID != id || rec.AgentID != agentID || rec.UploaderID != uploaderID || rec.ExpiresAt <= model.Now() {
		dir.Close()
		if err != nil {
			return nil, sessionRecord{}, sessionError(err)
		}
		return nil, sessionRecord{}, ErrNotFound
	}
	return dir, rec, nil
}

func sessionError(err error) error {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return ErrNotFound
	}
	return err
}

func (s *Store) sessionStatus(dir *os.Root, rec sessionRecord) (Session, error) {
	st := Session{ID: rec.ID, Size: rec.Size, ExpiresAt: rec.ExpiresAt}
	attachment, err := s.sessionAttachment(rec)
	if err == nil {
		st.Offset, st.Attachment = rec.Size, &attachment
		return st, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return st, err
	}
	info, err := dir.Lstat(sessionData)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return st, nil
	case err != nil:
		return st, err
	case !info.Mode().IsRegular(), info.Size() > rec.Size:
		return st, errors.New("invalid staged upload")
	}
	st.Offset = info.Size()
	return st, nil
}

// Session reports the offset from staged bytes or a completed attachment.
func (s *Store) Session(agentID, uploaderID, id string) (Session, error) {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	dir, rec, err := s.openSession(agentID, uploaderID, id)
	if err != nil {
		return Session{}, err
	}
	defer dir.Close()
	return s.sessionStatus(dir, rec)
}

// AppendSession only writes at the current offset. Stale retries get the
// authoritative offset without changing the file.
func (s *Store) AppendSession(agentID, uploaderID, id string, offset int64, chunk []byte) (Session, error) {
	if len(chunk) == 0 || len(chunk) > MaxSessionChunkBytes {
		return Session{}, ErrSessionRequest
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	dir, rec, err := s.openSession(agentID, uploaderID, id)
	if err != nil {
		return Session{}, err
	}
	defer dir.Close()
	st, err := s.sessionStatus(dir, rec)
	if err != nil {
		return st, err
	}
	if st.Attachment != nil || offset != st.Offset || int64(len(chunk)) > st.Size-st.Offset {
		return st, ErrSessionOffset
	}
	f, err := dir.OpenFile(sessionData, os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		return st, err
	}
	n, writeErr := f.WriteAt(chunk, st.Offset)
	if writeErr == nil && n != len(chunk) {
		writeErr = io.ErrShortWrite
	}
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return st, err
	}
	st.Offset += int64(len(chunk))
	return st, nil
}

// FinalizeSession publishes a standard attachment or returns the original
// attachment if the session was already finalized.
func (s *Store) FinalizeSession(agentID, uploaderID, id string) (Session, error) {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	dir, rec, err := s.openSession(agentID, uploaderID, id)
	if err != nil {
		return Session{}, err
	}
	defer dir.Close()
	st, err := s.sessionStatus(dir, rec)
	if err != nil || st.Attachment != nil {
		return st, err
	}
	if st.Offset != st.Size {
		return st, ErrSessionPending
	}
	f, err := s.publishSession(dir, rec)
	if err != nil {
		return st, err
	}
	st.Attachment = &f
	// The complete upload is now authoritative. A crash before removing the
	// staging copy is harmless; expiry still collects it.
	_ = dir.Remove(sessionData)
	return st, nil
}

// sessionAttachment checks the ordinary published upload. Its presence is the
// finalize receipt, including when the response or process was lost after publish.
func (s *Store) sessionAttachment(rec sessionRecord) (File, error) {
	_, fileID, _ := parseSessionID(rec.ID)
	agent, err := s.OpenAgentRoot(rec.AgentID)
	if err != nil {
		return File{}, err
	}
	defer agent.Close()
	dir, err := openRealDir(agent, fileID)
	if err != nil {
		return File{}, err
	}
	defer dir.Close()
	meta, err := dir.Open(metaFile)
	if err != nil {
		return File{}, err
	}
	defer meta.Close()
	var f File
	raw, err := io.ReadAll(io.LimitReader(meta, sessionMetaLimit+1))
	if err != nil {
		return f, err
	}
	if len(raw) > sessionMetaLimit || json.Unmarshal(raw, &f) != nil ||
		f.ID != fileID || f.AgentID != rec.AgentID || f.UploaderID != rec.UploaderID ||
		f.Name != rec.Name || f.Size != rec.Size || f.CreatedAt != rec.CreatedAt {
		return File{}, errors.New("finalized upload metadata does not match the session")
	}
	info, err := dir.Lstat(f.Name)
	if err != nil {
		return File{}, err
	}
	if !info.Mode().IsRegular() || info.Size() != f.Size {
		return File{}, errors.New("finalized upload bytes do not match the session")
	}
	f.Path = filepath.Join(s.AgentDir(rec.AgentID), fileID, f.Name)
	return f, nil
}

func (s *Store) publishSession(stage *os.Root, rec sessionRecord) (File, error) {
	_, fileID, _ := parseSessionID(rec.ID)
	src, err := stage.Open(sessionData)
	if err != nil {
		return File{}, err
	}
	defer src.Close()
	var head [512]byte
	n, err := src.ReadAt(head[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return File{}, err
	}
	f := File{ID: fileID, AgentID: rec.AgentID, UploaderID: rec.UploaderID, Name: rec.Name,
		Type: fileType(rec.Name, rec.Type, head[:n]), Size: rec.Size, CreatedAt: rec.CreatedAt,
		Path: filepath.Join(s.AgentDir(rec.AgentID), fileID, rec.Name)}
	if err := os.MkdirAll(s.root, 0700); err != nil {
		return File{}, err
	}
	uploads, err := os.OpenRoot(s.root)
	if err != nil {
		return File{}, err
	}
	err = uploads.MkdirAll(rec.AgentID, 0700)
	uploads.Close()
	if err != nil {
		return File{}, err
	}
	agent, err := s.OpenAgentRoot(rec.AgentID)
	if err != nil {
		return File{}, err
	}
	defer agent.Close()
	temp := ".upload-" + fileID
	if err := agent.RemoveAll(temp); err != nil {
		return File{}, err
	}
	if err := agent.Mkdir(temp, 0700); err != nil {
		return File{}, err
	}
	published := false
	defer func() {
		if !published {
			_ = agent.RemoveAll(temp)
		}
	}()
	out, err := openRealDir(agent, temp)
	if err != nil {
		return File{}, err
	}
	// Close the root handle before renaming the directory (including on Windows).
	err = writeSessionFile(out, f.Name, io.LimitReader(src, f.Size))
	if err == nil {
		info, statErr := out.Stat(f.Name)
		switch {
		case statErr != nil:
			err = statErr
		case info.Size() != f.Size:
			err = io.ErrUnexpectedEOF
		}
	}
	if err == nil {
		raw, marshalErr := json.Marshal(f)
		if marshalErr != nil {
			err = marshalErr
		} else {
			err = writeSessionFile(out, metaFile, bytes.NewReader(raw))
		}
	}
	out.Close()
	if err != nil {
		return File{}, err
	}
	if err := agent.Rename(temp, fileID); err != nil {
		return File{}, err
	}
	published = true
	return f, nil
}

func writeSessionFile(dir *os.Root, name string, content io.Reader) (err error) {
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if _, err := io.Copy(f, content); err != nil {
		return err
	}
	return f.Sync()
}

// RunSessionCleanup removes abandoned staging bytes. Work is read in bounded
// batches outside the upload lock, then rechecked under the lock per session.
func (s *Store) RunSessionCleanup(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		s.expireSessions(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Store) expireSessions(ctx context.Context, now time.Time) {
	root, err := s.sessionsRoot(false)
	if err != nil {
		return
	}
	defer root.Close()
	dirs, err := root.Open(".")
	if err != nil {
		return
	}
	defer dirs.Close()
	for ctx.Err() == nil {
		entries, err := dirs.ReadDir(128)
		for _, entry := range entries {
			if ctx.Err() != nil {
				return
			}
			if _, _, ok := parseSessionID(entry.Name() + ".x"); entry.IsDir() && ok {
				s.expireSession(root, entry.Name(), now)
			}
		}
		if err != nil || len(entries) == 0 {
			return
		}
	}
}

func (s *Store) expireSession(root *os.Root, key string, now time.Time) {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	dir, err := openRealDir(root, key)
	if err != nil {
		return
	}
	rec, err := readSessionRecord(dir)
	expired := err == nil && rec.ExpiresAt <= now.UnixMilli()
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrSessionRequest) {
		// Recover a create interrupted before its durable metadata was published.
		info, err := dir.Stat(".")
		expired = err == nil && !info.ModTime().Add(sessionTTL).After(now)
	}
	dir.Close()
	if expired {
		_ = root.RemoveAll(key)
		if err == nil {
			// A process may have stopped between copying to the publication
			// directory and renaming it. Never remove a published attachment.
			_, fileID, _ := parseSessionID(rec.ID)
			if agent, err := s.OpenAgentRoot(rec.AgentID); err == nil {
				_ = agent.RemoveAll(".upload-" + fileID)
				_ = agent.Close()
			}
		}
	}
}

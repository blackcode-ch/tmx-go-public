package chat

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/blackcode-ch/tmx-go/internal/model"
	"github.com/blackcode-ch/tmx-go/internal/p2p"
)

type rangeFileFetcher interface {
	FetchFrom(context.Context, string, string, string, io.Writer, int64, int64) (int64, error)
}

type filePartial struct {
	file      *os.File
	offset    int64
	resumable bool
}

func (s *Service) openFilePartial(f model.ChatFile, peer string) (filePartial, error) {
	dir := s.fileDir(f.ChatID, f.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return filePartial{}, err
	}
	if _, ok := s.node.(rangeFileFetcher); !ok {
		tmp, err := os.CreateTemp(dir, ".part-*")
		return filePartial{file: tmp}, err
	}
	// Keep a separate prefix per source, so a rejected or revoked member
	// cannot poison a later download from a different member.
	path := filepath.Join(dir, resumeFileName(peer))
	tmp, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return filePartial{}, err
	}
	var offset int64
	if offset, err = tmp.Seek(0, io.SeekEnd); err == nil && offset > f.Size {
		err = tmp.Truncate(0)
		if err == nil {
			offset, err = tmp.Seek(0, io.SeekStart)
		}
	}
	if err != nil {
		tmp.Close()
		return filePartial{}, err
	}
	return filePartial{file: tmp, offset: offset, resumable: true}, nil
}

func resumeFileName(peer string) string {
	return fmt.Sprintf(".resume-%x", sha256.Sum256([]byte(peer)))
}

func (s *Service) streamFilePartial(ctx context.Context, f model.ChatFile, peer string, part filePartial, audit io.Writer) error {
	// The audit always reads the entire attachment, including its prefix
	// from the previous attempt, before the file can be placed or served.
	if part.offset > 0 {
		if _, err := io.Copy(audit, io.NewSectionReader(part.file, 0, part.offset)); err != nil {
			return err
		}
	}
	dst := io.MultiWriter(part.file, audit)
	var n int64
	var err error
	if part.resumable {
		n, err = s.node.(rangeFileFetcher).FetchFrom(ctx, peer, f.ChatID, f.ID, dst, part.offset, f.Size)
	} else {
		n, err = s.node.Fetch(ctx, peer, f.ChatID, f.ID, dst, f.Size)
	}
	if err == nil && n+part.offset != f.Size {
		return io.ErrUnexpectedEOF
	}
	return err
}

func retryFilePartial(err error) bool {
	return errors.Is(err, p2p.ErrUnreachable) || errors.Is(err, context.DeadlineExceeded)
}

func (s *Service) keepFilePartial(f model.ChatFile, peer string, part filePartial, err error) bool {
	if !part.resumable {
		return false
	}
	stopping := s.ctx.Err() != nil && errors.Is(err, context.Canceled)
	return (retryFilePartial(err) || stopping) && s.fileSourceAllowed(f.ChatID, peer)
}

func (s *Service) fileSourceAllowedLocked(chatID, peer string) bool {
	ch, err := s.st.GetChat(chatID)
	if err != nil || ch.Status != model.ChatActive {
		return false
	}
	if ch.Kind == model.ChatDM {
		return ch.PeerID == peer
	}
	_, ok := s.memberLocked(chatID, peer)
	return ok
}

func (s *Service) fileSourceAllowed(chatID, peer string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fileSourceAllowedLocked(chatID, peer)
}

func (s *Service) removeFilePartials(f model.ChatFile) {
	dir := s.fileDir(f.ChatID, f.ID)
	files, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, file := range files {
		if !file.IsDir() && strings.HasPrefix(file.Name(), ".resume-") {
			_ = os.Remove(filepath.Join(dir, file.Name()))
		}
	}
}

func (s *Service) removeChatPartials(chatID, peer string) {
	if s.o.FilesDir == "" || !validFileID(chatID) {
		return
	}
	files, err := s.st.ReceivedChatFiles(chatID)
	if err != nil {
		return
	}
	for _, f := range files {
		if f.State != model.ChatFilePending {
			continue
		}
		if peer == "" {
			s.removeFilePartials(f)
		} else {
			_ = os.Remove(filepath.Join(s.fileDir(chatID, f.ID), resumeFileName(peer)))
		}
	}
}

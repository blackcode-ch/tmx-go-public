package p2p

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const (
	PieceManifestVersion = 1
	DefaultPieceSize     = 4 << 20
	MinPieceSize         = 64 << 10
	MaxPieceSize         = 16 << 20
	MaxPieceCount        = 1 << 15

	pieceManifestMagic      = "TMXPIECE"
	pieceManifestHeaderSize = 58
	pieceManifestIDDomain   = "tmx/p2p/piece-manifest/id/v1\x00"
	pieceHashBufferSize     = 64 << 10
	MaxPieceManifestBytes   = pieceManifestHeaderSize + MaxPieceCount*sha256.Size
)

var (
	ErrPieceChecksum = errors.New("p2p: piece SHA-256 mismatch")
	ErrFileChecksum  = errors.New("p2p: file SHA-256 mismatch")
)

// PieceManifest describes an immutable byte stream in fixed-size pieces.
// Each digest covers precisely its piece, including the shorter final piece.
// The manifest is content metadata and conveys no transfer permission.
type PieceManifest struct {
	Version    uint16
	Size       int64
	PieceSize  int64
	FileSHA256 [sha256.Size]byte
	Pieces     [][sha256.Size]byte
}

func pieceCount(version uint16, size, pieceSize int64) (int, error) {
	switch {
	case version != PieceManifestVersion:
		return 0, fmt.Errorf("p2p: unsupported piece manifest version %d", version)
	case size < 0:
		return 0, errors.New("p2p: piece manifest size is negative")
	case pieceSize < MinPieceSize || pieceSize > MaxPieceSize:
		return 0, fmt.Errorf("p2p: piece size must be between %d and %d bytes", MinPieceSize, MaxPieceSize)
	case size == 0:
		return 0, nil
	}
	count := 1 + (size-1)/pieceSize // avoids size + pieceSize overflow
	if count > MaxPieceCount {
		return 0, fmt.Errorf("p2p: piece manifest exceeds %d pieces", MaxPieceCount)
	}
	return int(count), nil
}

func (m PieceManifest) Validate() error {
	count, err := pieceCount(m.Version, m.Size, m.PieceSize)
	if err != nil {
		return err
	}
	if len(m.Pieces) != count {
		return fmt.Errorf("p2p: piece manifest has %d digests, expected %d", len(m.Pieces), count)
	}
	if m.Size == 0 && m.FileSHA256 != sha256.Sum256(nil) {
		return errors.New("p2p: invalid SHA-256 for an empty file")
	}
	return nil
}

// PieceBounds returns the half-open range [offset, offset+length) in the file.
func (m PieceManifest) PieceBounds(index int) (offset, length int64, err error) {
	if err = m.Validate(); err != nil {
		return 0, 0, err
	}
	if index < 0 || index >= len(m.Pieces) {
		return 0, 0, fmt.Errorf("p2p: piece index %d is outside the manifest", index)
	}
	offset = int64(index) * m.PieceSize // validated geometry bounds this by Size-1
	return offset, min(m.PieceSize, m.Size-offset), nil
}

// BuildPieceManifest hashes the source once with a fixed buffer and requires
// exactly size bytes. The caller supplies a snapshot or exclusive file handle
// if the source can change. An underlying blocking read needs its own deadline.
func BuildPieceManifest(ctx context.Context, r io.Reader, size, pieceSize int64) (PieceManifest, error) {
	m := PieceManifest{Version: PieceManifestVersion, Size: size, PieceSize: pieceSize}
	count, err := pieceCount(m.Version, m.Size, m.PieceSize)
	if err != nil {
		return PieceManifest{}, err
	}
	m.Pieces = make([][sha256.Size]byte, count)
	r = pieceProgressReader{r}
	whole, piece := sha256.New(), sha256.New()
	digests := io.MultiWriter(whole, piece)
	buf := make([]byte, pieceHashBufferSize)
	for i := range m.Pieces {
		piece.Reset()
		length := min(pieceSize, size-int64(i)*pieceSize)
		if err := hashDeclaredBytes(ctx, r, digests, buf, length); err != nil {
			return PieceManifest{}, fmt.Errorf("p2p: hash piece %d: %w", i, err)
		}
		copy(m.Pieces[i][:], piece.Sum(nil))
	}
	if err := requirePieceEOF(ctx, r); err != nil {
		return PieceManifest{}, err
	}
	copy(m.FileSHA256[:], whole.Sum(nil))
	return m, nil
}

// VerifyPiece checks a staged piece's exact length and digest. A section
// reader is suitable when verifying a piece of a larger local file.
func (m PieceManifest) VerifyPiece(ctx context.Context, index int, r io.Reader) error {
	_, length, err := m.PieceBounds(index)
	if err != nil {
		return err
	}
	return verifyPieceStream(ctx, r, length, m.Pieces[index], ErrPieceChecksum)
}

// VerifyFile checks the final assembled byte stream before committing it.
func (m PieceManifest) VerifyFile(ctx context.Context, r io.Reader) error {
	if err := m.Validate(); err != nil {
		return err
	}
	return verifyPieceStream(ctx, r, m.Size, m.FileSHA256, ErrFileChecksum)
}

func verifyPieceStream(ctx context.Context, r io.Reader, length int64, expected [sha256.Size]byte, mismatch error) error {
	r = pieceProgressReader{r}
	digest := sha256.New()
	if err := hashDeclaredBytes(ctx, r, digest, make([]byte, pieceHashBufferSize), length); err != nil {
		return err
	}
	if err := requirePieceEOF(ctx, r); err != nil {
		return err
	}
	var got [sha256.Size]byte
	copy(got[:], digest.Sum(nil))
	if got != expected {
		return mismatch
	}
	return nil
}

func hashDeclaredBytes(ctx context.Context, r io.Reader, digest io.Writer, buf []byte, remaining int64) error {
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := r.Read(buf[:min(int64(len(buf)), remaining)])
		if n > 0 {
			if _, hashErr := digest.Write(buf[:n]); hashErr != nil {
				return hashErr
			}
			remaining -= int64(n)
		}
		switch {
		case err == io.EOF && remaining == 0:
			return nil
		case err == io.EOF:
			return io.ErrUnexpectedEOF
		case err != nil:
			return err
		}
	}
	return nil
}

func requirePieceEOF(ctx context.Context, r io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var extra [1]byte
	n, err := r.Read(extra[:])
	switch {
	case n != 0:
		return errors.New("p2p: stream exceeds its declared length")
	case err == io.EOF:
		return nil
	default:
		return err
	}
}

// Like bufio, tolerate an occasional empty read but fail a Reader that
// repeatedly returns no data and no error.
type pieceProgressReader struct{ io.Reader }

func (r pieceProgressReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for range 100 {
		if n, err := r.Reader.Read(p); n != 0 || err != nil {
			return n, err
		}
	}
	return 0, io.ErrNoProgress
}

// WritePieceManifest writes one canonical binary v1 manifest. The fields are
// magic, u16 version, u64 file size, u32 piece size, u32 count, file digest,
// then count 32-byte digests. Integers are big-endian.
func WritePieceManifest(w io.Writer, m PieceManifest) error {
	if err := m.Validate(); err != nil {
		return err
	}
	var header [pieceManifestHeaderSize]byte
	copy(header[:8], pieceManifestMagic)
	binary.BigEndian.PutUint16(header[8:10], m.Version)
	binary.BigEndian.PutUint64(header[10:18], uint64(m.Size))
	binary.BigEndian.PutUint32(header[18:22], uint32(m.PieceSize))
	binary.BigEndian.PutUint32(header[22:26], uint32(len(m.Pieces)))
	copy(header[26:], m.FileSHA256[:])
	if err := manifestWrite(w, header[:]); err != nil {
		return err
	}
	for i := range m.Pieces {
		if err := manifestWrite(w, m.Pieces[i][:]); err != nil {
			return err
		}
	}
	return nil
}

func manifestWrite(w io.Writer, b []byte) error {
	n, err := w.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	return err
}

// ReadPieceManifest consumes one manifest without reading subsequent frames.
// It verifies the header geometry and declared digest count before allocation.
func ReadPieceManifest(r io.Reader) (PieceManifest, error) {
	r = pieceProgressReader{r}
	var header [pieceManifestHeaderSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return PieceManifest{}, err
	}
	if string(header[:8]) != pieceManifestMagic {
		return PieceManifest{}, errors.New("p2p: invalid piece manifest magic")
	}
	m := PieceManifest{
		Version:   binary.BigEndian.Uint16(header[8:10]),
		Size:      int64(binary.BigEndian.Uint64(header[10:18])),
		PieceSize: int64(binary.BigEndian.Uint32(header[18:22])),
	}
	count, err := pieceCount(m.Version, m.Size, m.PieceSize)
	if err != nil {
		return PieceManifest{}, err
	}
	if wireCount := binary.BigEndian.Uint32(header[22:26]); wireCount != uint32(count) {
		return PieceManifest{}, errors.New("p2p: piece manifest count does not match file geometry")
	}
	copy(m.FileSHA256[:], header[26:])
	m.Pieces = make([][sha256.Size]byte, count)
	for i := range m.Pieces {
		if _, err := io.ReadFull(r, m.Pieces[i][:]); err != nil {
			return PieceManifest{}, err
		}
	}
	if err := m.Validate(); err != nil {
		return PieceManifest{}, err
	}
	return m, nil
}

// ManifestID is a canonical content commitment, not an access credential.
func (m PieceManifest) ManifestID() (string, error) {
	digest := sha256.New()
	_, _ = io.WriteString(digest, pieceManifestIDDomain)
	if err := WritePieceManifest(digest, m); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

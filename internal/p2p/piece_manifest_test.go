package p2p

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"reflect"
	"strings"
	"testing"
)

func TestPieceManifestStreamingAndTamper(t *testing.T) {
	ctx := t.Context()
	data := bytes.Repeat([]byte("piece bytes"), MinPieceSize/11+8)
	m, err := BuildPieceManifest(ctx, bytes.NewReader(data), int64(len(data)), MinPieceSize)
	if err != nil {
		t.Fatal(err)
	}
	want := [][sha256.Size]byte{sha256.Sum256(data[:MinPieceSize]), sha256.Sum256(data[MinPieceSize:])}
	if m.FileSHA256 != sha256.Sum256(data) || !reflect.DeepEqual(m.Pieces, want) {
		t.Fatalf("incorrect file or piece digests: %+v", m)
	}
	for i := range m.Pieces {
		offset, size, err := m.PieceBounds(i)
		if err != nil || offset != int64(i)*MinPieceSize || size != min(int64(MinPieceSize), int64(len(data))-offset) {
			t.Fatalf("bad piece %d bounds: %d + %d, %v", i, offset, size, err)
		}
		if err := m.VerifyPiece(ctx, i, io.NewSectionReader(bytes.NewReader(data), offset, size)); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.VerifyFile(ctx, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{-1, len(m.Pieces)} {
		if _, _, err := m.PieceBounds(i); err == nil {
			t.Fatalf("accepted invalid piece index %d", i)
		}
	}
	corrupt := bytes.Clone(data)
	corrupt[MinPieceSize] ^= 1
	if err := m.VerifyPiece(ctx, 1, bytes.NewReader(corrupt[MinPieceSize:])); !errors.Is(err, ErrPieceChecksum) {
		t.Fatalf("tampered piece: %v", err)
	}
	if err := m.VerifyFile(ctx, bytes.NewReader(corrupt)); !errors.Is(err, ErrFileChecksum) {
		t.Fatalf("tampered final file: %v", err)
	}
	if err := m.VerifyPiece(ctx, 1, bytes.NewReader(data[MinPieceSize:len(data)-1])); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated piece: %v", err)
	}
	if err := m.VerifyPiece(ctx, 1, bytes.NewReader(data[MinPieceSize-1:])); err == nil {
		t.Fatal("accepted oversized piece")
	}
	if _, err := BuildPieceManifest(ctx, bytes.NewReader(data), int64(len(data))-1, MinPieceSize); err == nil {
		t.Fatal("accepted source longer than announced")
	}
	if _, err := BuildPieceManifest(ctx, bytes.NewReader(data), int64(len(data))+1, MinPieceSize); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short source: %v", err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if err := m.VerifyFile(stopped, bytes.NewReader(data)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled file verification: %v", err)
	}
}

func TestPieceManifestCanonicalEncodingAndStrictGeometry(t *testing.T) {
	m, err := BuildPieceManifest(t.Context(), strings.NewReader("abc"), 3, MinPieceSize)
	if err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	if err := WritePieceManifest(&encoded, m); err != nil {
		t.Fatal(err)
	}
	if encoded.Len() != pieceManifestHeaderSize+sha256.Size {
		t.Fatalf("wire size %d", encoded.Len())
	}
	following := []byte("following frame")
	framed := bytes.NewReader(append(bytes.Clone(encoded.Bytes()), following...))
	decoded, err := ReadPieceManifest(framed)
	if err != nil || !reflect.DeepEqual(m, decoded) {
		t.Fatalf("round trip: %+v, %v", decoded, err)
	}
	if left, err := io.ReadAll(framed); err != nil || !bytes.Equal(left, following) {
		t.Fatalf("reader consumed bytes after the manifest: %q %v", left, err)
	}
	id, err := decoded.ManifestID()
	const abcManifestID = "a17470fff0b2a6db15a9852a8c6be460b3dfe47fbf460bf024dc3b7a90f98234"
	if err != nil || id != abcManifestID {
		t.Fatalf("manifest ID: %q %v", id, err)
	}
	for _, alter := range []func(*PieceManifest){
		func(m *PieceManifest) { m.PieceSize++ },
		func(m *PieceManifest) { m.FileSHA256[0] ^= 1 },
		func(m *PieceManifest) { m.Pieces[0][0] ^= 1 },
	} {
		changed := m
		changed.Pieces = append([][sha256.Size]byte(nil), m.Pieces...)
		alter(&changed)
		if actual, err := changed.ManifestID(); err != nil || actual == id {
			t.Fatalf("manifest change did not change ID: %q %v", actual, err)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func([]byte)
	}{
		{"magic", func(b []byte) { b[0] ^= 1 }},
		{"version", func(b []byte) { binary.BigEndian.PutUint16(b[8:10], 2) }},
		{"overflowed-size", func(b []byte) { binary.BigEndian.PutUint64(b[10:18], math.MaxUint64) }},
		{"too-many-pieces", func(b []byte) { binary.BigEndian.PutUint64(b[10:18], (MaxPieceCount+1)*MinPieceSize) }},
		{"zero-piece-size", func(b []byte) { binary.BigEndian.PutUint32(b[18:22], 0) }},
		{"oversized-piece", func(b []byte) { binary.BigEndian.PutUint32(b[18:22], MaxPieceSize+1) }},
		{"false-table-count", func(b []byte) { binary.BigEndian.PutUint32(b[22:26], math.MaxUint32) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := bytes.Clone(encoded.Bytes()[:pieceManifestHeaderSize])
			tc.mutate(bad)
			if _, err := ReadPieceManifest(bytes.NewReader(bad)); err == nil || errors.Is(err, io.EOF) {
				t.Fatalf("invalid geometry was not rejected at the header: %v", err)
			}
		})
	}
	if _, err := ReadPieceManifest(bytes.NewReader(encoded.Bytes()[:encoded.Len()-1])); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated hash table: %v", err)
	}
	empty, err := BuildPieceManifest(t.Context(), bytes.NewReader(nil), 0, DefaultPieceSize)
	if err != nil || len(empty.Pieces) != 0 || empty.VerifyFile(t.Context(), bytes.NewReader(nil)) != nil {
		t.Fatalf("empty manifest: %+v %v", empty, err)
	}
}

type occasionallyEmptyPieceReader struct {
	io.Reader
	empty bool
}

func (r *occasionallyEmptyPieceReader) Read(p []byte) (int, error) {
	r.empty = !r.empty
	if r.empty {
		return 0, nil
	}
	return r.Reader.Read(p)
}

type stalledPieceReader struct{}

func (stalledPieceReader) Read([]byte) (int, error) { return 0, nil }

func TestPieceManifestHandlesEmptyReads(t *testing.T) {
	r := &occasionallyEmptyPieceReader{Reader: strings.NewReader("abc")}
	m, err := BuildPieceManifest(t.Context(), r, 3, MinPieceSize)
	if err != nil || m.FileSHA256 != sha256.Sum256([]byte("abc")) {
		t.Fatalf("occasional empty read: %+v, %v", m, err)
	}
	if _, err := BuildPieceManifest(t.Context(), stalledPieceReader{}, 3, MinPieceSize); !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("stalled source: %v", err)
	}
	if _, err := ReadPieceManifest(stalledPieceReader{}); !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("stalled manifest reader: %v", err)
	}
}

// sparsePieceReader describes a multi-gigabyte stream without allocating its
// file. Two nonzero bytes straddle the signed 32-bit offset boundary.
type sparsePieceReader struct {
	size int64
}

func (r sparsePieceReader) ReadAt(p []byte, offset int64) (int, error) {
	if offset >= r.size {
		return 0, io.EOF
	}
	n := int(min(r.size-offset, int64(len(p))))
	clear(p[:n])
	for _, marker := range []int64{(2 << 30) - 1, (2 << 30) + 16} {
		if marker >= offset && marker-offset < int64(n) {
			p[marker-offset] = 0x4b
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func TestPieceManifestSparseOffsetsOver2GiB(t *testing.T) {
	const boundary int64 = 2 << 30
	const tail = 17
	const last = int(boundary / DefaultPieceSize)
	m := PieceManifest{Version: PieceManifestVersion, Size: boundary + tail, PieceSize: DefaultPieceSize,
		Pieces: make([][sha256.Size]byte, last+1)}
	// This geometry fixture hashes only the two boundary pieces. Complete
	// file hashing is checked separately on a bounded stream.
	zeros := make([]byte, DefaultPieceSize)
	zeros[len(zeros)-1] = 0x4b
	m.Pieces[last-1] = sha256.Sum256(zeros)
	partial := make([]byte, tail)
	partial[tail-1] = 0x4b
	m.Pieces[last] = sha256.Sum256(partial)
	sparse := sparsePieceReader{size: m.Size}
	for _, i := range []int{last - 1, last} {
		offset, size, err := m.PieceBounds(i)
		wantSize := int64(DefaultPieceSize)
		if i == last {
			wantSize = tail
		}
		if err != nil || offset != int64(i)*DefaultPieceSize || size != wantSize {
			t.Fatalf("large bounds for %d: %d + %d, %v", i, offset, size, err)
		}
		if err := m.VerifyPiece(t.Context(), i, io.NewSectionReader(sparse, offset, size)); err != nil {
			t.Fatalf("verify piece %d at %d: %v", i, offset, err)
		}
	}
	if err := m.VerifyPiece(t.Context(), last, io.NewSectionReader(sparse, boundary-1, tail)); !errors.Is(err, ErrPieceChecksum) {
		t.Fatalf("wrong offset at the 2 GiB boundary: %v", err)
	}
}

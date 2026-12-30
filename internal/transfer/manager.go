package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	DefaultPieceSize = 4 * 1024 * 1024 // 4 MiB per piece
	MaxPieceSize     = 16 * 1024 * 1024
)

var (
	ErrSessionNotFound = errors.New("transfer session not found")
	ErrInvalidPiece    = errors.New("invalid piece index or length")
	ErrHashMismatch    = errors.New("piece SHA-256 verification failed")
	ErrIncomplete      = errors.New("transfer is missing pieces")
)

type InitRequest struct {
	TransferID  string `json:"transferId"`
	FileName    string `json:"fileName"`
	RelPath     string `json:"relPath,omitempty"`
	DestDir     string `json:"destDir,omitempty"`
	TotalSize   int64  `json:"totalSize"`
	PieceSize   int64  `json:"pieceSize"`
	TotalPieces int    `json:"totalPieces"`
}

type InitResponse struct {
	OK            bool   `json:"ok"`
	TransferID    string `json:"transferId"`
	PieceSize     int64  `json:"pieceSize"`
	TotalPieces   int    `json:"totalPieces"`
	ReceivedCount int    `json:"receivedCount"`
	MissingPieces []int  `json:"missingPieces"`
	Resumed       bool   `json:"resumed"`
}

type PieceResponse struct {
	OK            bool   `json:"ok"`
	Index         int    `json:"index"`
	SHA256        string `json:"sha256"`
	ReceivedCount int    `json:"receivedCount"`
	TotalPieces   int    `json:"totalPieces"`
}

type CompleteResponse struct {
	OK          bool   `json:"ok"`
	TransferID  string `json:"transferId"`
	FileName    string `json:"fileName"`
	SavedPath   string `json:"savedPath"`
	Size        int64  `json:"size"`
	TotalPieces int    `json:"totalPieces"`
}

type ProgressEvent struct {
	TransferID    string `json:"transferId"`
	FileName      string `json:"fileName"`
	FromDevice    string `json:"fromDevice"`
	Direction     string `json:"direction"` // "receive"
	TotalSize     int64  `json:"totalSize"`
	ReceivedBytes int64  `json:"receivedBytes"`
	PieceIndex    int    `json:"pieceIndex"`
	ReceivedCount int    `json:"receivedCount"`
	TotalPieces   int    `json:"totalPieces"`
	State         string `json:"state"` // "active", "done", "cancelled"
}

type diskMeta struct {
	TransferID  string `json:"transferId"`
	FileName    string `json:"fileName"`
	DestDir     string `json:"destDir"`
	TotalSize   int64  `json:"totalSize"`
	PieceSize   int64  `json:"pieceSize"`
	TotalPieces int    `json:"totalPieces"`
	FromDevice  string `json:"fromDevice"`
	Received    []bool `json:"received"`
}

type session struct {
	mu          sync.Mutex
	meta        diskMeta
	partPath    string
	metaPath    string
	file        *os.File
	receivedCnt int
	bytesDone   int64
	lastActive  time.Time
}

type Manager struct {
	mu         sync.Mutex
	sessions   map[string]*session
	onProgress func(ev ProgressEvent)
}

func NewManager(onProgress func(ev ProgressEvent)) *Manager {
	return &Manager{
		sessions:   make(map[string]*session),
		onProgress: onProgress,
	}
}

func (m *Manager) CloseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		s.mu.Lock()
		if s.file != nil {
			_ = s.file.Close()
			s.file = nil
		}
		s.mu.Unlock()
	}
	m.sessions = make(map[string]*session)
}

func (m *Manager) InitReceive(req InitRequest, defaultDest, fromDevice string) (*InitResponse, error) {
	id := sanitizeID(req.TransferID)
	if id == "" {
		return nil, fmt.Errorf("missing transferId")
	}
	fileName := sanitizeFileName(req.FileName)
	if fileName == "" {
		return nil, fmt.Errorf("invalid fileName")
	}
	if req.TotalSize < 0 {
		return nil, fmt.Errorf("invalid totalSize")
	}
	pieceSize := req.PieceSize
	if pieceSize <= 0 || pieceSize > MaxPieceSize {
		pieceSize = DefaultPieceSize
	}
	totalPieces := int((req.TotalSize + pieceSize - 1) / pieceSize)
	if req.TotalSize == 0 {
		totalPieces = 1
	}

	destDir := strings.TrimSpace(req.DestDir)
	if destDir == "" {
		destDir = defaultDest
	}
	if rel := sanitizeRelDir(req.RelPath); rel != "" {
		destDir = filepath.Join(destDir, rel)
	}
	if err := os.MkdirAll(destDir, 0755); err != nil {
		destDir = defaultDest
		_ = os.MkdirAll(destDir, 0755)
	}

	partPath := filepath.Join(destDir, fmt.Sprintf(".aether-%s.part", id))
	metaPath := filepath.Join(destDir, fmt.Sprintf(".aether-%s.meta.json", id))

	m.mu.Lock()
	if existing, ok := m.sessions[id]; ok {
		m.mu.Unlock()
		existing.mu.Lock()
		defer existing.mu.Unlock()
		return buildInitResp(existing, true), nil
	}
	m.mu.Unlock()

	var meta diskMeta
	resumed := false
	if raw, err := os.ReadFile(metaPath); err == nil {
		var saved diskMeta
		if json.Unmarshal(raw, &saved) == nil &&
			saved.TransferID == id &&
			saved.TotalSize == req.TotalSize &&
			saved.PieceSize == pieceSize &&
			saved.TotalPieces == totalPieces &&
			len(saved.Received) == totalPieces {
			if _, statErr := os.Stat(partPath); statErr == nil {
				meta = saved
				resumed = true
			}
		}
	}

	if !resumed {
		meta = diskMeta{
			TransferID:  id,
			FileName:    fileName,
			DestDir:     destDir,
			TotalSize:   req.TotalSize,
			PieceSize:   pieceSize,
			TotalPieces: totalPieces,
			FromDevice:  fromDevice,
			Received:    make([]bool, totalPieces),
		}
	}

	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return nil, fmt.Errorf("open part file: %w", err)
	}
	if !resumed && req.TotalSize > 0 {
		if err := f.Truncate(req.TotalSize); err != nil {
			_ = f.Close()
			_ = os.Remove(partPath)
			return nil, fmt.Errorf("allocate disk space (%d bytes): %w", req.TotalSize, err)
		}
	}

	recCnt := 0
	var bytesDone int64
	for i, ok := range meta.Received {
		if ok {
			recCnt++
			bytesDone += pieceLen(i, req.TotalSize, pieceSize)
		}
	}

	sess := &session{
		meta:        meta,
		partPath:    partPath,
		metaPath:    metaPath,
		file:        f,
		receivedCnt: recCnt,
		bytesDone:   bytesDone,
		lastActive:  time.Now(),
	}
	_ = sess.saveMetaLocked()

	m.mu.Lock()
	m.sessions[id] = sess
	m.mu.Unlock()

	if m.onProgress != nil {
		m.onProgress(ProgressEvent{
			TransferID:    id,
			FileName:      fileName,
			FromDevice:    fromDevice,
			Direction:     "receive",
			TotalSize:     req.TotalSize,
			ReceivedBytes: bytesDone,
			PieceIndex:    -1,
			ReceivedCount: recCnt,
			TotalPieces:   totalPieces,
			State:         "active",
		})
	}

	return buildInitResp(sess, resumed), nil
}

func buildInitResp(s *session, resumed bool) *InitResponse {
	missing := make([]int, 0, s.meta.TotalPieces-s.receivedCnt)
	for i, ok := range s.meta.Received {
		if !ok {
			missing = append(missing, i)
		}
	}
	return &InitResponse{
		OK:            true,
		TransferID:    s.meta.TransferID,
		PieceSize:     s.meta.PieceSize,
		TotalPieces:   s.meta.TotalPieces,
		ReceivedCount: s.receivedCnt,
		MissingPieces: missing,
		Resumed:       resumed && s.receivedCnt > 0,
	}
}

func (m *Manager) WritePiece(transferID string, index int, expectedSHA256 string, body io.Reader) (*PieceResponse, error) {
	id := sanitizeID(transferID)
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok {
		return nil, ErrSessionNotFound
	}

	// Compute expected length & offset without holding session lock during network read
	s.mu.Lock()
	if index < 0 || index >= s.meta.TotalPieces || s.file == nil {
		s.mu.Unlock()
		return nil, ErrInvalidPiece
	}
	expectedLen := pieceLen(index, s.meta.TotalSize, s.meta.PieceSize)
	offset := int64(index) * s.meta.PieceSize
	f := s.file
	s.mu.Unlock()

	// Read piece bytes & verify SHA-256 concurrently across pieces!
	data, err := io.ReadAll(io.LimitReader(body, expectedLen+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != expectedLen {
		return nil, fmt.Errorf("%w: got %d bytes, want %d", ErrInvalidPiece, len(data), expectedLen)
	}

	sum := sha256.Sum256(data)
	sumHex := hex.EncodeToString(sum[:])
	if expectedSHA256 != "" && !strings.EqualFold(expectedSHA256, sumHex) {
		return nil, fmt.Errorf("%w: piece %d", ErrHashMismatch, index)
	}

	if len(data) > 0 {
		if _, err := f.WriteAt(data, offset); err != nil {
			return nil, fmt.Errorf("write piece %d: %w", index, err)
		}
	}

	s.mu.Lock()
	if !s.meta.Received[index] {
		s.meta.Received[index] = true
		s.receivedCnt++
		s.bytesDone += expectedLen
	}
	s.lastActive = time.Now()
	recCnt := s.receivedCnt
	totalPieces := s.meta.TotalPieces
	totalSize := s.meta.TotalSize
	bytesDone := s.bytesDone
	fileName := s.meta.FileName
	fromDev := s.meta.FromDevice
	// Persist metadata checkpoint every 4 pieces (or on final piece) to minimize disk overhead
	if recCnt%4 == 0 || recCnt == totalPieces {
		_ = s.saveMetaLocked()
	}
	s.mu.Unlock()

	if m.onProgress != nil {
		m.onProgress(ProgressEvent{
			TransferID:    id,
			FileName:      fileName,
			FromDevice:    fromDev,
			Direction:     "receive",
			TotalSize:     totalSize,
			ReceivedBytes: bytesDone,
			PieceIndex:    index,
			ReceivedCount: recCnt,
			TotalPieces:   totalPieces,
			State:         "active",
		})
	}

	return &PieceResponse{
		OK:            true,
		Index:         index,
		SHA256:        sumHex,
		ReceivedCount: recCnt,
		TotalPieces:   totalPieces,
	}, nil
}

func (m *Manager) CompleteReceive(transferID string) (*CompleteResponse, error) {
	id := sanitizeID(transferID)
	m.mu.Lock()
	s, ok := m.sessions[id]
	m.mu.Unlock()
	if !ok {
		return nil, ErrSessionNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.receivedCnt < s.meta.TotalPieces {
		return nil, fmt.Errorf("%w: %d/%d pieces", ErrIncomplete, s.receivedCnt, s.meta.TotalPieces)
	}
	if s.file != nil {
		_ = s.file.Sync()
		_ = s.file.Close()
		s.file = nil
	}

	finalPath := uniqueFilePath(filepath.Join(s.meta.DestDir, s.meta.FileName))
	if err := os.Rename(s.partPath, finalPath); err != nil {
		return nil, fmt.Errorf("finalize file: %w", err)
	}
	_ = os.Remove(s.metaPath)

	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()

	if m.onProgress != nil {
		m.onProgress(ProgressEvent{
			TransferID:    id,
			FileName:      filepath.Base(finalPath),
			FromDevice:    s.meta.FromDevice,
			Direction:     "receive",
			TotalSize:     s.meta.TotalSize,
			ReceivedBytes: s.meta.TotalSize,
			PieceIndex:    -1,
			ReceivedCount: s.meta.TotalPieces,
			TotalPieces:   s.meta.TotalPieces,
			State:         "done",
		})
	}

	return &CompleteResponse{
		OK:          true,
		TransferID:  id,
		FileName:    filepath.Base(finalPath),
		SavedPath:   finalPath,
		Size:        s.meta.TotalSize,
		TotalPieces: s.meta.TotalPieces,
	}, nil
}

func (m *Manager) CancelReceive(transferID string) {
	id := sanitizeID(transferID)
	m.mu.Lock()
	s, ok := m.sessions[id]
	delete(m.sessions, id)
	m.mu.Unlock()
	if !ok {
		return
	}
	s.mu.Lock()
	if s.file != nil {
		_ = s.file.Close()
		s.file = nil
	}
	_ = os.Remove(s.partPath)
	_ = os.Remove(s.metaPath)
	fn := s.meta.FileName
	fromDev := s.meta.FromDevice
	total := s.meta.TotalSize
	tp := s.meta.TotalPieces
	s.mu.Unlock()

	if m.onProgress != nil {
		m.onProgress(ProgressEvent{
			TransferID:  id,
			FileName:    fn,
			FromDevice:  fromDev,
			Direction:   "receive",
			TotalSize:   total,
			TotalPieces: tp,
			State:       "cancelled",
		})
	}
}

func (s *session) saveMetaLocked() error {
	b, err := json.Marshal(s.meta)
	if err != nil {
		return err
	}
	return os.WriteFile(s.metaPath, b, 0600)
}

func pieceLen(index int, totalSize, pieceSize int64) int64 {
	if totalSize == 0 {
		return 0
	}
	off := int64(index) * pieceSize
	rem := totalSize - off
	if rem > pieceSize {
		return pieceSize
	}
	if rem < 0 {
		return 0
	}
	return rem
}

func sanitizeID(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	s := b.String()
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

func sanitizeFileName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "." || name == ".." || name == "" || name == string(os.PathSeparator) {
		return ""
	}
	for _, bad := range []string{"<", ">", ":", `"`, "/", "\\", "|", "?", "*"} {
		name = strings.ReplaceAll(name, bad, "_")
	}
	return name
}

func sanitizeRelDir(rel string) string {
	rel = strings.ReplaceAll(rel, "\\", "/")
	parts := strings.Split(rel, "/")
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." || p == ".." {
			continue
		}
		if sp := sanitizeFileName(p); sp != "" {
			clean = append(clean, sp)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	return filepath.Join(clean...)
}

func uniqueFilePath(p string) string {
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return p
	}
	ext := filepath.Ext(p)
	base := strings.TrimSuffix(p, ext)
	for i := 1; i < 10000; i++ {
		cand := fmt.Sprintf("%s (%d)%s", base, i, ext)
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return fmt.Sprintf("%s_%d%s", base, time.Now().Unix(), ext)
}

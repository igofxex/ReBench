package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	defaultPTYIdleTimeout = 400 * time.Millisecond
	defaultPTYSendMaxWait = 10 * time.Second
	maxPTYBufferBytes     = 4 * 1024 * 1024
)

// PTYChunkCallback is invoked continuously as raw output chunks arrive from a PTY session.
type PTYChunkCallback func(sessionID string, chunk string)

type ptyBackend interface {
	io.ReadWriteCloser
	PID() int
	KillAndWait() error
}

type ptySession struct {
	id      string
	taskID  int64
	backend ptyBackend
	onChunk PTYChunkCallback

	mu         sync.Mutex
	buf        []byte
	totalBase  int64
	readCursor int64
	eof        bool
	notify     chan struct{}

	closing    chan struct{}
	readerDone chan struct{}
	done       chan struct{}
	closeOnce  sync.Once
}

// PTYManager manages interactive stateful PTY sessions keyed by sessionID and
// grouped by taskID for deterministic cleanup.
type PTYManager struct {
	mu       sync.RWMutex
	sessions map[string]*ptySession
}

// NewPTYManager creates an empty thread-safe PTYManager.
func NewPTYManager() *PTYManager {
	return &PTYManager{
		sessions: make(map[string]*ptySession),
	}
}

// Open spawns an interactive shell or debugger inside runDir, starts background
// chunk streaming, and returns any initial prompt output collected briefly.
func (m *PTYManager) Open(ctx context.Context, taskID int64, sessionID, command, runDir string, env []string, onChunk PTYChunkCallback) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if sessionID == "" {
		return "", fmt.Errorf("sessionID is required")
	}
	if runDir == "" {
		return "", fmt.Errorf("runDir is required")
	}
	absRunDir, err := filepath.Abs(runDir)
	if err != nil {
		return "", fmt.Errorf("resolve runDir: %w", err)
	}
	if err := os.MkdirAll(absRunDir, 0o755); err != nil {
		return "", fmt.Errorf("create runDir: %w", err)
	}

	m.mu.Lock()
	if _, exists := m.sessions[sessionID]; exists {
		m.mu.Unlock()
		return "", fmt.Errorf("pty session %q already exists", sessionID)
	}
	m.mu.Unlock()

	mergedEnv := append([]string{}, os.Environ()...)
	mergedEnv = append(mergedEnv, "TERM=xterm-256color", "REBENCH_RUN_DIR="+absRunDir)
	mergedEnv = append(mergedEnv, env...)

	backend, err := startPTYBackend(command, absRunDir, mergedEnv)
	if err != nil {
		return "", err
	}

	sess := &ptySession{
		id:         sessionID,
		taskID:     taskID,
		backend:    backend,
		onChunk:    onChunk,
		notify:     make(chan struct{}),
		closing:    make(chan struct{}),
		readerDone: make(chan struct{}),
		done:       make(chan struct{}),
	}

	m.mu.Lock()
	if _, exists := m.sessions[sessionID]; exists {
		m.mu.Unlock()
		_ = backend.KillAndWait()
		return "", fmt.Errorf("pty session %q already exists", sessionID)
	}
	m.sessions[sessionID] = sess
	m.mu.Unlock()

	go sess.readLoop()

	// Cancel watcher guarantees child process-group reaping when ctx expires.
	go func() {
		select {
		case <-ctx.Done():
			_ = m.Close(sessionID)
		case <-sess.closing:
		}
	}()

	// Collect brief initial output (e.g. shell or gdb prompt).
	initCtx, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
	defer cancel()
	initial := sess.collectFrom(initCtx, 0, nil, 150*time.Millisecond)

	sess.mu.Lock()
	sess.readCursor = sess.endOffsetLocked()
	sess.mu.Unlock()

	return initial, nil
}

// Send writes input to the PTY session (appending a newline if absent) and collects
// new output until expectRegex matches, output goes idle for idleTimeout, or ctx expires.
func (m *PTYManager) Send(ctx context.Context, sessionID, input, expectRegex string, idleTimeout time.Duration) (string, error) {
	sess, err := m.getSession(sessionID)
	if err != nil {
		return "", err
	}

	var re *regexp.Regexp
	if expectRegex != "" {
		re, err = regexp.Compile(expectRegex)
		if err != nil {
			return "", fmt.Errorf("invalid expectRegex: %w", err)
		}
	}

	if idleTimeout <= 0 {
		idleTimeout = defaultPTYIdleTimeout
	}

	waitCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		waitCtx, cancel = context.WithTimeout(ctx, defaultPTYSendMaxWait)
		defer cancel()
	}

	sess.mu.Lock()
	if sess.eof {
		sess.mu.Unlock()
		return "", fmt.Errorf("pty session %q is closed", sessionID)
	}
	startOffset := sess.endOffsetLocked()
	sess.mu.Unlock()

	payload := input
	if !strings.HasSuffix(payload, "\n") && !strings.HasSuffix(payload, "\r") {
		payload += "\n"
	}
	if _, err := sess.backend.Write([]byte(payload)); err != nil {
		return "", fmt.Errorf("write to pty session %q: %w", sessionID, err)
	}

	out := sess.collectFrom(waitCtx, startOffset, re, idleTimeout)

	sess.mu.Lock()
	sess.readCursor = sess.endOffsetLocked()
	sess.mu.Unlock()

	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return out, ctx.Err()
	}
	return out, nil
}

// Read returns all unread buffered output from the PTY session and advances the cursor.
func (m *PTYManager) Read(sessionID string) (string, error) {
	sess, err := m.getSession(sessionID)
	if err != nil {
		return "", err
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	data := sess.sliceFromLocked(sess.readCursor)
	sess.readCursor = sess.endOffsetLocked()
	return string(data), nil
}

// Close terminates the PTY session, kills its entire process group, and waits
// until the child process has been completely reaped.
func (m *PTYManager) Close(sessionID string) error {
	m.mu.RLock()
	sess, ok := m.sessions[sessionID]
	m.mu.RUnlock()
	if !ok {
		return nil
	}

	sess.shutdown()

	m.mu.Lock()
	if cur, exists := m.sessions[sessionID]; exists && cur == sess {
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()
	return nil
}

// CloseTask terminates and reaps all PTY sessions belonging to taskID.
func (m *PTYManager) CloseTask(taskID int64) {
	m.mu.RLock()
	var targets []*ptySession
	for _, sess := range m.sessions {
		if sess.taskID == taskID {
			targets = append(targets, sess)
		}
	}
	m.mu.RUnlock()

	closeSessions(targets)

	m.mu.Lock()
	for id, sess := range m.sessions {
		if sess.taskID == taskID {
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()
}

// CloseAll terminates and reaps every active PTY session in the manager.
func (m *PTYManager) CloseAll() {
	m.mu.RLock()
	targets := make([]*ptySession, 0, len(m.sessions))
	for _, sess := range m.sessions {
		targets = append(targets, sess)
	}
	m.mu.RUnlock()

	closeSessions(targets)

	m.mu.Lock()
	for id, sess := range m.sessions {
		for _, t := range targets {
			if sess == t {
				delete(m.sessions, id)
				break
			}
		}
	}
	m.mu.Unlock()
}

// ActivePIDs returns the OS PIDs of all currently registered PTY sessions.
func (m *PTYManager) ActivePIDs() []int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	pids := make([]int, 0, len(m.sessions))
	for _, sess := range m.sessions {
		if pid := sess.backend.PID(); pid > 0 {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (m *PTYManager) getSession(sessionID string) (*ptySession, error) {
	m.mu.RLock()
	sess, ok := m.sessions[sessionID]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("pty session %q not found", sessionID)
	}
	return sess, nil
}

func closeSessions(targets []*ptySession) {
	var wg sync.WaitGroup
	for _, sess := range targets {
		sess := sess
		wg.Add(1)
		go func() {
			defer wg.Done()
			sess.shutdown()
		}()
	}
	wg.Wait()
}

func (s *ptySession) shutdown() {
	s.closeOnce.Do(func() {
		close(s.closing)
		_ = s.backend.KillAndWait()
		<-s.readerDone
		close(s.done)
	})
	<-s.done
}

func (s *ptySession) readLoop() {
	defer close(s.readerDone)
	tmp := make([]byte, 4096)
	for {
		n, err := s.backend.Read(tmp)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, tmp[:n])
			s.appendBytes(chunk)
			if s.onChunk != nil {
				s.onChunk(s.id, string(chunk))
			}
		}
		if err != nil {
			s.markEOF()
			return
		}
	}
}

func (s *ptySession) appendBytes(chunk []byte) {
	s.mu.Lock()
	s.buf = append(s.buf, chunk...)
	if len(s.buf) > maxPTYBufferBytes {
		drop := len(s.buf) - maxPTYBufferBytes
		s.buf = append([]byte(nil), s.buf[drop:]...)
		s.totalBase += int64(drop)
		if s.readCursor < s.totalBase {
			s.readCursor = s.totalBase
		}
	}
	close(s.notify)
	s.notify = make(chan struct{})
	s.mu.Unlock()
}

func (s *ptySession) markEOF() {
	s.mu.Lock()
	if !s.eof {
		s.eof = true
		close(s.notify)
		s.notify = make(chan struct{})
	}
	s.mu.Unlock()
}

func (s *ptySession) endOffsetLocked() int64 {
	return s.totalBase + int64(len(s.buf))
}

func (s *ptySession) sliceFromLocked(offset int64) []byte {
	if offset < s.totalBase {
		offset = s.totalBase
	}
	start := int(offset - s.totalBase)
	if start >= len(s.buf) {
		return nil
	}
	out := make([]byte, len(s.buf)-start)
	copy(out, s.buf[start:])
	return out
}

func (s *ptySession) collectFrom(ctx context.Context, startOffset int64, re *regexp.Regexp, idleTimeout time.Duration) string {
	idleTimer := time.NewTimer(idleTimeout)
	defer idleTimer.Stop()

	for {
		s.mu.Lock()
		data := s.sliceFromLocked(startOffset)
		ch := s.notify
		eof := s.eof
		s.mu.Unlock()

		if re != nil && len(data) > 0 && re.Match(data) {
			return string(data)
		}
		if eof {
			return string(data)
		}

		select {
		case <-ch:
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(idleTimeout)
		case <-idleTimer.C:
			s.mu.Lock()
			data = s.sliceFromLocked(startOffset)
			s.mu.Unlock()
			return string(data)
		case <-ctx.Done():
			s.mu.Lock()
			data = s.sliceFromLocked(startOffset)
			s.mu.Unlock()
			return string(data)
		}
	}
}

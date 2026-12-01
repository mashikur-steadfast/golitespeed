package lsapi

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// WorkerSpec defines an lsphp worker group managed by the Supervisor.
type WorkerSpec struct {
	Name        string
	Binary      string
	Socket      string
	UID         uint32
	GID         uint32
	Children    int
	MaxIdleSecs int
}

// WorkerCount returns the configured process group size or the supervisor default.
func (spec WorkerSpec) WorkerCount() int {
	if spec.Children > 0 {
		return spec.Children
	}
	return 10
}

type managedWorker struct {
	spec   WorkerSpec
	cancel context.CancelFunc
}

// Supervisor spawns, monitors, and cleanly stops per-version / per-tenant lsphp processes.
type Supervisor struct {
	logger  *slog.Logger
	mu      sync.Mutex
	workers map[string]*managedWorker
	wg      sync.WaitGroup
}

// NewSupervisor creates an lsphp process supervisor.
func NewSupervisor(logger *slog.Logger) *Supervisor {
	return &Supervisor{
		logger:  logger,
		workers: make(map[string]*managedWorker),
	}
}

// Ensure starts and supervises an lsphp worker group if it is not already running.
func (s *Supervisor) Ensure(spec WorkerSpec) error {
	if spec.Binary == "" || spec.Socket == "" {
		return fmt.Errorf("lsphp binary and socket are required")
	}
	if _, err := os.Stat(spec.Binary); err != nil {
		return fmt.Errorf("lsphp binary %q not found: %w", spec.Binary, err)
	}
	if spec.MaxIdleSecs <= 0 {
		spec.MaxIdleSecs = 60
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.workers[spec.Socket]; exists {
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	mw := &managedWorker{spec: spec, cancel: cancel}
	s.workers[spec.Socket] = mw

	s.wg.Add(1)
	go s.runWorkerLoop(ctx, spec)
	return nil
}

func (s *Supervisor) runWorkerLoop(ctx context.Context, spec WorkerSpec) {
	defer s.wg.Done()
	backoff := 500 * time.Millisecond

	for {
		if ctx.Err() != nil {
			return
		}

		err := s.spawnAndWait(ctx, spec)
		if ctx.Err() != nil {
			return
		}
		if s.logger != nil {
			s.logger.Warn("lsphp worker exited, restarting", "name", spec.Name, "socket", spec.Socket, "error", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 5*time.Second {
			backoff *= 2
		}
	}
}

func (s *Supervisor) spawnAndWait(ctx context.Context, spec WorkerSpec) error {
	isUnix := strings.HasPrefix(spec.Socket, "/")
	if isUnix {
		if err := os.MkdirAll(filepath.Dir(spec.Socket), 0755); err != nil {
			return err
		}
		_ = os.Remove(spec.Socket)
	}

	network := "unix"
	if !isUnix {
		network = "tcp"
	}
	ln, err := net.Listen(network, spec.Socket)
	if err != nil {
		return fmt.Errorf("listen %s: %w", spec.Socket, err)
	}
	defer func() {
		_ = ln.Close()
		if isUnix {
			_ = os.Remove(spec.Socket)
		}
	}()

	if spec.UID == 0 && os.Geteuid() == 0 {
		spec.UID = 65534
		spec.GID = 65534
	}
	if isUnix {
		_ = os.Chmod(spec.Socket, 0666)
		if spec.UID > 0 || spec.GID > 0 {
			_ = os.Chown(spec.Socket, int(spec.UID), int(spec.GID))
		}
	}

	var sockFile *os.File
	switch l := ln.(type) {
	case *net.UnixListener:
		sockFile, err = l.File()
	case *net.TCPListener:
		sockFile, err = l.File()
	default:
		return fmt.Errorf("unsupported listener type")
	}
	if err != nil {
		return fmt.Errorf("listener fd: %w", err)
	}
	defer sockFile.Close()

	cmd := exec.CommandContext(ctx, spec.Binary)
	// Pass listening socket as fd 0 (LSAPI_SOCK_FILENO = 0), matching OpenLiteSpeed's workerExec.
	cmd.Stdin = sockFile
	cmd.Env = []string{
		"LSAPI_PADDING=leave_some_room_to_avoid_overwrite_important_env",
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"LSAPI_CHILDREN=" + strconv.Itoa(spec.WorkerCount()),
		"LSAPI_ACCEPT_NOTIFY=1", // Acknowledge new connections only, not every keep-alive request.
		"LSAPI_AVOID_FORK=200M",
		"LSAPI_PPID_NO_CHECK=1",
		"LSAPI_KEEP_LISTEN=2",
		"LSAPI_PGRP_MAX_IDLE=" + strconv.Itoa(spec.MaxIdleSecs),
	}
	// Use the operator's PHP ini and extension scan path (including OPcache)
	// without passing the entire Go server environment to tenant workers.
	for _, name := range [...]string{"LSPHPRC", "PHPRC", "PHP_INI_SCAN_DIR"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	setProcCreds(cmd, spec.UID, spec.GID)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start lsphp: %w", err)
	}
	if s.logger != nil {
		s.logger.Info("lsphp worker started", "name", spec.Name, "pid", cmd.Process.Pid, "socket", spec.Socket, "uid", spec.UID)
	}
	return cmd.Wait()
}

// Stop terminates all supervised lsphp worker groups gracefully.
func (s *Supervisor) Stop() {
	s.mu.Lock()
	for _, mw := range s.workers {
		mw.cancel()
	}
	s.workers = make(map[string]*managedWorker)
	s.mu.Unlock()
	s.wg.Wait()
}

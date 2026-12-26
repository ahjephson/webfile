//go:build linux

package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

type elevationRecoveryIdentity struct {
	Username string
	Home     string
}

const elevationRecoveryIdentityFile = "compression-recovery.json"

func writeElevationRecoveryIdentity(stateDir string, id elevationRecoveryIdentity) error {
	data, err := json.Marshal(id)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(stateDir, elevationRecoveryIdentityFile), data, 0600)
}

// LockElevatedState prevents recovery from running alongside a worker that
// survived its launcher's exit. The worker holds the lock until process exit.
func LockElevatedState(stateDir string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(stateDir, "worker.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func (s *Server) recoverStaleElevations(ctx context.Context) error {
	elevated := filepath.Join(s.WorkerDir, "elevated")
	entries, err := os.ReadDir(elevated)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	go func() {
		for _, entry := range entries {
			if !entry.IsDir() || !validToken(entry.Name()) || ctx.Err() != nil {
				continue
			}
			userDir := filepath.Join(elevated, entry.Name())
			if err := s.recoverElevation(ctx, userDir); err != nil {
				slog.Warn("recover prior elevated compression staging", "err", err)
			}
		}
	}()
	return nil
}

func (s *Server) recoverElevation(ctx context.Context, userDir string) error {
	stateDir := filepath.Join(userDir, "state")
	info, err := os.Lstat(stateDir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return errors.New("elevated recovery state is not private")
	}
	data, err := os.ReadFile(filepath.Join(stateDir, elevationRecoveryIdentityFile))
	if errors.Is(err, os.ErrNotExist) {
		// Workers predating compression receipts have nothing to recover.
		return os.RemoveAll(userDir)
	}
	if err != nil {
		return err
	}
	var id elevationRecoveryIdentity
	if err := json.Unmarshal(data, &id); err != nil {
		return err
	}
	if id.Username == "" || !filepath.IsAbs(id.Home) {
		return errors.New("invalid elevated recovery identity")
	}
	// Give the old worker time to exit after its parent received a signal.
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		lock, err := LockElevatedState(stateDir)
		if err == nil {
			_ = lock.Close()
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		select {
		case <-deadline.Done():
			return deadline.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	cmd := exec.CommandContext(deadline, s.Executable, "worker", "-config", s.ConfigPath, "-username", id.Username,
		"-home", id.Home, "-state-dir", stateDir, "-recover-compression")
	cmd.Dir = id.Home
	cmd.Env = append(os.Environ(), "HOME="+id.Home, "USER="+id.Username, "LOGNAME="+id.Username)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	return os.RemoveAll(userDir)
}

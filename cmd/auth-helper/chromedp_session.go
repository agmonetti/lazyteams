package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
)

type cdpSessionOptions struct {
	ExecPath      string
	UserDataDir   string
	Headless      bool
	PasswordStore string
	WindowWidth   int
	WindowHeight  int
}

type cdpSession struct {
	BrowserCtx  context.Context
	allocCancel context.CancelFunc
	ctxCancel   context.CancelFunc

	mu         sync.Mutex
	browserPID int
	closed     bool
}

var openCDPSessionFn = openCDPSession

func openCDPSession(parent context.Context, opts cdpSessionOptions) (*cdpSession, error) {
	if opts.UserDataDir == "" {
		return nil, errors.New("UserDataDir is required (Chrome 136+ refuses remote debugging on default profiles)")
	}
	if err := os.MkdirAll(opts.UserDataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create isolated user-data-dir: %w", err)
	}
	if err := os.Chmod(opts.UserDataDir, 0o700); err != nil {
		return nil, fmt.Errorf("chmod user-data-dir 0700: %w", err)
	}
	if opts.ExecPath == "" {
		return nil, errors.New("browser executable path is required")
	}

	width, height := opts.WindowWidth, opts.WindowHeight
	if width <= 0 {
		width = 1280
	}
	if height <= 0 {
		height = 800
	}

	passwordStore := opts.PasswordStore
	if passwordStore == "" && runtime.GOOS == "linux" {
		// Avoid OSCrypt v11 keyring loss in headless Linux renewals inside 0700 profile.
		passwordStore = "basic"
	}

	s := &cdpSession{}

	allocOpts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	allocOpts = append(allocOpts,
		chromedp.ExecPath(opts.ExecPath),
		chromedp.UserDataDir(opts.UserDataDir),
		chromedp.NoFirstRun,
		chromedp.NoDefaultBrowserCheck,
		chromedp.WindowSize(width, height),
		chromedp.Flag("lang", "en-US"),
		chromedp.Flag("disable-features", "Translate,MediaRouter"),
		chromedp.ModifyCmdFunc(func(cmd *exec.Cmd) {
			go func() {
				for i := 0; i < 100; i++ {
					if cmd.Process != nil && cmd.Process.Pid > 0 {
						s.mu.Lock()
						s.browserPID = cmd.Process.Pid
						s.mu.Unlock()
						return
					}
					time.Sleep(20 * time.Millisecond)
				}
			}()
		}),
	)

	if passwordStore != "" {
		allocOpts = append(allocOpts, chromedp.Flag("password-store", passwordStore))
	}

	if opts.Headless {
		allocOpts = append(allocOpts, chromedp.Flag("headless", "new"))
	} else {
		allocOpts = append(allocOpts, chromedp.VisibleWindow)
	}

	allocCtx, allocCancel := chromedp.NewExecAllocator(parent, allocOpts...)
	browserCtx, ctxCancel := chromedp.NewContext(allocCtx)

	s.BrowserCtx = browserCtx
	s.allocCancel = allocCancel
	s.ctxCancel = ctxCancel

	if err := chromedp.Do(browserCtx); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("launch browser: %w", err)
	}
	return s, nil
}

func (s *cdpSession) PID() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.browserPID
}

func (s *cdpSession) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	closeCtx, cancel := context.WithTimeout(s.BrowserCtx, 8*time.Second)
	defer cancel()
	err := chromedp.Cancel(closeCtx)
	s.ctxCancel()
	s.allocCancel()
	return err
}

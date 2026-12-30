package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"khodam/internal/harness"
	"khodam/internal/runner"
	"khodam/internal/store"
	"khodam/internal/web"
)

func existingDir(name, value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("-%s is required", name)
	}
	dir, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("invalid -%s %q: %w", name, value, err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("-%s %q is not an existing directory", name, dir)
	}
	// Sessions report their folder with links resolved; compare like with like.
	return filepath.EvalSymlinks(dir)
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := fs.String("listen", "", "address to listen on, loopback only, e.g. 127.0.0.1:7070 (required)")
	workspace := fs.String("workspace", "", "directory under which the repositories live (required)")
	data := fs.String("data", "", "existing directory inside a git repository for item files and logs (required)")
	uploads := fs.String("uploads", "", "existing directory, outside any repository, for images dropped into the page (required)")
	coordinatorRepo := fs.String("coordinator-repo", "", "repository the coordinator session lives in, relative to the workspace (required)")
	coordinatorFile := fs.String("coordinator-instructions", "", "file with the coordinator's instructions (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *listen == "" {
		return errors.New("-listen is required")
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		return fmt.Errorf("invalid -listen %q: %w", *listen, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		// The page gives a terminal on this machine and has no login.
		return fmt.Errorf("-listen %q must be a loopback address", *listen)
	}
	workspaceDir, err := existingDir("workspace", *workspace)
	if err != nil {
		return err
	}
	dataDir, err := existingDir("data", *data)
	if err != nil {
		return err
	}
	uploadDir, err := existingDir("uploads", *uploads)
	if err != nil {
		return err
	}
	if *coordinatorRepo == "" {
		return errors.New("-coordinator-repo is required")
	}
	if _, err := os.Stat(filepath.Join(workspaceDir, *coordinatorRepo, ".git")); err != nil {
		return fmt.Errorf("-coordinator-repo %q is not a git repository under the workspace", *coordinatorRepo)
	}
	if *coordinatorFile == "" {
		return errors.New("-coordinator-instructions is required")
	}
	instructions, err := filepath.Abs(*coordinatorFile)
	if err != nil {
		return err
	}
	if _, err := os.Stat(instructions); err != nil {
		return fmt.Errorf("-coordinator-instructions: %w", err)
	}
	bin, err := exec.LookPath("claude")
	if err != nil {
		return fmt.Errorf("claude executable not found in PATH: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}

	claude := runner.Claude{Bin: bin, Workspace: workspaceDir, ProjectsDir: filepath.Join(home, ".claude", "projects")}
	st := store.Store{Dir: dataDir}
	if err := st.Init(); err != nil {
		return err
	}
	h := &harness.Harness{Store: st, Runner: claude, CoordinatorRepo: *coordinatorRepo, Now: time.Now}

	handler, err := web.Server{Harness: h, Claude: claude, UploadDir: uploadDir}.Handler()
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	url := "http://" + *listen
	slog.Info("listening", "url", url, "claude", bin, "data", dataDir)

	go func() {
		first := fmt.Sprintf("You are the coordinator of the khodam work harness. Read %s and follow it. "+
			"The harness command for this run is: %s -url %s  Reply with one line saying you are ready, then wait.",
			instructions, self, url)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := h.EnsureCoordinator(ctx, first); err != nil {
			slog.Error("start coordinator", "error", err)
		}
	}()

	return http.Serve(ln, handler)
}

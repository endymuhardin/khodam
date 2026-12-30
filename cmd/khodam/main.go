package main

import (
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"

	"khodam/internal/runner"
	"khodam/internal/web"
)

func main() {
	listen := flag.String("listen", "", "address to listen on, loopback only, e.g. 127.0.0.1:7070 (required)")
	uploads := flag.String("uploads", "", "existing directory, outside any repository, for images dropped into the page (required)")
	workspace := flag.String("workspace", "", "directory under which the repositories live (required)")
	flag.Parse()

	if *listen == "" {
		slog.Error("-listen is required")
		os.Exit(2)
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		slog.Error("invalid -listen", "value", *listen, "error", err)
		os.Exit(2)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		// The page gives a terminal on this machine and has no login.
		slog.Error("-listen must be a loopback address", "value", *listen)
		os.Exit(2)
	}
	if *uploads == "" {
		slog.Error("-uploads is required")
		os.Exit(2)
	}
	uploadDir, err := filepath.Abs(*uploads)
	if err != nil {
		slog.Error("invalid -uploads", "value", *uploads, "error", err)
		os.Exit(2)
	}
	if info, err := os.Stat(uploadDir); err != nil || !info.IsDir() {
		slog.Error("-uploads is not an existing directory", "value", uploadDir, "error", err)
		os.Exit(2)
	}
	if *workspace == "" {
		slog.Error("-workspace is required")
		os.Exit(2)
	}
	workspaceDir, err := filepath.Abs(*workspace)
	if err != nil {
		slog.Error("invalid -workspace", "value", *workspace, "error", err)
		os.Exit(2)
	}
	if info, err := os.Stat(workspaceDir); err != nil || !info.IsDir() {
		slog.Error("-workspace is not an existing directory", "value", workspaceDir, "error", err)
		os.Exit(2)
	}
	bin, err := exec.LookPath("claude")
	if err != nil {
		slog.Error("claude executable not found in PATH", "error", err)
		os.Exit(1)
	}

	handler, err := web.Server{Claude: runner.Claude{Bin: bin, Workspace: workspaceDir}, UploadDir: uploadDir}.Handler()
	if err != nil {
		slog.Error("build handler", "error", err)
		os.Exit(1)
	}
	slog.Info("listening", "url", "http://"+*listen, "claude", bin)
	if err := http.ListenAndServe(*listen, handler); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

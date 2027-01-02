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

	"github.com/endymuhardin/khodam/internal/harness"
	"github.com/endymuhardin/khodam/internal/runner"
	"github.com/endymuhardin/khodam/internal/store"
	"github.com/endymuhardin/khodam/internal/web"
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
	uploadsKeep := fs.String("uploads-keep", "", "how long a stored image is kept before it is removed, e.g. 24h (required)")
	usageFile := fs.String("usage", "", "file, in an existing directory outside any repository, in which sessions report the Claude plan's usage (required)")
	usageProbe := fs.String("usage-probe", "", "how often a small session takes a one-word turn to refresh the plan usage, e.g. 10m, or off (required)")
	coordinatorRepo := fs.String("coordinator-repo", "", "repository the coordinator session lives in, relative to the workspace (required)")
	coordinatorFile := fs.String("coordinator-instructions", "", "file with the coordinator's instructions (required)")
	contextFile := fs.String("coordinator-context", "", "file, in an existing directory outside any repository, to which the server writes what the coordinator is told at its start; the coordinator is given it again after /clear and compaction (required)")
	rulesFile := fs.String("rules", "", "file with the load limit, weights, late hour, fade times and item values (required)")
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
	if *uploadsKeep == "" {
		return errors.New("-uploads-keep is required")
	}
	keep, err := time.ParseDuration(*uploadsKeep)
	if err != nil {
		return fmt.Errorf("invalid -uploads-keep %q: %w", *uploadsKeep, err)
	}
	if keep <= 0 {
		return fmt.Errorf("-uploads-keep %q must be longer than zero", *uploadsKeep)
	}
	if *usageFile == "" {
		return errors.New("-usage is required")
	}
	usageDir, err := existingDir("usage", filepath.Dir(*usageFile))
	if err != nil {
		return fmt.Errorf("the directory of %w", err)
	}
	usagePath := filepath.Join(usageDir, filepath.Base(*usageFile))
	var probeEvery time.Duration
	switch *usageProbe {
	case "":
		return errors.New("-usage-probe is required: a duration or off")
	case "off":
	default:
		if probeEvery, err = time.ParseDuration(*usageProbe); err != nil {
			return fmt.Errorf("invalid -usage-probe %q: %w", *usageProbe, err)
		}
		if probeEvery <= 0 {
			return fmt.Errorf("-usage-probe %q must be longer than zero, or off", *usageProbe)
		}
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
	if *contextFile == "" {
		return errors.New("-coordinator-context is required")
	}
	contextDir, err := existingDir("coordinator-context", filepath.Dir(*contextFile))
	if err != nil {
		return fmt.Errorf("the directory of %w", err)
	}
	contextPath := filepath.Join(contextDir, filepath.Base(*contextFile))
	if *rulesFile == "" {
		return errors.New("-rules is required")
	}
	rules, err := harness.ReadRules(*rulesFile)
	if err != nil {
		return fmt.Errorf("-rules: %w", err)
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

	claude := runner.Claude{Bin: bin, Workspace: workspaceDir, ProjectsDir: filepath.Join(home, ".claude", "projects"),
		Self: self, UsageFile: usagePath}
	st := store.Store{Dir: dataDir, Values: rules.Values}
	if err := st.Init(); err != nil {
		return err
	}
	h := &harness.Harness{Store: st, Runner: claude, CoordinatorRepo: *coordinatorRepo, Rules: rules, Now: time.Now}

	server := web.Server{Harness: h, Claude: claude, UploadDir: uploadDir, UploadKeep: keep}
	handler, err := server.Handler()
	if err != nil {
		return err
	}
	// A stored image that cannot be removed is a reason not to start.
	if err := server.SweepUploads(time.Now()); err != nil {
		return fmt.Errorf("clean up -uploads: %w", err)
	}
	go func() {
		for range time.Tick(min(keep, time.Minute)) {
			if err := server.SweepUploads(time.Now()); err != nil {
				slog.Error("clean up uploads", "error", err)
			}
		}
	}()
	if probeEvery > 0 {
		go func() {
			for {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				if err := h.ProbeUsageIfStale(ctx, probeEvery); err != nil {
					slog.Error("usage probe", "error", err)
				}
				cancel()
				time.Sleep(probeEvery)
			}
		}()
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	url := "http://" + *listen
	slog.Info("listening", "url", url, "claude", bin, "data", dataDir)

	// The coordinator loses its first message when its conversation is
	// cleared or compacted; the file is where its session reads it again.
	// Written once the address is held, so that a start refused for a busy
	// address leaves the running server's file alone.
	told := fmt.Sprintf("You are the coordinator of the khodam work harness. Read %s and follow it. "+
		"The harness command for this run is: %s -url %s", instructions, self, url)
	if err := os.WriteFile(contextPath, []byte(told+"\n"), 0o644); err != nil {
		return fmt.Errorf("write -coordinator-context: %w", err)
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := h.EnsureCoordinator(ctx, told+"  Reply with one line saying you are ready, then wait.", contextPath); err != nil {
			slog.Error("start coordinator", "error", err)
		}
	}()

	return http.Serve(ln, handler)
}

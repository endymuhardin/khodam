// Package web serves the page and relays a session's terminal to the browser.
package web

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty"

	"khodam/internal/runner"
)

//go:embed static
var staticFiles embed.FS

type Server struct {
	Claude runner.Claude
	// UploadDir receives images dropped or pasted into the page. It must
	// exist and must lie outside any repository.
	UploadDir string
}

const maxUpload = 20 << 20

var imageExt = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

func (s Server) Handler() (http.Handler, error) {
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	files := http.FileServer(http.FS(static))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		// The page changes with every build; a cached copy shows stale behaviour.
		w.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/sessions", s.sessions)
	mux.HandleFunc("GET /ws/attach", s.attach)
	mux.HandleFunc("POST /api/uploads", s.upload)
	mux.HandleFunc("GET /api/repos", s.repos)
	mux.HandleFunc("POST /api/workers", s.startWorker)
	mux.HandleFunc("POST /api/workers/{id}/stop", s.stopWorker)
	return mux, nil
}

func (s Server) sessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.Claude.List(r.Context())
	if err != nil {
		slog.Error("list sessions", "error", err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, sessions)
}

// sameOrigin refuses a state-changing request that does not come from the
// page this server serves.
func sameOrigin(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Origin") == "http://"+r.Host {
		return true
	}
	slog.Error("request refused: foreign origin", "path", r.URL.Path, "origin", r.Header.Get("Origin"))
	http.Error(w, "foreign origin", http.StatusForbidden)
	return false
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("write response", "error", err)
	}
}

func (s Server) repos(w http.ResponseWriter, r *http.Request) {
	repos, err := s.Claude.Repos()
	if err != nil {
		slog.Error("list repositories", "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, repos)
}

func (s Server) startWorker(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(w, r) {
		return
	}
	var req struct {
		Repo        string `json:"repo"`
		Task        string `json:"task"`
		Instruction string `json:"instruction"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		slog.Error("bad start request", "error", err)
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	id, err := s.Claude.Start(r.Context(), req.Repo, req.Task, req.Instruction)
	if err != nil {
		slog.Error("start worker", "repo", req.Repo, "task", req.Task, "error", err)
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	slog.Info("started worker", "repo", req.Repo, "task", req.Task, "id", id)
	writeJSON(w, map[string]string{"id": id})
}

func (s Server) stopWorker(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(w, r) {
		return
	}
	id := r.PathValue("id")
	if err := s.Claude.Stop(r.Context(), id); err != nil {
		slog.Error("stop worker", "id", id, "error", err)
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	slog.Info("stopped worker", "id", id)
	writeJSON(w, map[string]string{"id": id})
}

// upload stores one image and answers with its absolute path, which the page
// then types into the session, as dragging a file into a terminal does.
func (s Server) upload(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(w, r) {
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxUpload))
	if err != nil {
		slog.Error("read upload", "error", err)
		http.Error(w, "cannot read upload: "+err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	kind := http.DetectContentType(data)
	ext, ok := imageExt[kind]
	if !ok {
		slog.Error("upload refused: not a supported image", "detected", kind)
		http.Error(w, "not a supported image: "+kind, http.StatusUnsupportedMediaType)
		return
	}
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		slog.Error("random name", "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	name := time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(suffix) + ext
	path := filepath.Join(s.UploadDir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		slog.Error("store upload", "path", path, "error", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	slog.Info("stored upload", "path", path, "bytes", len(data))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"path": path})
}

// titlePattern matches a terminal title sequence. The runner sets the title
// to "... claude agents" when its client leaves a session for its own
// session browser, which happens on /exit and on the left arrow.
var titlePattern = regexp.MustCompile("\\x1b\\][02];([^\\x07\\x1b]*)(?:\\x07|\\x1b\\\\)")

func showsSessionBrowser(output []byte) bool {
	for _, m := range titlePattern.FindAllSubmatch(output, -1) {
		if strings.HasSuffix(string(m[1]), "claude agents") {
			return true
		}
	}
	return false
}

type control struct {
	Type string `json:"type"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

// attach runs `claude attach <id>` in a pseudo-terminal and relays it over a
// WebSocket. Binary frames carry terminal bytes in both directions; text
// frames from the browser carry control messages. Closing the socket ends
// the attach process only; the background session keeps running.
func (s Server) attach(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	cmd, err := s.Claude.AttachCommand(r.Context(), id)
	if err != nil {
		slog.Error("attach refused", "id", id, "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Accept rejects a cross-origin handshake: no OriginPatterns are set, so
	// only a page served by this server may open a terminal.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		slog.Error("websocket accept", "error", err)
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)

	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	tty, err := pty.Start(cmd)
	if err != nil {
		slog.Error("start attach", "id", id, "error", err)
		conn.Close(websocket.StatusInternalError, "cannot start attach: "+err.Error())
		return
	}
	slog.Info("attached", "id", id, "pid", cmd.Process.Pid)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// closeWith ends the view once, telling the page why.
	var once sync.Once
	closeWith := func(reason string) {
		once.Do(func() {
			slog.Info("closing view", "id", id, "reason", reason)
			conn.Close(websocket.StatusNormalClosure, reason)
			cancel()
		})
	}

	go func() {
		defer cancel()
		buf := make([]byte, 32*1024)
		var tail []byte
		for {
			n, err := tty.Read(buf)
			if n > 0 {
				// A title sequence may be split across two reads.
				scan := append(tail, buf[:n]...)
				if showsSessionBrowser(scan) {
					// Leaving a session from inside ends it, as /exit does
					// in a plain terminal. To leave one running, select
					// another session in the page instead.
					stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
					err := s.Claude.Stop(stopCtx, id)
					stopCancel()
					if err != nil {
						slog.Error("stop session after exit", "id", id, "error", err)
						closeWith("detached")
						return
					}
					closeWith("session ended")
					return
				}
				tail = append(tail[:0], scan[max(0, len(scan)-256):]...)
				if werr := conn.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) && !errors.Is(err, syscall.EIO) {
					slog.Error("read terminal", "id", id, "error", err)
				}
				return
			}
		}
	}()

	// End the view when the session's process ends.
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				running, err := s.Claude.Running(ctx, id)
				if err != nil {
					if ctx.Err() == nil {
						slog.Error("watch session", "id", id, "error", err)
					}
					continue
				}
				if !running {
					closeWith("session ended")
					return
				}
			}
		}
	}()

	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			break
		}
		if kind == websocket.MessageBinary {
			if _, err := tty.Write(data); err != nil {
				slog.Error("write terminal", "id", id, "error", err)
				break
			}
			continue
		}
		var msg control
		if err := json.Unmarshal(data, &msg); err != nil {
			slog.Error("bad control message", "id", id, "error", err)
			conn.Close(websocket.StatusUnsupportedData, "bad control message")
			break
		}
		if msg.Type != "resize" || msg.Cols == 0 || msg.Rows == 0 {
			slog.Error("unknown control message", "id", id, "type", msg.Type)
			conn.Close(websocket.StatusUnsupportedData, "unknown control message")
			break
		}
		if err := pty.Setsize(tty, &pty.Winsize{Cols: msg.Cols, Rows: msg.Rows}); err != nil {
			slog.Error("resize terminal", "id", id, "error", err)
		}
	}

	cancel()
	tty.Close()
	// Ending the attach client leaves the background session running.
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		slog.Error("signal attach process", "id", id, "error", err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		slog.Error("attach process did not exit, killing", "id", id, "pid", cmd.Process.Pid)
		cmd.Process.Kill()
		<-done
	}
	closeWith("")
	slog.Info("detached", "id", id)
}

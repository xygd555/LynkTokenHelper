package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed assets/webui.html
var webUIHTML []byte

type webCommandRequest struct {
	Action string      `json:"action"`
	Input  actionInput `json:"input"`
}

type webUpdateInfo struct {
	LatestVersion string `json:"latest_version"`
	Notes         string `json:"notes"`
}

type webServer struct {
	app           *app
	listener      net.Listener
	commands      *json.Encoder
	commandsMu    sync.Mutex
	commandsPipe  io.WriteCloser
	snapshotMu    sync.Mutex
	snapshot      coreSnapshot
	snapshotReady chan struct{}
	requestID     int64
	lastSeen      atomic.Int64
	done          chan struct{}
	stopOnce      sync.Once
}

// 双击启动后没有终端可以按 Ctrl+C，网页停止轮询一段时间后自动退出。
var (
	webIdleTimeout = 2 * time.Minute
	webIdleCheck   = 5 * time.Second
)

func runWeb(app *app, listener net.Listener) error {
	commandReader, commandWriter := io.Pipe()
	snapshotReader, snapshotWriter := io.Pipe()
	server := &webServer{
		app:           app,
		commandsPipe:  commandWriter,
		commands:      json.NewEncoder(commandWriter),
		snapshotReady: make(chan struct{}, 1),
		done:          make(chan struct{}),
	}
	server.touch()
	coreDone := make(chan struct{})
	go func() {
		defer close(coreDone)
		_ = runCore(app, commandReader, snapshotWriter)
	}()
	go server.readSnapshots(snapshotReader)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", server.handleIndex)
	mux.HandleFunc("GET /api/state", server.handleState)
	mux.HandleFunc("POST /api/command", server.handleCommand)
	mux.HandleFunc("POST /api/select", server.handleSelect)
	mux.HandleFunc("POST /api/close", server.handleClose)
	mux.HandleFunc("GET /api/update", server.handleUpdate)
	server.listener = listener
	address := "http://" + listener.Addr().String()
	addressFile := webAddressPath(app.dir)
	_ = os.WriteFile(addressFile, []byte(address), 0600)
	defer os.Remove(addressFile)
	fmt.Println("本地网页界面已启动：" + address)
	if err := openBrowser(address); err != nil {
		fmt.Println("请手动打开：" + address)
	}
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	served := make(chan error, 1)
	go func() { served <- httpServer.Serve(listener) }()
	ticker := time.NewTicker(webIdleCheck)
	defer ticker.Stop()
	for {
		select {
		case err := <-served:
			return err
		case <-coreDone:
			server.stop()
		case <-ticker.C:
			if time.Since(time.Unix(0, server.lastSeen.Load())) > webIdleTimeout {
				server.stop()
			}
		case <-server.done:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := httpServer.Shutdown(ctx)
			cancel()
			if err == context.DeadlineExceeded {
				err = httpServer.Close()
			}
			_ = commandWriter.Close()
			_ = snapshotWriter.Close()
			if err != nil && err != http.ErrServerClosed {
				return err
			}
			return nil
		}
	}
}

func (s *webServer) stop() { s.stopOnce.Do(func() { close(s.done) }) }

func (s *webServer) touch() { s.lastSeen.Store(time.Now().UnixNano()) }

func webAddressPath(dir string) string { return filepath.Join(dir, "web-address.txt") }

// 再次双击时不重复启动内核，直接打开已在运行的界面。
func openExistingWeb(dir string) bool {
	raw, err := os.ReadFile(webAddressPath(dir))
	if err != nil {
		return false
	}
	address := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(address, "http://127.0.0.1:") || strings.ContainsAny(address, " \t\r\n\"'") {
		return false
	}
	client := &http.Client{Timeout: 2 * time.Second}
	response, err := client.Get(address + "/api/state")
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	return openBrowser(address) == nil
}

func (s *webServer) readSnapshots(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		var snapshot coreSnapshot
		if json.Unmarshal(scanner.Bytes(), &snapshot) != nil || snapshot.Type != "snapshot" {
			continue
		}
		s.snapshotMu.Lock()
		s.snapshot = snapshot
		s.snapshotMu.Unlock()
		select {
		case s.snapshotReady <- struct{}{}:
		default:
		}
	}
}

func (s *webServer) currentSnapshot() coreSnapshot {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	return s.snapshot
}

func (s *webServer) send(request coreRequest) error {
	s.commandsMu.Lock()
	defer s.commandsMu.Unlock()
	request.ID = atomic.AddInt64(&s.requestID, 1)
	return s.commands.Encode(request)
}

func (s *webServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	s.touch()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(webUIHTML)
}

func (s *webServer) handleState(w http.ResponseWriter, r *http.Request) {
	s.touch()
	if r.URL.Query().Get("wait") == "1" {
		select {
		case <-s.snapshotReady:
		case <-time.After(2 * time.Second):
		}
	}
	snapshot := s.currentSnapshot()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(snapshot)
}

func (s *webServer) handleCommand(w http.ResponseWriter, r *http.Request) {
	var request webCommandRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Action == "" {
		http.Error(w, "请求格式无效", http.StatusBadRequest)
		return
	}
	if err := s.send(coreRequest{Type: "command", Action: request.Action, Input: request.Input}); err != nil {
		http.Error(w, "无法发送指令", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (s *webServer) handleSelect(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Selected int `json:"selected"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Selected < 0 {
		http.Error(w, "选择无效", http.StatusBadRequest)
		return
	}
	if err := s.send(coreRequest{Type: "select", Selected: request.Selected}); err != nil {
		http.Error(w, "无法发送选择", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (s *webServer) handleClose(w http.ResponseWriter, r *http.Request) {
	if err := s.send(coreRequest{Type: "close"}); err != nil {
		http.Error(w, "无法发送退出指令", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (s *webServer) handleUpdate(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/xygd555/LynkTokenHelper/releases/latest", nil)
	if err != nil {
		http.Error(w, "无法检查更新", http.StatusInternalServerError)
		return
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		http.Error(w, "无法连接 GitHub", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		http.Error(w, "GitHub 返回异常", http.StatusBadGateway)
		return
	}
	var release struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
	}
	if err := json.NewDecoder(response.Body).Decode(&release); err != nil {
		http.Error(w, "更新信息无效", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(webUpdateInfo{LatestVersion: release.TagName, Notes: release.Body})
}

var openBrowser = defaultOpenBrowser

func defaultOpenBrowser(address string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", address).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", address).Start()
	default:
		return fmt.Errorf("当前平台不支持自动打开浏览器")
	}
}

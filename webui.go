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
	"os/exec"
	"runtime"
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
}

func runWeb(app *app, listener net.Listener) error {
	commandReader, commandWriter := io.Pipe()
	snapshotReader, snapshotWriter := io.Pipe()
	server := &webServer{
		app:           app,
		commandsPipe:  commandWriter,
		commands:      json.NewEncoder(commandWriter),
		snapshotReady: make(chan struct{}, 1),
	}
	go func() { _ = runCore(app, commandReader, snapshotWriter) }()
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
	fmt.Println("本地网页界面已启动：" + address)
	if err := openBrowser(address); err != nil {
		fmt.Println("请手动打开：" + address)
	}
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	return httpServer.Serve(listener)
}

func (s *webServer) readSnapshots(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		var snapshot coreSnapshot
		if json.Unmarshal(scanner.Bytes(), &snapshot) != nil {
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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(webUIHTML)
}

func (s *webServer) handleState(w http.ResponseWriter, r *http.Request) {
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

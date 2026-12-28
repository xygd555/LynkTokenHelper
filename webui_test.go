package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func webTestGet(t *testing.T, url string) string {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s returned %d", url, response.StatusCode)
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func webTestState(t *testing.T, base string, wait bool) coreSnapshot {
	t.Helper()
	url := base + "/api/state"
	if wait {
		url += "?wait=1"
	}
	raw := webTestGet(t, url)
	var snapshot coreSnapshot
	if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
		t.Fatalf("invalid state response: %v", err)
	}
	return snapshot
}

func webTestWaitState(t *testing.T, base string, ready func(coreSnapshot) bool) coreSnapshot {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last coreSnapshot
	for time.Now().Before(deadline) {
		last = webTestState(t, base, true)
		if ready(last) {
			return last
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("state did not become ready: %+v", last)
	return last
}

func webTestCommand(t *testing.T, base, action string) {
	t.Helper()
	body, _ := json.Marshal(webCommandRequest{Action: action})
	response, err := http.Post(base+"/api/command", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("command %s returned %d", action, response.StatusCode)
	}
}

func TestWebUIReadsSyntheticCache(t *testing.T) {
	root := t.TempDir()
	future := time.Now().Add(time.Hour).Unix()
	appid := "wx4e8c1172fe132106"
	storage := filepath.Join(root, "applet", "local", appid, "usrmmkvstorage0")
	if err := os.MkdirAll(storage, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestMMKV(t, storage, appid, appid, map[string][]byte{"login": testTokenJSON(future)}, nil)

	previousBases := discoverWeChatBases
	discoverWeChatBases = func() []string { return []string{root} }
	defer func() { discoverWeChatBases = previousBases }()
	previousBrowser := openBrowser
	openBrowser = func(string) error { return nil }
	defer func() { openBrowser = previousBrowser }()

	app := newApp(t.TempDir(), "", testCA(t))
	defer app.cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runWeb(app, listener) }()
	defer func() {
		_ = listener.Close()
		<-done
	}()
	base := "http://" + listener.Addr().String()

	webTestWaitState(t, base, func(snapshot coreSnapshot) bool { return true })
	webTestCommand(t, base, "capture/local")
	webTestWaitState(t, base, func(snapshot coreSnapshot) bool { return snapshot.State.LocalOnly })
	webTestCommand(t, base, "read")
	state := webTestWaitState(t, base, func(snapshot coreSnapshot) bool { return snapshot.Token == testToken() })
	if len(state.State.Candidates) != 1 || state.State.Candidates[0].Source != "微信缓存" {
		t.Fatalf("unexpected web candidates: %#v", state.State.Candidates)
	}
	page := webTestGet(t, base+"/")
	if !strings.Contains(page, "读取缓存") || !strings.Contains(page, "仅本地获取") {
		t.Fatal("web page misses core controls")
	}
}

func TestWebUIRejectsInvalidCommand(t *testing.T) {
	previousBrowser := openBrowser
	openBrowser = func(string) error { return nil }
	defer func() { openBrowser = previousBrowser }()
	app := newApp(t.TempDir(), "", testCA(t))
	defer app.cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runWeb(app, listener) }()
	defer func() {
		_ = listener.Close()
		<-done
	}()
	base := "http://" + listener.Addr().String()
	webTestWaitState(t, base, func(snapshot coreSnapshot) bool { return true })
	response, err := http.Post(base+"/api/command", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid command returned %d", response.StatusCode)
	}
}

func TestWebUIStopsAfterCloseAndReusesRunningInstance(t *testing.T) {
	previousBrowser := openBrowser
	opened := make(chan string, 8)
	openBrowser = func(address string) error {
		opened <- address
		return nil
	}
	defer func() { openBrowser = previousBrowser }()

	dir := t.TempDir()
	app := newApp(dir, "", testCA(t))
	defer app.cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runWeb(app, listener) }()
	base := "http://" + listener.Addr().String()
	webTestWaitState(t, base, func(coreSnapshot) bool { return true })

	if !openExistingWeb(dir) {
		t.Fatal("再次双击应复用已运行的界面")
	}
	openedCount := 0
	for len(opened) > 0 {
		address := <-opened
		if address != base {
			t.Fatalf("unexpected opened address %q", address)
		}
		openedCount++
	}
	if openedCount < 2 {
		t.Fatalf("再次双击未打开已运行界面，打开次数 %d", openedCount)
	}
	idleConnection, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer idleConnection.Close()
	response, err := http.Post(base+"/api/close", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("退出后网页服务返回错误：%v", err)
		}
	case <-time.After(15 * time.Second):
		_ = listener.Close()
		t.Fatal("点击退出后网页服务未停止")
	}
	if _, err := os.Stat(webAddressPath(dir)); !os.IsNotExist(err) {
		t.Fatal("退出后应清理网页地址文件")
	}
}

func TestWebUIStopsWhenPageStopsPolling(t *testing.T) {
	previousTimeout, previousCheck := webIdleTimeout, webIdleCheck
	webIdleTimeout, webIdleCheck = 200*time.Millisecond, 50*time.Millisecond
	defer func() { webIdleTimeout, webIdleCheck = previousTimeout, previousCheck }()
	previousBrowser := openBrowser
	openBrowser = func(string) error { return nil }
	defer func() { openBrowser = previousBrowser }()

	app := newApp(t.TempDir(), "", testCA(t))
	defer app.cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runWeb(app, listener) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("空闲退出返回错误：%v", err)
		}
	case <-time.After(15 * time.Second):
		_ = listener.Close()
		t.Fatal("网页关闭后工具未自动退出")
	}
}

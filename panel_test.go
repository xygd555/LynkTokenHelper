package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
)

const testCaptchaJSON = `{"captcha_id":"test-challenge","image":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+j4uoAAAAASUVORK5CYII=","expires_in":180}`

func TestPanelLoginAndImportUseSessionAndCSRF(t *testing.T) {
	imports := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/auth/captcha":
			_, _ = w.Write([]byte(testCaptchaJSON))
		case "/api/auth/login":
			var input map[string]string
			_ = json.NewDecoder(r.Body).Decode(&input)
			if input["username"] != "tester" || input["password"] != "test-password" ||
				input["captcha_id"] != "test-challenge" || input["captcha_code"] != "a2b3" {
				t.Error("login payload lost")
			}
			http.SetCookie(w, &http.Cookie{Name: "lynk_session", Value: "session-test", Path: "/", HttpOnly: true})
			_, _ = w.Write([]byte(`{"csrf_token":"csrf-test"}`))
		case "/api/auth/me":
			cookie, err := r.Cookie("lynk_session")
			if err != nil || cookie.Value != "session-test" {
				t.Error("missing session")
			}
			_, _ = w.Write([]byte(`{"username":"tester","entitlement":{"active":true}}`))
		case "/api/account/import":
			imports++
			if r.Header.Get("X-CSRF-Token") != "csrf-test" {
				t.Error("missing CSRF")
			}
			cookie, err := r.Cookie("lynk_session")
			if err != nil || cookie.Value != "session-test" {
				t.Error("import missing session")
			}
			var input map[string]string
			_ = json.NewDecoder(r.Body).Decode(&input)
			if input["refresh_token"] != "captured-test" || input["device_id"] != "device-test" {
				t.Error("wrong credential payload")
			}
			_, _ = w.Write([]byte(`{"ok":true,"account":{"id":"200","display_name":"模拟领克"}}`))
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	if runtime.GOOS != "windows" {
		upstream, proxyErr := panelUpstream()
		if proxyErr != nil || upstream != nil {
			t.Fatalf("platform login unexpectedly requires Windows proxy settings: %v", proxyErr)
		}
	}
	if _, err := newPanelClient(server.URL, false, nil); err == nil {
		t.Fatal("HTTP silently accepted")
	}
	panel, err := newPanelClient(server.URL, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	challenge, err := panel.captcha(ctx, server.URL, true)
	if err != nil || challenge.ID != "test-challenge" || challenge.Image == "" || challenge.panel != panel {
		t.Fatalf("captcha was not obtained on the login connection: %v", err)
	}
	if err := panel.login(ctx, "tester", "test-password", challenge.ID, "a2b3"); err != nil {
		t.Fatal(err)
	}
	app := &app{panel: panel}
	if err := app.submit(context.Background(), map[string]string{"refresh_token": "captured-test", "device_id": "device-test"}); err != nil {
		t.Fatal(err)
	}
	if imports != 1 || app.status.Account.ID != "200" || app.status.ConfirmationRequired {
		t.Fatal("import result lost")
	}
	state, _ := json.Marshal(app.status)
	if strings.Contains(string(state), "captured-test") || strings.Contains(string(state), "session-test") {
		t.Fatal("local status leaked secrets")
	}
}

func TestPanelRedirectAndRemoteErrorCannotLeakCredentials(t *testing.T) {
	received := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
	defer source.Close()
	panel, _ := newPanelClient(source.URL, true, nil)
	if err := panel.login(context.Background(), "tester", "private-password", "challenge", "A2B3"); err == nil || strings.Contains(err.Error(), "private-password") {
		t.Fatal("redirect accepted or error leaked")
	}
	if received {
		t.Fatal("credentials forwarded to redirect")
	}
	failure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(502)
		_, _ = w.Write([]byte(`{"error":"private-refresh private-password"}`))
	}))
	defer failure.Close()
	panel, _ = newPanelClient(failure.URL, true, nil)
	if err := panel.login(context.Background(), "tester", "private-password", "challenge", "A2B3"); err == nil || strings.Contains(err.Error(), "private-") {
		t.Fatal("remote message leaked")
	}
}

func TestPanelClientBypassesProxyForLoopback(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	panel, err := newPanelClient("http://panel.invalid", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	transport := panel.client.Transport.(*http.Transport)
	upstream, err := transport.Proxy(httptest.NewRequest(http.MethodGet, "http://127.0.0.1/helper/callback", nil))
	if err != nil || upstream != nil {
		t.Fatalf("local authorization callback must bypass proxy: %v, %v", upstream, err)
	}
}

func TestPanelLoginRetryAndOldPanel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/captcha":
			http.NotFound(w, r)
		case "/api/auth/login":
			w.Header().Set("Retry-After", "298")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"login_locked","retry_after":300,"error":"secret message"}`))
		}
	}))
	defer server.Close()
	panel, err := newPanelClient(server.URL, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := panel.captcha(ctx, server.URL, true); err == nil || !strings.Contains(err.Error(), "v1.5.13") {
		t.Fatalf("old panel did not report the minimum version: %v", err)
	}
	err = panel.login(ctx, "tester", "test-password", "challenge", "A2B3")
	var retry *panelRetryError
	if !errors.As(err, &retry) || retry.code != "login_locked" || retry.seconds != 298 || strings.Contains(err.Error(), "secret") {
		t.Fatalf("login lost safe retry metadata: %v", err)
	}
}

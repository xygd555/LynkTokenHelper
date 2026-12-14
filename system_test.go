package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestExistingProxySelection(t *testing.T) {
	for _, test := range []struct {
		settings proxySettings
		want     string
		failure  bool
	}{
		{proxySettings{Flags: 1}, "", false},
		{proxySettings{Flags: 3, Server: "127.0.0.1:7890"}, "http://127.0.0.1:7890", false},
		{proxySettings{Flags: 3, Server: "http=127.0.0.1:7890;https=127.0.0.1:7890"}, "http://127.0.0.1:7890", false},
		{proxySettings{Flags: 5, PAC: "https://example.test/proxy.pac"}, "", true},
		{proxySettings{Flags: 3, Server: "socks=127.0.0.1:1080"}, "", true},
		{proxySettings{Flags: 3, Server: "http=127.0.0.1:7890;https=127.0.0.1:7891"}, "", true},
	} {
		proxy, err := test.settings.upstream()
		if (err != nil) != test.failure {
			t.Fatalf("unexpected proxy error: %v", err)
		}
		got := ""
		if proxy != nil {
			got = proxy.String()
		}
		if got != test.want {
			t.Fatalf("upstream %q want %q", got, test.want)
		}
	}
}

func TestProxyRecoveryPreservesExternalChangesAndRetryRecord(t *testing.T) {
	for _, scenario := range []string{"owned", "external change", "write failure"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			backup := proxyBackup{Before: proxySettings{Flags: 9, Bypass: "<local>"}, Installed: proxySettings{Flags: 3, Server: "http=127.0.0.1:1234;https=127.0.0.1:1234"}}
			raw, _ := json.Marshal(backup)
			path := filepath.Join(dir, "proxy-backup.json")
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			current := backup.Installed
			if scenario == "external change" {
				current = proxySettings{Flags: 3, Server: "127.0.0.1:7890"}
			}
			writes := 0
			err := restoreProxyUsing(dir, nil, func() (proxySettings, error) { return current, nil }, func(settings proxySettings) error {
				writes++
				if settings != backup.Before {
					t.Fatal("restored wrong settings")
				}
				if scenario == "write failure" {
					return fmt.Errorf("test failure")
				}
				current = settings
				return nil
			})
			if scenario == "write failure" {
				if err == nil {
					t.Fatal("restore failure hidden")
				}
				if _, err := os.Stat(path); err != nil {
					t.Fatal("retry record lost")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("recovery record not cleaned")
				}
				if scenario == "external change" && writes != 0 {
					t.Fatal("overwrote another application's proxy")
				}
				if scenario == "owned" && writes != 1 {
					t.Fatal("owned proxy was not restored")
				}
			}
		})
	}
}

func TestProxyRecoveryWindowsReadback(t *testing.T) {
	const address = "127.0.0.1:54321"
	installed := proxySettings{Flags: 3, Server: "http=" + address + ";https=" + address, Bypass: ";<local>;localhost;127.0.0.1"}
	for _, tc := range []struct {
		name                 string
		current              proxySettings
		wantWrite, wantError bool
	}{
		{"empty bypass normalized", proxySettings{Flags: 3, Server: installed.Server, Bypass: "<local>;localhost;127.0.0.1"}, true, false},
		{"flags changed", proxySettings{Flags: 11, Server: installed.Server, Bypass: installed.Bypass}, true, false},
		{"single address", proxySettings{Flags: 3, Server: address}, true, false},
		{"reordered", proxySettings{Flags: 3, Server: "HTTPS=" + address + "; http=" + address + ";"}, true, false},
		{"disabled", proxySettings{Flags: 1, Server: installed.Server}, false, false},
		{"different port", proxySettings{Flags: 3, Server: "127.0.0.1:5432"}, false, false},
		{"mixed", proxySettings{Flags: 3, Server: "http=" + address + ";https=127.0.0.1:7890"}, false, true},
		{"write ignored", installed, true, true},
		{"readback failed", installed, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			before := proxySettings{Flags: 9}
			path := filepath.Join(dir, "proxy-backup.json")
			raw, _ := json.Marshal(proxyBackup{Before: before, Installed: installed})
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			current := tc.current
			wrote := false
			read := func() (proxySettings, error) {
				if wrote && tc.name == "readback failed" {
					return proxySettings{}, fmt.Errorf("read failed")
				}
				return current, nil
			}
			write := func(s proxySettings) error {
				if s != before {
					t.Fatal("wrong original settings")
				}
				wrote = true
				if tc.name != "write ignored" {
					current = s
				}
				return nil
			}
			err := restoreProxyUsing(dir, nil, read, write)
			if wrote != tc.wantWrite || (err != nil) != tc.wantError {
				t.Errorf("wrote=%v err=%v", wrote, err)
			}
			if _, err := os.Stat(path); (err == nil) != tc.wantError {
				t.Fatal("unexpected recovery record state")
			}
			if tc.name == "write ignored" {
				if err := restoreProxyUsing(dir, nil, read, func(s proxySettings) error { current = s; return nil }); err != nil || current != before {
					t.Fatal("manual retry did not restore original proxy")
				}
			}
		})
	}
}

func TestManualProxyRestoreAfterAutomaticCleanup(t *testing.T) {
	dir := t.TempDir()
	before := proxySettings{Flags: 3, Server: "127.0.0.1:7890", Bypass: "intranet"}
	backup := newProxyBackup(before, "127.0.0.1:54321")
	if got := newProxyBackup(proxySettings{}, "127.0.0.1:54321").Installed.Bypass; got != "<local>;localhost;127.0.0.1" {
		t.Fatalf("unexpected first-run bypass: %q", got)
	}
	path := filepath.Join(dir, "proxy-backup.json")
	raw, _ := json.Marshal(backup)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	current := backup.Installed
	read := func() (proxySettings, error) { return current, nil }
	writes := 0
	write := func(s proxySettings) error { current = s; writes++; return nil }
	if err := restoreProxyUsing(dir, nil, read, write); err != nil || current != before {
		t.Fatalf("automatic recovery failed: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("automatic cleanup did not remove the file")
	}
	current = backup.Installed
	if err := restoreProxyUsing(dir, &backup, read, write); err != nil || current != before || writes != 2 {
		t.Fatalf("manual recovery failed: %v", err)
	}
	current.Server = "127.0.0.1:7891"
	if err := restoreProxyUsing(dir, &backup, read, write); err != nil || writes != 2 {
		t.Fatal("manual retry replaced an unrelated proxy")
	}
}

func TestManualProxyRestoreWithoutBackup(t *testing.T) {
	dir := t.TempDir()
	if err := restoreProxy(dir); err != nil {
		t.Fatal("missing record should not block normal startup")
	}
	a := &app{dir: dir}
	if err := a.execute(t.Context(), "restore", actionInput{}); err == nil {
		t.Fatal("manual restore reported success without a record")
	}
}

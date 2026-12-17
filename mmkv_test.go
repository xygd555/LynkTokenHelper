package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func testToken() string { return "token-0123456789abcdef" }

func testTokenJSON(expireAt int64) []byte {
	return []byte(fmt.Sprintf(`{"refreshToken":%q,"refreshExpireAt":%d}`, testToken(), expireAt))
}

func appendTestVarint(data []byte, value int) []byte {
	for value >= 0x80 {
		data = append(data, byte(value)|0x80)
		value >>= 7
	}
	return append(data, byte(value))
}

func encodeTestMap(entries map[string][]byte) []byte {
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var body []byte
	for _, key := range keys {
		body = appendTestVarint(body, len(key))
		body = append(body, key...)
		body = appendTestVarint(body, len(entries[key]))
		body = append(body, entries[key]...)
	}
	data := appendTestVarint(nil, len(body))
	return append(data, body...)
}

// writeTestMMKV 按逆向还原的布局写入合成缓存：主文件 = 4 字节头 + 密文，
// .crc = [crc32][版本=4][4 字节保留][16 字节 IV][密文长度]。
func writeTestMMKV(t *testing.T, directory, appid, storage string, entries map[string][]byte, mutate func(mainData, sidecar []byte) ([]byte, []byte)) string {
	t.Helper()
	plaintext := encodeTestMap(entries)
	iv := make([]byte, 16)
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(mmkvKeyForAppID(appid))
	if err != nil {
		t.Fatal(err)
	}
	ciphertext := make([]byte, len(plaintext))
	cipher.NewCFBEncrypter(block, iv).XORKeyStream(ciphertext, plaintext)
	mainData := make([]byte, 4, 4+len(ciphertext))
	binary.LittleEndian.PutUint32(mainData, uint32(len(plaintext)))
	mainData = append(mainData, ciphertext...)
	sidecar := make([]byte, mmkvCRCLength)
	binary.LittleEndian.PutUint32(sidecar[0x00:], crc32.ChecksumIEEE(ciphertext))
	binary.LittleEndian.PutUint32(sidecar[0x04:], 4)
	copy(sidecar[0x0C:0x1C], iv)
	binary.LittleEndian.PutUint32(sidecar[0x1C:], uint32(len(ciphertext)))
	if mutate != nil {
		mainData, sidecar = mutate(mainData, sidecar)
	}
	path := filepath.Join(directory, storage)
	if err := os.WriteFile(path, mainData, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".crc", sidecar, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadMMKVDecryptsAndExtractsToken(t *testing.T) {
	future := time.Now().Add(time.Hour).Unix()
	entries := map[string][]byte{"login": testTokenJSON(future)}
	path := writeTestMMKV(t, t.TempDir(), "wx4e8c1172fe132106", "usrmmkvstorage0", entries, nil)
	decoded, err := readMMKV(path, "wx4e8c1172fe132106")
	if err != nil {
		t.Fatal(err)
	}
	if string(decoded["login"]) != string(entries["login"]) {
		t.Fatal("decrypted entry does not match the original")
	}
	values := mmkvCredentials(decoded)
	if len(values) != 1 || values[0].Token != testToken() || values[0].Source != "微信缓存" {
		t.Fatalf("unexpected credentials: %#v", values)
	}
}

func TestReadMMKVRejectsCorruptCaches(t *testing.T) {
	future := time.Now().Add(time.Hour).Unix()
	entries := map[string][]byte{"login": testTokenJSON(future)}
	appid := "wx4e8c1172fe132106"
	cases := map[string]func(mainData, sidecar []byte) ([]byte, []byte){
		"bad version": func(mainData, sidecar []byte) ([]byte, []byte) {
			binary.LittleEndian.PutUint32(sidecar[0x04:], 3)
			return mainData, sidecar
		},
		"bad checksum": func(mainData, sidecar []byte) ([]byte, []byte) {
			binary.LittleEndian.PutUint32(sidecar[0x00:], 0)
			return mainData, sidecar
		},
		"bad length": func(mainData, sidecar []byte) ([]byte, []byte) {
			binary.LittleEndian.PutUint32(sidecar[0x1C:], uint32(len(mainData)))
			return mainData, sidecar
		},
		"short sidecar": func(mainData, sidecar []byte) ([]byte, []byte) {
			return mainData, sidecar[:0x20]
		},
		"flipped payload": func(mainData, sidecar []byte) ([]byte, []byte) {
			mainData[6] ^= 0xff
			return mainData, sidecar
		},
	}
	for name, mutate := range cases {
		path := writeTestMMKV(t, t.TempDir(), appid, "usrmmkvstorage0", entries, mutate)
		if _, err := readMMKV(path, appid); err == nil {
			t.Fatalf("%s corruption was accepted", name)
		}
	}
}

func TestReadMMKVKeyDerivation(t *testing.T) {
	appid := "wx4e8c1172fe132106"
	expected := []byte("w4817f120\x00\x00\x00\x00\x00\x00\x00")
	if key := mmkvKeyForAppID(appid); string(key) != string(expected) {
		t.Fatalf("unexpected key %x for appid %s", key, appid)
	}
}

func TestValidMMKVTokenRejectsExpiredAndMissingExpiry(t *testing.T) {
	nowMs := time.Now().UnixMilli()
	if !validMMKVToken(mmkvToken{token: testToken(), expireAt: nowMs + 60000}) {
		t.Fatal("valid candidate was rejected")
	}
	if validMMKVToken(mmkvToken{token: testToken(), expireAt: nowMs - 60000}) {
		t.Fatal("expired candidate was accepted")
	}
	if validMMKVToken(mmkvToken{token: testToken(), expireAt: 0}) {
		t.Fatal("candidate without expiry was accepted")
	}
}

func TestMMKVCredentialsRejectsMalformedTokens(t *testing.T) {
	future := time.Now().Add(time.Hour).Unix()
	payloads := []string{
		fmt.Sprintf(`{"refreshToken":"short","refreshExpireAt":%d}`, future),
		fmt.Sprintf(`{"refreshToken":"%s\r\n","refreshExpireAt":%d}`, testToken(), future),
		fmt.Sprintf(`{"refreshToken":"%s","refreshExpireAt":%d}`, strings.Repeat("x", 5000), future),
		fmt.Sprintf(`{"refreshToken":"%s","refreshExpireAt":%d}`, testToken(), future-7200),
	}
	for _, payload := range payloads {
		values := mmkvCredentials(map[string][]byte{"login": []byte(payload)})
		if len(values) != 0 {
			t.Fatalf("malformed token was accepted: %s -> %#v", payload, values)
		}
	}
	spaced := fmt.Sprintf(`{"refreshToken":" %s ","refreshExpireAt":%d}`, testToken(), future)
	values := mmkvCredentials(map[string][]byte{"login": []byte(spaced)})
	if len(values) != 1 || values[0].Token != testToken() {
		t.Fatalf("token surrounded by spaces should be trimmed and accepted: %#v", values)
	}
}

func TestMMKVExpireMillisHandlesSecondsAndMilliseconds(t *testing.T) {
	nowMs := time.Now().UnixMilli()
	// 13 位毫秒（真实微信格式）
	if got := mmkvExpireMillis(float64(nowMs + 3600000)); got <= nowMs {
		t.Fatalf("millisecond expiry should be in the future: %d", got)
	}
	// 秒值自动转毫秒
	seconds := float64(time.Now().Add(time.Hour).Unix())
	if got := mmkvExpireMillis(seconds); got <= nowMs {
		t.Fatalf("second expiry should convert to future milliseconds: %d", got)
	}
	// 超过 2100 年或非法值
	if mmkvExpireMillis(float64(4102444800001)) != 0 || mmkvExpireMillis("bad") != 0 || mmkvExpireMillis(float64(-1)) != 0 {
		t.Fatal("invalid expiry should return 0")
	}
}

// TestMMKVRealWorldAuthToken 模拟真实 authToken 值：2 字节类型前缀 +
// {"data":"<嵌套JSON字符串>","dataType":"String"}，refreshExpireAt 为毫秒。
func TestMMKVRealWorldAuthToken(t *testing.T) {
	future := time.Now().Add(30 * 24 * time.Hour).UnixMilli()
	inner := fmt.Sprintf(`{"token":"%s","refreshToken":"%s","refreshExpireAt":%d,"expireAt":%d}`,
		"c3ede319-6852-44f0-a756-71ec3da42669", testToken(), future, future-2592000000)
	outer := fmt.Sprintf(`{"data":%q,"dataType":"String"}`, inner)
	// 值前有 2 字节 MMKV 类型前缀，JSON 起点不在偏移 0
	value := append([]byte{0x00, 0x02}, outer...)
	values := mmkvCredentials(map[string][]byte{"authToken": value})
	if len(values) != 1 || values[0].Token != testToken() {
		t.Fatalf("real-world nested authToken was not extracted: %#v", values)
	}
}

func TestMMKVCredentialsFollowsNestedJSON(t *testing.T) {
	future := time.Now().Add(time.Hour).Unix()
	nested := fmt.Sprintf(`{"data":%q}`, fmt.Sprintf(`{"auth":{"refreshToken":"%s","refreshExpireAt":%d}}`, testToken(), future))
	values := mmkvCredentials(map[string][]byte{"login": []byte(nested)})
	if len(values) != 1 || values[0].Token != testToken() {
		t.Fatalf("nested token was not extracted: %#v", values)
	}
}

func TestDecodeMMKVMapStructuralErrors(t *testing.T) {
	emptyKey := []byte{0x03, 0x00}                       // 头 varint 后 keyLen=0 → 空键
	keyTooLong := []byte{0x01, 0x88, 0x27}               // keyLen=5000 → 键长度无效
	valueOverrun := []byte{0x01, 0x01, 'k', 0x09}        // 值长度超出剩余数据 → 值长度无效
	controlKey := []byte{0x01, 0x03, 'a', 0x01, 'b'}     // 键含控制字符 → 键无效
	overlong := []byte{0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF} // varint 超过 5 字节 → 结构不受支持
	for _, data := range [][]byte{emptyKey, keyTooLong, valueOverrun, controlKey, overlong} {
		if _, err := decodeMMKVMap(data); err == nil {
			t.Fatalf("malformed map stream was accepted: %x", data)
		}
	}
	deleted := []byte{0x01, 0x01, 'k', 0x00} // valLen=0 表示删除键，应得到空表
	result, err := decodeMMKVMap(deleted)
	if err != nil || len(result) != 0 {
		t.Fatalf("deleted entry should produce an empty map: %v %v", result, err)
	}
}

func TestScanBasesExtractsAppletStorages(t *testing.T) {
	root := t.TempDir()
	future := time.Now().Add(time.Hour).UnixMilli()
	appid := "wx4e8c1172fe132106"
	// 真实结构：usrmmkvstorage0/1 是目录，主文件名 = appid
	storage0 := filepath.Join(root, "WeChat Files", "wxid_test", "applet", "local", appid, "usrmmkvstorage0")
	storage1 := filepath.Join(root, "WeChat Files", "wxid_test", "applet", "local", appid, "usrmmkvstorage1")
	for _, dir := range []string{storage0, storage1} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeTestMMKV(t, storage0, appid, appid, map[string][]byte{"login": testTokenJSON(future)}, nil)
	writeTestMMKV(t, storage1, appid, appid, map[string][]byte{"login": testTokenJSON(future + 1)}, nil)
	values, err := scanBases(context.Background(), []string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(values) != 1 || values[0].Token != testToken() {
		t.Fatalf("duplicate cache tokens were not deduplicated: %#v", values)
	}
}

func TestScanBasesIgnoresOtherAppIDs(t *testing.T) {
	root := t.TempDir()
	future := time.Now().Add(time.Hour).UnixMilli()
	appid := "wx1111111111111111"
	storageDir := filepath.Join(root, "applet", "local", appid, "usrmmkvstorage0")
	if err := os.MkdirAll(storageDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestMMKV(t, storageDir, appid, appid, map[string][]byte{"login": testTokenJSON(future)}, nil)
	_, err := scanBases(context.Background(), []string{root})
	if err == nil || !strings.Contains(err.Error(), "未找到领克小程序缓存") {
		t.Fatalf("non-whitelisted appid should not be scanned: %v", err)
	}
}

func TestReadFromCachePublishesLocalCredentials(t *testing.T) {
	root := t.TempDir()
	future := time.Now().Add(time.Hour).Unix()
	appid := "wx4e8c1172fe132106"
	storageDir := filepath.Join(root, "applet", "local", appid, "usrmmkvstorage0")
	if err := os.MkdirAll(storageDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestMMKV(t, storageDir, appid, appid, map[string][]byte{"login": testTokenJSON(future)}, nil)
	previous := discoverWeChatBases
	discoverWeChatBases = func() []string { return []string{root} }
	defer func() { discoverWeChatBases = previous }()
	app := newApp(t.TempDir(), "", testCA(t))
	defer app.cancel()
	app.status.LocalOnly = true
	if err := app.execute(context.Background(), "read", actionInput{}); err != nil {
		t.Fatal(err)
	}
	state := app.currentStatus()
	if len(state.Candidates) != 1 || state.Candidates[0].Source != "微信缓存" {
		t.Fatalf("read action did not publish cache credentials: %#v", state.Candidates)
	}
	if state.Capturing {
		t.Fatal("read action unexpectedly started proxy capture")
	}
	if len(app.candidates) != 1 || app.candidates[0].Token != testToken() {
		t.Fatal("credentials were not stored in the session")
	}
	if !strings.Contains(state.Message, "读取") {
		t.Fatalf("unexpected status message: %s", state.Message)
	}
}

func TestReadFromCacheSubmitsToPanel(t *testing.T) {
	root := t.TempDir()
	future := time.Now().Add(time.Hour).Unix()
	appid := "wxc56f0ed70b24f43a"
	storageDir := filepath.Join(root, "applet", "local", appid, "usrmmkvstorage0")
	if err := os.MkdirAll(storageDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestMMKV(t, storageDir, appid, appid, map[string][]byte{"login": testTokenJSON(future)}, nil)
	previous := discoverWeChatBases
	discoverWeChatBases = func() []string { return []string{root} }
	defer func() { discoverWeChatBases = previous }()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"account":{"id":"cache-account","display_name":"缓存账号"}}`))
	}))
	defer server.Close()
	app := newApp(t.TempDir(), "", testCA(t))
	defer app.cancel()
	app.panel = &panelClient{base: server.URL, client: server.Client()}
	if err := app.execute(context.Background(), "read", actionInput{}); err != nil {
		t.Fatal(err)
	}
	state := app.currentStatus()
	if state.Submission != "saved" || state.Account.ID != "cache-account" {
		t.Fatalf("read action did not submit through the panel: %#v", state)
	}
}

package main

// MMKV 微信小程序缓存读取：扫描本机微信数据目录中的领克小程序
// 缓存（applet/local/{appid}/usrmmkvstorage0/1），按 MMKV v4 布局校验并
// AES-128-CFB 解密，再从 JSON 值中提取未过期的 refreshToken 候选。
// 该通道不依赖代理与证书，作为抓包之外的冗余获取方式。

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	mmkvMainLimit   = 0x800000 // 主缓存文件最大 8 MiB
	mmkvCRCLimit    = 0x10000  // .crc 伴生文件最大 64 KiB
	mmkvCRCLength   = 0x24     // .crc 最小长度
	mmkvMaxJSONScan = 64       // 每个缓存值最多尝试 64 个 JSON 起始位置
	mmkvMaxDepth    = 8        // JSON 递归深度上限
	mmkvMinToken    = 16       // refreshToken 最短长度
	mmkvMaxToken    = 4096     // refreshToken 最长长度
	mmkvMaxScanDirs = 3000     // 每个扫描根下的目录数量上限
	mmkvMaxDepthDir = 10       // 目录扫描相对深度上限
)

// lynkAppIDs 是领克小程序 AppID 白名单。
var lynkAppIDs = []string{"wx4e8c1172fe132106", "wxc56f0ed70b24f43a"}

var errMMKVCacheChanged = errors.New("微信缓存正在被微信写入，请稍后重试")

// discoverWeChatBases 可替换，便于测试注入扫描根目录。
var discoverWeChatBases = wechatScanBases

type mmkvToken struct {
	token    string
	expireAt int64 // epoch 毫秒
}

// scanWeChatCaches 扫描本机微信数据目录并提取缓存中的领克凭据。
func scanWeChatCaches(ctx context.Context) ([]credential, error) {
	return scanBases(ctx, discoverWeChatBases())
}

func scanBases(ctx context.Context, bases []string) ([]credential, error) {
	if len(bases) == 0 {
		return nil, fmt.Errorf("未找到微信数据目录；请确认已在电脑上安装并登录微信。")
	}
	seenBase := map[string]bool{}
	seenPath := map[string]bool{}
	var files []string
	for _, base := range bases {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		clean := filepath.Clean(base)
		if clean == "" || seenBase[clean] {
			continue
		}
		seenBase[clean] = true
		for _, path := range findAppletStorages(clean) {
			if !seenPath[path] {
				seenPath[path] = true
				files = append(files, path)
			}
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("未找到领克小程序缓存；请先在电脑微信中打开领克小程序。")
	}
	var values []credential
	seenToken := map[string]bool{}
	var decodeErr error
	decoded := false
	for _, path := range files {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		entries, err := readMMKV(path, filepath.Base(path))
		if err != nil {
			if decodeErr == nil {
				decodeErr = err
			}
			continue
		}
		decoded = true
		for _, value := range mmkvCredentials(entries) {
			if !seenToken[value.Token] {
				seenToken[value.Token] = true
				values = append(values, value)
			}
		}
	}
	if len(values) == 0 {
		if !decoded && decodeErr != nil {
			return nil, fmt.Errorf("微信缓存解析失败：%v", decodeErr)
		}
		return nil, fmt.Errorf("微信缓存中未找到有效的领克凭据（可能已过期）；请在微信中重新登录领克小程序后重试。")
	}
	return values, nil
}

// mmkvSkipDirs 是小程序缓存所在目录不需要遍历的媒体与聊天数据目录。
var mmkvSkipDirs = map[string]bool{
	"msg": true, "chat": true, "image": true, "video": true,
	"chatfiles": true, "msgattach": true, "db_storage": true, "filestorage": true,
}

// findAppletStorages 查找领克小程序缓存主文件。
// 真实目录结构：applet\local\{领克AppID}\usrmmkvstorage0|1\{AppID}
// （usrmmkvstorage0/1 是目录，主文件名与 AppID 同名，伴生文件为 同名.crc）。
func findAppletStorages(base string) []string {
	var found []string
	directories := 0
	_ = filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !entry.IsDir() {
			return nil
		}
		directories++
		if directories > mmkvMaxScanDirs {
			return fs.SkipAll
		}
		name := strings.ToLower(entry.Name())
		if mmkvSkipDirs[name] {
			return fs.SkipDir
		}
		rel, relErr := filepath.Rel(base, path)
		if relErr != nil || strings.Count(rel, string(filepath.Separator))+1 > mmkvMaxDepthDir {
			return fs.SkipDir
		}
		if !lynkAppletDir(entry.Name(), path) {
			return nil
		}
		for _, storage := range []string{"usrmmkvstorage0", "usrmmkvstorage1"} {
			mainFile := filepath.Join(path, storage, entry.Name())
			if info, statErr := os.Lstat(mainFile); statErr == nil && info.Mode().IsRegular() {
				found = append(found, mainFile)
			}
		}
		return nil
	})
	return found
}

func lynkAppletDir(name, path string) bool {
	if !isLynkAppID(name) {
		return false
	}
	parent := filepath.Base(filepath.Dir(path))
	grandparent := filepath.Base(filepath.Dir(filepath.Dir(path)))
	return strings.ToLower(parent) == "local" && strings.ToLower(grandparent) == "applet"
}

func isLynkAppID(name string) bool {
	for _, appid := range lynkAppIDs {
		if name == appid {
			return true
		}
	}
	return false
}

// readMMKV 读取主缓存与 .crc 伴生文件，校验后解密并解析键值表。
func readMMKV(path, appid string) (map[string][]byte, error) {
	main, err := stableReadFile(path, mmkvMainLimit)
	if err != nil {
		return nil, err
	}
	sidecar, err := stableReadFile(path+".crc", mmkvCRCLimit)
	if err != nil {
		return nil, err
	}
	repeat, err := stableReadFile(path, mmkvMainLimit)
	if err != nil {
		return nil, err
	}
	repeatSidecar, err := stableReadFile(path+".crc", mmkvCRCLimit)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(main, repeat) || !bytes.Equal(sidecar, repeatSidecar) {
		return nil, errMMKVCacheChanged
	}
	if len(main) < 4 || len(sidecar) < mmkvCRCLength {
		return nil, fmt.Errorf("微信缓存元数据不完整")
	}
	checksum := binary.LittleEndian.Uint32(sidecar[0x00:0x04])
	version := binary.LittleEndian.Uint32(sidecar[0x04:0x08])
	if version != 4 {
		return nil, fmt.Errorf("微信缓存版本不受支持")
	}
	iv := sidecar[0x0C:0x1C]
	encLen := int(binary.LittleEndian.Uint32(sidecar[0x1C:0x20]))
	if encLen <= 0 || encLen > len(main)-4 || encLen > mmkvMainLimit {
		return nil, fmt.Errorf("微信缓存长度无效")
	}
	if crc32.ChecksumIEEE(main[4:4+encLen]) != checksum {
		return nil, fmt.Errorf("微信缓存校验失败")
	}
	block, err := aes.NewCipher(mmkvKeyForAppID(appid))
	if err != nil {
		return nil, fmt.Errorf("解密失败")
	}
	plaintext := make([]byte, encLen)
	cipher.NewCFBDecrypter(block, iv).XORKeyStream(plaintext, main[4:4+encLen])
	return decodeMMKVMap(plaintext)
}

// mmkvKeyForAppID 由 AppID 偶数位字节派生 16 字节 AES 密钥，其余补零。
func mmkvKeyForAppID(appid string) []byte {
	key := make([]byte, 16)
	for i := 0; i < len(appid) && i/2 < 16; i += 2 {
		key[i/2] = appid[i]
	}
	return key
}

// stableReadFile 读取文件并复查大小与修改时间，避免读到正在写入的缓存。
func stableReadFile(path string, limit int) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(limit) {
		return nil, fmt.Errorf("微信缓存文件格式不受支持")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	after, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !after.ModTime().Equal(info.ModTime()) || after.Size() != info.Size() {
		return nil, errMMKVCacheChanged
	}
	return data, nil
}

// decodeMMKVMap 解析解密后的 MMKV 键值流：跳过开头的长度 varint，
// 之后反复读取“键长 varint + 键 + 值长 varint + 值”。
func decodeMMKVMap(data []byte) (map[string][]byte, error) {
	_, position, err := mmkvVarint(data, 0)
	if err != nil {
		return nil, err
	}
	result := make(map[string][]byte)
	for position < len(data) {
		keyLen, afterKeyLen, err := mmkvVarint(data, position)
		if err != nil {
			return nil, err
		}
		if keyLen == 0 {
			return nil, fmt.Errorf("微信缓存包含空键")
		}
		if keyLen > 0x1000 || keyLen > len(data)-afterKeyLen {
			return nil, fmt.Errorf("微信缓存键长度无效")
		}
		key := data[afterKeyLen : afterKeyLen+keyLen]
		position = afterKeyLen + keyLen
		if !utf8.Valid(key) || mmkvHasControlRune(key) {
			return nil, fmt.Errorf("微信缓存键无效")
		}
		valueLen, afterValueLen, err := mmkvVarint(data, position)
		if err != nil {
			return nil, err
		}
		if valueLen > len(data)-afterValueLen {
			return nil, fmt.Errorf("微信缓存值长度无效")
		}
		if valueLen > 0 {
			result[string(key)] = data[afterValueLen : afterValueLen+valueLen]
		}
		position = afterValueLen + valueLen
	}
	return result, nil
}

// mmkvVarint 读取 7 比特小端 varint，最多 5 字节。
func mmkvVarint(data []byte, position int) (int, int, error) {
	var value int
	for index := 0; index < 5; index++ {
		if position >= len(data) {
			return 0, position, fmt.Errorf("微信缓存数据被截断")
		}
		current := data[position]
		position++
		value |= int(current&0x7f) << (7 * index)
		if current < 0x80 {
			return value, position, nil
		}
	}
	return 0, position, fmt.Errorf("微信缓存结构不受支持")
}

func mmkvHasControlRune(key []byte) bool {
	for _, r := range string(key) {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// mmkvCredentials 从解密后的键值表中提取凭据候选。
func mmkvCredentials(entries map[string][]byte) []credential {
	var result []credential
	seen := map[string]bool{}
	for _, value := range entries {
		var tokens []mmkvToken
		for _, document := range mmkvJSONDocuments(value) {
			collectMMKVTokens(document, 0, &tokens)
		}
		for _, candidate := range tokens {
			if validMMKVToken(candidate) && !seen[candidate.token] {
				seen[candidate.token] = true
				result = append(result, credential{Token: candidate.token, Source: "微信缓存"})
			}
		}
	}
	return result
}

// mmkvJSONDocuments 在值的前 64 个字节位置尝试解码内嵌 JSON 文档。
func mmkvJSONDocuments(value []byte) []any {
	var documents []any
	limit := len(value)
	if limit > mmkvMaxJSONScan {
		limit = mmkvMaxJSONScan
	}
	for index := 0; index < limit; index++ {
		switch value[index] {
		case '{', '[', '"':
			var document any
			if json.NewDecoder(bytes.NewReader(value[index:])).Decode(&document) == nil {
				documents = append(documents, document)
			}
		}
	}
	return documents
}

// collectMMKVTokens 递归提取 refreshToken 与 refreshExpireAt。
func collectMMKVTokens(value any, depth int, tokens *[]mmkvToken) {
	if depth > mmkvMaxDepth {
		return
	}
	switch typed := value.(type) {
	case map[string]any:
		if text, ok := typed["refreshToken"].(string); ok {
			if token, valid := mmkvTokenShape(text); valid {
				*tokens = append(*tokens, mmkvToken{token: token, expireAt: mmkvExpireMillis(typed["refreshExpireAt"])})
			}
		}
		for _, nested := range typed {
			collectMMKVTokens(nested, depth+1, tokens)
		}
	case []any:
		for _, nested := range typed {
			collectMMKVTokens(nested, depth+1, tokens)
		}
	case string:
		text := strings.TrimSpace(typed)
		if text != "" && len(text) < mmkvMainLimit && strings.HasPrefix(text, "{") {
			var nested any
			if json.Unmarshal([]byte(text), &nested) == nil {
				collectMMKVTokens(nested, depth+1, tokens)
			}
		}
	}
}

func mmkvTokenShape(token string) (string, bool) {
	// 原始值不允许包含换行（与 lynkco-gui 一致），合法后按工具惯例去首尾空白。
	if strings.ContainsAny(token, "\r\n") {
		return "", false
	}
	trimmed := strings.TrimSpace(token)
	if trimmed == "" || len(trimmed) < mmkvMinToken || len(trimmed) > mmkvMaxToken {
		return "", false
	}
	return trimmed, true
}

// mmkvExpireMillis 解析 refreshExpireAt 为 epoch 毫秒。
// 实测微信缓存中的 refreshExpireAt 为 13 位毫秒值；同时兼容秒值（自动 *1000）。
func mmkvExpireMillis(value any) int64 {
	number, ok := value.(float64)
	if !ok || number < 0 {
		return 0
	}
	millis := int64(number)
	if millis > 0 && millis < 100000000000 { // 小于 1e11 视为 epoch 秒
		millis *= 1000
	}
	if millis > 4102444800000 { // 超过 2100 年视为无效
		return 0
	}
	return millis
}

func validMMKVToken(candidate mmkvToken) bool {
	return candidate.expireAt > time.Now().UnixMilli()
}

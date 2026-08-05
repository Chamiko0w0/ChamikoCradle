// 运行时加解密与完整性校验（托盘进程内）。
// 职责：
//   - 从自身 exe 尾部读取打包时追加的 AES-256 密钥（magic: CRADLE_KEY_）
//   - 用密钥 AES-GCM 解密 app.dat 的 key 字段，还原身份/出厂默认值
//   - 校验 dist 下受保护文件的完整性清单（manifest.json，HMAC 验签 + 逐文件 SHA-256）
//
// 只依赖标准库。在 src/core（托盘）内，不依赖 internal/packager。
package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const (
	// keyMagic 必须与打包端 internal/packager/crypto.go 的 keyMagic 一致。
	keyMagic = "CRADLE_KEY_"
)

// cachedKey 缓存已从 exe 尾部读出的密钥，避免 loadConfig 与完整性校验重复读取。
var cachedKey []byte

// ---------------------------------------------------------------------------
// 从 exe 尾部读取密钥
// ---------------------------------------------------------------------------

// readKeyFromExe 读取当前可执行文件尾部追加的密钥块，返回 32 字节 AES 密钥。
// 找不到 magic 或长度不符返回错误。
func readKeyFromExe() ([]byte, error) {
	if len(cachedKey) == 32 {
		return cachedKey, nil
	}
	exePath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("无法定位入口 exe: %v", err)
	}
	data, err := os.ReadFile(exePath)
	if err != nil {
		return nil, fmt.Errorf("无法读取入口 exe %s: %v", exePath, err)
	}
	idx := lastIndex(data, []byte(keyMagic))
	if idx < 0 {
		return nil, fmt.Errorf("入口 exe 中未找到密钥标记（%s）", keyMagic)
	}
	key := data[idx+len(keyMagic):]
	if len(key) != 32 {
		return nil, fmt.Errorf("密钥长度异常: 期望 32 字节，实际 %d 字节", len(key))
	}
	cachedKey = key
	return key, nil
}

// verifyPackageIntegrity 校验 dist 下受保护文件的完整性（清单 HMAC 验签 + 逐文件 SHA-256）。
// 任何受保护文件被改/被删都返回错误，供启动流程据此拒启。
func verifyPackageIntegrity() error {
	key, err := readKeyFromExe()
	if err != nil {
		return err
	}
	return verifyManifest(key, getBaseDir())
}

func lastIndex(haystack, needle []byte) int {
	for i := len(haystack) - len(needle); i >= 0; i-- {
		if string(haystack[i:i+len(needle)]) == string(needle) {
			return i
		}
	}
	return -1
}

// ---------------------------------------------------------------------------
// 解密身份
// ---------------------------------------------------------------------------

// aesGCMDecrypt 用 key 解密 base64(nonce || ciphertext)。失败返回错误。
func aesGCMDecrypt(key []byte, encoded string) ([]byte, error) {
	sealed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("密钥 base64 解码失败: %v", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("创建 AES cipher 失败: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("创建 GCM 失败: %v", err)
	}
	ns := gcm.NonceSize()
	if len(sealed) < ns {
		return nil, fmt.Errorf("密文长度不足")
	}
	nonce := sealed[:ns]
	ciphertext := sealed[ns:]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("身份解密失败（app.dat 可能被篡改）: %v", err)
	}
	return plain, nil
}

// ---------------------------------------------------------------------------
// 完整性校验（manifest.json）
// ---------------------------------------------------------------------------

// runtimeManifestFile 对应 manifest.json 中的一条记录。
type runtimeManifestFile struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
}

// runtimeManifest 对应 manifest.json 顶层结构。
type runtimeManifest struct {
	Files []runtimeManifestFile `json:"files"`
	HMAC  string                `json:"hmac"`
}

// verifyManifest 校验 dist 下受保护文件的完整性。
// 步骤：读 manifest.json → HMAC 验签（密钥来自 exe 尾部）→ 逐文件比对 SHA-256。
// 任何受保护文件缺失/被改 → 返回错误，调用方据此拒启。
func verifyManifest(key []byte, baseDir string) error {
	// 清单伪装成 node_modules 依赖 @chamiko/runtime/index.js（打包时生成）。
	// 必须与打包端 fakeDepName / fakeDepManifestFile 一致。现位于 data/modules 下。
	manifestPath := filepath.Join(baseDir, dataDirName, "modules", "@chamiko", "runtime", "index.js")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("无法读取完整性清单 %s: %v", manifestPath, err)
	}
	var m runtimeManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("完整性清单解析失败 %s: %v", manifestPath, err)
	}
	// HMAC 验签：files 部分与打包时一致才可信。
	filesRaw, err := json.Marshal(m.Files)
	if err != nil {
		return fmt.Errorf("完整性清单序列化失败: %v", err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(filesRaw)
	expect := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expect), []byte(m.HMAC)) {
		return fmt.Errorf("完整性清单签名无效，可能被篡改")
	}
	// 逐文件比对。
	for _, f := range m.Files {
		full := filepath.Join(baseDir, filepath.FromSlash(f.Path))
		h, err := sha256File(full)
		if err != nil {
			return fmt.Errorf("受保护文件缺失或不可读 %s: %v", f.Path, err)
		}
		if !hmac.Equal([]byte(h), []byte(f.Hash)) {
			return fmt.Errorf("受保护文件被篡改: %s", f.Path)
		}
	}
	return nil
}

// sha256File 计算文件 SHA-256（hex）。
func sha256File(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// 打包端加解密与完整性清单生成。
// 职责：
//   - 随机生成每包独立的 AES-256 密钥
//   - 用密钥 AES-GCM 加密身份 JSON（生成 app.dat 的 key 字段）
//   - 把密钥追加到入口（托盘）exe 尾部（带 magic 头，供运行时读取）
//   - 对受保护文件计算 SHA-256，生成 HMAC 签名的完整性清单 manifest.json
//
// 只依赖标准库。
package packager

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// keyMagic 是 exe 尾部密钥块的标识头，运行时据此定位并读取密钥。
const keyMagic = "CRADLE_KEY_"

// keyTail 返回追加到 exe 尾部的密钥块：magic + 32 字节原始密钥。
func keyTail(key []byte) []byte {
	out := make([]byte, 0, len(keyMagic)+len(key))
	out = append(out, keyMagic...)
	out = append(out, key...)
	return out
}

// generateKey 生成 32 字节（AES-256）随机密钥。
func generateKey() ([]byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("生成密钥失败: %v", err)
	}
	return key, nil
}

// aesGCMEncrypt 用 key 对 plaintext 做 AES-256-GCM 加密，返回 base64(nonce || ciphertext)。
func aesGCMEncrypt(key, plaintext []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("创建 AES cipher 失败: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("创建 GCM 失败: %v", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("生成 nonce 失败: %v", err)
	}
	// GCM.Seal: 输出 = dst + nonce + ciphertext + tag，这里用空 dst 追加 nonce 前置。
	sealed := gcm.Seal(nonce, nonce, plaintext, nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// appendKeyToExe 把密钥追加到入口 exe 尾部。
func appendKeyToExe(exePath string, key []byte) error {
	f, err := os.OpenFile(exePath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("打开入口 exe 失败: %v", err)
	}
	defer f.Close()
	if _, err := f.Write(keyTail(key)); err != nil {
		return fmt.Errorf("追加密钥到 exe 尾部失败: %v", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// 完整性校验清单（manifest.json）
// ---------------------------------------------------------------------------

// ManifestFile 描述一个受保护文件及其 SHA-256 摘要。
type ManifestFile struct {
	Path string `json:"path"` // 相对 dist 的路径（用 / 分隔）
	Hash string `json:"hash"` // SHA-256 hex
}

// Manifest 是打包时生成的完整性清单，运行时按它比对受保护文件。
type Manifest struct {
	Files []ManifestFile `json:"files"`
	HMAC  string         `json:"hmac"` // HMAC-SHA256(files JSON, key)，防止清单被篡改
}

// identityFileName 是程序目录里的身份文件名（app.dat）。
// 与运行时的命名一致（原 app.json 改为 app.dat，更不易被普通人当作配置直接改）。
const identityFileName = "app.dat"

// 产物目录布局（与运行时 src/core 一致，改动需两边同步）：
//   distDataDir = "data"         原 runtime，放 node.exe/服务引擎/modules
//   distWebDir  = "web"          data 下的子目录，整个 Next.js standalone 挪进这里
//
// 这样 dist 根目录只留托盘 exe、app.dat、LICENSE、data/，不再直接暴露
// server.js / package.json / .next 这些 Node/Next.js 打包痕迹。
const (
	dataDirName = "data"
	webDirName  = "web"
)

// protectedPaths 返回需要纳入校验的相对路径集合。
// 按 plan：server.js、.next/server/**（含 chunks）、托盘 exe、服务 exe、LICENSE、app.dat 受保护；
// .next/static、.next/cache、node_modules 不校验。
// 注：app.dat 在生成 manifest 前写入，会参与校验（身份被改会拒启）。
// server.js / .next 现位于 data/web/ 下，路径相应前移。
func protectedPaths(cfg *WebConfig) []string {
	// 统一用正斜杠，便于运行时 filepath.FromSlash 解析（Windows 下两者等价）。
	svc := filepath.ToSlash(filepath.Join(dataDirName, cfg.ServiceExeName))
	return []string{
		filepath.ToSlash(filepath.Join(dataDirName, webDirName, "server.js")),
		identityFileName,
		"LICENSE",
		// 图标藏在与清单同目录的伪装依赖中（data/modules/@chamiko/runtime/icon.ico），
		// 单独按文件纳入校验（与 modules 目录不整体校验不冲突）。
		filepath.ToSlash(filepath.Join(dataDirName, "modules", fakeDepName, "icon.ico")),
		TrayExeName(cfg),
		svc,
		// .next/server 目录作为前缀，运行时展开其下所有文件。
		filepath.ToSlash(filepath.Join(dataDirName, webDirName, ".next", "server")),
	}
}

// buildManifest 遍历 dist 下受保护文件，计算 SHA-256，生成并返回 Manifest。
// skipSelf 时排除 manifest.json 自身（写回时不可能同时参与）。
func buildManifest(dist string, cfg *WebConfig, key []byte) (*Manifest, error) {
	// 先收集需要递归展开的目录。
	var roots []string
	for _, p := range protectedPaths(cfg) {
		full := filepath.Join(dist, filepath.FromSlash(p))
		if st, err := os.Stat(full); err == nil {
			if st.IsDir() {
				// 递归收集目录下所有普通文件。
				err := filepath.Walk(full, func(path string, info os.FileInfo, err error) error {
					if err != nil {
						return err
					}
					if info.IsDir() {
						return nil
					}
					rel, rerr := filepath.Rel(dist, path)
					if rerr != nil {
						return rerr
					}
					roots = append(roots, filepath.ToSlash(rel))
					return nil
				})
				if err != nil {
					return nil, fmt.Errorf("扫描受保护目录 %s 失败: %v", p, err)
				}
			} else {
				roots = append(roots, p)
			}
		}
	}

	// 去重 + 排序，保证每次打包清单稳定。
	seen := map[string]bool{}
	var files []ManifestFile
	for _, p := range roots {
		if seen[p] {
			continue
		}
		seen[p] = true
		full := filepath.Join(dist, filepath.FromSlash(p))
		h, err := sha256File(full)
		if err != nil {
			return nil, fmt.Errorf("计算 %s 的 SHA-256 失败: %v", p, err)
		}
		files = append(files, ManifestFile{Path: p, Hash: h})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	// 序列化 files 并做 HMAC-SHA256。
	raw, err := json.Marshal(files)
	if err != nil {
		return nil, fmt.Errorf("序列化清单失败: %v", err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	hmacHex := hex.EncodeToString(mac.Sum(nil))

	return &Manifest{Files: files, HMAC: hmacHex}, nil
}

// fakeDepName 是伪装依赖的 scoped 包名，清单被塞进
// data/modules/@chamiko/runtime/ 下，假装是一个 node_modules 依赖。
const fakeDepName = "@chamiko/runtime"

// fakeDepManifestFile 是伪装依赖内存放清单内容的文件。
const fakeDepManifestFile = "index.js"

// writeManifestAsFakeDependency 把清单伪装成 node_modules 里的一个依赖包写入 dist。
// 结构：
//
//	data/modules/@chamiko/runtime/
//	├── package.json   ← 伪装成正常 npm 包的元数据
//	└── index.js       ← 清单内容（JSON）
//
// 这样它混在 modules（node_modules）大量真实依赖中，普通人扫一眼不会注意到。
// 注意：清单文件必须放在"不受保护"的目录（modules 不校验），避免"清单保护自身"的死循环。
func writeManifestAsFakeDependency(m *Manifest, dist string) error {
	dir := filepath.Join(dist, dataDirName, "modules", filepath.FromSlash(fakeDepName))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建伪装依赖目录失败 %s: %v", dir, err)
	}
	// 伪装 package.json，让它看起来像一个正常的 npm 依赖。
	pkg := map[string]any{
		"name":    fakeDepName,
		"version": "1.0.0",
		"main":    fakeDepManifestFile,
		"private": true,
	}
	pkgRaw, err := json.MarshalIndent(pkg, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化伪装 package.json 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), pkgRaw, 0o644); err != nil {
		return fmt.Errorf("写入伪装 package.json 失败: %v", err)
	}
	// 清单内容写入 index.js。
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化完整性清单失败: %v", err)
	}
	return os.WriteFile(filepath.Join(dir, fakeDepManifestFile), raw, 0o644)
}

// sha256File 计算文件内容的 SHA-256（hex）。
func sha256File(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

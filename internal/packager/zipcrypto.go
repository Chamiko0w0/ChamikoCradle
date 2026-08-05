// 托盘 zip 容器的自定义加密。
//
// 托盘 zip（扁平结构：app.manifest + <exe>.exe + icon.ico + LICENSE）打包成
// 未加密的标准 zip 后，再对整个 zip 文件做一层 AES-256-GCM 加密，得到
// "自定义加密容器"（非标准 zip 加密，普通解压工具无法直接打开，仅防普通人查看内容）。
//
// 文件格式：
//
//	CRADLE_ZIP_ | nonce(12B) | AES-256-GCM(zip 字节)
//
// 密钥为写死常量（由密码 Chamiko 填充到 32 字节），与 exe 尾部的 CRADLE_KEY_ 密钥块
// 是两套独立机制：前者保护托盘 zip 内容，后者保护运行时 app.dat 身份。
//
// 打包端（template 子命令）用 EncryptTrayZip；解压端（extractTrayExe）用
// DecryptTrayZip。两端对称，仅依赖标准库。
package packager

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
)

// zipMagic 是托盘 zip 加密容器的标识头，解压端据此探测是否加密。
// 用 CRADLE_DLL_ 伪装成静态库标记，配合 .lib 扩展名，避免暴露"这是 zip"的痕迹。
const zipMagic = "CRADLE_DLL_"

// zipKey 是写死常量 AES-256 密钥，由密码 "Chamiko" 填充到 32 字节。
// 项目开源，此处仅作防普通人直接查看 zip 内容的混淆层，非真正的强加密。
var zipKey = [32]byte{
	'C', 'h', 'a', 'm', 'i', 'k', 'o', 0,
	0, 0, 0, 0, 0, 0, 0, 0,
	0, 0, 0, 0, 0, 0, 0, 0,
	0, 0, 0, 0, 0, 0, 0, 0,
}

// EncryptTrayZip 用写死密钥加密 zip 字节，返回加密容器字节。
// 输出 = zipMagic + nonce(12B) + ciphertext+tag。
func EncryptTrayZip(zipData []byte) ([]byte, error) {
	block, err := aes.NewCipher(zipKey[:])
	if err != nil {
		return nil, fmt.Errorf("创建 AES cipher 失败: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("创建 GCM 失败: %v", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("生成 nonce 失败: %v", err)
	}
	out := make([]byte, 0, len(zipMagic)+len(nonce)+len(zipData)+gcm.Overhead())
	out = append(out, zipMagic...)
	out = append(out, nonce...)
	out = gcm.Seal(out, nonce, zipData, nil)
	return out, nil
}

// DecryptTrayZip 解密 EncryptTrayZip 产生的加密容器，返回原始 zip 字节。
// 若数据不以 zipMagic 开头（未加密），原样返回。
func DecryptTrayZip(data []byte) ([]byte, error) {
	if !bytes.HasPrefix(data, []byte(zipMagic)) {
		return data, nil // 未加密，原样透传（兼容旧托盘 zip）
	}
	body := data[len(zipMagic):]
	block, err := aes.NewCipher(zipKey[:])
	if err != nil {
		return nil, fmt.Errorf("创建 AES cipher 失败: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("创建 GCM 失败: %v", err)
	}
	if len(body) < gcm.NonceSize() {
		return nil, errors.New("托盘 zip 加密容器长度非法")
	}
	nonce, sealed := body[:gcm.NonceSize()], body[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		return nil, fmt.Errorf("托盘 zip 解密失败（密码不匹配或文件损坏）: %v", err)
	}
	return plain, nil
}

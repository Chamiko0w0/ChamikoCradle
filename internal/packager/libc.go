// 复合打包原料容器 cradle.lib。
//
// 旧的 assets/cradle.lib 只是"纯托盘模板"（一个 CRADLE_DLL_ 加密容器，内含扁平 zip），
// 只供打包时提取托盘 exe。新格式把多个 7z 压缩包（各含一类运行组件）各自加密后拼接，
// 作为**自包含打包原料**，使 go run . dist 打包时从这一个文件里解出托盘 exe、服务引擎
// x64.exe、node.exe，不再需要外部 temp_Zip / 本地 node。
//
// 文件格式：
//
//	CRADLE_LIB_ | JSON目录头 | 段1密文(加密cradle.7z) | 段2密文(加密node.7z,可选)
//
// 目录头（JSON，固定长度段后拼接各段密文）：
//
//	{ "version":1, "segments":[ {"type":"cradle","offset":...,"length":...,"encrypted":true}, ... ] }
//
// offset/length 指向容器内绝对字节区间；解密后即原始 7z 字节。各段用 EncryptTrayZip
// 加密（写死 zipKey，CRADLE_DLL_ 容器），是防普通人查看的混淆层，非强加密。
//
// 7z 内容由打包器调 runtime/7zr.exe（外部命令）解包（Go 标准库不支持 7z 格式）。
// 本容器仅由打包链路（internal/packager + tools/package）使用，托盘运行时（src/core）不感知。
package packager

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// libMagic 是复合容器文件头的标识。区别于旧 CRADLE_DLL_（zipMagic，各段内容标记）。
const libMagic = "CRADLE_LIB_"

// libSegmentType 标识容器内各段的运行组件类型。
type libSegmentType string

const (
	// segCradle 必用段：含托盘 exe + x64.exe（服务引擎）+ app.manifest + icon.ico + LICENSE。
	segCradle libSegmentType = "cradle"
	// segNode 可选段：含 node.exe。缺失时解析端缺 node 回退系统 node / 用户 nodePath。
	segNode libSegmentType = "node"
)

// CradleSegment 描述容器内一个加密段的位置与属性。
type CradleSegment struct {
	Type      libSegmentType `json:"type"`
	Offset    int64          `json:"offset"`
	Length    int64          `json:"length"`
	Encrypted bool           `json:"encrypted"`
}

// CradleLibHeader 是容器 JSON 目录头。
type CradleLibHeader struct {
	Version  int             `json:"version"`
	Segments []CradleSegment `json:"segments"`
}

// cradleLibHeaderMaxLen 是目录头 JSON 的预估最大长度（用于预留头部空间）。
// 两个段、每段路径/字段完整，JSON 很小；预留 4096 字节足够，且不敏感。
const cradleLibHeaderMaxLen = 4096

// BuildCradleLib 把两个 7z 压缩包各自加密后拼装成新的 cradle.lib。
//
// cradle7z 必用（不存在报错）；node7z 可空（为空/不存在则容器只有 cradle 段）。
// 输出覆盖 outPath。返回实际写入的段数。
func BuildCradleLib(cradle7z, node7z, outPath string) (int, error) {
	if !FileExists(cradle7z) {
		return 0, fmt.Errorf("必用的 cradle.7z 不存在: %s", cradle7z)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return 0, fmt.Errorf("创建输出目录失败: %v", err)
	}

	// 逐段加密：先加密得到密文块，再据此算 offset/length。
	segments := []CradleSegment{}

	encCradle, err := EncryptTrayZip(readOrErr(cradle7z))
	if err != nil {
		return 0, fmt.Errorf("加密 cradle.7z 失败: %v", err)
	}
	segments = append(segments, CradleSegment{Type: segCradle, Length: int64(len(encCradle)), Encrypted: true})

	var encNode []byte
	if node7z != "" && FileExists(node7z) {
		var err error
		encNode, err = EncryptTrayZip(readOrErr(node7z))
		if err != nil {
			return 0, fmt.Errorf("加密 node.7z 失败: %v", err)
		}
		segments = append(segments, CradleSegment{Type: segNode, Length: int64(len(encNode)), Encrypted: true})
	}

	// 计算 offset：header(headerLen) 之后依次排列各段。
	// 先占位 headerLen = libMagic + 4B(头长度) + cradleLibHeaderMaxLen，再回填。
	const magicAndLen = int64(len(libMagic) + 4)
	cur := magicAndLen + cradleLibHeaderMaxLen
	for i := range segments {
		segments[i].Offset = cur
		cur += segments[i].Length
	}

	header := CradleLibHeader{Version: 1, Segments: segments}
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return 0, fmt.Errorf("序列化容器目录头失败: %v", err)
	}
	if int64(len(headerJSON)) > cradleLibHeaderMaxLen {
		return 0, fmt.Errorf("容器目录头超出预留长度 %d", cradleLibHeaderMaxLen)
	}

	out := &bytes.Buffer{}
	out.WriteString(libMagic)
	// 4 字节大端：目录头 JSON 长度（不含 magic 与长度本身）。
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(headerJSON)))
	out.Write(lenBuf[:])
	out.Write(headerJSON)
	// 补齐到 cradleLibHeaderMaxLen，保证各段 offset 稳定。
	if pad := cradleLibHeaderMaxLen - int64(len(headerJSON)); pad > 0 {
		out.Write(make([]byte, pad))
	}
	out.Write(encCradle)
	if len(segments) == 2 {
		out.Write(encNode)
	}

	if err := os.WriteFile(outPath, out.Bytes(), 0o644); err != nil {
		return 0, fmt.Errorf("写出 cradle.lib 失败: %v", err)
	}
	return len(segments), nil
}

// readOrErr 读取文件字节，失败返回空切片（由调用方负责非空校验）。
func readOrErr(path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return data
}

// CradleLib 是打开后的复合容器，持有文件句柄以便按需读段。
type CradleLib struct {
	path     string
	header   CradleLibHeader
	fileSize int64
}

// OpenCradleLib 读取并解析 cradle.lib 的 magic 与 JSON 目录头。
func OpenCradleLib(path string) (*CradleLib, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	// 头部 = libMagic + 4B(头长) + headerJSON。
	magic := make([]byte, len(libMagic))
	if _, err := f.ReadAt(magic, 0); err != nil {
		return nil, fmt.Errorf("读取容器 magic 失败: %v", err)
	}
	if !bytes.Equal(magic, []byte(libMagic)) {
		return nil, fmt.Errorf("不是有效的复合容器（缺 %s magic）: %s", libMagic, path)
	}
	var lenBuf [4]byte
	if _, err := f.ReadAt(lenBuf[:], int64(len(libMagic))); err != nil {
		return nil, fmt.Errorf("读取容器头长度失败: %v", err)
	}
	hdrLen := int64(binary.BigEndian.Uint32(lenBuf[:]))
	if hdrLen <= 0 || hdrLen > cradleLibHeaderMaxLen {
		return nil, fmt.Errorf("容器目录头长度非法: %d", hdrLen)
	}
	hdr := make([]byte, hdrLen)
	if _, err := f.ReadAt(hdr, int64(len(libMagic)+4)); err != nil {
		return nil, fmt.Errorf("读取容器目录头失败: %v", err)
	}
	var header CradleLibHeader
	if err := json.Unmarshal(hdr, &header); err != nil {
		return nil, fmt.Errorf("解析容器目录头失败: %v", err)
	}
	return &CradleLib{path: path, header: header, fileSize: st.Size()}, nil
}

// Segments 返回容器内的段列表。
func (l *CradleLib) Segments() []CradleSegment {
	return l.header.Segments
}

// HasSegment 判断指定类型的段是否存在。
func (l *CradleLib) HasSegment(t libSegmentType) bool {
	for _, s := range l.header.Segments {
		if s.Type == t {
			return true
		}
	}
	return false
}

// ReadSegment 按类型定位并解密出该段的原始 7z 字节。
// 段不存在返回 (nil, nil)，调用方据 HasSegment 或 nil 判断是否缺段。
func (l *CradleLib) ReadSegment(t libSegmentType) ([]byte, error) {
	for _, s := range l.header.Segments {
		if s.Type != t {
			continue
		}
		if s.Offset < 0 || s.Length <= 0 || s.Offset+s.Length > l.fileSize {
			return nil, fmt.Errorf("容器段 %s 越界（offset=%d len=%d file=%d）", t, s.Offset, s.Length, l.fileSize)
		}
		f, err := os.Open(l.path)
		if err != nil {
			return nil, err
		}
		data := make([]byte, s.Length)
		if _, err := f.ReadAt(data, s.Offset); err != nil {
			f.Close()
			return nil, fmt.Errorf("读取容器段 %s 失败: %v", t, err)
		}
		f.Close()
		if !s.Encrypted {
			return data, nil
		}
		plain, err := DecryptTrayZip(data)
		if err != nil {
			return nil, fmt.Errorf("解密容器段 %s 失败: %v", t, err)
		}
		return plain, nil
	}
	return nil, nil // 段不存在
}

// WriteSegmentTo 把某段的原始 7z 字节写出到磁盘文件（供 extract7z 解包）。
func (l *CradleLib) WriteSegmentTo(t libSegmentType, dst string) (bool, error) {
	data, err := l.ReadSegment(t)
	if err != nil {
		return false, err
	}
	if data == nil {
		return false, nil // 段不存在
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// extract7z 用 7zr.exe 把 archive（7z 字节文件）解包到 outDir。
// sevenZip 为 7zr.exe 完整路径。解包产物平铺在 outDir 下。
func extract7z(sevenZip, archive, outDir string) error {
	if !FileExists(sevenZip) {
		return fmt.Errorf("7zr.exe 不存在: %s（请确认 runtime/7zr.exe 已就位）", sevenZip)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	// 7zr.exe x <archive> -o<outdir> -y：-y 自动覆盖。
	if err := runCommand("", sevenZip, "x", archive, "-o"+outDir, "-y"); err != nil {
		return fmt.Errorf("7zr.exe 解包失败: %v", err)
	}
	return nil
}

// CradleLibComponents 是从复合容器 cradle.lib 解出的组件文件路径（供 Package() 组装 dist）。
type CradleLibComponents struct {
	TrayExe    string // 托盘 exe（cradle 段内首个非 x64.exe 的 .exe）
	ServiceExe string // 服务引擎 x64.exe
	NodeExe    string // node.exe（node 段存在时为路径；缺失为空）
	License    string // LICENSE（cradle 段内若有）
	IconIco    string // icon.ico（cradle 段内若有）
}

// ExtractCradleLib 打开复合容器（默认 assets/cradle.lib），把 cradle 段（必用）与 node 段
// （可选）用 runtime/7zr.exe 解包到 workDir，识别出各组件文件路径。
//
// libPath 为空时默认 root/assets/cradle.lib。
//
// 返回：
//   - (components, nil)：容器存在且至少解出托盘 exe；
//   - (nil, nil)：容器文件不存在（调用方回退旧逻辑）；
//   - (nil, err)：容器损坏、缺必用段、7z 解包失败等。
func ExtractCradleLib(root, libPath, workDir string) (*CradleLibComponents, error) {
	if libPath == "" {
		libPath = filepath.Join(root, assetDirName, "cradle.lib")
	}
	if !FileExists(libPath) {
		return nil, nil // 无容器，回退旧逻辑
	}
	lib, err := OpenCradleLib(libPath)
	if err != nil {
		return nil, fmt.Errorf("打开复合容器失败: %v", err)
	}
	sevenZip := filepath.Join(root, "runtime", "7zr.exe")
	comp := &CradleLibComponents{}

	// ---- cradle 段（必用）----
	cradle7z := filepath.Join(workDir, "cradle.7z")
	ok, err := lib.WriteSegmentTo(segCradle, cradle7z)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("复合容器缺少必用的 cradle 段")
	}
	cradleOut := filepath.Join(workDir, "cradle")
	if err := extract7z(sevenZip, cradle7z, cradleOut); err != nil {
		return nil, err
	}
	// 托盘 exe = 首个非 x64.exe 的 .exe（cradle.7z 内为 CradleApp.exe）。
	files, err := listExtractedFiles(cradleOut)
	if err != nil {
		return nil, err
	}
	for _, rel := range files {
		if strings.EqualFold(filepath.Ext(rel), ".exe") && !strings.EqualFold(filepath.Base(rel), "x64.exe") {
			comp.TrayExe = filepath.Join(cradleOut, rel)
			break
		}
	}
	if comp.TrayExe == "" {
		return nil, fmt.Errorf("cradle 段内未找到托盘 exe（.exe，非 x64.exe）")
	}
	// 服务引擎 x64.exe、LICENSE、icon.ico（有则取）。
	if p, ok := findFileByName(cradleOut, "x64.exe"); ok {
		comp.ServiceExe = p
	}
	if p, ok := findFileByName(cradleOut, "LICENSE"); ok {
		comp.License = p
	}
	if p, ok := findFileByName(cradleOut, "icon.ico"); ok {
		comp.IconIco = p
	}

	// ---- node 段（可选）----
	if lib.HasSegment(segNode) {
		node7z := filepath.Join(workDir, "node.7z")
		if ok, err := lib.WriteSegmentTo(segNode, node7z); err != nil {
			return nil, err
		} else if ok {
			nodeOut := filepath.Join(workDir, "node")
			if err := extract7z(sevenZip, node7z, nodeOut); err != nil {
				return nil, err
			}
			if p, ok := findFileByName(nodeOut, "node.exe"); ok {
				comp.NodeExe = p
			}
		}
	}
	return comp, nil
}

// 便捷：列出解包目录内所有文件（相对路径）。
func listExtractedFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil {
			return rerr
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	return files, err
}

// findFileByExt 在解包目录内找扩展名为 ext 的文件（不区分大小写，取第一个匹配普通文件）。
// ext 形如 ".exe"。
func findFileByExt(dir, ext string) (string, bool) {
	files, err := listExtractedFiles(dir)
	if err != nil {
		return "", false
	}
	for _, rel := range files {
		if strings.EqualFold(filepath.Ext(rel), ext) {
			return filepath.Join(dir, rel), true
		}
	}
	return "", false
}

// findFileByName 在解包目录内找文件名（含路径）末尾与 name 完全一致（不区分大小写）的普通文件。
func findFileByName(dir, name string) (string, bool) {
	files, err := listExtractedFiles(dir)
	if err != nil {
		return "", false
	}
	for _, rel := range files {
		if strings.EqualFold(rel, name) {
			return filepath.Join(dir, rel), true
		}
	}
	return "", false
}

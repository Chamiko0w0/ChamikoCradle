package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 产物目录布局（与打包端 internal/packager/crypto.go 的 dataDirName/webDirName 一致，改动需两边同步）：
//   dataDirName = "data"   原 runtime，放 node.exe/服务引擎/modules
//   webDirName  = "web"    data 下的子目录，整个 Next.js standalone 挪进这里
// 这样 dist 根目录不再直接暴露 server.js / package.json / .next 这些 Node/Next.js 打包痕迹。
const (
	dataDirName = "data"
	webDirName  = "web"
)

// Config holds the effective hosted web application settings used by the tray.
// It is assembled at load time from the minimal identity file app.dat (next to
// the tray exe) overlaid with the authoritative, receiver-editable config.json
// from ProgramData. This struct is what service.xml generation and tray display use.
type Config struct {
	AppName           string     `json:"appName"`
	ServiceID         string     `json:"serviceId"`
	ServiceName       string     `json:"serviceName"`
	ServiceDescription string    `json:"serviceDescription"`
	Port              int        `json:"port"`
	LogPath           string     `json:"logPath"`
	Log               *LogConfig `json:"log"`
	ServiceExeName    string     `json:"serviceExeName"`
	TrayTitle         string     `json:"trayTitle"`
	TrayTooltip       string     `json:"trayTooltip"`
	IconFile          string     `json:"iconFile"`
}

// LogConfig controls the service log rotation (the <log> element).
// All fields optional — zero values fall back to defaults in applyLogDefaults.
type LogConfig struct {
	Mode          string `json:"mode"`          // e.g. "roll-by-size" (default), "roll-by-time", "none"
	SizeThreshold int    `json:"sizeThreshold"` // KB, e.g. 2048 = 2MB; default 10240
	KeepFiles     int    `json:"keepFiles"`     // number of rotated files kept; default 8
}

// AppIdentity is the minimal identity file written into dist/app.dat (next to the
// tray exe). It is NOT user-editable — it is the fixed deployment identity the tray
// uses to locate the per-app ProgramData dir and the service engine, plus the
// "factory defaults" that get seeded into ProgramData config.json on first install.
type AppIdentity struct {
	AppName        string          `json:"appName"`
	ServiceID      string          `json:"serviceId"`
	ServiceExeName string          `json:"serviceExeName"`
	IconFile       string          `json:"iconFile"`
	Defaults       RuntimeConfig   `json:"defaults"`
}

// RuntimeConfig holds the authoritative, receiver-editable configurable options.
// It lives at C:\ProgramData\CradleApps\<appName>\config.json (writable by normal
// users), separate from the read-only program directory. When present it overrides
// the factory defaults from app.dat.
type RuntimeConfig struct {
	ServiceName       string     `json:"serviceName,omitempty"`
	ServiceDescription string    `json:"serviceDescription,omitempty"`
	Port              int        `json:"port,omitempty"`
	LogPath           string     `json:"logPath,omitempty"`
	Log               *LogConfig `json:"log,omitempty"`
	TrayTitle         string     `json:"trayTitle,omitempty"`
	TrayTooltip       string     `json:"trayTooltip,omitempty"`
}

// appDataDir is resolved lazily on first use (appName comes from app.dat).
var appDataDir string

// currentConfig is the loaded application configuration.
var currentConfig *Config

// getAppDataDir returns the per-app ProgramData base directory:
// C:\ProgramData\CradleApps\<appName>.
// All writable runtime data (config.json, service xml, logs) lives here so that
// the program install directory (incl. C:\Program Files) stays read-only at runtime.
func getAppDataDir() string {
	if appDataDir != "" {
		return appDataDir
	}
	programData := os.Getenv("ProgramData")
	if programData == "" {
		programData = `C:\ProgramData`
	}
	name := currentConfig.AppName
	if name == "" {
		name = "CradleApp"
	}
	appDataDir = filepath.Join(programData, "CradleApps", name)
	return appDataDir
}

// getServiceXmlPath returns the service config path:
// <appDataDir>\service\<serviceExeName without .exe>.xml.
// The service engine locates its config by the path passed on the command line
// (install/start/stop/uninstall), so it no longer needs to sit next to the exe.
func getServiceXmlPath() string {
	return filepath.Join(getAppDataDir(), "service",
		strings.TrimSuffix(currentConfig.ServiceExeName, ".exe")+".xml")
}

// getDefaultLogPath returns the default service log directory:
// <appDataDir>\logs, used when neither app.dat defaults nor config.json sets logPath.
func getDefaultLogPath() string {
	return filepath.Join(getAppDataDir(), "logs")
}

// getRuntimeConfigPath returns the receiver-editable config file path.
func getRuntimeConfigPath() string {
	return filepath.Join(getAppDataDir(), "config.json")
}

// loadRuntimeConfig reads the authoritative config.json from ProgramData.
// A missing or malformed file yields an empty RuntimeConfig (not an error), so the
// app keeps working with app.dat factory defaults until the file is fixed.
func loadRuntimeConfig() RuntimeConfig {
	var rc RuntimeConfig
	path := getRuntimeConfigPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return rc
	}
	// Unknown fields are ignored; a broken file is treated as empty to stay resilient.
	_ = json.Unmarshal(data, &rc)
	return rc
}

// seedRuntimeConfig writes ONLY the receiver-editable options (port + log) into
// ProgramData config.json, but ONLY if the file does not already exist. This
// preserves any config the receiver may have created/edited. The rest (service
// name/description, tray title/tooltip, log path) are factory defaults read from
// app.dat at runtime and are intentionally NOT written here, so the config.json
// the receiver opens only shows fields they can actually change. It is called
// from the elevated install action, where writing ProgramData is permitted.
func seedRuntimeConfig() error {
	path := getRuntimeConfigPath()
	if _, err := os.Stat(path); err == nil {
		return nil // already exists — never overwrite receiver edits
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return fmt.Errorf("创建配置目录失败 %s: %v", filepath.Dir(path), err)
	}
	// 只写用户可改的 port + log；出厂默认值（服务名/描述、托盘标题/提示、日志路径）
	// 由程序从 app.dat 读取，不写入 config.json。
	data, err := json.MarshalIndent(&struct {
		Port int        `json:"port,omitempty"`
		Log  *LogConfig `json:"log,omitempty"`
	}{
		Port: currentConfig.Port,
		Log:  currentConfig.Log,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化默认配置失败: %v", err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		return fmt.Errorf("写入默认配置失败 %s: %v", path, err)
	}
	return nil
}

// mergeRuntimeConfig applies ONLY the receiver-editable fields (port + log) from
// config.json over the effective config. All other fields (service name/
// description, log path, tray title/tooltip) are factory defaults read from
// app.dat and are intentionally NOT overridden by config.json — the receiver can
// only change port and log rotation via config.json.
func mergeRuntimeConfig(cfg *Config, rc RuntimeConfig) {
	if rc.Port != 0 {
		cfg.Port = rc.Port
	}
	if rc.Log != nil {
		if rc.Log.Mode != "" {
			cfg.Log.Mode = rc.Log.Mode
		}
		if rc.Log.SizeThreshold != 0 {
			cfg.Log.SizeThreshold = rc.Log.SizeThreshold
		}
		if rc.Log.KeepFiles != 0 {
			cfg.Log.KeepFiles = rc.Log.KeepFiles
		}
	}
}

// appFilePlain 对应 app.dat 的明文部分（仅 key）。
// 身份与出厂默认值（含 port/log/logPath）全部加密在 key 中，明文不暴露任何可配置项，
// 避免接收方误改明文。可配置项统一通过 ProgramData 的 config.json 修改。
type appFilePlain struct {
	Key string `json:"key"`
}

// loadConfig reads the minimal identity file app.dat (next to the tray exe),
// overlays the authoritative receiver config.json from ProgramData, and falls back
// the log directory to ProgramData\logs when no explicit logPath is set.
//
// 新格式（强制）：app.dat 明文只含 key；身份与全部出厂默认值（含 port/log/logPath）
// 用 AES-GCM 加密进 key，密钥从入口 exe 尾部读取。缺少 key 字段或解密失败即报错拒启
// （老包/被篡改）。
func loadConfig() (*Config, error) {
	baseDir := getBaseDir()
	identityPath := filepath.Join(baseDir, "app.dat")

	data, err := os.ReadFile(identityPath)
	if err != nil {
		return nil, fmt.Errorf("无法读取身份配置文件 %s: %v", identityPath, err)
	}

	var plain appFilePlain
	if err := json.Unmarshal(data, &plain); err != nil {
		return nil, fmt.Errorf("解析身份配置文件 %s 失败: %v", identityPath, err)
	}
	// 强制新格式：无 key 字段视为旧包，直接拒启（不兼容）。
	if plain.Key == "" {
		return nil, fmt.Errorf("身份配置文件 %s 缺少加密 key 字段（旧格式已不受支持，请重新打包）", identityPath)
	}

	// 从入口 exe 尾部取密钥并解密身份。
	key, err := readKeyFromExe()
	if err != nil {
		return nil, fmt.Errorf("%v\n请确认入口 exe 未被重新打包或替换。", err)
	}
	decrypted, err := aesGCMDecrypt(key, plain.Key)
	if err != nil {
		return nil, fmt.Errorf("%v\n身份文件可能被篡改，请勿修改 dist 下的 app.dat。", err)
	}
	var id AppIdentity
	if err := json.Unmarshal(decrypted, &id); err != nil {
		return nil, fmt.Errorf("解密后的身份解析失败: %v", err)
	}
	if id.AppName == "" {
		return nil, fmt.Errorf("身份配置文件 %s 缺少 appName", identityPath)
	}

	// Assemble the effective Config from decrypted identity + factory defaults.
	// port/log/logPath 均来自加密的 defaults（app.dat 明文不再暴露它们），
	// 之后由 ProgramData 的 config.json 覆盖。
	cfg := &Config{
		AppName:            id.AppName,
		ServiceID:          id.ServiceID,
		ServiceExeName:     id.ServiceExeName,
		IconFile:           id.IconFile,
		ServiceName:        id.Defaults.ServiceName,
		ServiceDescription: id.Defaults.ServiceDescription,
		Port:               id.Defaults.Port,
		LogPath:            id.Defaults.LogPath,
		Log:                id.Defaults.Log,
		TrayTitle:          id.Defaults.TrayTitle,
		TrayTooltip:        id.Defaults.TrayTooltip,
	}
	// Apply defaults for optional/empty fields.
	if cfg.ServiceID == "" {
		cfg.ServiceID = "CradleAppService"
	}
	if cfg.ServiceExeName == "" {
		cfg.ServiceExeName = "CradleAppService.exe"
	}
	if cfg.ServiceName == "" {
		cfg.ServiceName = cfg.ServiceID
	}
	if cfg.Port == 0 {
		cfg.Port = 3000
	}
	if cfg.TrayTitle == "" {
		cfg.TrayTitle = cfg.AppName
	}
	if cfg.TrayTooltip == "" {
		cfg.TrayTooltip = cfg.AppName
	}
	applyLogDefaults(cfg)

	currentConfig = cfg

	// Overlay authoritative receiver config.json (ProgramData), then default the log dir.
	mergeRuntimeConfig(currentConfig, loadRuntimeConfig())
	if currentConfig.LogPath == "" {
		currentConfig.LogPath = getDefaultLogPath()
	}

	return currentConfig, nil
}

// applyLogDefaults fills the Log config with defaults.
// If the whole "log" block is omitted, keep the current behavior (roll-by-size, 10MB x 8).
func applyLogDefaults(cfg *Config) {
	if cfg.Log == nil {
		cfg.Log = &LogConfig{}
	}
	if cfg.Log.Mode == "" {
		cfg.Log.Mode = "roll-by-size"
	}
	if cfg.Log.SizeThreshold <= 0 {
		cfg.Log.SizeThreshold = 10240
	}
	if cfg.Log.KeepFiles <= 0 {
		cfg.Log.KeepFiles = 8
	}
}

// getConfig returns the current config, loading it on first use.
func getConfig() (*Config, error) {
	if currentConfig != nil {
		return currentConfig, nil
	}
	return loadConfig()
}

// AppURL returns the full URL to open the web app in the browser.
func (c *Config) AppURL() string {
	return fmt.Sprintf("http://localhost:%d", c.Port)
}

// ServiceExePath returns the full path to the service executable in data/.
func (c *Config) ServiceExePath(baseDir string) string {
	return filepath.Join(baseDir, dataDirName, c.ServiceExeName)
}

// WebServerJsPath returns the full path to the Next.js standalone web entry
// (data/web/server.js), the <arguments> target for the service engine.
func (c *Config) WebServerJsPath(baseDir string) string {
	return filepath.Join(baseDir, dataDirName, webDirName, "server.js")
}

// WebDirPath returns the full path to the standalone web dir (data/web),
// used as the WinSW working directory so process.chdir(__dirname) resolves
// .next / package.json / node_modules correctly.
func (c *Config) WebDirPath(baseDir string) string {
	return filepath.Join(baseDir, dataDirName, webDirName)
}

// TrayMutexName returns a unique mutex name derived from the service.
func (c *Config) TrayMutexName() string {
	return "Global\\" + c.ServiceID + "Tray"
}

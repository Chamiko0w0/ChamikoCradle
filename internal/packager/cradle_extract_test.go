package packager

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// TestExtractCradleLib decrypts assets/cradle.lib (CRADLE_DLL_ container) and
// extracts every entry to the given output dir, mirroring the real flat tray zip.
func TestExtractCradleLib(t *testing.T) {
	lib := `C:\Code\NodeJS\ChamikoCradle\assets\cradle.lib`
	out := `C:\Code\NodeJS\ChamikoCradle\_cradle_extracted`
	if err := os.RemoveAll(out); err != nil {
		t.Fatalf("clean out dir: %v", err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatalf("mkdir out: %v", err)
	}

	raw, err := os.ReadFile(lib)
	if err != nil {
		t.Fatalf("read cradle.lib: %v", err)
	}
	zipData, err := DecryptTrayZip(raw)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		dst := filepath.Join(out, f.Name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dst, err)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read entry %s: %v", f.Name, err)
		}
		if err := os.WriteFile(dst, data, 0o755); err != nil {
			t.Fatalf("write %s: %v", dst, err)
		}
		t.Logf("extracted: %s (%d bytes)", f.Name, len(data))
	}
}

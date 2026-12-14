package agent

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rebench/db"
)

func TestApplyReadelfHeaderGuardAgainstErrors(t *testing.T) {
	s := db.Sample{Format: "SHELL_SCRIPT", Arch: "noarch", Bits: 0}
	applyReadelfHeader(&s, "readelf: Error: Not an ELF file - it has the wrong magic bytes at the start\n")
	if s.Format != "SHELL_SCRIPT" || s.Bits != 0 || s.Arch != "noarch" {
		t.Fatalf("applyReadelfHeader must ignore error output, got %+v", s)
	}

	s2 := db.Sample{Format: "unknown"}
	applyReadelfHeader(&s2, "ELF Header:\n  Class:                             ELF64\n  Machine:                           Advanced Micro Devices X86-64\n  Entry point address:               0x401000\n")
	if s2.Format != "ELF" || s2.Bits != 64 || s2.Arch != "x86_64" || s2.EntryVA != "0x401000" {
		t.Fatalf("expected ELF header parsed cleanly, got %+v", s2)
	}
}

func TestUniversalFormatDetection(t *testing.T) {
	dir := t.TempDir()

	writeSample := func(name string, content []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, content, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	cases := []struct {
		name     string
		content  []byte
		wantFmt  string
		wantCat  string
		fileDesc string
	}{
		{"elf_bin", []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0}, "ELF", "binary", ""},
		{"macho_bin", []byte{0xcf, 0xfa, 0xed, 0xfe, 0, 0, 0, 0}, "Mach-O", "binary", ""},
		{"installer.exe", []byte{'M', 'Z', 0x90, 0x00}, "PE", "binary", ""},
		{"app.apk", []byte{'P', 'K', 0x03, 0x04, 0x14, 0x00}, "APK", "archive", ""},
		{"lib.jar", []byte{'P', 'K', 0x03, 0x04, 0x14, 0x00}, "JAR", "archive", ""},
		{"bundle.zip", []byte{'P', 'K', 0x03, 0x04, 0x14, 0x00}, "ZIP", "archive", ""},
		{"bundle.tar.gz", []byte{0x1f, 0x8b, 0x08, 0x00}, "TAR.GZ", "archive", ""},
		{"bundle.tgz", []byte{0x1f, 0x8b, 0x08, 0x00}, "TAR.GZ", "archive", ""},
		{"raw.7z", []byte{'7', 'z', 0xbc, 0xaf, 0x27, 0x1c}, "7Z", "archive", ""},
		{"raw.rar", []byte{'R', 'a', 'r', '!', 0x1a, 0x07}, "RAR", "archive", ""},
		{"setup.msi", []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}, "MSI", "package", ""},
		{"pkg.deb", []byte("!<arch>\ndebian-binary   "), "DEB", "package", ""},
		{"pkg.rpm", []byte{0xed, 0xab, 0xee, 0xdb, 0, 0}, "RPM", "package", ""},
		{"deploy.sh", []byte("#!/bin/bash\necho hi\n"), "SHELL_SCRIPT", "script", ""},
		{"tool.py", []byte("#!/usr/bin/env python3\ndef run(): pass\n"), "PYTHON", "script", ""},
		{"index.js", []byte("function init() { return 1; }\n"), "JAVASCRIPT", "script", ""},
		{"setup.ps1", []byte("function Invoke-Check { Write-Host 'ok' }\n"), "POWERSHELL", "script", ""},
		{"notes.md", []byte("# Title\nSome docs\n"), "MARKDOWN", "text", ""},
		{"config.json", []byte(`{"host":"https://example.com"}`), "JSON", "text", ""},
		{"shebang_only", []byte("#!/usr/bin/env python3\nprint(1)\n"), "PYTHON", "script", ""},
	}

	for _, tc := range cases {
		p := writeSample(tc.name, tc.content)
		gotFmt, gotCat := detectSampleFormat(p, tc.name, tc.fileDesc)
		if gotFmt != tc.wantFmt || gotCat != tc.wantCat {
			t.Fatalf("detectSampleFormat(%s): got (%s, %s), want (%s, %s)", tc.name, gotFmt, gotCat, tc.wantFmt, tc.wantCat)
		}
	}
}

func TestAnalyzeSampleZipUnpackAndSymbols(t *testing.T) {
	taskDir := t.TempDir()
	samplesDir := filepath.Join(taskDir, "samples")
	if err := os.MkdirAll(samplesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	zipPath := filepath.Join(samplesDir, "payload_bundle.zip")
	createTestZip(t, zipPath, map[string]string{
		"README.md":          "# Payload bundle\n",
		"scripts/install.sh": "#!/bin/bash\necho installed\n",
		"bin/helper.py":      "def main():\n    return 42\n",
		"native/libcore.so":  "\x7fELFdummy",
	})

	info, err := os.Stat(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	analyzed, err := analyzeSample(context.Background(), 1, zipPath, "payload_bundle.zip", info.Size(), "deadbeef")
	if err != nil {
		t.Fatalf("analyzeSample zip failed: %v", err)
	}
	if analyzed.Sample.Format != "ZIP" || analyzed.Sample.Bits != 0 || analyzed.Sample.Arch != "noarch" {
		t.Fatalf("unexpected zip sample metadata: format=%s bits=%d arch=%s", analyzed.Sample.Format, analyzed.Sample.Bits, analyzed.Sample.Arch)
	}
	if analyzed.Unpack == nil {
		t.Fatalf("expected unpack result for zip sample")
	}

	wantUnpackDir := filepath.Join(taskDir, "workspace", "unpacked", "payload_bundle")
	if filepath.Clean(analyzed.Unpack.UnpackedDir) != filepath.Clean(wantUnpackDir) {
		t.Fatalf("expected unpack dir %s, got %s", wantUnpackDir, analyzed.Unpack.UnpackedDir)
	}
	if analyzed.Unpack.TotalFiles != 4 {
		t.Fatalf("expected 4 extracted files, got %d", analyzed.Unpack.TotalFiles)
	}
	if len(analyzed.Unpack.DetectedBinaries) != 3 {
		t.Fatalf("expected 3 detected binaries (.sh, .py, .so), got %v", analyzed.Unpack.DetectedBinaries)
	}

	// Verify extracted file exists on disk.
	if data, err := os.ReadFile(filepath.Join(wantUnpackDir, "scripts", "install.sh")); err != nil || !strings.Contains(string(data), "echo installed") {
		t.Fatalf("expected extracted install.sh on disk, err=%v", err)
	}

	// Verify metadata JSON contains required keys.
	var meta map[string]any
	if err := json.Unmarshal(analyzed.Sample.Metadata, &meta); err != nil {
		t.Fatalf("invalid metadata JSON: %v", err)
	}
	if meta["unpacked_dir"] == "" || meta["extracted_files_count"] != float64(4) {
		t.Fatalf("missing unpack fields in sample metadata: %+v", meta)
	}

	// Verify module symbols generated for archive files.
	syms := buildArchiveFileSymbols(10, 1, analyzed.Unpack)
	if len(syms) != 4 {
		t.Fatalf("expected 4 archive symbols, got %d", len(syms))
	}
	if syms[0].Kind != "module" {
		t.Fatalf("expected archive symbol kind=module (schema-valid), got %s", syms[0].Kind)
	}
}

func TestAnalyzeSampleTarGzUnpack(t *testing.T) {
	taskDir := t.TempDir()
	samplesDir := filepath.Join(taskDir, "samples")
	if err := os.MkdirAll(samplesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	tgzPath := filepath.Join(samplesDir, "release.tar.gz")
	createTestTarGz(t, tgzPath, map[string]string{
		"release/run.sh":   "#!/bin/sh\necho ok\n",
		"release/app.js":   "function main() {}\n",
		"release/info.txt": "hello tar.gz",
	})

	info, err := os.Stat(tgzPath)
	if err != nil {
		t.Fatal(err)
	}
	analyzed, err := analyzeSample(context.Background(), 2, tgzPath, "release.tar.gz", info.Size(), "cafebabe")
	if err != nil {
		t.Fatalf("analyzeSample tar.gz failed: %v", err)
	}
	if analyzed.Sample.Format != "TAR.GZ" || analyzed.Sample.Bits != 0 || analyzed.Sample.Arch != "noarch" {
		t.Fatalf("unexpected tar.gz sample fields: %+v", analyzed.Sample)
	}
	if analyzed.Unpack == nil || analyzed.Unpack.TotalFiles != 3 || len(analyzed.Unpack.DetectedBinaries) != 2 {
		t.Fatalf("unexpected tar.gz unpack result: %+v", analyzed.Unpack)
	}
}

func TestArchiveZipSlipAndZipBombProtection(t *testing.T) {
	tmp := t.TempDir()
	destDir := filepath.Join(tmp, "out")

	// 1. Zip Slip via ".." in ZIP
	slipZip := filepath.Join(tmp, "slip.zip")
	createTestZip(t, slipZip, map[string]string{
		"../../escaped.txt": "pwned",
	})
	if _, err := unpackArchiveSafely(context.Background(), slipZip, "ZIP", destDir); err == nil || !strings.Contains(strings.ToLower(err.Error()), "zip slip") {
		t.Fatalf("expected zip slip error for .. entry, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("escaped.txt must not be created outside destDir")
	}

	// 2. Zip Slip via absolute path in TAR
	slipTar := filepath.Join(tmp, "slip.tar.gz")
	createTestTarGz(t, slipTar, map[string]string{
		"/etc/evil.conf": "bad",
	})
	if _, err := unpackArchiveSafely(context.Background(), slipTar, "TAR.GZ", destDir); err == nil || !strings.Contains(strings.ToLower(err.Error()), "zip slip") {
		t.Fatalf("expected zip slip error for absolute tar entry, got %v", err)
	}

	// 3. Zip Bomb size limit enforcement in writeLimitedArchiveFile
	bombTarget := filepath.Join(destDir, "bomb.bin")
	if _, err := writeLimitedArchiveFile(bombTarget, bytes.NewReader(bytes.Repeat([]byte("A"), 1024)), 512); err == nil || !strings.Contains(strings.ToLower(err.Error()), "zip bomb") {
		t.Fatalf("expected zip bomb error when exceeding byte limit, got %v", err)
	}
	if _, err := os.Stat(bombTarget); !os.IsNotExist(err) {
		t.Fatalf("partial zip bomb file should be removed")
	}
}

func TestAnalyzeSampleScriptMetadataExtraction(t *testing.T) {
	dir := t.TempDir()

	shPath := filepath.Join(dir, "installer.sh")
	shContent := `#!/usr/bin/env bash
set -euo pipefail
API_URL="https://downloads.example.com/agent/v2/install.bin"

download_payload() {
  curl -fsSL "$API_URL" -o /tmp/payload
}

function verify_checksum {
  echo "secret_token=abc12345"
}
`
	if err := os.WriteFile(shPath, []byte(shContent), 0o644); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(shPath)
	analyzed, err := analyzeSample(context.Background(), 3, shPath, "installer.sh", info.Size(), "112233")
	if err != nil {
		t.Fatalf("analyzeSample script failed: %v", err)
	}
	if analyzed.Sample.Format != "SHELL_SCRIPT" || analyzed.Sample.Bits != 0 || analyzed.Sample.Arch != "noarch" {
		t.Fatalf("unexpected script sample fields: format=%s bits=%d arch=%s", analyzed.Sample.Format, analyzed.Sample.Bits, analyzed.Sample.Arch)
	}
	if analyzed.Meta["shebang"] != "#!/usr/bin/env bash" {
		t.Fatalf("expected shebang in metadata, got %v", analyzed.Meta["shebang"])
	}
	if len(analyzed.Funcs) != 2 {
		t.Fatalf("expected 2 bash functions (download_payload, verify_checksum), got %+v", analyzed.Funcs)
	}
	foundURL := false
	for _, s := range analyzed.Strings {
		if strings.Contains(s.Value, "https://downloads.example.com/agent/v2/install.bin") {
			foundURL = true
			break
		}
	}
	if !foundURL {
		t.Fatalf("expected URL extracted as string symbol, got %+v", analyzed.Strings)
	}

	// Python script test
	pyPath := filepath.Join(dir, "decryptor.py")
	pyContent := `#!/usr/bin/env python3
class KeyLoader:
    pass

def decrypt_blob(data):
    endpoint = "https://api.example.org/keys"
    return data
`
	if err := os.WriteFile(pyPath, []byte(pyContent), 0o644); err != nil {
		t.Fatal(err)
	}
	pyInfo, _ := os.Stat(pyPath)
	pyAnalyzed, err := analyzeSample(context.Background(), 3, pyPath, "decryptor.py", pyInfo.Size(), "445566")
	if err != nil {
		t.Fatalf("analyzeSample python failed: %v", err)
	}
	if pyAnalyzed.Sample.Format != "PYTHON" || len(pyAnalyzed.Funcs) != 2 {
		t.Fatalf("expected PYTHON with 2 defs/classes, got fmt=%s funcs=%+v", pyAnalyzed.Sample.Format, pyAnalyzed.Funcs)
	}
}

func createTestZip(t *testing.T, zipPath string, files map[string]string) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func createTestTarGz(t *testing.T, tgzPath string, files map[string]string) {
	t.Helper()
	f, err := os.Create(tgzPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
}

package agent

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/elf"
	"debug/pe"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"rebench/db"
	"rebench/sandbox"
)

const (
	maxIngestStrings     = 300
	maxIngestFunctions   = 1000
	ingestToolTimeout    = 10 * time.Second
	maxScriptInspectSize = 2 * 1024 * 1024 // 2MB
	maxArchiveTotalBytes = 512 * 1024 * 1024
	maxArchiveFiles      = 4000
	maxExtractedPreview  = 80
	maxArchiveSymbols    = 120
)

type parsedSection struct {
	Name    string
	VAStart string
	VAEnd   string
	VAVal   uint64
	Offset  uint64
	Size    int64
	Flags   string
}

type parsedFunction struct {
	Name    string
	VAStart string
	VAEnd   string
	VAVal   uint64
	Size    int64
}

type parsedString struct {
	Value   string
	Offset  uint64
	VAStart string
}

type unpackedFileInfo struct {
	RelPath   string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	IsBinary  bool   `json:"is_binary,omitempty"`
}

type unpackResult struct {
	UnpackedDir      string             `json:"unpacked_dir"`
	TotalFiles       int                `json:"extracted_files_count"`
	TotalBytes       int64              `json:"extracted_total_bytes"`
	Preview          []unpackedFileInfo `json:"extracted_preview"`
	DetectedBinaries []string           `json:"detected_binaries"`
	AllFiles         []unpackedFileInfo `json:"-"`
	Error            string             `json:"unpack_error,omitempty"`
}

type analyzedSample struct {
	Sample   db.Sample
	Category string
	Sections []parsedSection
	Funcs    []parsedFunction
	Strings  []parsedString
	Unpack   *unpackResult
	Meta     map[string]any
}

// IngestSample analyzes any sample (native binary, archive, package/installer, script, or document)
// at samplePath and persists the Sample plus hierarchical Symbol rows to PostgreSQL.
func IngestSample(ctx context.Context, store *db.DB, taskID int64, samplePath, originalName string) (db.Sample, []db.Symbol, error) {
	if store == nil {
		return db.Sample{}, nil, fmt.Errorf("store is required")
	}
	absPath, err := filepath.Abs(samplePath)
	if err != nil {
		return db.Sample{}, nil, fmt.Errorf("resolve samplePath: %w", err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return db.Sample{}, nil, fmt.Errorf("stat sample: %w", err)
	}
	if info.IsDir() {
		return db.Sample{}, nil, fmt.Errorf("samplePath %q is a directory", absPath)
	}

	hashHex, err := computeFileSHA256(absPath)
	if err != nil {
		return db.Sample{}, nil, fmt.Errorf("hash sample: %w", err)
	}

	if strings.TrimSpace(originalName) == "" {
		originalName = filepath.Base(absPath)
	}

	analyzed, err := analyzeSample(ctx, taskID, absPath, originalName, info.Size(), hashHex)
	if err != nil {
		return db.Sample{}, nil, err
	}

	savedSample, err := store.UpsertSample(ctx, analyzed.Sample)
	if err != nil {
		return db.Sample{}, nil, err
	}

	// Step 1: Upsert root sample symbol.
	rootBatch, err := store.UpsertSymbols(ctx, savedSample.ID, []db.Symbol{
		{
			SampleID:  savedSample.ID,
			Kind:      "sample",
			Name:      originalName,
			VAStart:   savedSample.EntryVA,
			SizeBytes: savedSample.SizeBytes,
			DedupKey:  "sample:" + savedSample.SHA256,
			Metadata:  analyzed.Sample.Metadata,
		},
	})
	if err != nil {
		return savedSample, nil, fmt.Errorf("upsert root symbol: %w", err)
	}
	rootID := rootBatch[0].ID
	allSaved := append([]db.Symbol{}, rootBatch...)

	// Step 2: Upsert section symbols under rootID (native binaries).
	secIDByIndex := make(map[int]int64, len(analyzed.Sections))
	if len(analyzed.Sections) > 0 {
		secSyms := make([]db.Symbol, 0, len(analyzed.Sections))
		for _, sec := range analyzed.Sections {
			secMeta, _ := json.Marshal(map[string]any{
				"offset": fmt.Sprintf("0x%x", sec.Offset),
				"flags":  sec.Flags,
			})
			secSyms = append(secSyms, db.Symbol{
				SampleID:  savedSample.ID,
				ParentID:  &rootID,
				Kind:      "section",
				Name:      sec.Name,
				VAStart:   sec.VAStart,
				VAEnd:     sec.VAEnd,
				SizeBytes: sec.Size,
				DedupKey:  fmt.Sprintf("section:%s:%s", sec.Name, sec.VAStart),
				Metadata:  secMeta,
			})
		}
		savedSecs, err := store.UpsertSymbols(ctx, savedSample.ID, secSyms)
		if err != nil {
			return savedSample, allSaved, fmt.Errorf("upsert section symbols: %w", err)
		}
		for i := range savedSecs {
			secIDByIndex[i] = savedSecs[i].ID
		}
		allSaved = append(allSaved, savedSecs...)
	}

	// Step 2b: Upsert discovered archive files as module symbols under rootID.
	if analyzed.Unpack != nil && len(analyzed.Unpack.AllFiles) > 0 {
		archiveSyms := buildArchiveFileSymbols(savedSample.ID, rootID, analyzed.Unpack)
		if len(archiveSyms) > 0 {
			savedFiles, err := store.UpsertSymbols(ctx, savedSample.ID, archiveSyms)
			if err != nil {
				return savedSample, allSaved, fmt.Errorf("upsert archive file symbols: %w", err)
			}
			allSaved = append(allSaved, savedFiles...)
		}
	}

	// Step 3: Upsert function & string symbols linked to their containing section (else rootID).
	childSyms := make([]db.Symbol, 0, len(analyzed.Funcs)+len(analyzed.Strings))
	for _, fn := range analyzed.Funcs {
		parentID := findSectionByVA(analyzed.Sections, secIDByIndex, fn.VAVal)
		if parentID == nil {
			parentID = &rootID
		}
		childSyms = append(childSyms, db.Symbol{
			SampleID:  savedSample.ID,
			ParentID:  parentID,
			Kind:      "function",
			Name:      fn.Name,
			VAStart:   fn.VAStart,
			VAEnd:     fn.VAEnd,
			SizeBytes: fn.Size,
			DedupKey:  fmt.Sprintf("function:%s:%s", fn.VAStart, fn.Name),
		})
	}
	for _, st := range analyzed.Strings {
		parentID := findSectionByOffset(analyzed.Sections, secIDByIndex, st.Offset)
		if parentID == nil {
			parentID = &rootID
		}
		va := st.VAStart
		if va == "" {
			va = fmt.Sprintf("file+0x%x", st.Offset)
		}
		strMeta, _ := json.Marshal(map[string]any{
			"file_offset": fmt.Sprintf("0x%x", st.Offset),
		})
		dedupKey := fmt.Sprintf("string:0x%x", st.Offset)
		if strings.HasPrefix(va, "line:") {
			dedupKey = fmt.Sprintf("string:%s:%s", va, truncateText(st.Value, 64))
		}
		childSyms = append(childSyms, db.Symbol{
			SampleID:  savedSample.ID,
			ParentID:  parentID,
			Kind:      "string",
			Name:      truncateText(st.Value, 160),
			VAStart:   va,
			SizeBytes: int64(len(st.Value)),
			Signature: st.Value,
			DedupKey:  dedupKey,
			Metadata:  strMeta,
		})
	}

	if len(childSyms) > 0 {
		savedChildren, err := store.UpsertSymbols(ctx, savedSample.ID, childSyms)
		if err != nil {
			return savedSample, allSaved, fmt.Errorf("upsert child symbols: %w", err)
		}
		allSaved = append(allSaved, savedChildren...)
	}

	return savedSample, allSaved, nil
}

// analyzeSample performs format detection, binary/archive/script extraction, and metadata assembly
// without touching the database (making the full pipeline directly unit-testable).
func analyzeSample(ctx context.Context, taskID int64, absPath, originalName string, sizeBytes int64, hashHex string) (analyzedSample, error) {
	sample := db.Sample{
		TaskID:    taskID,
		Name:      originalName,
		SHA256:    hashHex,
		Format:    "unknown",
		Arch:      "noarch",
		Bits:      0,
		SizeBytes: sizeBytes,
		FilePath:  absPath,
	}

	fileDesc := strings.TrimSpace(runIngestCmd(ctx, "file", "-b", absPath))
	format, category := detectSampleFormat(absPath, originalName, fileDesc)
	sample.Format = format

	metaMap := map[string]any{
		"file_desc": fileDesc,
		"category":  category,
	}

	var sections []parsedSection
	var funcs []parsedFunction
	var strs []parsedString
	var unpackRes *unpackResult

	switch category {
	case "binary":
		sample.Arch = "unknown"
		sample.Bits = 64
		if fileDesc != "" {
			applyFileOutput(&sample, fileDesc)
		}
		if sample.Format == "ELF" || sample.Format == "unknown" {
			if readelfHdr := runIngestCmd(ctx, "readelf", "-h", "-W", absPath); readelfHdr != "" {
				applyReadelfHeader(&sample, readelfHdr)
			}
			if readelfSec := runIngestCmd(ctx, "readelf", "-S", "-W", absPath); readelfSec != "" {
				sections = parseReadelfSections(readelfSec, &sample)
			}
		}

		// Fallback / supplement via Go stdlib debug/elf or debug/pe.
		if sample.Format == "unknown" || len(sections) == 0 || sample.EntryVA == "" {
			supplementFromStdlib(absPath, &sample, &sections)
		}

		if nmOut := runIngestCmd(ctx, "nm", "-C", "--defined-only", absPath); nmOut != "" {
			funcs = parseNmFunctions(nmOut)
		}
		if len(funcs) == 0 {
			funcs = fallbackELFFunctions(absPath)
		}
		// When stripped or no symbols were found by nm, scan objdump -d for function entry prologues.
		if len(funcs) == 0 || sample.Stripped {
			if objOut := runIngestCmd(ctx, "objdump", "-d", absPath); objOut != "" {
				scanned := scanObjdumpPrologues(objOut, sample.EntryVA)
				if len(scanned) > 0 {
					funcs = mergeFunctions(funcs, scanned)
				}
			}
		}
		if len(funcs) > maxIngestFunctions {
			funcs = funcs[:maxIngestFunctions]
		}

		if strOut := runIngestCmd(ctx, "strings", "-tx", "-n", "5", absPath); strOut != "" {
			strs = parseStringsOutput(strOut, sections)
		} else {
			strs = extractStringsFallback(absPath, sections)
		}
		if len(strs) > maxIngestStrings {
			strs = strs[:maxIngestStrings]
		}

		// Record PE installer / .NET hints if present in file(1) output.
		if sample.Format == "PE" && fileDesc != "" {
			lowerDesc := strings.ToLower(fileDesc)
			switch {
			case strings.Contains(lowerDesc, "mono/.net") || strings.Contains(lowerDesc, ".net assembly"):
				metaMap["runtime_hint"] = "dotnet"
			case strings.Contains(lowerDesc, "nullsoft") || strings.Contains(lowerDesc, "nsis"):
				metaMap["installer_hint"] = "nsis"
			case strings.Contains(lowerDesc, "inno setup"):
				metaMap["installer_hint"] = "inno"
			}
		}

	case "archive":
		sample.Bits = 0
		sample.Arch = "noarch"
		destDir := resolveUnpackDir(absPath, originalName)
		res, unpackErr := unpackArchiveSafely(ctx, absPath, format, destDir)
		unpackRes = &res
		metaMap["unpacked_dir"] = res.UnpackedDir
		metaMap["extracted_files_count"] = res.TotalFiles
		metaMap["extracted_total_bytes"] = res.TotalBytes
		metaMap["extracted_preview"] = res.Preview
		metaMap["detected_binaries"] = res.DetectedBinaries
		if unpackErr != nil {
			res.Error = unpackErr.Error()
			metaMap["unpack_error"] = unpackErr.Error()
		}

	case "script", "text":
		sample.Bits = 0
		sample.Arch = "noarch"
		if sizeBytes <= maxScriptInspectSize {
			shebang, urls, scriptFuncs, scriptStrs := extractScriptMetadata(absPath, format)
			funcs = scriptFuncs
			strs = scriptStrs
			if shebang != "" {
				metaMap["shebang"] = shebang
			}
			if len(urls) > 0 {
				metaMap["urls"] = urls
			}
		}

	case "package":
		sample.Bits = 0
		sample.Arch = "noarch"
		if strOut := runIngestCmd(ctx, "strings", "-tx", "-n", "6", absPath); strOut != "" {
			strs = parseStringsOutput(strOut, nil)
		} else if sizeBytes <= maxScriptInspectSize {
			strs = extractStringsFallback(absPath, nil)
		}
		if len(strs) > maxIngestStrings {
			strs = strs[:maxIngestStrings]
		}

	default:
		sample.Bits = 0
		sample.Arch = "noarch"
		if sizeBytes <= maxScriptInspectSize {
			strs = extractStringsFallback(absPath, nil)
			if len(strs) > maxIngestStrings {
				strs = strs[:maxIngestStrings]
			}
		}
	}

	metaMap["section_count"] = len(sections)
	metaMap["func_count"] = len(funcs)
	metaMap["string_count"] = len(strs)

	metaBytes, _ := json.Marshal(metaMap)
	sample.Metadata = metaBytes

	return analyzedSample{
		Sample:   sample,
		Category: category,
		Sections: sections,
		Funcs:    funcs,
		Strings:  strs,
		Unpack:   unpackRes,
		Meta:     metaMap,
	}, nil
}

// detectSampleFormat classifies any file using magic bytes, filename extension, shebang, and file(1) output.
func detectSampleFormat(absPath, originalName, fileDesc string) (format string, category string) {
	header := readMagicHeader(absPath, 512)
	lowerName := strings.ToLower(originalName)
	if lowerName == "" {
		lowerName = strings.ToLower(filepath.Base(absPath))
	}
	ext := strings.ToLower(filepath.Ext(lowerName))

	// 1. Magic bytes detection (highest priority for binary & archive formats).
	if len(header) >= 4 && bytes.Equal(header[:4], []byte{0x7f, 'E', 'L', 'F'}) {
		return "ELF", "binary"
	}
	if len(header) >= 2 && header[0] == 'M' && header[1] == 'Z' {
		if pf, err := pe.Open(absPath); err == nil {
			_ = pf.Close()
			return "PE", "binary"
		}
		if ext == ".exe" || ext == ".dll" || ext == ".sys" || ext == ".ocx" || ext == ".scr" {
			return "PE", "binary"
		}
	}
	if isMachOMagic(header) {
		return "Mach-O", "binary"
	}
	// ZIP / APK / JAR / IPA magic
	if len(header) >= 4 && header[0] == 'P' && header[1] == 'K' &&
		((header[2] == 0x03 && header[3] == 0x04) || (header[2] == 0x05 && header[3] == 0x06) || (header[2] == 0x07 && header[3] == 0x08)) {
		switch ext {
		case ".apk":
			return "APK", "archive"
		case ".jar":
			return "JAR", "archive"
		case ".ipa":
			return "IPA", "archive"
		default:
			return "ZIP", "archive"
		}
	}
	// GZIP / TAR.GZ / TGZ magic
	if len(header) >= 2 && header[0] == 0x1f && header[1] == 0x8b {
		if strings.HasSuffix(lowerName, ".tar.gz") || ext == ".tgz" {
			return "TAR.GZ", "archive"
		}
		return "GZIP", "archive"
	}
	// TAR magic ("ustar" at offset 257)
	if len(header) >= 262 && bytes.Equal(header[257:262], []byte("ustar")) {
		return "TAR", "archive"
	}
	// 7Z magic
	if len(header) >= 6 && bytes.Equal(header[:6], []byte{'7', 'z', 0xbc, 0xaf, 0x27, 0x1c}) {
		return "7Z", "archive"
	}
	// RAR magic ("Rar!\x1a\x07")
	if len(header) >= 6 && bytes.Equal(header[:6], []byte{'R', 'a', 'r', '!', 0x1a, 0x07}) {
		return "RAR", "archive"
	}
	// RPM magic
	if len(header) >= 4 && bytes.Equal(header[:4], []byte{0xed, 0xab, 0xee, 0xdb}) {
		return "RPM", "package"
	}
	// DEB magic ("!<arch>\n")
	if len(header) >= 8 && bytes.Equal(header[:8], []byte("!<arch>\n")) && (ext == ".deb" || bytes.Contains(header, []byte("debian-binary"))) {
		return "DEB", "package"
	}
	// MSI OLE Compound File magic
	if len(header) >= 8 && bytes.Equal(header[:8], []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}) && ext == ".msi" {
		return "MSI", "package"
	}

	// 2. Extension-based detection.
	if strings.HasSuffix(lowerName, ".tar.gz") || ext == ".tgz" {
		return "TAR.GZ", "archive"
	}
	switch ext {
	case ".zip":
		return "ZIP", "archive"
	case ".jar":
		return "JAR", "archive"
	case ".apk":
		return "APK", "archive"
	case ".ipa":
		return "IPA", "archive"
	case ".tar":
		return "TAR", "archive"
	case ".gz":
		return "GZIP", "archive"
	case ".7z":
		return "7Z", "archive"
	case ".rar":
		return "RAR", "archive"
	case ".msi":
		return "MSI", "package"
	case ".deb":
		return "DEB", "package"
	case ".rpm":
		return "RPM", "package"
	case ".dmg":
		return "DMG", "package"
	case ".sh", ".bash":
		return "SHELL_SCRIPT", "script"
	case ".ps1":
		return "POWERSHELL", "script"
	case ".py":
		return "PYTHON", "script"
	case ".js", ".mjs", ".cjs":
		return "JAVASCRIPT", "script"
	case ".ts", ".tsx":
		return "TYPESCRIPT", "script"
	case ".bat", ".cmd":
		return "BATCH", "script"
	case ".c", ".h":
		return "C_SOURCE", "script"
	case ".cpp", ".cc", ".cxx", ".hpp":
		return "CPP_SOURCE", "script"
	case ".go":
		return "GO_SOURCE", "script"
	case ".java":
		return "JAVA_SOURCE", "script"
	case ".md", ".markdown":
		return "MARKDOWN", "text"
	case ".json":
		return "JSON", "text"
	case ".yaml", ".yml":
		return "YAML", "text"
	case ".xml":
		return "XML", "text"
	case ".ini":
		return "INI", "text"
	case ".cfg", ".conf":
		return "CONFIG", "text"
	case ".txt", ".log", ".csv":
		return "TEXT", "text"
	}

	// 3. Shebang detection for extensionless scripts.
	if bytes.HasPrefix(header, []byte("#!")) {
		firstLine := string(header)
		if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
			firstLine = firstLine[:idx]
		}
		lowerShebang := strings.ToLower(firstLine)
		switch {
		case strings.Contains(lowerShebang, "python"):
			return "PYTHON", "script"
		case strings.Contains(lowerShebang, "node"):
			return "JAVASCRIPT", "script"
		case strings.Contains(lowerShebang, "pwsh") || strings.Contains(lowerShebang, "powershell"):
			return "POWERSHELL", "script"
		case strings.Contains(lowerShebang, "bash") || strings.Contains(lowerShebang, "sh") || strings.Contains(lowerShebang, "zsh"):
			return "SHELL_SCRIPT", "script"
		}
	}

	// 4. file(1) output fallback.
	if fileDesc != "" {
		lowerDesc := strings.ToLower(fileDesc)
		switch {
		case strings.Contains(lowerDesc, "elf"):
			return "ELF", "binary"
		case strings.Contains(lowerDesc, "pe32"):
			return "PE", "binary"
		case strings.Contains(lowerDesc, "mach-o"):
			return "Mach-O", "binary"
		case strings.Contains(lowerDesc, "zip archive"):
			return "ZIP", "archive"
		case strings.Contains(lowerDesc, "tar archive"):
			return "TAR", "archive"
		case strings.Contains(lowerDesc, "gzip compressed"):
			return "GZIP", "archive"
		case strings.Contains(lowerDesc, "7-zip"):
			return "7Z", "archive"
		case strings.Contains(lowerDesc, "rar archive"):
			return "RAR", "archive"
		case strings.Contains(lowerDesc, "shell script") || strings.Contains(lowerDesc, "bourne-again") || strings.Contains(lowerDesc, "posix shell"):
			return "SHELL_SCRIPT", "script"
		case strings.Contains(lowerDesc, "python script"):
			return "PYTHON", "script"
		case strings.Contains(lowerDesc, "json"):
			return "JSON", "text"
		case strings.Contains(lowerDesc, "text") || strings.Contains(lowerDesc, "ascii"):
			return "TEXT", "text"
		}
	}

	// 5. Plain text heuristic (valid UTF-8 without NUL bytes).
	if len(header) > 0 && !bytes.ContainsRune(header, 0) && utf8.Valid(header) {
		return "TEXT", "text"
	}

	return "unknown", "unknown"
}

func readMagicHeader(path string, n int) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	buf := make([]byte, n)
	readN, _ := io.ReadFull(f, buf)
	return buf[:readN]
}

func isMachOMagic(h []byte) bool {
	if len(h) < 4 {
		return false
	}
	magics := [][]byte{
		{0xfe, 0xed, 0xfa, 0xce},
		{0xce, 0xfa, 0xed, 0xfe},
		{0xfe, 0xed, 0xfa, 0xcf},
		{0xcf, 0xfa, 0xed, 0xfe},
	}
	for _, m := range magics {
		if bytes.Equal(h[:4], m) {
			return true
		}
	}
	return false
}

// resolveUnpackDir computes the safe unpack directory for an archive sample:
// <taskDir>/workspace/unpacked/<baseName>/ when in <taskDir>/samples/<file>,
// otherwise <sampleDir>/unpacked/<baseName>/.
func resolveUnpackDir(absPath, originalName string) string {
	parentDir := filepath.Dir(absPath)
	baseName := sanitizeUnpackBaseName(originalName)
	if strings.EqualFold(filepath.Base(parentDir), "samples") {
		taskDir := filepath.Dir(parentDir)
		return filepath.Join(taskDir, "workspace", "unpacked", baseName)
	}
	return filepath.Join(parentDir, "unpacked", baseName)
}

func sanitizeUnpackBaseName(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	lower := strings.ToLower(base)
	for _, suf := range []string{".tar.gz", ".tgz", ".zip", ".jar", ".apk", ".ipa", ".tar", ".gz", ".7z", ".rar"} {
		if strings.HasSuffix(lower, suf) {
			base = base[:len(base)-len(suf)]
			break
		}
	}
	var b strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	clean := strings.Trim(b.String(), "._ ")
	if clean == "" {
		return "archive"
	}
	return clean
}

// safeJoinArchivePath enforces Zip Slip protection: rejects absolute paths, drive letters,
// NUL bytes, and any ".." traversal escaping destDir.
func safeJoinArchivePath(destDir, entryName string) (string, string, error) {
	if entryName == "" || strings.ContainsRune(entryName, 0) {
		return "", "", fmt.Errorf("invalid archive entry name")
	}
	norm := strings.ReplaceAll(entryName, "\\", "/")
	if strings.HasPrefix(norm, "/") {
		return "", "", fmt.Errorf("zip slip rejected (absolute path): %s", entryName)
	}
	if len(norm) >= 2 && norm[1] == ':' {
		return "", "", fmt.Errorf("zip slip rejected (drive letter): %s", entryName)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", "", fmt.Errorf("zip slip rejected (path traversal): %s", entryName)
		}
	}
	cleanRel := filepath.Clean(filepath.FromSlash(norm))
	if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) || filepath.IsAbs(cleanRel) {
		return "", "", fmt.Errorf("zip slip rejected (escaped dest): %s", entryName)
	}
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return "", "", err
	}
	target := filepath.Join(absDest, cleanRel)
	rel, err := filepath.Rel(absDest, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("zip slip rejected (outside destDir): %s", entryName)
	}
	return target, filepath.ToSlash(rel), nil
}

func isDetectedBinaryPath(relPath string) bool {
	lower := strings.ToLower(relPath)
	ext := filepath.Ext(lower)
	switch ext {
	case ".exe", ".dll", ".so", ".elf", ".dex", ".sh", ".py", ".js":
		return true
	}
	if strings.Contains(lower, ".so.") {
		return true
	}
	return false
}

// unpackArchiveSafely extracts supported archive formats into destDir while enforcing
// Zip Slip and Zip Bomb (max 512MB, max 4000 files) protections.
func unpackArchiveSafely(ctx context.Context, absPath, format, destDir string) (unpackResult, error) {
	res := unpackResult{UnpackedDir: destDir}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return res, fmt.Errorf("create unpack dir: %w", err)
	}

	var err error
	switch format {
	case "ZIP", "APK", "JAR", "IPA":
		err = extractZipSafely(absPath, destDir, &res)
	case "TAR":
		err = extractTarFileSafely(absPath, destDir, false, &res)
	case "TAR.GZ":
		err = extractTarFileSafely(absPath, destDir, true, &res)
	case "GZIP":
		err = extractGzipSafely(absPath, destDir, &res)
	case "7Z", "RAR":
		err = extractViaCLIArchiveTool(ctx, absPath, format, destDir, &res)
	default:
		return res, fmt.Errorf("unsupported archive format %s", format)
	}

	// Build deterministic preview (first 80 files) and detected_binaries list.
	sort.Slice(res.AllFiles, func(i, j int) bool {
		return res.AllFiles[i].RelPath < res.AllFiles[j].RelPath
	})
	for _, f := range res.AllFiles {
		if len(res.Preview) < maxExtractedPreview {
			res.Preview = append(res.Preview, f)
		}
		if f.IsBinary {
			res.DetectedBinaries = append(res.DetectedBinaries, f.RelPath)
		}
	}
	return res, err
}

func extractZipSafely(absPath, destDir string, res *unpackResult) error {
	zr, err := zip.OpenReader(absPath)
	if err != nil {
		return fmt.Errorf("open zip: %w", err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		// Skip symlinks to prevent symlink escape attacks.
		if f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if strings.HasSuffix(f.Name, "/") || f.FileInfo().IsDir() {
			if _, _, pathErr := safeJoinArchivePath(destDir, strings.TrimSuffix(f.Name, "/")); pathErr != nil {
				return pathErr
			}
			continue
		}
		targetPath, relSlash, pathErr := safeJoinArchivePath(destDir, f.Name)
		if pathErr != nil {
			return pathErr
		}
		if res.TotalFiles+1 > maxArchiveFiles {
			return fmt.Errorf("zip bomb rejected: exceeds max file count (%d)", maxArchiveFiles)
		}
		rc, openErr := f.Open()
		if openErr != nil {
			return fmt.Errorf("open zip entry %s: %w", f.Name, openErr)
		}
		written, writeErr := writeLimitedArchiveFile(targetPath, rc, maxArchiveTotalBytes-res.TotalBytes)
		_ = rc.Close()
		if writeErr != nil {
			return writeErr
		}
		res.TotalFiles++
		res.TotalBytes += written
		res.AllFiles = append(res.AllFiles, unpackedFileInfo{
			RelPath:   relSlash,
			SizeBytes: written,
			IsBinary:  isDetectedBinaryPath(relSlash),
		})
	}
	return nil
}

func extractTarFileSafely(absPath, destDir string, gzipped bool, res *unpackResult) error {
	f, err := os.Open(absPath)
	if err != nil {
		return fmt.Errorf("open tar: %w", err)
	}
	defer f.Close()

	var reader io.Reader = f
	if gzipped {
		gz, gzErr := gzip.NewReader(f)
		if gzErr != nil {
			return fmt.Errorf("open gzip stream: %w", gzErr)
		}
		defer gz.Close()
		reader = gz
	}

	tr := tar.NewReader(reader)
	for {
		hdr, nextErr := tr.Next()
		if nextErr == io.EOF {
			break
		}
		if nextErr != nil {
			return fmt.Errorf("read tar entry: %w", nextErr)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			trimmed := strings.TrimSuffix(hdr.Name, "/")
			if trimmed == "" || trimmed == "." {
				continue
			}
			if _, _, pathErr := safeJoinArchivePath(destDir, trimmed); pathErr != nil {
				return pathErr
			}
			continue
		case tar.TypeSymlink, tar.TypeLink:
			// Never create symlinks/hardlinks from untrusted archives.
			continue
		case tar.TypeReg, tar.TypeRegA:
			targetPath, relSlash, pathErr := safeJoinArchivePath(destDir, hdr.Name)
			if pathErr != nil {
				return pathErr
			}
			if res.TotalFiles+1 > maxArchiveFiles {
				return fmt.Errorf("zip bomb rejected: exceeds max file count (%d)", maxArchiveFiles)
			}
			written, writeErr := writeLimitedArchiveFile(targetPath, tr, maxArchiveTotalBytes-res.TotalBytes)
			if writeErr != nil {
				return writeErr
			}
			res.TotalFiles++
			res.TotalBytes += written
			res.AllFiles = append(res.AllFiles, unpackedFileInfo{
				RelPath:   relSlash,
				SizeBytes: written,
				IsBinary:  isDetectedBinaryPath(relSlash),
			})
		}
	}
	return nil
}

func extractGzipSafely(absPath, destDir string, res *unpackResult) error {
	f, err := os.Open(absPath)
	if err != nil {
		return fmt.Errorf("open gzip: %w", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("read gzip header: %w", err)
	}
	defer gz.Close()

	outName := strings.TrimSuffix(filepath.Base(absPath), filepath.Ext(absPath))
	if outName == "" {
		outName = "payload.bin"
	}
	targetPath, relSlash, pathErr := safeJoinArchivePath(destDir, outName)
	if pathErr != nil {
		return pathErr
	}
	written, writeErr := writeLimitedArchiveFile(targetPath, gz, maxArchiveTotalBytes)
	if writeErr != nil {
		return writeErr
	}
	res.TotalFiles = 1
	res.TotalBytes = written
	res.AllFiles = append(res.AllFiles, unpackedFileInfo{
		RelPath:   relSlash,
		SizeBytes: written,
		IsBinary:  isDetectedBinaryPath(relSlash),
	})
	return nil
}

func extractViaCLIArchiveTool(ctx context.Context, absPath, format, destDir string, res *unpackResult) error {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	if _, err := exec.LookPath("7z"); err == nil {
		cmd = exec.CommandContext(cctx, "7z", "x", "-y", "-o"+destDir, absPath)
	} else if format == "RAR" {
		if _, err := exec.LookPath("unrar"); err == nil {
			cmd = exec.CommandContext(cctx, "unrar", "x", "-y", absPath, destDir+string(filepath.Separator))
		}
	}
	if cmd == nil {
		return fmt.Errorf("no CLI extractor (7z/unrar) available for %s", format)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("extract %s failed: %w (%s)", format, err, truncateText(string(out), 200))
	}

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	return filepath.Walk(absDest, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || info == nil || info.IsDir() {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(p)
			return nil
		}
		rel, relErr := filepath.Rel(absDest, p)
		if relErr != nil || strings.HasPrefix(rel, "..") {
			return nil
		}
		res.TotalFiles++
		res.TotalBytes += info.Size()
		if res.TotalFiles > maxArchiveFiles || res.TotalBytes > maxArchiveTotalBytes {
			return fmt.Errorf("zip bomb rejected: archive exceeded safety limits")
		}
		relSlash := filepath.ToSlash(rel)
		res.AllFiles = append(res.AllFiles, unpackedFileInfo{
			RelPath:   relSlash,
			SizeBytes: info.Size(),
			IsBinary:  isDetectedBinaryPath(relSlash),
		})
		return nil
	})
}

func writeLimitedArchiveFile(targetPath string, r io.Reader, remaining int64) (int64, error) {
	if remaining < 0 {
		return 0, fmt.Errorf("zip bomb rejected: exceeds max uncompressed bytes (%d)", maxArchiveTotalBytes)
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return 0, err
	}
	out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	written, copyErr := io.Copy(out, io.LimitReader(r, remaining+1))
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(targetPath)
		return 0, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(targetPath)
		return 0, closeErr
	}
	if written > remaining {
		_ = os.Remove(targetPath)
		return 0, fmt.Errorf("zip bomb rejected: exceeds max uncompressed bytes (%d)", maxArchiveTotalBytes)
	}
	return written, nil
}

func buildArchiveFileSymbols(sampleID, rootID int64, res *unpackResult) []db.Symbol {
	// Prioritize detected binaries first, then remaining files, up to maxArchiveSymbols.
	ordered := make([]unpackedFileInfo, 0, len(res.AllFiles))
	for _, f := range res.AllFiles {
		if f.IsBinary {
			ordered = append(ordered, f)
		}
	}
	for _, f := range res.AllFiles {
		if !f.IsBinary {
			ordered = append(ordered, f)
		}
	}
	if len(ordered) > maxArchiveSymbols {
		ordered = ordered[:maxArchiveSymbols]
	}

	syms := make([]db.Symbol, 0, len(ordered))
	for _, f := range ordered {
		fullPath := filepath.Join(res.UnpackedDir, filepath.FromSlash(f.RelPath))
		meta, _ := json.Marshal(map[string]any{
			"type":      "file",
			"rel_path":  f.RelPath,
			"full_path": fullPath,
			"is_binary": f.IsBinary,
		})
		syms = append(syms, db.Symbol{
			SampleID:  sampleID,
			ParentID:  &rootID,
			Kind:      "module",
			Name:      f.RelPath,
			SizeBytes: f.SizeBytes,
			DedupKey:  "file:" + f.RelPath,
			Metadata:  meta,
		})
	}
	return syms
}

var (
	reBashFunc1 = regexp.MustCompile(`^\s*(?:function\s+)?([a-zA-Z_][a-zA-Z0-9_]*)\s*\(\s*\)\s*\{?`)
	reBashFunc2 = regexp.MustCompile(`^\s*function\s+([a-zA-Z_][a-zA-Z0-9_]*)\s*\{`)
	rePyFunc    = regexp.MustCompile(`^\s*(?:async\s+)?def\s+([a-zA-Z_][a-zA-Z0-9_]*)\s*\(`)
	rePyClass   = regexp.MustCompile(`^\s*class\s+([a-zA-Z_][a-zA-Z0-9_]*)\s*[:(]`)
	reJSFunc1   = regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s+([a-zA-Z_$][a-zA-Z0-9_$]*)\s*\(`)
	reJSFunc2   = regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let|var)\s+([a-zA-Z_$][a-zA-Z0-9_$]*)\s*=\s*(?:async\s+)?(?:\([^)]*\)|[a-zA-Z_$][a-zA-Z0-9_$]*)\s*=>`)
	rePSFunc    = regexp.MustCompile(`(?i)^\s*function\s+([a-zA-Z_][a-zA-Z0-9_-]*)`)
	reGoFunc    = regexp.MustCompile(`^\s*func\s+(?:\([^)]+\)\s+)?([a-zA-Z_][a-zA-Z0-9_]*)\s*\(`)
	reScriptURL = regexp.MustCompile(`https?://[^\s"'<>` + "`" + `\)\]]+`)
	reQuotedStr = regexp.MustCompile(`["']([^"'\\]{6,160})["']`)
)

// extractScriptMetadata extracts shebang, function definitions, URLs, and interesting strings
// from scripts and text documents without invoking binary tools like readelf/objdump.
func extractScriptMetadata(absPath, format string) (shebang string, urls []string, funcs []parsedFunction, strs []parsedString) {
	data, err := os.ReadFile(absPath)
	if err != nil {
		return "", nil, nil, nil
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) > 0 && strings.HasPrefix(lines[0], "#!") {
		shebang = strings.TrimSpace(lines[0])
	}

	seenFunc := map[string]bool{}
	seenURL := map[string]bool{}
	seenStr := map[string]bool{}

	addFunc := func(name string, lineNum int) {
		if name == "" || seenFunc[name] || len(funcs) >= maxIngestFunctions {
			return
		}
		// Avoid common shell/script control keywords.
		switch name {
		case "if", "for", "while", "until", "case", "switch", "return", "elif":
			return
		}
		seenFunc[name] = true
		funcs = append(funcs, parsedFunction{
			Name:    name,
			VAStart: fmt.Sprintf("line:%d", lineNum),
		})
	}

	addStr := func(val string, lineNum int) {
		val = strings.TrimSpace(val)
		if len(val) < 5 || seenStr[val] || len(strs) >= maxIngestStrings {
			return
		}
		seenStr[val] = true
		strs = append(strs, parsedString{
			Value:   val,
			Offset:  uint64(lineNum),
			VAStart: fmt.Sprintf("line:%d", lineNum),
		})
	}

	for idx, line := range lines {
		lineNum := idx + 1

		// Extract function definitions based on format.
		switch format {
		case "SHELL_SCRIPT":
			if m := reBashFunc1.FindStringSubmatch(line); len(m) == 2 {
				addFunc(m[1], lineNum)
			} else if m := reBashFunc2.FindStringSubmatch(line); len(m) == 2 {
				addFunc(m[1], lineNum)
			}
		case "PYTHON":
			if m := rePyFunc.FindStringSubmatch(line); len(m) == 2 {
				addFunc(m[1], lineNum)
			} else if m := rePyClass.FindStringSubmatch(line); len(m) == 2 {
				addFunc(m[1], lineNum)
			}
		case "JAVASCRIPT", "TYPESCRIPT":
			if m := reJSFunc1.FindStringSubmatch(line); len(m) == 2 {
				addFunc(m[1], lineNum)
			} else if m := reJSFunc2.FindStringSubmatch(line); len(m) == 2 {
				addFunc(m[1], lineNum)
			}
		case "POWERSHELL":
			if m := rePSFunc.FindStringSubmatch(line); len(m) == 2 {
				addFunc(m[1], lineNum)
			}
		case "GO_SOURCE":
			if m := reGoFunc.FindStringSubmatch(line); len(m) == 2 {
				addFunc(m[1], lineNum)
			}
		}

		// Extract URLs from any script/text file.
		for _, u := range reScriptURL.FindAllString(line, -1) {
			u = strings.TrimRight(u, ".,;:")
			if !seenURL[u] {
				seenURL[u] = true
				urls = append(urls, u)
			}
			addStr(u, lineNum)
		}

		// Extract interesting quoted strings.
		for _, m := range reQuotedStr.FindAllStringSubmatch(line, -1) {
			if len(m) == 2 && isInterestingScriptString(m[1]) {
				addStr(m[1], lineNum)
			}
		}
	}

	return shebang, urls, funcs, strs
}

func isInterestingScriptString(s string) bool {
	if len(s) < 6 {
		return false
	}
	lower := strings.ToLower(s)
	for _, kw := range []string{"http://", "https://", "/etc/", "/bin/", "/tmp/", "/usr/", "api", "token", "key", "secret", "pass", "flag", "cmd", "exec", "eval", "base64", "curl", "wget"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func computeFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func runIngestCmd(ctx context.Context, bin string, args ...string) string {
	cctx, cancel := context.WithTimeout(ctx, ingestToolTimeout)
	defer cancel()
	out, err := sandbox.RunAnalysisCLI(cctx, bin, args...)
	if err != nil && len(out) == 0 {
		return ""
	}
	return string(out)
}

func applyFileOutput(sample *db.Sample, out string) {
	lower := strings.ToLower(out)
	switch {
	case strings.Contains(lower, "elf"):
		sample.Format = "ELF"
	case strings.Contains(lower, "pe32"):
		sample.Format = "PE"
	case strings.Contains(lower, "mach-o"):
		sample.Format = "Mach-O"
	}
	switch {
	case strings.Contains(lower, "64-bit"):
		sample.Bits = 64
	case strings.Contains(lower, "32-bit"):
		sample.Bits = 32
	}
	switch {
	case strings.Contains(lower, "x86-64") || strings.Contains(lower, "x86_64"):
		sample.Arch = "x86_64"
	case strings.Contains(lower, "aarch64") || strings.Contains(lower, "arm64"):
		sample.Arch = "aarch64"
	case strings.Contains(lower, "intel 80386") || strings.Contains(lower, "80386"):
		sample.Arch = "x86"
	case strings.Contains(lower, "arm"):
		sample.Arch = "arm"
	case strings.Contains(lower, "risc-v"):
		sample.Arch = "riscv"
	}
	if strings.Contains(lower, "stripped") && !strings.Contains(lower, "not stripped") {
		sample.Stripped = true
	}
}

func applyReadelfHeader(sample *db.Sample, out string) {
	if !strings.Contains(out, "ELF Header:") {
		return
	}
	sample.Format = "ELF"
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "Class:"):
			if strings.Contains(line, "ELF32") {
				sample.Bits = 32
			} else if strings.Contains(line, "ELF64") {
				sample.Bits = 64
			}
		case strings.HasPrefix(line, "Machine:"):
			m := strings.ToLower(line)
			switch {
			case strings.Contains(m, "x86-64"):
				sample.Arch = "x86_64"
			case strings.Contains(m, "aarch64"):
				sample.Arch = "aarch64"
			case strings.Contains(m, "80386"):
				sample.Arch = "x86"
			case strings.Contains(m, "arm"):
				sample.Arch = "arm"
			}
		case strings.HasPrefix(line, "Entry point address:"):
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				va := strings.TrimSpace(parts[1])
				if va != "" && va != "0x0" {
					sample.EntryVA = va
				}
			}
		}
	}
}

var reReadelfSection = regexp.MustCompile(`^\s*\[\s*\d+\]\s+(\S+)\s+\S+\s+([0-9a-fA-F]+)\s+([0-9a-fA-F]+)\s+([0-9a-fA-F]+)`)

func parseReadelfSections(out string, sample *db.Sample) []parsedSection {
	var sections []parsedSection
	hasSymtab := false
	for _, line := range strings.Split(out, "\n") {
		m := reReadelfSection.FindStringSubmatch(line)
		if len(m) != 5 {
			continue
		}
		name := m[1]
		if name == "NULL" || name == "" {
			continue
		}
		if name == ".symtab" {
			hasSymtab = true
		}
		va, _ := strconv.ParseUint(m[2], 16, 64)
		off, _ := strconv.ParseUint(m[3], 16, 64)
		sz, _ := strconv.ParseUint(m[4], 16, 64)
		vaStart := fmt.Sprintf("0x%x", va)
		vaEnd := fmt.Sprintf("0x%x", va+sz)
		sections = append(sections, parsedSection{
			Name:    name,
			VAStart: vaStart,
			VAEnd:   vaEnd,
			VAVal:   va,
			Offset:  off,
			Size:    int64(sz),
		})
	}
	if len(sections) > 0 && !hasSymtab {
		sample.Stripped = true
	}
	return sections
}

func supplementFromStdlib(path string, sample *db.Sample, sections *[]parsedSection) {
	if ef, err := elf.Open(path); err == nil {
		defer ef.Close()
		sample.Format = "ELF"
		if ef.Class == elf.ELFCLASS32 {
			sample.Bits = 32
		} else {
			sample.Bits = 64
		}
		switch ef.Machine {
		case elf.EM_X86_64:
			sample.Arch = "x86_64"
		case elf.EM_386:
			sample.Arch = "x86"
		case elf.EM_AARCH64:
			sample.Arch = "aarch64"
		case elf.EM_ARM:
			sample.Arch = "arm"
		case elf.EM_RISCV:
			sample.Arch = "riscv"
		}
		if sample.EntryVA == "" && ef.Entry != 0 {
			sample.EntryVA = fmt.Sprintf("0x%x", ef.Entry)
		}
		hasSymtab := false
		if len(*sections) == 0 {
			for _, s := range ef.Sections {
				if s.Type == elf.SHT_SYMTAB {
					hasSymtab = true
				}
				if s.Name == "" || s.Type == elf.SHT_NULL {
					continue
				}
				*sections = append(*sections, parsedSection{
					Name:    s.Name,
					VAStart: fmt.Sprintf("0x%x", s.Addr),
					VAEnd:   fmt.Sprintf("0x%x", s.Addr+s.Size),
					VAVal:   s.Addr,
					Offset:  s.Offset,
					Size:    int64(s.Size),
					Flags:   s.Flags.String(),
				})
			}
		} else {
			for _, s := range ef.Sections {
				if s.Type == elf.SHT_SYMTAB {
					hasSymtab = true
					break
				}
			}
		}
		if !hasSymtab {
			sample.Stripped = true
		}
		return
	}

	if pf, err := pe.Open(path); err == nil {
		defer pf.Close()
		sample.Format = "PE"
		if pf.Machine == pe.IMAGE_FILE_MACHINE_AMD64 || pf.Machine == pe.IMAGE_FILE_MACHINE_ARM64 {
			sample.Bits = 64
		} else {
			sample.Bits = 32
		}
		switch pf.Machine {
		case pe.IMAGE_FILE_MACHINE_AMD64:
			sample.Arch = "x86_64"
		case pe.IMAGE_FILE_MACHINE_I386:
			sample.Arch = "x86"
		case pe.IMAGE_FILE_MACHINE_ARM64:
			sample.Arch = "aarch64"
		}
		if len(*sections) == 0 {
			for _, s := range pf.Sections {
				*sections = append(*sections, parsedSection{
					Name:    s.Name,
					VAStart: fmt.Sprintf("0x%x", s.VirtualAddress),
					VAEnd:   fmt.Sprintf("0x%x", s.VirtualAddress+s.VirtualSize),
					VAVal:   uint64(s.VirtualAddress),
					Offset:  uint64(s.Offset),
					Size:    int64(s.Size),
				})
			}
		}
	}
}

var reNmLine = regexp.MustCompile(`^\s*([0-9a-fA-F]+)\s+([tTwW])\s+(.+)$`)

func parseNmFunctions(out string) []parsedFunction {
	var funcs []parsedFunction
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		m := reNmLine.FindStringSubmatch(strings.TrimSpace(line))
		if len(m) != 4 {
			continue
		}
		vaVal, err := strconv.ParseUint(m[1], 16, 64)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(m[3])
		vaStr := fmt.Sprintf("0x%x", vaVal)
		key := vaStr + ":" + name
		if seen[key] {
			continue
		}
		seen[key] = true
		funcs = append(funcs, parsedFunction{
			Name:    name,
			VAStart: vaStr,
			VAVal:   vaVal,
		})
	}
	return funcs
}

func fallbackELFFunctions(path string) []parsedFunction {
	ef, err := elf.Open(path)
	if err != nil {
		return nil
	}
	defer ef.Close()
	syms, err := ef.Symbols()
	if err != nil {
		syms, _ = ef.DynamicSymbols()
	}
	var funcs []parsedFunction
	for _, s := range syms {
		if elf.ST_TYPE(s.Info) != elf.STT_FUNC || s.Value == 0 {
			continue
		}
		funcs = append(funcs, parsedFunction{
			Name:    s.Name,
			VAStart: fmt.Sprintf("0x%x", s.Value),
			VAEnd:   fmt.Sprintf("0x%x", s.Value+s.Size),
			VAVal:   s.Value,
			Size:    int64(s.Size),
		})
	}
	return funcs
}

var (
	reObjdumpHeader = regexp.MustCompile(`^([0-9a-fA-F]+)\s+<([^>]+)>:`)
	reObjdumpInsn   = regexp.MustCompile(`^\s*([0-9a-fA-F]+):\s+([0-9a-fA-F ]+?)\s{2,}(.+)$`)
)

// scanObjdumpPrologues discovers probable function entry points in stripped binaries
// by scanning objdump -d for function headers and common x86_64/aarch64 prologues
// (endbr64, push %rbp / mov %rsp,%rbp, stp x29,x30) after ret/nop/section boundaries.
func scanObjdumpPrologues(out, entryVA string) []parsedFunction {
	var funcs []parsedFunction
	seenVA := map[uint64]bool{}
	addFunc := func(va uint64, name string) {
		if va == 0 || seenVA[va] {
			return
		}
		seenVA[va] = true
		if name == "" {
			name = fmt.Sprintf("sub_%x", va)
		}
		funcs = append(funcs, parsedFunction{
			Name:    name,
			VAStart: fmt.Sprintf("0x%x", va),
			VAVal:   va,
		})
	}

	if entryVA != "" {
		if ev, err := strconv.ParseUint(strings.TrimPrefix(strings.ToLower(entryVA), "0x"), 16, 64); err == nil {
			addFunc(ev, "_start")
		}
	}

	inText := false
	prevWasBoundary := true
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Disassembly of section ") {
			inText = strings.Contains(trimmed, ".text")
			prevWasBoundary = true
			continue
		}
		if !inText {
			continue
		}
		if hm := reObjdumpHeader.FindStringSubmatch(trimmed); len(hm) == 3 {
			if va, err := strconv.ParseUint(hm[1], 16, 64); err == nil {
				addFunc(va, hm[2])
			}
			prevWasBoundary = false
			continue
		}
		if im := reObjdumpInsn.FindStringSubmatch(line); len(im) == 4 {
			va, err := strconv.ParseUint(im[1], 16, 64)
			if err != nil {
				continue
			}
			asm := strings.ToLower(strings.TrimSpace(im[3]))
			if prevWasBoundary && (strings.HasPrefix(asm, "endbr64") ||
				strings.HasPrefix(asm, "push   %rbp") ||
				strings.HasPrefix(asm, "push   rbp") ||
				strings.HasPrefix(asm, "stp    x29")) {
				addFunc(va, "")
				prevWasBoundary = false
				continue
			}
			prevWasBoundary = strings.HasPrefix(asm, "ret") ||
				strings.HasPrefix(asm, "nop") ||
				strings.HasPrefix(asm, "int3") ||
				strings.HasPrefix(asm, "ud2")
		}
	}

	sort.Slice(funcs, func(i, j int) bool {
		return funcs[i].VAVal < funcs[j].VAVal
	})
	return funcs
}

func mergeFunctions(primary, extra []parsedFunction) []parsedFunction {
	seenVA := make(map[uint64]bool, len(primary))
	out := make([]parsedFunction, 0, len(primary)+len(extra))
	for _, f := range primary {
		seenVA[f.VAVal] = true
		out = append(out, f)
	}
	for _, f := range extra {
		if !seenVA[f.VAVal] {
			seenVA[f.VAVal] = true
			out = append(out, f)
		}
	}
	return out
}

var reStringsLine = regexp.MustCompile(`^\s*([0-9a-fA-F]+)\s+(.+)$`)

func parseStringsOutput(out string, sections []parsedSection) []parsedString {
	var strs []parsedString
	for _, line := range strings.Split(out, "\n") {
		m := reStringsLine.FindStringSubmatch(line)
		if len(m) != 3 {
			continue
		}
		off, err := strconv.ParseUint(m[1], 16, 64)
		if err != nil {
			continue
		}
		val := strings.TrimSpace(m[2])
		if val == "" {
			continue
		}
		vaStr := offsetToVA(sections, off)
		strs = append(strs, parsedString{
			Value:   val,
			Offset:  off,
			VAStart: vaStr,
		})
	}
	return strs
}

func extractStringsFallback(path string, sections []parsedSection) []parsedString {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var strs []parsedString
	var cur []byte
	var startOff uint64
	for i, b := range data {
		if b >= 0x20 && b <= 0x7e {
			if len(cur) == 0 {
				startOff = uint64(i)
			}
			cur = append(cur, b)
		} else {
			if len(cur) >= 5 {
				strs = append(strs, parsedString{
					Value:   string(cur),
					Offset:  startOff,
					VAStart: offsetToVA(sections, startOff),
				})
				if len(strs) >= maxIngestStrings {
					break
				}
			}
			cur = cur[:0]
		}
	}
	if len(cur) >= 5 && len(strs) < maxIngestStrings {
		strs = append(strs, parsedString{
			Value:   string(cur),
			Offset:  startOff,
			VAStart: offsetToVA(sections, startOff),
		})
	}
	return strs
}

func offsetToVA(sections []parsedSection, off uint64) string {
	for _, s := range sections {
		if s.Size <= 0 || s.VAVal == 0 {
			continue
		}
		if off >= s.Offset && off < s.Offset+uint64(s.Size) {
			return fmt.Sprintf("0x%x", s.VAVal+(off-s.Offset))
		}
	}
	return ""
}

func findSectionByVA(sections []parsedSection, idByIdx map[int]int64, va uint64) *int64 {
	if va == 0 {
		return nil
	}
	for i, s := range sections {
		if s.Size <= 0 || s.VAVal == 0 {
			continue
		}
		if va >= s.VAVal && va < s.VAVal+uint64(s.Size) {
			if id, ok := idByIdx[i]; ok {
				cp := id
				return &cp
			}
		}
	}
	return nil
}

func findSectionByOffset(sections []parsedSection, idByIdx map[int]int64, off uint64) *int64 {
	for i, s := range sections {
		if s.Size <= 0 {
			continue
		}
		if off >= s.Offset && off < s.Offset+uint64(s.Size) {
			if id, ok := idByIdx[i]; ok {
				cp := id
				return &cp
			}
		}
	}
	return nil
}

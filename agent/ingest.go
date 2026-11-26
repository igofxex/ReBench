package agent

import (
	"context"
	"crypto/sha256"
	"debug/elf"
	"debug/pe"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"fmt"

	"rebench/db"
	"rebench/sandbox"
)

const (
	maxIngestStrings   = 300
	maxIngestFunctions = 1000
	ingestToolTimeout  = 10 * time.Second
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

// IngestSample analyzes a binary sample at samplePath using file/readelf/nm/objdump/strings
// (with Go debug/elf + debug/pe fallbacks when CLI tools are absent), and persists the
// Sample plus hierarchical Symbol rows (sample -> section -> function/string) to PostgreSQL.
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

	sample := db.Sample{
		TaskID:    taskID,
		Name:      originalName,
		SHA256:    hashHex,
		Format:    "unknown",
		Arch:      "unknown",
		Bits:      64,
		SizeBytes: info.Size(),
		FilePath:  absPath,
	}

	fileDesc := runIngestCmd(ctx, "file", "-b", absPath)
	if fileDesc != "" {
		applyFileOutput(&sample, fileDesc)
	}

	readelfHdr := runIngestCmd(ctx, "readelf", "-h", "-W", absPath)
	if readelfHdr != "" {
		applyReadelfHeader(&sample, readelfHdr)
	}

	var sections []parsedSection
	if readelfSec := runIngestCmd(ctx, "readelf", "-S", "-W", absPath); readelfSec != "" {
		sections = parseReadelfSections(readelfSec, &sample)
	}

	// Fallback / supplement via Go stdlib debug/elf or debug/pe.
	if sample.Format == "unknown" || len(sections) == 0 || sample.EntryVA == "" {
		supplementFromStdlib(absPath, &sample, &sections)
	}

	var funcs []parsedFunction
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

	var strs []parsedString
	if strOut := runIngestCmd(ctx, "strings", "-tx", "-n", "5", absPath); strOut != "" {
		strs = parseStringsOutput(strOut, sections)
	} else {
		strs = extractStringsFallback(absPath, sections)
	}
	if len(strs) > maxIngestStrings {
		strs = strs[:maxIngestStrings]
	}

	metaMap := map[string]any{
		"file_desc":     strings.TrimSpace(fileDesc),
		"section_count": len(sections),
		"func_count":    len(funcs),
		"string_count":  len(strs),
	}
	metaBytes, _ := json.Marshal(metaMap)
	sample.Metadata = metaBytes

	savedSample, err := store.UpsertSample(ctx, sample)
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
			Metadata:  metaBytes,
		},
	})
	if err != nil {
		return savedSample, nil, fmt.Errorf("upsert root symbol: %w", err)
	}
	rootID := rootBatch[0].ID
	allSaved := append([]db.Symbol{}, rootBatch...)

	// Step 2: Upsert section symbols under rootID.
	secIDByIndex := make(map[int]int64, len(sections))
	if len(sections) > 0 {
		secSyms := make([]db.Symbol, 0, len(sections))
		for _, sec := range sections {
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

	// Step 3: Upsert function & string symbols linked to their containing section (else rootID).
	childSyms := make([]db.Symbol, 0, len(funcs)+len(strs))
	for _, fn := range funcs {
		parentID := findSectionByVA(sections, secIDByIndex, fn.VAVal)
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
	for _, st := range strs {
		parentID := findSectionByOffset(sections, secIDByIndex, st.Offset)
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
		childSyms = append(childSyms, db.Symbol{
			SampleID:  savedSample.ID,
			ParentID:  parentID,
			Kind:      "string",
			Name:      truncateText(st.Value, 160),
			VAStart:   va,
			SizeBytes: int64(len(st.Value)),
			Signature: st.Value,
			DedupKey:  fmt.Sprintf("string:0x%x", st.Offset),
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

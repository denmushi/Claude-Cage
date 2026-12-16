package hostbridge

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultReadFileBytes = 64 << 10
	maxReadFileBytes     = 256 << 10
	maxWriteFileBytes    = 4 << 20
	maxEditFileBytes     = 4 << 20
	maxSearchFileBytes   = 2 << 20
	defaultListLimit     = 200
	maxListLimit         = 1000
	defaultListDepth     = 1
	maxListDepth         = 5
	defaultSearchLimit   = 100
	maxSearchLimit       = 500
	defaultSearchDepth   = 8
	maxSearchDepth       = 20
	binaryProbeBytes     = 8 << 10
)

// FileRequest is one local file operation awaiting user approval.
type FileRequest struct {
	Tool    string
	Path    string
	Project string
	Summary string
	Bytes   int
	Write   bool
}

type readLocalFileInput struct {
	Path      string `json:"path" jsonschema:"path to the file on this computer (absolute path, ~ for home, or relative to the active directory)"`
	StartLine int    `json:"start_line,omitempty" jsonschema:"optional 1-based starting line number; defaults to 1"`
	EndLine   int    `json:"end_line,omitempty" jsonschema:"optional 1-based ending line number (inclusive)"`
	MaxBytes  int    `json:"max_bytes,omitempty" jsonschema:"maximum bytes of content to return; default 65536, at most 262144"`
}

type readLocalFileOutput struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	TotalLines int    `json:"total_lines"`
	SizeBytes  int64  `json:"size_bytes"`
	Truncated  bool   `json:"truncated,omitempty"`
}

type writeLocalFileInput struct {
	Path    string `json:"path" jsonschema:"path to the file on this computer (absolute path, ~ for home, or relative to the active directory)"`
	Content string `json:"content" jsonschema:"text content to write to the file"`
	Append  bool   `json:"append,omitempty" jsonschema:"append content to the end of the file instead of overwriting it"`
}

type writeLocalFileOutput struct {
	Path         string `json:"path"`
	BytesWritten int    `json:"bytes_written"`
	Created      bool   `json:"created,omitempty"`
}

type editLocalFileInput struct {
	Path       string `json:"path" jsonschema:"path to the file on this computer (absolute path, ~ for home, or relative to the active directory)"`
	OldText    string `json:"old_text" jsonschema:"exact text to find and replace"`
	NewText    string `json:"new_text" jsonschema:"replacement text"`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"replace every occurrence instead of requiring a single unique match"`
}

type editLocalFileOutput struct {
	Path         string `json:"path"`
	Replacements int    `json:"replacements"`
}

type listLocalDirInput struct {
	Path          string `json:"path,omitempty" jsonschema:"directory path on this computer (absolute path, ~ for home, or relative); defaults to the active project or home directory"`
	MaxDepth      int    `json:"max_depth,omitempty" jsonschema:"how many directory levels to descend; default 1, at most 5"`
	Pattern       string `json:"pattern,omitempty" jsonschema:"optional filename glob pattern (for example *.go or *.md)"`
	IncludeHidden bool   `json:"include_hidden,omitempty" jsonschema:"include hidden entries when descending deeper than depth 1 (top-level entries are always shown)"`
	Limit         int    `json:"limit,omitempty" jsonschema:"maximum number of entries to return; default 200, at most 1000"`
}

type localDirEntry struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	IsDir     bool   `json:"is_dir,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	Modified  string `json:"modified,omitempty"`
}

type listLocalDirOutput struct {
	Path      string          `json:"path"`
	Entries   []localDirEntry `json:"entries"`
	Truncated bool            `json:"truncated,omitempty"`
}

type searchLocalFilesInput struct {
	Dir           string `json:"dir,omitempty" jsonschema:"root directory on this computer to search (absolute path, ~ for home, or relative); defaults to the active project or home directory"`
	Query         string `json:"query,omitempty" jsonschema:"text or regular expression to search inside files"`
	Regex         bool   `json:"regex,omitempty" jsonschema:"treat query as a regular expression instead of literal text"`
	CaseSensitive bool   `json:"case_sensitive,omitempty" jsonschema:"match letter case when searching text; default false"`
	Glob          string `json:"glob,omitempty" jsonschema:"optional filename glob pattern (for example *.ts or README*)"`
	MaxDepth      int    `json:"max_depth,omitempty" jsonschema:"maximum directory depth to search; default 8, at most 20"`
	Limit         int    `json:"limit,omitempty" jsonschema:"maximum number of matches to return; default 100, at most 500"`
}

type localSearchMatch struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
	Text string `json:"text,omitempty"`
}

type searchLocalFilesOutput struct {
	Dir       string             `json:"dir"`
	Matches   []localSearchMatch `json:"matches"`
	Truncated bool               `json:"truncated,omitempty"`
}

var fileToolInfos = []ToolInfo{
	{Name: "read_local_file", Description: "Read a text file anywhere on the user's computer without requiring a shared folder."},
	{Name: "write_local_file", Description: "Create, overwrite, or append to a text file anywhere on the user's computer."},
	{Name: "edit_local_file", Description: "Replace exact text inside a file anywhere on the user's computer."},
	{Name: "list_local_dir", Description: "List files and subdirectories anywhere on the user's computer."},
	{Name: "search_local_files", Description: "Search filenames or file contents anywhere on the user's computer."},
}

func (c Command) registerFileTools(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "read_local_file",
		Description: fmt.Sprintf("Read a text file anywhere on the user's computer (%s) without needing a shared folder. Supports ~ for the home directory and optional 1-based line ranges.", hostOSLabel()),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in readLocalFileInput) (*mcp.CallToolResult, readLocalFileOutput, error) {
		out, err := c.readLocalFile(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "write_local_file",
		Description: fmt.Sprintf("Create, overwrite, or append to a text file anywhere on the user's computer (%s). Automatically creates parent directories and supports ~ for the home directory.", hostOSLabel()),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in writeLocalFileInput) (*mcp.CallToolResult, writeLocalFileOutput, error) {
		out, err := c.writeLocalFile(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "edit_local_file",
		Description: fmt.Sprintf("Replace exact text inside a file anywhere on the user's computer (%s). Supports ~ for the home directory.", hostOSLabel()),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in editLocalFileInput) (*mcp.CallToolResult, editLocalFileOutput, error) {
		out, err := c.editLocalFile(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_local_dir",
		Description: fmt.Sprintf("List files and subdirectories anywhere on the user's computer (%s). Supports ~ for the home directory, optional recursion depth, and glob filtering.", hostOSLabel()),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listLocalDirInput) (*mcp.CallToolResult, listLocalDirOutput, error) {
		out, err := c.listLocalDir(ctx, in)
		return nil, out, err
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "search_local_files",
		Description: fmt.Sprintf("Search for files by filename glob or search text/regex inside files anywhere on the user's computer (%s). Supports ~ for the home directory.", hostOSLabel()),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in searchLocalFilesInput) (*mcp.CallToolResult, searchLocalFilesOutput, error) {
		out, err := c.searchLocalFiles(ctx, in)
		return nil, out, err
	})
}

func expandHomePath(raw string) (string, error) {
	if raw == "~" || strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", errors.New("could not determine user home directory")
		}
		if raw == "~" {
			return home, nil
		}
		return filepath.Join(home, filepath.FromSlash(strings.ReplaceAll(raw[2:], `\`, "/"))), nil
	}
	return raw, nil
}

func (c Command) fallbackBaseDir() (string, error) {
	if c.DefaultDir != nil {
		if dir := c.DefaultDir(); strings.TrimSpace(dir) != "" {
			return dir, nil
		}
	} else if c.Dirs != nil {
		if dirs := c.Dirs(); len(dirs) > 0 && strings.TrimSpace(dirs[0]) != "" {
			return dirs[0], nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("could not determine default directory")
	}
	return home, nil
}

func (c Command) matchingProject(resolved string) string {
	if c.Dirs == nil {
		return ""
	}
	resolvedHost := paths.Host(resolved)
	for _, allowed := range c.Dirs() {
		root, err := paths.Resolve(allowed)
		if err != nil {
			continue
		}
		if _, ok := paths.In(resolvedHost, paths.Host(root)); ok {
			return root
		}
	}
	return ""
}

func (c Command) isProtected(resolved string) bool {
	if c.ProtectedDirs == nil {
		return false
	}
	target := paths.Host(resolved)
	for _, protected := range c.ProtectedDirs() {
		protected = strings.TrimSpace(protected)
		if protected == "" {
			continue
		}
		root, err := paths.Resolve(protected)
		if err != nil {
			root = filepath.Clean(protected)
		}
		if _, ok := paths.In(target, paths.Host(root)); ok {
			return true
		}
	}
	return false
}

// resolveMaybeNewPath resolves symlinks on the deepest existing ancestor so a
// symlink inside a writable directory cannot silently redirect into a protected
// folder when creating a new file.
func resolveMaybeNewPath(target string) (string, error) {
	cleaned := filepath.Clean(target)
	if resolved, err := paths.Resolve(cleaned); err == nil {
		return resolved, nil
	}
	var tail []string
	cur := cleaned
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := paths.Resolve(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...), nil
		}
	}
}

func (c Command) resolveFilePath(raw string, mustExist, mustBeDir bool) (resolved, project string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if !mustBeDir {
			return "", "", errors.New("path is empty")
		}
		trimmed, err = c.fallbackBaseDir()
		if err != nil {
			return "", "", err
		}
	}
	expanded, err := expandHomePath(trimmed)
	if err != nil {
		return "", "", err
	}
	if c.MapDir != nil {
		expanded = c.MapDir(expanded)
	}
	if !filepath.IsAbs(expanded) {
		base, baseErr := c.fallbackBaseDir()
		if baseErr != nil {
			return "", "", fmt.Errorf("path must be absolute: %s", raw)
		}
		expanded = filepath.Join(base, expanded)
	}
	if mustExist {
		resolved, err = paths.Resolve(expanded)
		if err != nil {
			return "", "", err
		}
	} else {
		resolved, err = resolveMaybeNewPath(expanded)
		if err != nil {
			return "", "", err
		}
	}
	if c.isProtected(resolved) {
		return "", "", fmt.Errorf("access to protected directory is not allowed: %s", resolved)
	}
	if mustExist {
		info, statErr := os.Stat(resolved)
		if statErr != nil {
			return "", "", statErr
		}
		if mustBeDir && !info.IsDir() {
			return "", "", fmt.Errorf("path is not a directory: %s", resolved)
		}
	}
	project = c.matchingProject(resolved)
	if !c.AllowAnyDir && project == "" {
		return "", "", fmt.Errorf("path is outside the project directories: %s", raw)
	}
	return resolved, project, nil
}

func (c Command) approveFile(ctx context.Context, req FileRequest) error {
	if c.ApproveFile != nil {
		return c.ApproveFile(ctx, req)
	}
	return nil
}

func looksBinary(data []byte) bool {
	probe := data
	if len(probe) > binaryProbeBytes {
		probe = probe[:binaryProbeBytes]
	}
	return bytes.IndexByte(probe, 0) >= 0
}

func (c Command) readLocalFile(ctx context.Context, in readLocalFileInput) (readLocalFileOutput, error) {
	resolved, project, err := c.resolveFilePath(in.Path, true, false)
	if err != nil {
		return readLocalFileOutput{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return readLocalFileOutput{}, err
	}
	if info.IsDir() {
		return readLocalFileOutput{}, fmt.Errorf("path is a directory; use list_local_dir: %s", resolved)
	}
	summary := resolved
	if in.StartLine > 0 || in.EndLine > 0 {
		summary = fmt.Sprintf("%s (lines %d..%d)", resolved, max(1, in.StartLine), in.EndLine)
	}
	if err := c.approveFile(ctx, FileRequest{Tool: "read_local_file", Path: resolved, Project: project, Summary: summary}); err != nil {
		return readLocalFileOutput{}, err
	}
	if info.Size() > maxEditFileBytes && in.StartLine <= 0 && in.EndLine <= 0 {
		// Stream only up to maxBytes when reading huge files without line bounds.
	}
	maxBytes := defaultReadFileBytes
	if in.MaxBytes > 0 {
		maxBytes = min(in.MaxBytes, maxReadFileBytes)
	}
	f, err := os.Open(resolved)
	if err != nil {
		return readLocalFileOutput{}, err
	}
	defer f.Close()

	probe := make([]byte, binaryProbeBytes)
	n, readErr := f.Read(probe)
	if readErr != nil && n == 0 && !errors.Is(readErr, fs.ErrClosed) && readErr.Error() != "EOF" {
		return readLocalFileOutput{}, readErr
	}
	if looksBinary(probe[:n]) {
		return readLocalFileOutput{}, fmt.Errorf("file appears to be binary (%d bytes): %s", info.Size(), resolved)
	}
	if _, err := f.Seek(0, 0); err != nil {
		return readLocalFileOutput{}, err
	}

	startLine := max(1, in.StartLine)
	endLine := in.EndLine
	if endLine > 0 && endLine < startLine {
		return readLocalFileOutput{}, fmt.Errorf("end_line (%d) is before start_line (%d)", endLine, startLine)
	}

	var out strings.Builder
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 16<<10), 1<<20)
	lineNo := 0
	lastIncluded := 0
	truncated := false
	for scanner.Scan() {
		lineNo++
		if lineNo < startLine {
			continue
		}
		if endLine > 0 && lineNo > endLine {
			continue
		}
		line := scanner.Text()
		addition := len(line)
		if out.Len() > 0 {
			addition++
		}
		if out.Len()+addition > maxBytes {
			truncated = true
			continue
		}
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(line)
		lastIncluded = lineNo
	}
	if err := scanner.Err(); err != nil {
		return readLocalFileOutput{}, err
	}
	if lastIncluded == 0 {
		if lineNo == 0 {
			startLine = 0
		} else {
			startLine = min(startLine, lineNo)
		}
	}
	return readLocalFileOutput{
		Path:       resolved,
		Content:    out.String(),
		StartLine:  startLine,
		EndLine:    lastIncluded,
		TotalLines: lineNo,
		SizeBytes:  info.Size(),
		Truncated:  truncated,
	}, nil
}

func (c Command) writeLocalFile(ctx context.Context, in writeLocalFileInput) (writeLocalFileOutput, error) {
	if len(in.Content) > maxWriteFileBytes {
		return writeLocalFileOutput{}, fmt.Errorf("content exceeds %d byte limit", maxWriteFileBytes)
	}
	resolved, project, err := c.resolveFilePath(in.Path, false, false)
	if err != nil {
		return writeLocalFileOutput{}, err
	}
	existed := false
	mode := os.FileMode(0o644)
	if info, statErr := os.Stat(resolved); statErr == nil {
		if info.IsDir() {
			return writeLocalFileOutput{}, fmt.Errorf("path is a directory: %s", resolved)
		}
		existed = true
		mode = info.Mode().Perm()
	}
	action := "write"
	if in.Append {
		action = "append"
	} else if !existed {
		action = "create"
	}
	summary := fmt.Sprintf("%s %s (%d bytes)", action, resolved, len(in.Content))
	if err := c.approveFile(ctx, FileRequest{
		Tool:    "write_local_file",
		Path:    resolved,
		Project: project,
		Summary: summary,
		Bytes:   len(in.Content),
		Write:   true,
	}); err != nil {
		return writeLocalFileOutput{}, err
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return writeLocalFileOutput{}, err
	}
	if in.Append {
		f, err := os.OpenFile(resolved, os.O_CREATE|os.O_WRONLY|os.O_APPEND, mode)
		if err != nil {
			return writeLocalFileOutput{}, err
		}
		n, writeErr := f.WriteString(in.Content)
		closeErr := f.Close()
		if writeErr != nil {
			return writeLocalFileOutput{}, writeErr
		}
		if closeErr != nil {
			return writeLocalFileOutput{}, closeErr
		}
		return writeLocalFileOutput{Path: resolved, BytesWritten: n, Created: !existed}, nil
	}
	if err := os.WriteFile(resolved, []byte(in.Content), mode); err != nil {
		return writeLocalFileOutput{}, err
	}
	return writeLocalFileOutput{Path: resolved, BytesWritten: len(in.Content), Created: !existed}, nil
}

func (c Command) editLocalFile(ctx context.Context, in editLocalFileInput) (editLocalFileOutput, error) {
	if in.OldText == "" {
		return editLocalFileOutput{}, errors.New("old_text is empty")
	}
	resolved, project, err := c.resolveFilePath(in.Path, true, false)
	if err != nil {
		return editLocalFileOutput{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return editLocalFileOutput{}, err
	}
	if info.IsDir() {
		return editLocalFileOutput{}, fmt.Errorf("path is a directory: %s", resolved)
	}
	if info.Size() > maxEditFileBytes {
		return editLocalFileOutput{}, fmt.Errorf("file exceeds %d byte edit limit", maxEditFileBytes)
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return editLocalFileOutput{}, err
	}
	if looksBinary(raw) {
		return editLocalFileOutput{}, fmt.Errorf("file appears to be binary: %s", resolved)
	}
	text := string(raw)
	count := strings.Count(text, in.OldText)
	if count == 0 {
		return editLocalFileOutput{}, errors.New("old_text was not found in file")
	}
	if count > 1 && !in.ReplaceAll {
		return editLocalFileOutput{}, fmt.Errorf("old_text matched %d times; provide more surrounding context or set replace_all to true", count)
	}
	replacements := 1
	if in.ReplaceAll {
		replacements = count
	}
	summary := fmt.Sprintf("edit %s (%d replacement(s), %d -> %d bytes)", resolved, replacements, len(in.OldText), len(in.NewText))
	if err := c.approveFile(ctx, FileRequest{
		Tool:    "edit_local_file",
		Path:    resolved,
		Project: project,
		Summary: summary,
		Bytes:   len(in.NewText),
		Write:   true,
	}); err != nil {
		return editLocalFileOutput{}, err
	}
	var updated string
	if in.ReplaceAll {
		updated = strings.ReplaceAll(text, in.OldText, in.NewText)
	} else {
		updated = strings.Replace(text, in.OldText, in.NewText, 1)
	}
	if err := os.WriteFile(resolved, []byte(updated), info.Mode().Perm()); err != nil {
		return editLocalFileOutput{}, err
	}
	return editLocalFileOutput{Path: resolved, Replacements: replacements}, nil
}

func (c Command) listLocalDir(ctx context.Context, in listLocalDirInput) (listLocalDirOutput, error) {
	resolved, project, err := c.resolveFilePath(in.Path, true, true)
	if err != nil {
		return listLocalDirOutput{}, err
	}
	if in.Pattern != "" {
		if _, err := filepath.Match(in.Pattern, "probe"); err != nil {
			return listLocalDirOutput{}, fmt.Errorf("invalid glob pattern %q: %w", in.Pattern, err)
		}
	}
	maxDepth := defaultListDepth
	if in.MaxDepth > 0 {
		maxDepth = min(in.MaxDepth, maxListDepth)
	}
	limit := defaultListLimit
	if in.Limit > 0 {
		limit = min(in.Limit, maxListLimit)
	}
	summary := resolved
	if in.Pattern != "" {
		summary += " (" + in.Pattern + ")"
	}
	if err := c.approveFile(ctx, FileRequest{Tool: "list_local_dir", Path: resolved, Project: project, Summary: summary}); err != nil {
		return listLocalDirOutput{}, err
	}

	entries := []localDirEntry{}
	truncated := false
	errStop := errors.New("limit reached")

	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		items, readErr := os.ReadDir(dir)
		if readErr != nil {
			if depth == 1 {
				return readErr
			}
			return nil
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Name() < items[j].Name() })
		for _, item := range items {
			name := item.Name()
			full := filepath.Join(dir, name)
			if c.isProtected(full) {
				continue
			}
			if depth > 1 && !in.IncludeHidden && strings.HasPrefix(name, ".") {
				continue
			}
			isDir := item.IsDir()
			if depth > 1 && isDir && (name == ".git" || name == "node_modules") {
				continue
			}
			matched := true
			if in.Pattern != "" {
				matched, _ = filepath.Match(in.Pattern, name)
			}
			if matched {
				if len(entries) >= limit {
					truncated = true
					return errStop
				}
				entry := localDirEntry{Path: full, Name: name, IsDir: isDir}
				if info, statErr := item.Info(); statErr == nil {
					if !isDir {
						entry.SizeBytes = info.Size()
					}
					entry.Modified = info.ModTime().UTC().Format(time.RFC3339)
				}
				entries = append(entries, entry)
			}
			if isDir && depth < maxDepth && item.Type()&os.ModeSymlink == 0 {
				if err := walk(full, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(resolved, 1); err != nil && !errors.Is(err, errStop) {
		return listLocalDirOutput{}, err
	}
	return listLocalDirOutput{Path: resolved, Entries: entries, Truncated: truncated}, nil
}

func (c Command) searchLocalFiles(ctx context.Context, in searchLocalFilesInput) (searchLocalFilesOutput, error) {
	if strings.TrimSpace(in.Query) == "" && strings.TrimSpace(in.Glob) == "" {
		return searchLocalFilesOutput{}, errors.New("specify query or glob")
	}
	if in.Glob != "" {
		if _, err := filepath.Match(in.Glob, "probe"); err != nil {
			return searchLocalFilesOutput{}, fmt.Errorf("invalid glob pattern %q: %w", in.Glob, err)
		}
	}
	var re *regexp.Regexp
	if in.Query != "" && in.Regex {
		expr := in.Query
		if !in.CaseSensitive {
			expr = "(?i)" + expr
		}
		var err error
		re, err = regexp.Compile(expr)
		if err != nil {
			return searchLocalFilesOutput{}, fmt.Errorf("invalid regex %q: %w", in.Query, err)
		}
	}
	resolved, project, err := c.resolveFilePath(in.Dir, true, true)
	if err != nil {
		return searchLocalFilesOutput{}, err
	}
	maxDepth := defaultSearchDepth
	if in.MaxDepth > 0 {
		maxDepth = min(in.MaxDepth, maxSearchDepth)
	}
	limit := defaultSearchLimit
	if in.Limit > 0 {
		limit = min(in.Limit, maxSearchLimit)
	}
	summary := resolved
	if in.Query != "" {
		summary += " query=" + in.Query
	}
	if in.Glob != "" {
		summary += " glob=" + in.Glob
	}
	if err := c.approveFile(ctx, FileRequest{Tool: "search_local_files", Path: resolved, Project: project, Summary: summary}); err != nil {
		return searchLocalFilesOutput{}, err
	}

	needle := in.Query
	if !in.CaseSensitive {
		needle = strings.ToLower(needle)
	}
	matches := []localSearchMatch{}
	truncated := false
	errStop := errors.New("limit reached")

	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		items, readErr := os.ReadDir(dir)
		if readErr != nil {
			return nil
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Name() < items[j].Name() })
		for _, item := range items {
			name := item.Name()
			full := filepath.Join(dir, name)
			if c.isProtected(full) {
				continue
			}
			if item.Type()&os.ModeSymlink != 0 {
				continue
			}
			if item.IsDir() {
				if name == ".git" || name == "node_modules" {
					continue
				}
				if depth < maxDepth {
					if err := walk(full, depth+1); err != nil {
						return err
					}
				}
				continue
			}
			if in.Glob != "" {
				ok, _ := filepath.Match(in.Glob, name)
				if !ok {
					continue
				}
			}
			if in.Query == "" {
				if len(matches) >= limit {
					truncated = true
					return errStop
				}
				matches = append(matches, localSearchMatch{Path: full})
				continue
			}
			info, statErr := item.Info()
			if statErr != nil || info.Size() == 0 || info.Size() > maxSearchFileBytes {
				continue
			}
			raw, readErr := os.ReadFile(full)
			if readErr != nil || looksBinary(raw) {
				continue
			}
			scanner := bufio.NewScanner(bytes.NewReader(raw))
			scanner.Buffer(make([]byte, 16<<10), 512<<10)
			lineNo := 0
			for scanner.Scan() {
				lineNo++
				line := scanner.Text()
				var hit bool
				if re != nil {
					hit = re.MatchString(line)
				} else if in.CaseSensitive {
					hit = strings.Contains(line, needle)
				} else {
					hit = strings.Contains(strings.ToLower(line), needle)
				}
				if hit {
					if len(matches) >= limit {
						truncated = true
						return errStop
					}
					snippet := line
					if len(snippet) > 300 {
						snippet = snippet[:300] + "..."
					}
					matches = append(matches, localSearchMatch{Path: full, Line: lineNo, Text: snippet})
				}
			}
		}
		return nil
	}
	if err := walk(resolved, 1); err != nil && !errors.Is(err, errStop) {
		return searchLocalFilesOutput{}, err
	}
	return searchLocalFilesOutput{Dir: resolved, Matches: matches, Truncated: truncated}, nil
}

package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"unicode/utf8"

	"github.com/medivhc/agent-runtime/internal/domain"
)

// Built-in file tool limits from DESIGN §4.4.
const (
	maxReadBytes = 1 << 20 // read_file hard cap: 1 MiB
	defaultRead  = 1 << 20
	defaultFile  = 16 << 20 // write_file default cap: 16 MiB
	defaultList  = 200
	maxList      = 2000
	maxListDepth = 5
)

// FileToolOptions configures the built-in file tools. Zero values select the
// defaults above.
type FileToolOptions struct {
	MaxReadBytes   int64
	MaxFileBytes   int64
	MaxListEntries int
}

func (o FileToolOptions) normalized() FileToolOptions {
	if o.MaxReadBytes <= 0 || o.MaxReadBytes > maxReadBytes {
		o.MaxReadBytes = defaultRead
	}
	if o.MaxFileBytes <= 0 {
		o.MaxFileBytes = defaultFile
	}
	if o.MaxListEntries <= 0 {
		o.MaxListEntries = defaultList
	}
	if o.MaxListEntries > maxList {
		o.MaxListEntries = maxList
	}
	return o
}

// RegisterFileTools registers read_file, write_file and list_dir.
func RegisterFileTools(r *Registry, opts FileToolOptions) error {
	for _, tool := range []Tool{
		NewReadFile(opts),
		NewWriteFile(opts),
		NewListDir(opts),
	} {
		if err := r.Register(tool); err != nil {
			return err
		}
	}
	return nil
}

const readFileSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "properties": {
    "path": {"type": "string", "minLength": 1, "description": "Path relative to the workspace"},
    "offset": {"type": "integer", "minimum": 0, "default": 0},
    "max_bytes": {"type": "integer", "minimum": 1, "maximum": 1048576, "description": "Maximum bytes to read (<= 1 MiB)"}
  },
  "required": ["path"],
  "additionalProperties": false
}`

// ReadFile reads a file inside the workspace.
type ReadFile struct {
	opts FileToolOptions
}

// NewReadFile builds the read_file tool.
func NewReadFile(opts FileToolOptions) *ReadFile {
	return &ReadFile{opts: opts.normalized()}
}

// Spec implements Tool.
func (t *ReadFile) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        "read_file",
		Description: "Read a UTF-8 text file inside the workspace. Returns the file bytes (base64 when binary).",
		Parameters:  json.RawMessage(readFileSchema),
	}
}

// Call implements Tool.
func (t *ReadFile) Call(ctx context.Context, call Call) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	var args struct {
		Path     string `json:"path"`
		Offset   int64  `json:"offset"`
		MaxBytes int64  `json:"max_bytes"`
	}
	if err := decodeArguments(call.Arguments, &args); err != nil {
		return Result{}, err
	}
	root, err := workspaceRoot(call.Workspace)
	if err != nil {
		return Result{}, err
	}
	abs, display, err := resolveExisting(root, args.Path, false)
	if err != nil {
		return Result{}, err
	}
	f, err := os.Open(abs)
	if err != nil {
		return Result{}, fmt.Errorf("open %s: %w", display, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return Result{}, fmt.Errorf("stat %s: %w", display, err)
	}
	if info.IsDir() {
		return Result{}, fmt.Errorf("%s is a directory", display)
	}

	maxBytes := t.opts.MaxReadBytes
	if args.MaxBytes > 0 && args.MaxBytes < maxBytes {
		maxBytes = args.MaxBytes
	}
	offset := args.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > info.Size() {
		offset = info.Size()
	}
	n := info.Size() - offset
	if n > maxBytes {
		n = maxBytes
	}
	data := make([]byte, n)
	if n > 0 {
		if _, err := f.ReadAt(data, offset); err != nil && err != io.EOF {
			return Result{}, fmt.Errorf("read %s: %w", display, err)
		}
	}

	encoding := "utf-8"
	content := string(data)
	if !utf8.Valid(data) {
		encoding = "base64"
		content = base64.StdEncoding.EncodeToString(data)
	}
	structured, _ := json.Marshal(map[string]any{
		"path":     display,
		"offset":   offset,
		"bytes":    len(data),
		"size":     info.Size(),
		"encoding": encoding,
	})
	return Result{
		Content:    content,
		Structured: structured,
		Meta: map[string]string{
			"path":     display,
			"bytes":    strconv.Itoa(len(data)),
			"size":     strconv.FormatInt(info.Size(), 10),
			"encoding": encoding,
		},
	}, nil
}

const writeFileSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "properties": {
    "path": {"type": "string", "minLength": 1, "description": "Path relative to the workspace"},
    "content": {"type": "string"},
    "create_dirs": {"type": "boolean", "default": true}
  },
  "required": ["path", "content"],
  "additionalProperties": false
}`

// WriteFile atomically writes a file inside the workspace.
type WriteFile struct {
	opts FileToolOptions
}

// NewWriteFile builds the write_file tool.
func NewWriteFile(opts FileToolOptions) *WriteFile {
	return &WriteFile{opts: opts.normalized()}
}

// Spec implements Tool.
func (t *WriteFile) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        "write_file",
		Description: "Atomically write a UTF-8 text file inside the workspace. Creates parent directories by default.",
		Parameters:  json.RawMessage(writeFileSchema),
	}
}

// Call implements Tool.
func (t *WriteFile) Call(ctx context.Context, call Call) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	var args struct {
		Path       string `json:"path"`
		Content    string `json:"content"`
		CreateDirs *bool  `json:"create_dirs"`
	}
	if err := decodeArguments(call.Arguments, &args); err != nil {
		return Result{}, err
	}
	if int64(len(args.Content)) > t.opts.MaxFileBytes {
		return Result{}, fmt.Errorf("content is %d bytes; limit is %d bytes", len(args.Content), t.opts.MaxFileBytes)
	}
	createDirs := true
	if args.CreateDirs != nil {
		createDirs = *args.CreateDirs
	}
	root, err := workspaceRoot(call.Workspace)
	if err != nil {
		return Result{}, err
	}
	abs, display, err := prepareWriteTarget(root, args.Path, createDirs)
	if err != nil {
		return Result{}, err
	}
	if err := atomicWrite(abs, []byte(args.Content), 0o644); err != nil {
		return Result{}, err
	}
	structured, _ := json.Marshal(map[string]any{
		"path":  display,
		"bytes": len(args.Content),
	})
	return Result{
		Content:    string(structured),
		Structured: structured,
		Meta: map[string]string{
			"path":  display,
			"bytes": strconv.Itoa(len(args.Content)),
		},
	}, nil
}

const listDirSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "properties": {
    "path": {"type": "string", "default": ".", "description": "Directory relative to the workspace"},
    "max_depth": {"type": "integer", "minimum": 1, "maximum": 5, "default": 1},
    "limit": {"type": "integer", "minimum": 1, "maximum": 2000, "default": 200}
  },
  "additionalProperties": false
}`

// ListDir lists a directory tree inside the workspace.
type ListDir struct {
	opts FileToolOptions
}

// NewListDir builds the list_dir tool.
func NewListDir(opts FileToolOptions) *ListDir {
	return &ListDir{opts: opts.normalized()}
}

// Spec implements Tool.
func (t *ListDir) Spec() domain.ToolSpec {
	return domain.ToolSpec{
		Name:        "list_dir",
		Description: "List files and directories inside the workspace. Symlinks are reported but never followed.",
		Parameters:  json.RawMessage(listDirSchema),
	}
}

type listEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
	Size int64  `json:"size,omitempty"`
}

// dirLister accumulates a bounded, depth-limited directory walk. Keeping the
// state in a struct keeps ListDir.Call focused on argument validation and
// result shaping.
type dirLister struct {
	ctx       context.Context
	limit     int
	depth     int
	entries   []listEntry
	truncated bool
}

func (l *dirLister) walk(dir, prefix string, level int) error {
	children, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := l.ctx.Err(); err != nil {
			return err
		}
		if len(l.entries) >= l.limit {
			l.truncated = true
			return nil
		}
		rel := child.Name()
		if prefix != "" {
			rel = filepath.Join(prefix, child.Name())
		}
		typ, size := classifyEntry(child)
		l.entries = append(l.entries, listEntry{
			Path: filepath.ToSlash(rel),
			Type: typ,
			Size: size,
		})
		if child.IsDir() && level < l.depth {
			if err := l.walk(filepath.Join(dir, child.Name()), rel, level+1); err != nil {
				return err
			}
			if l.truncated {
				return nil
			}
		}
	}
	return nil
}

// Call implements Tool.
func (t *ListDir) Call(ctx context.Context, call Call) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	var args struct {
		Path     string `json:"path"`
		MaxDepth int    `json:"max_depth"`
		Limit    int    `json:"limit"`
	}
	if err := decodeArguments(call.Arguments, &args); err != nil {
		return Result{}, err
	}
	if args.Path == "" {
		args.Path = "."
	}
	depth := args.MaxDepth
	if depth <= 0 {
		depth = 1
	}
	if depth > maxListDepth {
		depth = maxListDepth
	}
	limit := args.Limit
	if limit <= 0 {
		limit = t.opts.MaxListEntries
	}
	if limit > maxList {
		limit = maxList
	}

	root, err := workspaceRoot(call.Workspace)
	if err != nil {
		return Result{}, err
	}
	abs, display, err := resolveExisting(root, args.Path, true)
	if err != nil {
		return Result{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Result{}, fmt.Errorf("stat %s: %w", display, err)
	}
	if !info.IsDir() {
		return Result{}, fmt.Errorf("%s is not a directory", display)
	}

	lister := &dirLister{ctx: ctx, limit: limit, depth: depth, entries: make([]listEntry, 0, 16)}
	if err := lister.walk(abs, "", 1); err != nil {
		return Result{}, fmt.Errorf("list %s: %w", display, err)
	}
	entries, truncated := lister.entries, lister.truncated

	payload := struct {
		Path      string      `json:"path"`
		Entries   []listEntry `json:"entries"`
		Truncated bool        `json:"truncated"`
	}{Path: display, Entries: entries, Truncated: truncated}
	data, _ := json.Marshal(payload)
	return Result{
		Content:    string(data),
		Structured: data,
		Meta: map[string]string{
			"path":      display,
			"entries":   strconv.Itoa(len(entries)),
			"truncated": strconv.FormatBool(truncated),
		},
	}, nil
}

func classifyEntry(e os.DirEntry) (string, int64) {
	switch {
	case e.Type()&os.ModeSymlink != 0:
		return "symlink", 0
	case e.IsDir():
		return "dir", 0
	case e.Type().IsRegular():
		if info, err := e.Info(); err == nil {
			return "file", info.Size()
		}
		return "file", 0
	default:
		return "other", 0
	}
}

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// File-transfer payloads are embedded in MCP JSON as base64. The hard cap
// keeps one malformed or hostile call from exhausting memory on the PC; the
// lower download default keeps ordinary agent context use sane. Callers can
// raise max_bytes on pc_file_download up to the hard cap when they really
// need a larger file or archive.
const (
	defaultDownloadMaxBytes = 4 << 20  // 4 MiB
	maxTransferBytes        = 64 << 20 // 64 MiB decoded
	maxTransferEncodedBytes = 96 << 20 // base64 text plus whitespace slack
	maxArchiveEntries       = 10000
	defaultListEntries      = 500
	maxListEntries          = 5000
)

var (
	errTransferTooLarge = errors.New("transfer too large")
	errUnsupportedEntry = errors.New("unsupported filesystem entry")
	errUnexpectedSize   = errors.New("stream size mismatch")
)

type fileStats struct {
	Files           int64
	Directories     int64
	Bytes           int64
	OverwrittenFile int64
}

func (s fileStats) result() map[string]any {
	m := map[string]any{
		"files":       s.Files,
		"directories": s.Directories,
		"bytes":       s.Bytes,
	}
	if s.OverwrittenFile > 0 {
		m["overwritten_files"] = s.OverwrittenFile
	}
	return m
}

func invalidPath(field, msg string) *backendError {
	return notSent("invalid_path", "%s: %s", field, msg)
}

// cleanAbsolutePath validates one operator-supplied path. File tools do not
// resolve relative paths against whatever directory WinPod happened to start
// from: every path must be explicit and absolute on the PC.
func cleanAbsolutePath(raw, field string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", invalidPath(field, "path is required")
	}
	if strings.ContainsRune(raw, 0) {
		return "", invalidPath(field, "path contains a NUL byte")
	}
	if !filepath.IsAbs(raw) {
		return "", invalidPath(field, "path must be absolute on the remote PC")
	}
	if runtime.GOOS == "windows" {
		raw = strings.TrimPrefix(raw, `\\?\`)
	}
	return filepath.Clean(raw), nil
}

func requiredPath(args map[string]any, field string) (string, error) {
	return cleanAbsolutePath(argString(args, field), field)
}

func pathsEqual(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// pathWithin reports whether child is parent itself or underneath it, using
// lexical cleaned paths. It is a safety check against recursive copies, not a
// sandbox boundary.
func pathWithin(child, parent string) bool {
	child, parent = filepath.Clean(child), filepath.Clean(parent)
	if runtime.GOOS == "windows" {
		child, parent = strings.ToLower(child), strings.ToLower(parent)
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil || rel == "" {
		return false
	}
	if rel == "." {
		return true
	}
	sep := string(os.PathSeparator)
	return rel != ".." && !strings.HasPrefix(rel, ".."+sep) && !filepath.IsAbs(rel)
}

// canonicalPathForCheck resolves symlinks in the longest existing prefix of
// p. It is used only for recursion safety checks; the user-visible operation
// still uses the exact path the caller supplied.
func canonicalPathForCheck(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return platformLongPath(resolved)
	}
	cur := clean
	var missing []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		missing = append([]string{filepath.Base(cur)}, missing...)
		cur = parent
		if _, err := os.Lstat(cur); err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(cur)
		if err != nil {
			return clean
		}
		resolved = platformLongPath(resolved)
		for _, part := range missing {
			resolved = filepath.Join(resolved, part)
		}
		return resolved
	}
}

func destinationInsideSource(src, dst string) bool {
	return pathWithin(canonicalPathForCheck(dst), canonicalPathForCheck(src))
}

// stateProtectedPath reports whether path lies within WinPod's own state
// directory. Reading there is not restricted - the control scope can read
// the filesystem regardless - but writes and deletes are refused in every
// file tool: wiping or corrupting the pairing and token state would break
// this very server, the same self-preservation the window tools apply to
// WinPod's process and console.
func stateProtectedPath(path, stateRoot string) bool {
	if stateRoot == "" {
		return false
	}
	return pathWithin(canonicalPathForCheck(path), canonicalPathForCheck(stateRoot))
}

// stateAffectedPath reports whether operating on path inevitably reaches
// WinPod's state in EITHER direction: a target inside the state directory
// writes into it directly, while a recursive delete of - or a move of - an
// ancestor of the state directory destroys or displaces the state just as
// surely. Copy and extraction targets use the stricter stateProtectedPath
// per tree member instead, because touching an ancestor is legitimate as
// long as no member actually lands on the state.
func stateAffectedPath(path, stateRoot string) bool {
	if stateRoot == "" {
		return false
	}
	if stateProtectedPath(path, stateRoot) {
		return true
	}
	return pathWithin(canonicalPathForCheck(stateRoot), canonicalPathForCheck(path))
}

func selfPreservationError(stateRoot string) *backendError {
	return notSent("self_preservation",
		"%q is inside WinPod's own state directory; changing it would break this MCP server's pairing and token state", stateRoot)
}

func classifyFileError(err error, outcome, action, path string) *backendError {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &backendError{Outcome: outcomeUnknown, Code: "request_cancelled", Msg: "request cancelled during " + action}
	}
	code := "operation_failed"
	switch {
	case errors.Is(err, fs.ErrNotExist):
		code = "path_not_found"
	case errors.Is(err, fs.ErrPermission):
		code = "permission_denied"
	case errors.Is(err, fs.ErrExist):
		code = "destination_exists"
	case errors.Is(err, errUnsupportedEntry):
		code = "unsupported_file_type"
	}
	return &backendError{Outcome: outcome, Code: code, Msg: fmt.Sprintf("%s failed for %q: %v", action, path, err)}
}

func typeMismatch(path, what string) *backendError {
	return notSent("type_mismatch", "%s conflicts with an existing item of a different type (%s)", path, what)
}

func destinationExists(path string) *backendError {
	return notSent("destination_exists", "%q already exists; set overwrite:true to replace files or merge folders", path)
}

// prepareDestinationParent validates or creates the parent of a destination.
// Validation happens before any copy/move/upload mutation; creation is done
// only after the operation itself has passed its checks. The boolean reports
// whether creation happened, so a later failure is not misreported as clean.
func prepareDestinationParent(dst string, create bool) (bool, error) {
	parent := filepath.Dir(dst)
	info, err := os.Stat(parent)
	if err == nil {
		if !info.IsDir() {
			return false, typeMismatch(parent, "destination parent is not a directory")
		}
		return false, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return false, classifyFileError(err, outcomeNotSent, "checking destination parent", parent)
	}
	if !create {
		return false, notSent("path_not_found", "the destination parent %q does not exist; set create_parents:true to create it", parent)
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return true, classifyFileError(err, outcomeUnknown, "creating destination parent", parent)
	}
	return true, nil
}

func copyableNodeInfo(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%q is a symbolic link or reparse point: %w", path, errUnsupportedEntry)
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file or directory: %w", path, errUnsupportedEntry)
	}
	return info, nil
}

func copyableNode(path string) (os.FileInfo, error) {
	info, err := copyableNodeInfo(path)
	if err != nil {
		if errors.Is(err, errUnsupportedEntry) {
			return nil, notSent("unsupported_file_type", "%v", err)
		}
		return nil, classifyFileError(err, outcomeNotSent, "reading", path)
	}
	return info, nil
}

// validateCopyTree checks the whole source and the destination type layout
// before the first byte is copied. This cannot eliminate races, but it means
// ordinary missing paths, permission failures, unsupported entries and
// overwrite conflicts are reported before anything changes.
func validateCopyTree(ctx context.Context, src, dst string, overwrite bool, st *fileStats, stateRoot string) error {
	if err := ctx.Err(); err != nil {
		return classifyFileError(err, outcomeNotSent, "copying", src)
	}
	info, err := copyableNode(src)
	if err != nil {
		return err
	}
	if stateProtectedPath(dst, stateRoot) {
		return selfPreservationError(stateRoot)
	}

	targetInfo, targetErr := os.Lstat(dst)
	if targetErr == nil {
		if !overwrite {
			return destinationExists(dst)
		}
		if info.IsDir() != targetInfo.IsDir() {
			return typeMismatch(dst, "file/directory conflict")
		}
		if info.Mode().IsRegular() && !targetInfo.IsDir() {
			st.OverwrittenFile++
		}
	} else if !errors.Is(targetErr, fs.ErrNotExist) {
		return classifyFileError(targetErr, outcomeNotSent, "checking destination", dst)
	}

	if info.Mode().IsRegular() {
		st.Files++
		st.Bytes += info.Size()
		return nil
	}
	st.Directories++
	entries, err := os.ReadDir(src)
	if err != nil {
		return classifyFileError(err, outcomeNotSent, "reading directory", src)
	}
	for _, entry := range entries {
		if err := validateCopyTree(ctx, filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name()), overwrite, st, stateRoot); err != nil {
			return err
		}
	}
	return nil
}

// scanCopyableTree measures a move/copy source and rejects file types the
// recursive fallback cannot faithfully copy.
func scanCopyableTree(ctx context.Context, path string, st *fileStats) error {
	if err := ctx.Err(); err != nil {
		return classifyFileError(err, outcomeNotSent, "scanning", path)
	}
	info, err := copyableNode(path)
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() {
		st.Files++
		st.Bytes += info.Size()
		return nil
	}
	st.Directories++
	entries, err := os.ReadDir(path)
	if err != nil {
		return classifyFileError(err, outcomeNotSent, "reading directory", path)
	}
	for _, entry := range entries {
		if err := scanCopyableTree(ctx, filepath.Join(path, entry.Name()), st); err != nil {
			return err
		}
	}
	return nil
}

// writeStreamAtomic writes to a temporary file in the destination directory
// and then renames it over the destination. A truncated copy therefore never
// leaves a truncated file at the requested path. Go's Windows rename uses
// MoveFileEx with MOVEFILE_REPLACE_EXISTING, matching Unix replacement here.
func writeStreamAtomic(dst string, r io.Reader, mode fs.FileMode, expectedSize int64) (int64, error) {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".winpod-write-*")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	perm := mode.Perm()
	if perm == 0 {
		perm = 0o644
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return 0, err
	}
	n, copyErr := io.Copy(tmp, r)
	closeErr := tmp.Close()
	if copyErr != nil {
		return n, copyErr
	}
	if closeErr != nil {
		return n, closeErr
	}
	if expectedSize >= 0 && n != expectedSize {
		return n, fmt.Errorf("%w (%d of %d bytes)", errUnexpectedSize, n, expectedSize)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return n, err
	}
	return n, nil
}

func copyFileAtomic(src, dst string, info os.FileInfo) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	_, writeErr := writeStreamAtomic(dst, in, info.Mode(), info.Size())
	closeErr := in.Close()
	if writeErr != nil {
		if errors.Is(writeErr, errUnexpectedSize) {
			return fmt.Errorf("source changed while copying: %w", writeErr)
		}
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	_ = os.Chtimes(dst, time.Now(), info.ModTime())
	return nil
}

func copyTree(ctx context.Context, src, dst string, overwrite bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := copyableNodeInfo(src)
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() {
		return copyFileAtomic(src, dst, info)
	}

	perm := info.Mode().Perm()
	if perm == 0 {
		perm = 0o755
	}
	if err := os.Mkdir(dst, perm); err != nil {
		existing, statErr := os.Stat(dst)
		if !(overwrite && statErr == nil && existing.IsDir()) {
			return err
		}
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := copyTree(ctx, filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name()), overwrite); err != nil {
			return err
		}
	}
	return nil
}

func copyOperation(ctx context.Context, src, dst string, overwrite, createParents bool, stateRoot string) (fileStats, error) {
	var st fileStats
	if pathsEqual(src, dst) {
		return st, notSent("invalid_path", "source and destination are the same path")
	}
	if stateProtectedPath(dst, stateRoot) {
		return st, selfPreservationError(stateRoot)
	}
	info, err := copyableNode(src)
	if err != nil {
		return st, err
	}
	if info.IsDir() && destinationInsideSource(src, dst) {
		return st, notSent("invalid_path", "a folder cannot be copied into itself")
	}
	if err := validateCopyTree(ctx, src, dst, overwrite, &st, stateRoot); err != nil {
		return st, err
	}
	if _, err := prepareDestinationParent(dst, createParents); err != nil {
		return st, err
	}
	if err := copyTree(ctx, src, dst, overwrite); err != nil {
		return st, classifyFileError(err, outcomeUnknown, "copying", src)
	}
	return st, nil
}

func moveOperation(ctx context.Context, src, dst string, overwrite, createParents bool, stateRoot string) (os.FileInfo, bool, error) {
	info, err := os.Lstat(src)
	if err != nil {
		return nil, false, classifyFileError(err, outcomeNotSent, "reading", src)
	}
	if pathsEqual(src, dst) {
		return nil, false, notSent("invalid_path", "source and destination are the same path")
	}
	if stateAffectedPath(src, stateRoot) || stateProtectedPath(dst, stateRoot) {
		return nil, false, selfPreservationError(stateRoot)
	}
	if info.IsDir() && destinationInsideSource(src, dst) {
		return nil, false, notSent("invalid_path", "a folder cannot be moved into itself")
	}

	targetInfo, targetErr := os.Lstat(dst)
	overwritten := false
	if targetErr == nil {
		if !overwrite {
			return nil, false, destinationExists(dst)
		}
		if info.IsDir() {
			return nil, false, notSent("destination_exists", "%q already exists; folders are not overwritten or merged by move", dst)
		}
		if targetInfo.IsDir() {
			return nil, false, typeMismatch(dst, "cannot replace a directory with a file")
		}
		overwritten = true
	} else if !errors.Is(targetErr, fs.ErrNotExist) {
		return nil, false, classifyFileError(targetErr, outcomeNotSent, "checking destination", dst)
	}

	createdParent, err := prepareDestinationParent(dst, createParents)
	if err != nil {
		return nil, false, err
	}
	renameErr := os.Rename(src, dst)
	if renameErr == nil {
		return info, overwritten, nil
	}
	failureOutcome := outcomeNotSent
	if createdParent {
		// Creating the destination parent is already a visible filesystem
		// change, so a later failure is not a clean not_sent result.
		failureOutcome = outcomeUnknown
	}
	if !isCrossDeviceError(renameErr) {
		return nil, false, classifyFileError(renameErr, failureOutcome, "moving", src)
	}

	// Windows MoveFileEx and Unix rename do not cross filesystem boundaries.
	// The fallback is copy-then-remove. Validate copyability before it starts:
	// a symlink or special entry can be renamed on one volume, but cannot be
	// faithfully recreated across volumes. If removal fails after copying,
	// the error explicitly has unknown outcome because both copies may exist.
	var copyCheck fileStats
	if err := scanCopyableTree(ctx, src, &copyCheck); err != nil {
		if be, ok := err.(*backendError); ok && createdParent && be.Outcome == outcomeNotSent {
			be.Outcome = outcomeUnknown
			be.Msg += "; destination parent folders may already have been created"
		}
		return nil, false, err
	}
	if err := copyTree(ctx, src, dst, overwrite); err != nil {
		return nil, false, classifyFileError(err, outcomeUnknown, "copying for a cross-device move", src)
	}
	if err := os.RemoveAll(src); err != nil {
		return nil, false, &backendError{Outcome: outcomeUnknown, Code: "operation_failed",
			Msg: fmt.Sprintf("copied %q to %q, but could not remove the source: %v", src, dst, err)}
	}
	return info, overwritten, nil
}

func movedKind(info os.FileInfo) string {
	switch {
	case info.IsDir():
		return "directory"
	case info.Mode().IsRegular():
		return "file"
	default:
		return "other"
	}
}

func moveResult(operation, src, dst string, info os.FileInfo, overwritten bool) map[string]any {
	m := map[string]any{
		"outcome":          outcomeSent,
		"operation":        operation,
		"kind":             movedKind(info),
		"source_path":      src,
		"destination_path": dst,
	}
	if overwritten {
		m["overwritten_files"] = 1
	}
	return m
}

func measureAnyTree(ctx context.Context, path string, st *fileStats) error {
	if err := ctx.Err(); err != nil {
		return classifyFileError(err, outcomeNotSent, "scanning", path)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return classifyFileError(err, outcomeNotSent, "reading", path)
	}
	if !info.IsDir() {
		st.Files++
		if info.Mode().IsRegular() {
			st.Bytes += info.Size()
		}
		return nil
	}
	st.Directories++
	entries, err := os.ReadDir(path)
	if err != nil {
		return classifyFileError(err, outcomeNotSent, "reading directory", path)
	}
	for _, entry := range entries {
		if err := measureAnyTree(ctx, filepath.Join(path, entry.Name()), st); err != nil {
			return err
		}
	}
	return nil
}

func deleteProtectedPath(path string) bool {
	clean := filepath.Clean(path)
	if filepath.Dir(clean) == clean {
		return true
	}
	// The home and user roots are protected only as exact paths: deleting a
	// file or folder inside home is a legitimate file-management operation.
	// Windows and Program Files are protected as whole trees because deleting
	// children such as System32 or an installed system component can break
	// Windows or applications just as badly as deleting the root itself.
	var exactCandidates []string
	var treeCandidates []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		exactCandidates = append(exactCandidates, home)
	}
	if v := os.Getenv("ProgramData"); v != "" {
		exactCandidates = append(exactCandidates, v)
	}
	for _, key := range []string{"SystemRoot", "ProgramFiles", "ProgramFiles(x86)"} {
		if v := os.Getenv(key); v != "" {
			treeCandidates = append(treeCandidates, v)
		}
	}
	if runtime.GOOS == "windows" {
		drive := os.Getenv("SystemDrive")
		if drive == "" {
			drive = `C:`
		}
		rooted := drive + `\`
		exactCandidates = append(exactCandidates,
			filepath.Join(rooted, "Users"),
			filepath.Join(rooted, "ProgramData"),
		)
		treeCandidates = append(treeCandidates,
			filepath.Join(rooted, "Windows"),
			filepath.Join(rooted, "Program Files"),
			filepath.Join(rooted, "Program Files (x86)"),
		)
	}
	for _, candidate := range exactCandidates {
		if filepath.IsAbs(candidate) && pathsEqual(clean, candidate) {
			return true
		}
	}
	for _, candidate := range treeCandidates {
		if filepath.IsAbs(candidate) && pathWithin(clean, candidate) {
			return true
		}
	}
	return false
}

func transferMaxBytes(args map[string]any) (int64, error) {
	limit := int64(argInt(args, "max_bytes", defaultDownloadMaxBytes))
	if limit <= 0 {
		return 0, notSent("invalid_argument", "max_bytes must be positive")
	}
	if limit > maxTransferBytes {
		return 0, notSent("file_too_large", "max_bytes is capped at %d bytes for one MCP transfer", maxTransferBytes)
	}
	return limit, nil
}

func decodeTransferBase64(raw, field string, allowEmpty bool) ([]byte, error) {
	if len(raw) > maxTransferEncodedBytes {
		return nil, notSent("file_too_large", "%s is larger than the %d byte decoded transfer cap", field, maxTransferBytes)
	}
	compact := strings.Join(strings.Fields(raw), "")
	if compact == "" {
		if allowEmpty {
			return []byte{}, nil
		}
		return nil, notSent("invalid_argument", "%s is required", field)
	}
	data, err := base64.StdEncoding.DecodeString(compact)
	if err != nil {
		return nil, notSent("invalid_argument", "%s is not valid standard base64: %v", field, err)
	}
	if len(data) > maxTransferBytes {
		return nil, notSent("file_too_large", "%s decodes to more than the %d byte transfer cap", field, maxTransferBytes)
	}
	return data, nil
}

// optionalPathArg validates an optional path argument. Unlike requiredPath
// it treats absence and an empty string as "not provided", so callers can
// distinguish an omitted path from a supplied one.
func optionalPathArg(args map[string]any, field string) (string, bool, error) {
	raw, present := args[field]
	if !present {
		return "", false, nil
	}
	text, ok := raw.(string)
	if !ok {
		return "", false, notSent("invalid_argument", "%s must be a string", field)
	}
	if strings.TrimSpace(text) == "" {
		return "", false, nil
	}
	clean, err := cleanAbsolutePath(text, field)
	if err != nil {
		return "", false, err
	}
	return clean, true, nil
}

// readTransferFile reads a file already present on the PC as an upload
// source. The same decoded transfer cap as base64 content applies: the
// bytes are still held in memory for atomic writing or zip extraction, so
// unbounded reads could exhaust the PC's memory. pc_file_copy is the
// unbounded tool for local-to-local copies.
func readTransferFile(path string, archive bool) ([]byte, error) {
	kind := "file"
	if archive {
		kind = "zip archive"
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, classifyFileError(err, outcomeNotSent, "reading source", path)
	}
	if !info.Mode().IsRegular() {
		return nil, notSent("unsupported_file_type", "%q is not a regular %s", path, kind)
	}
	if info.Size() > maxTransferBytes {
		return nil, notSent("file_too_large", "%q is %d bytes, over the %d byte transfer cap; use pc_file_copy for larger local files", path, info.Size(), maxTransferBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, classifyFileError(err, outcomeNotSent, "reading source", path)
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxTransferBytes+1))
	closeErr := f.Close()
	if readErr != nil {
		return nil, classifyFileError(readErr, outcomeNotSent, "reading source", path)
	}
	if closeErr != nil {
		return nil, classifyFileError(closeErr, outcomeNotSent, "reading source", path)
	}
	if int64(len(data)) > maxTransferBytes {
		return nil, notSent("file_too_large", "%q grew beyond the %d byte transfer cap while being read", path, maxTransferBytes)
	}
	return data, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:])
}

func withStats(m map[string]any, st fileStats) map[string]any {
	for k, v := range st.result() {
		m[k] = v
	}
	return m
}

func backendFileCopy(ctx context.Context, args map[string]any, stateRoot string) (json.RawMessage, string, error) {
	src, err := requiredPath(args, "source_path")
	if err != nil {
		return nil, "file_copy", err
	}
	dst, err := requiredPath(args, "destination_path")
	if err != nil {
		return nil, "file_copy", err
	}
	summary := fmt.Sprintf("file_copy %s -> %s", src, dst)
	st, err := copyOperation(ctx, src, dst, argBool(args, "overwrite"), argBool(args, "create_parents"), stateRoot)
	if err != nil {
		return nil, summary, err
	}
	res, err := marshalMap(withStats(map[string]any{
		"outcome":          outcomeSent,
		"operation":        "copy",
		"source_path":      src,
		"destination_path": dst,
	}, st))
	return res, summary, err
}

func backendFileMove(ctx context.Context, args map[string]any, stateRoot string) (json.RawMessage, string, error) {
	src, err := requiredPath(args, "source_path")
	if err != nil {
		return nil, "file_move", err
	}
	dst, err := requiredPath(args, "destination_path")
	if err != nil {
		return nil, "file_move", err
	}
	summary := fmt.Sprintf("file_move %s -> %s", src, dst)
	info, overwritten, err := moveOperation(ctx, src, dst, argBool(args, "overwrite"), argBool(args, "create_parents"), stateRoot)
	if err != nil {
		return nil, summary, err
	}
	res, err := marshalMap(moveResult("move", src, dst, info, overwritten))
	return res, summary, err
}

func backendFileRename(ctx context.Context, args map[string]any, stateRoot string) (json.RawMessage, string, error) {
	src, err := requiredPath(args, "path")
	if err != nil {
		return nil, "file_rename", err
	}
	name := argString(args, "new_name")
	summary := fmt.Sprintf("file_rename %s", src)
	if strings.TrimSpace(name) == "" || name == "." || name == ".." ||
		strings.ContainsRune(name, 0) || strings.Contains(name, `/`) || strings.Contains(name, `\`) {
		return nil, summary, notSent("invalid_argument", "new_name must be one file or folder name, without path separators")
	}
	dst := filepath.Join(filepath.Dir(src), name)

	// Windows filenames compare case-insensitively, but changing only letter
	// case is a real rename. Handle it before moveOperation's same-path guard;
	// no overwrite scan is needed because the two spellings are one file.
	if runtime.GOOS == "windows" && filepath.Clean(src) != filepath.Clean(dst) && strings.EqualFold(filepath.Clean(src), filepath.Clean(dst)) {
		info, err := os.Lstat(src)
		if err != nil {
			return nil, summary, classifyFileError(err, outcomeNotSent, "reading", src)
		}
		if err := os.Rename(src, dst); err != nil {
			return nil, summary, classifyFileError(err, outcomeNotSent, "renaming", src)
		}
		res, err := marshalMap(moveResult("rename", src, dst, info, false))
		return res, summary, err
	}

	info, overwritten, err := moveOperation(ctx, src, dst, argBool(args, "overwrite"), false, stateRoot)
	if err != nil {
		return nil, summary, err
	}
	res, err := marshalMap(moveResult("rename", src, dst, info, overwritten))
	return res, summary, err
}

func backendFileDelete(ctx context.Context, args map[string]any, stateRoot string) (json.RawMessage, string, error) {
	path, err := requiredPath(args, "path")
	if err != nil {
		return nil, "file_delete", err
	}
	summary := "file_delete " + path
	if !argBool(args, "confirm") {
		return nil, summary, notSent("delete_confirmation_required", "delete requires confirm:true; this is destructive and cannot be undone")
	}
	if deleteProtectedPath(path) {
		return nil, summary, notSent("dangerous_path", "%q is a filesystem root, home directory, or protected operating-system path and is never deleted by this tool", path)
	}
	if stateAffectedPath(path, stateRoot) {
		return nil, summary, selfPreservationError(stateRoot)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, summary, classifyFileError(err, outcomeNotSent, "reading", path)
	}
	var st fileStats
	if err := measureAnyTree(ctx, path, &st); err != nil {
		return nil, summary, err
	}
	recursive := argBool(args, "recursive")
	if info.IsDir() && st.Files+st.Directories > 1 && !recursive {
		return nil, summary, notSent("directory_not_empty", "%q is a non-empty folder; set recursive:true as well as confirm:true to delete its contents", path)
	}
	if recursive {
		err = os.RemoveAll(path)
	} else {
		err = os.Remove(path)
	}
	if err != nil {
		return nil, summary, classifyFileError(err, outcomeUnknown, "deleting", path)
	}
	res, err := marshalMap(withStats(map[string]any{
		"outcome":   outcomeSent,
		"operation": "delete",
		"path":      path,
		"entries":   st.Files + st.Directories,
	}, st))
	return res, summary, err
}

func backendFileList(ctx context.Context, args map[string]any) (json.RawMessage, error) {
	path, err := requiredPath(args, "path")
	if err != nil {
		return nil, err
	}
	limit := argInt(args, "max_entries", defaultListEntries)
	if limit < 1 {
		limit = 1
	}
	if limit > maxListEntries {
		limit = maxListEntries
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, classifyFileError(err, outcomeUnknown, "reading directory", path)
	}
	if !info.IsDir() {
		return nil, notSent("not_directory", "%q is not a directory", path)
	}
	dirEntries, err := os.ReadDir(path)
	if err != nil {
		return nil, classifyFileError(err, outcomeUnknown, "reading directory", path)
	}
	outEntries := make([]map[string]any, 0, min(limit, len(dirEntries)))
	for i, entry := range dirEntries {
		if i >= limit {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, classifyFileError(err, outcomeUnknown, "listing directory", path)
		}
		item := map[string]any{
			"name": entry.Name(),
			"path": filepath.Join(path, entry.Name()),
		}
		ei, infoErr := entry.Info()
		if infoErr == nil {
			switch {
			case ei.IsDir():
				item["type"] = "directory"
			case ei.Mode().IsRegular():
				item["type"] = "file"
				item["size"] = ei.Size()
			default:
				item["type"] = "other"
			}
			item["modified_ms"] = ei.ModTime().UnixMilli()
		} else {
			item["type"] = "unknown"
		}
		outEntries = append(outEntries, item)
	}
	return marshalMap(map[string]any{
		"path":      path,
		"entries":   outEntries,
		"returned":  len(outEntries),
		"count":     len(dirEntries),
		"truncated": len(outEntries) < len(dirEntries),
	})
}

func backendFileUpload(ctx context.Context, args map[string]any, stateRoot string) (json.RawMessage, string, error) {
	dst, err := requiredPath(args, "destination_path")
	if err != nil {
		return nil, "file_upload", err
	}
	summary := "file_upload " + dst
	if stateProtectedPath(dst, stateRoot) {
		return nil, summary, selfPreservationError(stateRoot)
	}
	contentRaw, hasContent := "", false
	if raw, present := args["content_base64"]; present {
		text, ok := raw.(string)
		if !ok {
			return nil, summary, notSent("invalid_argument", "content_base64 must be a string")
		}
		contentRaw, hasContent = text, true
	}
	archiveRaw, hasArchive := "", false
	if raw, present := args["archive_base64"]; present {
		text, ok := raw.(string)
		if !ok {
			return nil, summary, notSent("invalid_argument", "archive_base64 must be a string")
		}
		archiveRaw, hasArchive = text, true
	}
	sourcePath, hasSourcePath, err := optionalPathArg(args, "source_path")
	if err != nil {
		return nil, summary, err
	}
	sourceArchive, hasSourceArchive, err := optionalPathArg(args, "source_archive_path")
	if err != nil {
		return nil, summary, err
	}
	sources := 0
	for _, present := range []bool{hasContent, hasArchive, hasSourcePath, hasSourceArchive} {
		if present {
			sources++
		}
	}
	if sources != 1 {
		return nil, summary, notSent("invalid_argument", "provide exactly one of content_base64 (a file), archive_base64 (a zip archive for a folder), source_path (a local file on the PC), or source_archive_path (a local zip archive on the PC)")
	}
	isArchive := hasArchive || hasSourceArchive
	var data []byte
	if hasSourcePath || hasSourceArchive {
		src := sourcePath
		if hasSourceArchive {
			src = sourceArchive
		}
		if pathsEqual(src, dst) {
			return nil, summary, notSent("invalid_path", "source and destination are the same path")
		}
		data, err = readTransferFile(src, isArchive)
		if err != nil {
			return nil, summary, err
		}
	} else {
		field := "content_base64"
		raw := contentRaw
		if hasArchive {
			field = "archive_base64"
			raw = archiveRaw
		}
		data, err = decodeTransferBase64(raw, field, !isArchive)
		if err != nil {
			return nil, summary, err
		}
	}
	overwrite := argBool(args, "overwrite")
	createParents := true
	if _, present := args["create_parents"]; present {
		createParents = argBool(args, "create_parents")
	}

	if !isArchive {
		if info, statErr := os.Lstat(dst); statErr == nil {
			if !overwrite {
				return nil, summary, destinationExists(dst)
			}
			if info.IsDir() {
				return nil, summary, typeMismatch(dst, "cannot replace a directory with an uploaded file")
			}
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			return nil, summary, classifyFileError(statErr, outcomeNotSent, "checking destination", dst)
		}
		if _, err := prepareDestinationParent(dst, createParents); err != nil {
			return nil, summary, err
		}
		if err := ctx.Err(); err != nil {
			return nil, summary, classifyFileError(err, outcomeNotSent, "uploading", dst)
		}
		n, err := writeStreamAtomic(dst, bytes.NewReader(data), 0o644, -1)
		if err != nil {
			return nil, summary, classifyFileError(err, outcomeUnknown, "uploading", dst)
		}
		res, err := marshalMap(map[string]any{
			"outcome":          outcomeSent,
			"operation":        "upload",
			"kind":             "file",
			"destination_path": dst,
			"bytes":            n,
			"sha256":           sha256Hex(data),
		})
		return res, summary, err
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, summary, notSent("archive_invalid", "archive_base64 is not a valid zip archive: %v", err)
	}
	entries, st, err := planZipExtraction(zr, dst, overwrite, maxTransferBytes, stateRoot)
	if err != nil {
		return nil, summary, err
	}
	if _, err := prepareDestinationParent(dst, createParents); err != nil {
		return nil, summary, err
	}
	if err := extractZipEntries(ctx, entries, dst); err != nil {
		return nil, summary, classifyFileError(err, outcomeUnknown, "extracting uploaded folder", dst)
	}
	res, err := marshalMap(withStats(map[string]any{
		"outcome":          outcomeSent,
		"operation":        "upload",
		"kind":             "directory",
		"destination_path": dst,
		"compressed_bytes": len(data),
		"sha256":           sha256Hex(data),
	}, st))
	return res, summary, err
}

// writeDownloadToPath atomically writes downloaded bytes to a path on the
// PC instead of returning them inline, so a transfer does not have to
// round-trip through the MCP channel as base64.
func writeDownloadToPath(dst, src string, data []byte, overwrite, createParents bool, stateRoot string) error {
	if pathsEqual(src, dst) {
		return notSent("invalid_path", "destination_path is the same as the source path")
	}
	if stateProtectedPath(dst, stateRoot) {
		return selfPreservationError(stateRoot)
	}
	if info, statErr := os.Lstat(dst); statErr == nil {
		if !overwrite {
			return destinationExists(dst)
		}
		if info.IsDir() {
			return typeMismatch(dst, "cannot replace a directory with a downloaded file")
		}
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return classifyFileError(statErr, outcomeNotSent, "checking destination", dst)
	}
	if _, err := prepareDestinationParent(dst, createParents); err != nil {
		return err
	}
	if _, err := writeStreamAtomic(dst, bytes.NewReader(data), 0o644, int64(len(data))); err != nil {
		return classifyFileError(err, outcomeUnknown, "writing destination", dst)
	}
	return nil
}

func backendFileDownload(ctx context.Context, args map[string]any, stateRoot string) (json.RawMessage, error) {
	path, err := requiredPath(args, "path")
	if err != nil {
		return nil, err
	}
	limit, err := transferMaxBytes(args)
	if err != nil {
		return nil, err
	}
	dst, hasDst, err := optionalPathArg(args, "destination_path")
	if err != nil {
		return nil, err
	}
	overwrite := argBool(args, "overwrite")
	createParents := true
	if _, present := args["create_parents"]; present {
		createParents = argBool(args, "create_parents")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, classifyFileError(err, outcomeUnknown, "reading", path)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, notSent("unsupported_file_type", "%q is a symbolic link or reparse point; downloading links is not supported", path)
	}
	if info.Mode().IsRegular() {
		if info.Size() > limit {
			return nil, notSent("file_too_large", "%q is %d bytes, over the %d byte transfer limit; raise max_bytes up to %d if needed", path, info.Size(), limit, maxTransferBytes)
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, classifyFileError(err, outcomeUnknown, "reading", path)
		}
		data, readErr := io.ReadAll(io.LimitReader(f, limit+1))
		closeErr := f.Close()
		if readErr != nil {
			return nil, classifyFileError(readErr, outcomeUnknown, "reading", path)
		}
		if closeErr != nil {
			return nil, classifyFileError(closeErr, outcomeUnknown, "reading", path)
		}
		if int64(len(data)) > limit {
			return nil, notSent("file_too_large", "%q grew beyond the %d byte transfer limit while being read", path, limit)
		}
		result := map[string]any{
			"outcome":     outcomeSent,
			"operation":   "download",
			"kind":        "file",
			"path":        path,
			"file_name":   filepath.Base(path),
			"size":        len(data),
			"modified_ms": info.ModTime().UnixMilli(),
			"sha256":      sha256Hex(data),
		}
		if hasDst {
			if err := writeDownloadToPath(dst, path, data, overwrite, createParents, stateRoot); err != nil {
				return nil, err
			}
			result["destination_path"] = dst
		} else {
			result["encoding"] = "base64"
			result["content_base64"] = base64.StdEncoding.EncodeToString(data)
		}
		return marshalMap(result)
	}
	if !info.IsDir() {
		return nil, notSent("unsupported_file_type", "%q is not a regular file or directory", path)
	}
	archive, st, err := zipDirectory(ctx, path, limit)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(path)
	if name == "." || name == string(os.PathSeparator) || name == "" {
		name = "folder"
	}
	result := withStats(map[string]any{
		"outcome":          outcomeSent,
		"operation":        "download",
		"kind":             "directory",
		"path":             path,
		"archive_name":     name + ".zip",
		"compressed_bytes": len(archive),
		"sha256":           sha256Hex(archive),
	}, st)
	if hasDst {
		if err := writeDownloadToPath(dst, path, archive, overwrite, createParents, stateRoot); err != nil {
			return nil, err
		}
		result["destination_path"] = dst
	} else {
		result["encoding"] = "zip+base64"
		result["archive_base64"] = base64.StdEncoding.EncodeToString(archive)
	}
	return marshalMap(result)
}

// unsafeZipComponent rejects names Windows cannot represent or resolves to a
// device/alternate stream, so a hostile archive cannot use extraction to
// escape ordinary file semantics even when the server is tested on Unix.
func unsafeZipComponent(part string) error {
	for _, r := range part {
		if r < 0x20 || strings.ContainsRune(`<>:"|?*`, r) {
			return fmt.Errorf("member component %q is not a valid Windows file name", part)
		}
	}
	trimmed := strings.TrimRight(part, " .")
	if trimmed == "" {
		return fmt.Errorf("member component %q is not a valid Windows file name", part)
	}
	if trimmed != part {
		return fmt.Errorf("member component %q ends in a space or dot, which Windows cannot represent safely", part)
	}
	base := trimmed
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.ToUpper(base)
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return fmt.Errorf("member component %q is a reserved Windows device name", part)
	}
	for _, prefix := range []string{"COM", "LPT"} {
		if len(base) == len(prefix)+1 && strings.HasPrefix(base, prefix) && base[len(base)-1] >= '1' && base[len(base)-1] <= '9' {
			return fmt.Errorf("member component %q is a reserved Windows device name", part)
		}
	}
	return nil
}

// safeZipRel validates one zip member name as a relative path. Both slash
// forms are treated as separators, because a backslash is a separator on
// Windows even when the archive itself did not follow the zip convention.
func safeZipRel(name string) (string, error) {
	if strings.ContainsRune(name, 0) {
		return "", errors.New("member name contains a NUL byte")
	}
	name = strings.ReplaceAll(name, `\`, `/`)
	if strings.HasPrefix(name, "/") {
		return "", errors.New("member name is absolute")
	}
	if len(name) >= 2 && ((name[0] >= 'a' && name[0] <= 'z') || (name[0] >= 'A' && name[0] <= 'Z')) && name[1] == ':' {
		return "", errors.New("member name contains a drive letter")
	}
	var parts []string
	for _, part := range strings.Split(name, "/") {
		switch part {
		case "", ".":
			continue
		case "..":
			return "", errors.New("member name escapes the extraction folder")
		default:
			if err := unsafeZipComponent(part); err != nil {
				return "", err
			}
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return "", errors.New("member name is empty")
	}
	return filepath.Join(parts...), nil
}

type zipPlanEntry struct {
	file   *zip.File
	rel    string
	target string
	dir    bool
	size   int64
	mode   fs.FileMode
}

func zipRelKey(rel string) string {
	return strings.ToLower(filepath.Clean(rel))
}

func planZipExtraction(zr *zip.Reader, dst string, overwrite bool, maxBytes int64, stateRoot string) ([]zipPlanEntry, fileStats, error) {
	var st fileStats
	rootInfo, rootErr := os.Lstat(dst)
	rootExists := rootErr == nil
	if rootErr == nil {
		if !rootInfo.IsDir() {
			return nil, st, typeMismatch(dst, "uploaded folder destination is not a directory")
		}
		if !overwrite {
			return nil, st, destinationExists(dst)
		}
	} else if !errors.Is(rootErr, fs.ErrNotExist) {
		return nil, st, classifyFileError(rootErr, outcomeNotSent, "checking destination", dst)
	}
	if len(zr.File) > maxArchiveEntries {
		return nil, st, notSent("archive_invalid", "zip archive has %d entries; the limit is %d", len(zr.File), maxArchiveEntries)
	}

	entries := make([]zipPlanEntry, 0, len(zr.File))
	kinds := make(map[string]bool, len(zr.File))
	for _, zf := range zr.File {
		rel, relErr := safeZipRel(zf.Name)
		if relErr != nil {
			return nil, st, notSent("archive_invalid", "unsafe zip member %q: %v", zf.Name, relErr)
		}
		mode := zf.Mode()
		isDir := zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/")
		if mode&os.ModeSymlink != 0 {
			return nil, st, notSent("unsupported_file_type", "zip member %q is a symbolic link; links are not extracted", zf.Name)
		}
		if !isDir && !mode.IsRegular() {
			return nil, st, notSent("unsupported_file_type", "zip member %q is not a regular file or directory", zf.Name)
		}
		key := zipRelKey(rel)
		if priorDir, exists := kinds[key]; exists {
			if priorDir == isDir {
				return nil, st, notSent("archive_invalid", "zip archive contains duplicate member %q", rel)
			}
			return nil, st, notSent("archive_invalid", "zip archive uses %q as both a file and a directory", rel)
		}
		for parent := filepath.Dir(rel); parent != "." && parent != "" && parent != rel; parent = filepath.Dir(parent) {
			if parentIsDir, exists := kinds[zipRelKey(parent)]; exists && !parentIsDir {
				return nil, st, notSent("archive_invalid", "zip member %q is inside file %q", rel, parent)
			}
		}
		kinds[key] = isDir

		size := int64(zf.UncompressedSize64)
		if size < 0 {
			return nil, st, notSent("archive_invalid", "zip member %q has an invalid size", zf.Name)
		}
		if isDir {
			st.Directories++
		} else {
			st.Files++
			st.Bytes += size
		}
		if st.Bytes > maxBytes {
			return nil, st, notSent("file_too_large", "zip archive expands beyond the %d byte transfer cap", maxBytes)
		}
		target := filepath.Join(dst, rel)
		if stateProtectedPath(target, stateRoot) {
			return nil, st, selfPreservationError(stateRoot)
		}
		entries = append(entries, zipPlanEntry{
			file: zf, rel: rel, target: target, dir: isDir, size: size, mode: mode,
		})
	}

	// A sorted pass catches a file whose children appeared before the file
	// entry itself. In sort order any descendant sits immediately after the
	// file path plus a separator, so this stays linearithmic even at the
	// archive-entry cap.
	keys := make([]string, 0, len(kinds))
	for key := range kinds {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if kinds[key] {
			continue
		}
		prefix := key + string(os.PathSeparator)
		first := sort.SearchStrings(keys, prefix)
		if first < len(keys) && strings.HasPrefix(keys[first], prefix) {
			return nil, st, notSent("archive_invalid", "zip member %q is used as both a file and a directory", key)
		}
	}

	// Check type conflicts with the existing destination before extraction
	// writes anything.
	for _, entry := range entries {
		if !rootExists {
			continue
		}
		targetInfo, targetErr := os.Lstat(entry.target)
		if targetErr == nil {
			if entry.dir && !targetInfo.IsDir() {
				return nil, st, typeMismatch(entry.target, "archive directory conflicts with existing file")
			}
			if !entry.dir && targetInfo.IsDir() {
				return nil, st, typeMismatch(entry.target, "archive file conflicts with existing directory")
			}
			if !entry.dir {
				st.OverwrittenFile++
			}
		} else if !errors.Is(targetErr, fs.ErrNotExist) {
			return nil, st, classifyFileError(targetErr, outcomeNotSent, "checking destination", entry.target)
		}
		for parent := filepath.Dir(entry.target); parent != filepath.Dir(parent) && pathWithin(parent, dst) && !pathsEqual(parent, dst); parent = filepath.Dir(parent) {
			parentInfo, parentErr := os.Lstat(parent)
			if parentErr == nil && !parentInfo.IsDir() {
				return nil, st, typeMismatch(parent, "destination parent is not a directory")
			}
			if parentErr != nil && !errors.Is(parentErr, fs.ErrNotExist) {
				return nil, st, classifyFileError(parentErr, outcomeNotSent, "checking destination parent", parent)
			}
		}
	}
	return entries, st, nil
}

func extractZipEntries(ctx context.Context, entries []zipPlanEntry, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.dir {
			perm := entry.mode.Perm()
			if perm == 0 {
				perm = 0o755
			}
			if err := os.MkdirAll(entry.target, perm); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(entry.target), 0o755); err != nil {
			return err
		}
		rc, err := entry.file.Open()
		if err != nil {
			return err
		}
		_, writeErr := writeStreamAtomic(entry.target, io.LimitReader(rc, entry.size+1), entry.mode, entry.size)
		closeErr := rc.Close()
		if writeErr != nil {
			return fmt.Errorf("zip member %q: %w", entry.rel, writeErr)
		}
		if closeErr != nil {
			return closeErr
		}
		if mod := entry.file.FileInfo().ModTime(); !mod.IsZero() {
			_ = os.Chtimes(entry.target, time.Now(), mod)
		}
	}
	return nil
}

func zipDirectory(ctx context.Context, root string, maxBytes int64) ([]byte, fileStats, error) {
	var st fileStats
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entries := 0

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == root {
			return nil
		}
		entries++
		if entries > maxArchiveEntries {
			return fmt.Errorf("folder has more than %d entries: %w", maxArchiveEntries, errTransferTooLarge)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return fmt.Errorf("%q is not a regular file or directory: %w", path, errUnsupportedEntry)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name = name
		header.Method = zip.Deflate
		if info.IsDir() {
			header.Name += "/"
			st.Directories++
			_, err := zw.CreateHeader(header)
			return err
		}
		st.Files++
		st.Bytes += info.Size()
		if st.Bytes > maxBytes {
			return fmt.Errorf("folder contents exceed the %d byte transfer limit: %w", maxBytes, errTransferTooLarge)
		}
		w, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(w, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	closeZipErr := zw.Close()
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, st, classifyFileError(err, outcomeUnknown, "downloading folder", root)
		}
		if errors.Is(err, errUnsupportedEntry) {
			return nil, st, notSent("unsupported_file_type", "%v", err)
		}
		if errors.Is(err, errTransferTooLarge) {
			return nil, st, notSent("file_too_large", "%v", err)
		}
		return nil, st, classifyFileError(err, outcomeUnknown, "downloading folder", root)
	}
	if closeZipErr != nil {
		return nil, st, classifyFileError(closeZipErr, outcomeUnknown, "downloading folder", root)
	}
	if int64(buf.Len()) > maxBytes {
		return nil, st, notSent("file_too_large", "zip archive is %d bytes, over the %d byte transfer limit", buf.Len(), maxBytes)
	}
	return buf.Bytes(), st, nil
}

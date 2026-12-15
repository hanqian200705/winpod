package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func callFileTool(t *testing.T, app *App, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	ctx := withCaller(context.Background(), rpcCaller{ClientID: "file-test", ClientName: "File Test", Scope: scopeFull})
	text, isError := callTool(t, app, ctx, name, args)
	return decode(t, text), isError
}

func requireFileError(t *testing.T, out map[string]any, isError bool, code string) {
	t.Helper()
	if !isError || out["error_code"] != code {
		t.Fatalf("tool error = isError:%v %v, want error_code %q", isError, out, code)
	}
}

func writeFileForTest(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFileForTest(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func zipForTest(t *testing.T, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i, name := range names {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(name, "/") {
			if _, err := w.Write([]byte("data" + string(rune('a'+i)))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipNames(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			out[f.Name] = "<dir>"
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name] = string(b)
	}
	return out
}

func TestFileListShapeAndLimit(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	writeFileForTest(t, filepath.Join(root, "a.txt"), "a")
	writeFileForTest(t, filepath.Join(root, "b.txt"), "bb")
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, isError := callFileTool(t, app, "pc_file_list", map[string]any{"path": root})
	if isError {
		t.Fatalf("pc_file_list failed: %v", out)
	}
	if out["count"] != 3.0 || out["returned"] != 3.0 || out["truncated"] != false {
		t.Fatalf("bad list counts: %v", out)
	}
	seen := map[string]string{}
	for _, item := range out["entries"].([]any) {
		m := item.(map[string]any)
		seen[m["name"].(string)] = m["type"].(string)
	}
	if seen["a.txt"] != "file" || seen["b.txt"] != "file" || seen["sub"] != "directory" {
		t.Fatalf("bad entry types: %v", seen)
	}

	out, isError = callFileTool(t, app, "pc_file_list", map[string]any{"path": root, "max_entries": 1.0})
	if isError || out["returned"] != 1.0 || out["truncated"] != true {
		t.Fatalf("max_entries did not truncate: isError=%v %v", isError, out)
	}
	out, isError = callFileTool(t, app, "pc_file_list", map[string]any{"path": filepath.Join(root, "a.txt")})
	requireFileError(t, out, isError, "not_directory")
}

func TestFileCopyFileAndFolder(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	src := filepath.Join(root, "source.txt")
	dst := filepath.Join(root, "copied.txt")
	writeFileForTest(t, src, "copy me")

	out, isError := callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": src, "destination_path": dst,
	})
	if isError || out["outcome"] != outcomeSent || out["bytes"] != 7.0 {
		t.Fatalf("file copy failed: isError=%v %v", isError, out)
	}
	if got := readFileForTest(t, dst); got != "copy me" {
		t.Fatalf("copied content = %q", got)
	}

	out, isError = callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": src, "destination_path": dst,
	})
	requireFileError(t, out, isError, "destination_exists")
	if out["outcome"] != outcomeNotSent {
		t.Fatalf("copy conflict outcome = %v, want not_sent", out["outcome"])
	}
	if hint, _ := out["hint"].(string); !strings.Contains(hint, "overwrite:true") {
		t.Fatalf("copy conflict is missing an overwrite hint: %v", out)
	}

	out, isError = callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": src, "destination_path": dst, "overwrite": true,
	})
	if isError || out["overwritten_files"] != 1.0 {
		t.Fatalf("overwrite copy failed: isError=%v %v", isError, out)
	}

	folderSrc := filepath.Join(root, "folder-src")
	folderDst := filepath.Join(root, "nested", "folder-dst")
	writeFileForTest(t, filepath.Join(folderSrc, "a.txt"), "aaa")
	writeFileForTest(t, filepath.Join(folderSrc, "sub", "b.txt"), "bbbb")
	out, isError = callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": folderSrc, "destination_path": folderDst, "create_parents": true,
	})
	if isError || out["files"] != 2.0 || out["directories"] != 2.0 || out["bytes"] != 7.0 {
		t.Fatalf("folder copy failed: isError=%v %v", isError, out)
	}
	if got := readFileForTest(t, filepath.Join(folderDst, "sub", "b.txt")); got != "bbbb" {
		t.Fatalf("nested copied content = %q", got)
	}

	writeFileForTest(t, filepath.Join(folderDst, "extra.txt"), "keep")
	writeFileForTest(t, filepath.Join(folderSrc, "a.txt"), "new")
	out, isError = callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": folderSrc, "destination_path": folderDst, "overwrite": true,
	})
	if isError {
		t.Fatalf("merge copy failed: %v", out)
	}
	if got := readFileForTest(t, filepath.Join(folderDst, "a.txt")); got != "new" {
		t.Fatalf("overwritten nested content = %q", got)
	}
	if got := readFileForTest(t, filepath.Join(folderDst, "extra.txt")); got != "keep" {
		t.Fatalf("merge deleted extra destination file: %q", got)
	}

	out, isError = callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": folderSrc, "destination_path": filepath.Join(folderSrc, "inside"),
	})
	requireFileError(t, out, isError, "invalid_path")
}

func TestFileMoveAndRename(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	src := filepath.Join(root, "move.txt")
	dst := filepath.Join(root, "moved.txt")
	writeFileForTest(t, src, "move")

	out, isError := callFileTool(t, app, "pc_file_move", map[string]any{
		"source_path": src, "destination_path": dst,
	})
	if isError || out["outcome"] != outcomeSent {
		t.Fatalf("move failed: isError=%v %v", isError, out)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("source still exists after move: %v", err)
	}
	if got := readFileForTest(t, dst); got != "move" {
		t.Fatalf("moved content = %q", got)
	}

	writeFileForTest(t, src, "replacement")
	out, isError = callFileTool(t, app, "pc_file_move", map[string]any{
		"source_path": src, "destination_path": dst,
	})
	requireFileError(t, out, isError, "destination_exists")
	out, isError = callFileTool(t, app, "pc_file_move", map[string]any{
		"source_path": src, "destination_path": dst, "overwrite": true,
	})
	if isError || out["overwritten_files"] != 1.0 {
		t.Fatalf("overwrite move failed: isError=%v %v", isError, out)
	}
	if got := readFileForTest(t, dst); got != "replacement" {
		t.Fatalf("overwritten move content = %q", got)
	}

	out, isError = callFileTool(t, app, "pc_file_rename", map[string]any{
		"path": dst, "new_name": "renamed.txt",
	})
	if isError || out["destination_path"] != filepath.Join(root, "renamed.txt") {
		t.Fatalf("rename failed: isError=%v %v", isError, out)
	}
	if got := readFileForTest(t, filepath.Join(root, "renamed.txt")); got != "replacement" {
		t.Fatalf("renamed content = %q", got)
	}
	out, isError = callFileTool(t, app, "pc_file_rename", map[string]any{
		"path": filepath.Join(root, "renamed.txt"), "new_name": `bad\name`,
	})
	requireFileError(t, out, isError, "invalid_argument")

	folderSrc := filepath.Join(root, "folder-move")
	folderDst := filepath.Join(root, "folder-existing")
	writeFileForTest(t, filepath.Join(folderSrc, "x.txt"), "x")
	if err := os.Mkdir(folderDst, 0o755); err != nil {
		t.Fatal(err)
	}
	out, isError = callFileTool(t, app, "pc_file_move", map[string]any{
		"source_path": folderSrc, "destination_path": folderDst, "overwrite": true,
	})
	requireFileError(t, out, isError, "destination_exists")
	if _, err := os.Stat(filepath.Join(folderSrc, "x.txt")); err != nil {
		t.Fatalf("folder source changed after rejected move: %v", err)
	}
}

func TestFileDeleteSafeguardsAndRecursiveDelete(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	file := filepath.Join(root, "delete.txt")
	writeFileForTest(t, file, "delete")

	out, isError := callFileTool(t, app, "pc_file_delete", map[string]any{"path": file})
	requireFileError(t, out, isError, "delete_confirmation_required")
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("file removed without confirm: %v", err)
	}
	out, isError = callFileTool(t, app, "pc_file_delete", map[string]any{"path": file, "confirm": true})
	if isError || out["entries"] != 1.0 {
		t.Fatalf("file delete failed: isError=%v %v", isError, out)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("file still exists after delete: %v", err)
	}

	folder := filepath.Join(root, "tree")
	writeFileForTest(t, filepath.Join(folder, "sub", "x.txt"), "x")
	out, isError = callFileTool(t, app, "pc_file_delete", map[string]any{"path": folder, "confirm": true})
	requireFileError(t, out, isError, "directory_not_empty")
	out, isError = callFileTool(t, app, "pc_file_delete", map[string]any{"path": folder, "confirm": true, "recursive": true})
	if isError || out["entries"] != 3.0 {
		t.Fatalf("recursive delete failed: isError=%v %v", isError, out)
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatalf("folder still exists after recursive delete: %v", err)
	}

	// The protected-root probe must itself be an absolute path on every
	// platform: bare "\" is drive-relative on Windows and would be
	// rejected as invalid_path before the dangerous-path classification
	// this test exercises. Deriving the volume root keeps the invariant
	// identical everywhere: a filesystem root is never deleted.
	rootPath := string(filepath.Separator)
	if runtime.GOOS == "windows" {
		drive := os.Getenv("SystemDrive")
		if drive == "" {
			drive = `C:`
		}
		rootPath = drive + `\`
	}
	out, isError = callFileTool(t, app, "pc_file_delete", map[string]any{
		"path": rootPath, "confirm": true, "recursive": true,
	})
	requireFileError(t, out, isError, "dangerous_path")
}

func TestFileUploadAndDownloadFile(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	data := []byte{'h', 'e', 'l', 'l', 'o', 0, 1, 2}
	dst := filepath.Join(root, "new", "upload.bin")

	out, isError := callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": dst,
		"content_base64":   base64.StdEncoding.EncodeToString(data),
	})
	if isError || out["kind"] != "file" || out["bytes"] != float64(len(data)) {
		t.Fatalf("upload failed: isError=%v %v", isError, out)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("uploaded bytes = %v err=%v", got, err)
	}

	out, isError = callFileTool(t, app, "pc_file_download", map[string]any{"path": dst})
	if isError || out["kind"] != "file" || out["size"] != float64(len(data)) {
		t.Fatalf("download failed: isError=%v %v", isError, out)
	}
	downloaded, err := base64.StdEncoding.DecodeString(out["content_base64"].(string))
	if err != nil || !bytes.Equal(downloaded, data) {
		t.Fatalf("downloaded bytes mismatch: %v err=%v", downloaded, err)
	}

	out, isError = callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": dst,
		"content_base64":   base64.StdEncoding.EncodeToString([]byte("new")),
	})
	requireFileError(t, out, isError, "destination_exists")
	out, isError = callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": dst,
		"content_base64":   base64.StdEncoding.EncodeToString([]byte("new")),
		"overwrite":        true,
	})
	if isError {
		t.Fatalf("overwrite upload failed: %v", out)
	}
	if got := readFileForTest(t, dst); got != "new" {
		t.Fatalf("overwritten upload content = %q", got)
	}

	emptyDst := filepath.Join(root, "empty.bin")
	out, isError = callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": emptyDst,
		"content_base64":   "",
	})
	if isError || out["bytes"] != 0.0 {
		t.Fatalf("zero-byte upload failed: isError=%v %v", isError, out)
	}
	if info, err := os.Stat(emptyDst); err != nil || info.Size() != 0 {
		t.Fatalf("zero-byte upload stat: info=%v err=%v", info, err)
	}

	out, isError = callFileTool(t, app, "pc_file_download", map[string]any{"path": dst, "max_bytes": 2.0})
	requireFileError(t, out, isError, "file_too_large")
	out, isError = callFileTool(t, app, "pc_file_upload", map[string]any{"destination_path": dst})
	requireFileError(t, out, isError, "invalid_argument")
}

func TestFolderDownloadAndUploadRoundTrip(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	src := filepath.Join(root, "folder")
	writeFileForTest(t, filepath.Join(src, "a.txt"), "alpha")
	writeFileForTest(t, filepath.Join(src, "sub", "b.txt"), "bravo")
	if err := os.Mkdir(filepath.Join(src, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, isError := callFileTool(t, app, "pc_file_download", map[string]any{"path": src, "max_bytes": float64(maxTransferBytes)})
	if isError || out["kind"] != "directory" || out["files"] != 2.0 {
		t.Fatalf("folder download failed: isError=%v %v", isError, out)
	}
	archive, err := base64.StdEncoding.DecodeString(out["archive_base64"].(string))
	if err != nil {
		t.Fatal(err)
	}
	names := zipNames(t, archive)
	if names["a.txt"] != "alpha" || names["sub/b.txt"] != "bravo" || names["sub/"] != "<dir>" || names["empty/"] != "<dir>" {
		t.Fatalf("zip archive contents wrong: %v", names)
	}

	dst := filepath.Join(root, "restored")
	out, isError = callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": dst,
		"archive_base64":   out["archive_base64"],
	})
	if isError || out["kind"] != "directory" || out["files"] != 2.0 {
		t.Fatalf("folder upload failed: isError=%v %v", isError, out)
	}
	if got := readFileForTest(t, filepath.Join(dst, "a.txt")); got != "alpha" {
		t.Fatalf("restored a.txt = %q", got)
	}
	if got := readFileForTest(t, filepath.Join(dst, "sub", "b.txt")); got != "bravo" {
		t.Fatalf("restored sub/b.txt = %q", got)
	}
	if info, err := os.Stat(filepath.Join(dst, "empty")); err != nil || !info.IsDir() {
		t.Fatalf("restored empty directory missing: %v", err)
	}

	out, isError = callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": dst,
		"archive_base64":   base64.StdEncoding.EncodeToString(archive),
	})
	requireFileError(t, out, isError, "destination_exists")
}

func TestUploadRejectsUnsafeOrConflictingZip(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	for _, name := range []string{"../evil.txt", "/absolute.txt", `C:\evil.txt`, `sub\..\..\evil.txt`, "NUL", "file:stream.txt", "bad name."} {
		archive := zipForTest(t, name)
		out, isError := callFileTool(t, app, "pc_file_upload", map[string]any{
			"destination_path": filepath.Join(root, "extract"),
			"archive_base64":   base64.StdEncoding.EncodeToString(archive),
		})
		requireFileError(t, out, isError, "archive_invalid")
		if _, err := os.Stat(filepath.Join(root, "evil.txt")); !os.IsNotExist(err) {
			t.Fatalf("unsafe zip member %q wrote outside destination", name)
		}
	}

	// A file-as-parent conflict must be caught in either entry order, before
	// extraction starts.
	for _, entries := range [][]string{{"a", "a/b"}, {"a/b", "a"}} {
		archive := zipForTest(t, entries...)
		out, isError := callFileTool(t, app, "pc_file_upload", map[string]any{
			"destination_path": filepath.Join(root, "conflict"),
			"archive_base64":   base64.StdEncoding.EncodeToString(archive),
		})
		requireFileError(t, out, isError, "archive_invalid")
		if _, err := os.Stat(filepath.Join(root, "conflict")); !os.IsNotExist(err) {
			t.Fatalf("conflicting archive %v partially extracted", entries)
		}
	}
}

func TestMoveFailureAfterCreatedParentReportsUnknown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory permissions do not model Windows ACLs")
	}
	app := newApp(t.TempDir())
	root := t.TempDir()
	srcDir := filepath.Join(root, "src-parent")
	if err := os.Mkdir(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(srcDir, "move.txt")
	writeFileForTest(t, src, "move")
	if err := os.Chmod(srcDir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(srcDir, 0o755) }()
	if probe, err := os.CreateTemp(srcDir, ".probe"); err == nil {
		_ = probe.Close()
		_ = os.Remove(probe.Name())
		t.Skip("test process can write despite the read-only directory mode")
	}

	dst := filepath.Join(root, "new-parent", "move.txt")
	out, isError := callFileTool(t, app, "pc_file_move", map[string]any{
		"source_path":      src,
		"destination_path": dst,
		"create_parents":   true,
	})
	requireFileError(t, out, isError, "permission_denied")
	if out["outcome"] != outcomeUnknown {
		t.Fatalf("failed move after parent creation outcome = %v, want unknown", out["outcome"])
	}
	if info, err := os.Stat(filepath.Dir(dst)); err != nil || !info.IsDir() {
		t.Fatalf("test setup expected created destination parent: info=%v err=%v", info, err)
	}
	if got := readFileForTest(t, src); got != "move" {
		t.Fatalf("source changed after failed move: %q", got)
	}
}

func TestWriteStreamAtomicRejectsSizeMismatchBeforeRename(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "file.txt")
	writeFileForTest(t, dst, "old")
	_, err := writeStreamAtomic(dst, strings.NewReader("new"), 0o644, 4)
	if !errors.Is(err, errUnexpectedSize) {
		t.Fatalf("size mismatch error = %v, want errUnexpectedSize", err)
	}
	if got := readFileForTest(t, dst); got != "old" {
		t.Fatalf("mismatched write replaced destination with %q", got)
	}
}

func TestDeleteProtectedSystemTreesIncludeChildren(t *testing.T) {
	root := t.TempDir()
	systemRoot := filepath.Join(root, "Windows")
	programFiles := filepath.Join(root, "Program Files")
	t.Setenv("SystemRoot", systemRoot)
	t.Setenv("ProgramFiles", programFiles)
	for _, path := range []string{
		systemRoot,
		filepath.Join(systemRoot, "System32"),
		programFiles,
		filepath.Join(programFiles, "Example", "app.exe"),
	} {
		if !deleteProtectedPath(path) {
			t.Errorf("deleteProtectedPath(%q) = false, want protected", path)
		}
	}
	home, err := os.UserHomeDir()
	if err == nil && filepath.IsAbs(home) && filepath.Join(home, "x") != home {
		if deleteProtectedPath(filepath.Join(home, "ordinary-user-file.txt")) {
			t.Error("ordinary files inside home must remain deletable")
		}
	}
}

func TestFileRejectsRelativeAndSymlinkCopies(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	src := filepath.Join(root, "real.txt")
	writeFileForTest(t, src, "real")

	out, isError := callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": "relative.txt", "destination_path": filepath.Join(root, "x"),
	})
	requireFileError(t, out, isError, "invalid_path")

	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(src, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	out, isError = callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": link, "destination_path": filepath.Join(root, "copy.txt"),
	})
	requireFileError(t, out, isError, "unsupported_file_type")
	out, isError = callFileTool(t, app, "pc_file_download", map[string]any{"path": link})
	requireFileError(t, out, isError, "unsupported_file_type")

	// Recursion detection follows a symlinked destination prefix instead of
	// trusting only the lexical path.
	folder := filepath.Join(root, "folder")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	folderLink := filepath.Join(root, "folder-link")
	if err := os.Symlink(folder, folderLink); err != nil {
		t.Fatal(err)
	}
	out, isError = callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": folder, "destination_path": filepath.Join(folderLink, "inside"),
	})
	requireFileError(t, out, isError, "invalid_path")

	// Rename/move of the link itself is safe on one filesystem because no
	// recursive copy is needed; only the cross-device fallback rejects links.
	moved := filepath.Join(root, "link-moved.txt")
	out, isError = callFileTool(t, app, "pc_file_move", map[string]any{
		"source_path": link, "destination_path": moved,
	})
	if isError {
		t.Fatalf("same-volume symlink move failed: %v", out)
	}
	if info, err := os.Lstat(moved); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("moved symlink missing or no longer a symlink: %v", err)
	}
}

// WinPod's own state directory holds the pairing and token state. Mutating
// file operations must refuse to touch it, whatever shape the operation has.
func TestFileToolsProtectWinpodState(t *testing.T) {
	stateDir := t.TempDir()
	app := newApp(stateDir)
	outside := t.TempDir()
	writeFileForTest(t, filepath.Join(outside, "innocent.txt"), "data")

	stateFile := filepath.Join(stateDir, "mcp-state.json")
	anyInside := filepath.Join(stateDir, "anything.txt")

	out, isErr := callFileTool(t, app, "pc_file_delete", map[string]any{"path": stateFile, "confirm": true})
	requireFileError(t, out, isErr, "self_preservation")

	out, isErr = callFileTool(t, app, "pc_file_delete", map[string]any{"path": anyInside, "confirm": true, "recursive": true})
	requireFileError(t, out, isErr, "self_preservation")

	out, isErr = callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": anyInside, "content_base64": base64.StdEncoding.EncodeToString([]byte("x")),
	})
	requireFileError(t, out, isErr, "self_preservation")

	out, isErr = callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": filepath.Join(outside, "innocent.txt"), "destination_path": anyInside,
	})
	requireFileError(t, out, isErr, "self_preservation")

	out, isErr = callFileTool(t, app, "pc_file_move", map[string]any{
		"source_path": filepath.Join(outside, "innocent.txt"), "destination_path": anyInside,
	})
	requireFileError(t, out, isErr, "self_preservation")

	out, isErr = callFileTool(t, app, "pc_file_move", map[string]any{
		"source_path": stateFile, "destination_path": filepath.Join(outside, "stolen.json"),
	})
	requireFileError(t, out, isErr, "self_preservation")

	out, isErr = callFileTool(t, app, "pc_file_rename", map[string]any{"path": stateFile, "new_name": "renamed.json"})
	requireFileError(t, out, isErr, "self_preservation")

	// Reading and listing are not restricted: the control scope can read the
	// filesystem regardless, and locking operators out of their own logs
	// would help nobody.
	if _, isErr = callFileTool(t, app, "pc_file_list", map[string]any{"path": stateDir}); isErr {
		t.Errorf("listing the state directory should be allowed")
	}

	// Operations outside the state directory still work.
	out, isErr = callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": filepath.Join(outside, "innocent.txt"), "destination_path": filepath.Join(outside, "copy.txt"),
	})
	if isErr {
		t.Errorf("copy outside the state directory failed: %v", out)
	}
}

func TestFileUploadFromLocalSourcePath(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	src := filepath.Join(root, "staged.bin")
	writeFileForTest(t, src, "staged-content")
	dst := filepath.Join(root, "out", "upload.bin")

	out, isError := callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": dst,
		"source_path":      src,
	})
	if isError || out["kind"] != "file" || out["bytes"] != float64(len("staged-content")) {
		t.Fatalf("source_path upload failed: isError=%v %v", isError, out)
	}
	if got := readFileForTest(t, dst); got != "staged-content" {
		t.Fatalf("uploaded content = %q", got)
	}
	// The source is read, not moved.
	if got := readFileForTest(t, src); got != "staged-content" {
		t.Fatalf("source file changed: %q", got)
	}

	// Exactly-one-of validation covers the local sources too.
	out, isError = callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": dst,
		"source_path":      src,
		"content_base64":   base64.StdEncoding.EncodeToString([]byte("x")),
	})
	requireFileError(t, out, isError, "invalid_argument")
	out, isError = callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": dst,
		"source_path":      src,
		"overwrite":        true,
	})
	if isError {
		t.Fatalf("overwrite source_path upload failed: %v", out)
	}

	// Same source and destination is rejected instead of rewriting in place.
	out, isError = callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": src,
		"source_path":      src,
		"overwrite":        true,
	})
	requireFileError(t, out, isError, "invalid_path")

	// A directory is not a valid single-file source.
	out, isError = callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path": filepath.Join(root, "dir-upload"),
		"source_path":      root,
	})
	requireFileError(t, out, isError, "unsupported_file_type")
}

func TestFileUploadFromLocalArchivePath(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	archiveSrc := filepath.Join(root, "staged.zip")
	if err := os.WriteFile(archiveSrc, zipForTest(t, "in/inner.txt"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, "extracted")

	out, isError := callFileTool(t, app, "pc_file_upload", map[string]any{
		"destination_path":    dst,
		"source_archive_path": archiveSrc,
	})
	if isError || out["kind"] != "directory" {
		t.Fatalf("source_archive_path upload failed: isError=%v %v", isError, out)
	}
	if got := readFileForTest(t, filepath.Join(dst, "in", "inner.txt")); got != "dataa" {
		t.Fatalf("extracted content = %q", got)
	}
}

func TestFileDownloadToLocalPath(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	src := filepath.Join(root, "src.bin")
	writeFileForTest(t, src, "download-me")
	dst := filepath.Join(root, "landing", "dl.bin")

	out, isError := callFileTool(t, app, "pc_file_download", map[string]any{
		"path":             src,
		"destination_path": dst,
	})
	if isError || out["destination_path"] != dst {
		t.Fatalf("path download failed: isError=%v %v", isError, out)
	}
	if _, inline := out["content_base64"]; inline {
		t.Fatalf("path download must not return inline content: %v", out)
	}
	if got := readFileForTest(t, dst); got != "download-me" {
		t.Fatalf("downloaded content = %q", got)
	}
	if out["sha256"] == nil || out["size"] != float64(len("download-me")) {
		t.Fatalf("path download metadata missing: %v", out)
	}

	// Existing destination conflicts unless overwrite is set.
	out, isError = callFileTool(t, app, "pc_file_download", map[string]any{
		"path":             src,
		"destination_path": dst,
	})
	requireFileError(t, out, isError, "destination_exists")
	writeFileForTest(t, src, "replacement")
	out, isError = callFileTool(t, app, "pc_file_download", map[string]any{
		"path":             src,
		"destination_path": dst,
		"overwrite":        true,
	})
	if isError {
		t.Fatalf("overwrite path download failed: %v", out)
	}
	if got := readFileForTest(t, dst); got != "replacement" {
		t.Fatalf("overwritten download content = %q", got)
	}

	// Downloading a file onto itself is rejected.
	out, isError = callFileTool(t, app, "pc_file_download", map[string]any{
		"path":             src,
		"destination_path": src,
		"overwrite":        true,
	})
	requireFileError(t, out, isError, "invalid_path")
}

func TestFolderDownloadToLocalPath(t *testing.T) {
	app := newApp(t.TempDir())
	root := t.TempDir()
	writeFileForTest(t, filepath.Join(root, "folder", "a.txt"), "aaa")
	dst := filepath.Join(root, "archives", "folder.zip")

	out, isError := callFileTool(t, app, "pc_file_download", map[string]any{
		"path":             filepath.Join(root, "folder"),
		"destination_path": dst,
	})
	if isError || out["kind"] != "directory" || out["destination_path"] != dst {
		t.Fatalf("folder path download failed: isError=%v %v", isError, out)
	}
	if _, inline := out["archive_base64"]; inline {
		t.Fatalf("folder path download must not return inline content: %v", out)
	}
	archive, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	names := zipNames(t, archive)
	if names["a.txt"] != "aaa" {
		t.Fatalf("archive entries = %v", names)
	}
}

func TestFileDownloadToPathProtectsWinpodState(t *testing.T) {
	stateDir := t.TempDir()
	app := newApp(stateDir)
	outside := t.TempDir()
	src := filepath.Join(outside, "innocent.txt")
	writeFileForTest(t, src, "data")

	out, isErr := callFileTool(t, app, "pc_file_download", map[string]any{
		"path":             src,
		"destination_path": filepath.Join(stateDir, "injected.json"),
	})
	requireFileError(t, out, isErr, "self_preservation")

	// Inline downloads from outside the state directory are unaffected.
	out, isErr = callFileTool(t, app, "pc_file_download", map[string]any{"path": src})
	if isErr {
		t.Fatalf("inline download failed: %v", out)
	}
}

// Operations on an ANCESTOR of the state directory destroy or displace the
// state just as surely as operations inside it: a recursive delete of the
// parent reaches the state files, and moving the parent moves them out from
// under the running server.
func TestStateProtectionCoversAncestors(t *testing.T) {
	stateDir := t.TempDir()
	app := newApp(stateDir)
	parent := filepath.Dir(stateDir)
	outside := t.TempDir()

	out, isErr := callFileTool(t, app, "pc_file_delete", map[string]any{"path": parent, "confirm": true, "recursive": true})
	requireFileError(t, out, isErr, "self_preservation")

	out, isErr = callFileTool(t, app, "pc_file_move", map[string]any{
		"source_path": parent, "destination_path": filepath.Join(outside, "moved-away"),
	})
	requireFileError(t, out, isErr, "self_preservation")
}

// Copying or extracting INTO an ancestor of the state directory is fine in
// general, but the moment a tree member would land on a state file the
// operation must be refused before anything is written.
func TestStateProtectionCoversTreeMembers(t *testing.T) {
	stateDir := t.TempDir()
	app := newApp(stateDir)
	if err := os.WriteFile(filepath.Join(stateDir, "tokens.json"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(stateDir)

	// A copy tree containing a winpod-state-shaped subtree must be refused.
	src := t.TempDir()
	stateBase := filepath.Base(stateDir)
	if err := os.MkdirAll(filepath.Join(src, stateBase), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileForTest(t, filepath.Join(src, stateBase, "tokens.json"), "corrupted")
	// Copy the tree ONTO the state dir's parent with merge: the winpod-state
	// member lands exactly on the real state directory.
	copyRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(copyRoot, stateBase), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileForTest(t, filepath.Join(copyRoot, stateBase, "tokens.json"), "corrupted")
	out, isErr := callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": copyRoot, "destination_path": parent, "overwrite": true,
	})
	requireFileError(t, out, isErr, "self_preservation")

	// The state file must be untouched.
	data, err := os.ReadFile(filepath.Join(stateDir, "tokens.json"))
	if err != nil || string(data) != "secret" {
		t.Fatalf("state file was modified: %q %v", data, err)
	}

	// Copying an unrelated tree into the same parent still works.
	out, isErr = callFileTool(t, app, "pc_file_copy", map[string]any{
		"source_path": filepath.Join(src, stateBase), "destination_path": filepath.Join(parent, "unrelated-copy"),
	})
	if isErr {
		t.Errorf("copying an unrelated tree into the state parent failed: %v", out)
	}
}

package main

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"
)

type fakeClipboardOps struct {
	readData clipboardData
	readErr  error
	writeErr error
	written  string
	writeSeq uint32
	writes   int
}

func (f *fakeClipboardOps) Read() (clipboardData, error) {
	return f.readData, f.readErr
}

func (f *fakeClipboardOps) Write(text string) (uint32, error) {
	f.writes++
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	f.written = text
	return f.writeSeq, nil
}

func decodeRawMessage(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	return decode(t, string(raw))
}

func callClipboardGet(t *testing.T, ops clipboardOps, args map[string]any) (map[string]any, error) {
	t.Helper()
	res, err := backendClipboardGet(context.Background(), args, ops)
	if err != nil {
		return nil, err
	}
	return decodeRawMessage(t, res), nil
}

func TestClipboardGetTextAndMetadata(t *testing.T) {
	ops := &fakeClipboardOps{readData: clipboardData{
		HasText:  true,
		Text:     "héllo clipboard",
		Formats:  []string{"CF_UNICODETEXT", "CF_TEXT"},
		Sequence: 42,
	}}
	out, err := callClipboardGet(t, ops, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if out["has_text"] != true || out["text"] != "héllo clipboard" || out["sequence"] != 42.0 {
		t.Fatalf("unexpected result: %v", out)
	}
	if out["chars"] != 15.0 || out["bytes"] != 16.0 {
		t.Fatalf("chars/bytes = %v/%v, want 15/16", out["chars"], out["bytes"])
	}
	if out["truncated"] != false {
		t.Fatalf("truncated = %v", out["truncated"])
	}
	formats, _ := out["formats"].([]any)
	if len(formats) != 2 {
		t.Fatalf("formats = %v", out["formats"])
	}
	if out["sha256"] == nil {
		t.Fatal("sha256 missing")
	}
}

func TestClipboardGetTruncatesAtRuneBoundary(t *testing.T) {
	text := "ab" + strings.Repeat("🚀", 20) // 4 bytes per emoji
	ops := &fakeClipboardOps{readData: clipboardData{HasText: true, Text: text}}
	out, err := callClipboardGet(t, ops, map[string]any{"max_bytes": 7.0})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := out["text"].(string)
	if out["truncated"] != true {
		t.Fatalf("truncated = %v", out["truncated"])
	}
	if !utf8.ValidString(got) {
		t.Fatalf("truncated text is not valid UTF-8: %q", got)
	}
	// 2 bytes of "ab" plus one 4-byte emoji fit in 7; the next emoji would not.
	if got != "ab🚀" {
		t.Fatalf("truncated text = %q", got)
	}
	// Metadata still describes the full clipboard text.
	if out["bytes"] != float64(len(text)) {
		t.Fatalf("bytes = %v, want full length %d", out["bytes"], len(text))
	}
}

func TestClipboardGetMetadataOnlyAndNonText(t *testing.T) {
	ops := &fakeClipboardOps{readData: clipboardData{HasText: true, Text: "secret text"}}
	out, err := callClipboardGet(t, ops, map[string]any{"include_content": false})
	if err != nil {
		t.Fatal(err)
	}
	if _, has := out["text"]; has {
		t.Fatalf("include_content:false returned text: %v", out)
	}
	if out["chars"] != 11.0 || out["sha256"] == nil {
		t.Fatalf("metadata missing: %v", out)
	}

	ops.readData = clipboardData{HasText: false, Formats: []string{"CF_BITMAP", "CF_HDROP"}, Sequence: 7}
	out, err = callClipboardGet(t, ops, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if out["has_text"] != false {
		t.Fatalf("has_text = %v", out["has_text"])
	}
	if _, has := out["text"]; has {
		t.Fatalf("non-text clipboard returned text: %v", out)
	}
	if out["sequence"] != 7.0 {
		t.Fatalf("sequence = %v", out["sequence"])
	}
}

func TestClipboardGetValidatesMaxBytes(t *testing.T) {
	ops := &fakeClipboardOps{readData: clipboardData{HasText: true, Text: "x"}}
	for _, bad := range []float64{0, -5} {
		if _, err := callClipboardGet(t, ops, map[string]any{"max_bytes": bad}); err == nil {
			t.Fatalf("max_bytes %v accepted", bad)
		}
	}
	if _, err := callClipboardGet(t, ops, map[string]any{"max_bytes": float64(maxClipboardMaxBytes + 1)}); err == nil {
		t.Fatal("oversized max_bytes accepted")
	}
	if _, err := callClipboardGet(t, ops, map[string]any{"max_bytes": float64(maxClipboardMaxBytes)}); err != nil {
		t.Fatalf("exact cap rejected: %v", err)
	}
}

func TestClipboardSetValidationAndSuccess(t *testing.T) {
	ops := &fakeClipboardOps{writeSeq: 99}
	res, summary, err := backendClipboardSet(context.Background(), map[string]any{"text": "paste me"}, ops)
	if err != nil {
		t.Fatal(err)
	}
	out := decodeRawMessage(t, res)
	if out["outcome"] != outcomeSent || out["sequence"] != 99.0 {
		t.Fatalf("unexpected result: %v", out)
	}
	if ops.written != "paste me" {
		t.Fatalf("written = %q", ops.written)
	}
	if !strings.Contains(summary, "clipboard_set") {
		t.Fatalf("summary = %q", summary)
	}

	// Empty text is meaningful: it sets empty clipboard text.
	ops2 := &fakeClipboardOps{writeSeq: 100}
	if _, _, err := backendClipboardSet(context.Background(), map[string]any{"text": ""}, ops2); err != nil {
		t.Fatalf("empty text rejected: %v", err)
	}

	// Missing or non-string text is rejected before touching the clipboard.
	for _, args := range []map[string]any{
		{},
		{"text": 42.0},
	} {
		ops3 := &fakeClipboardOps{}
		_, _, err := backendClipboardSet(context.Background(), args, ops3)
		be, ok := err.(*backendError)
		if !ok || be.Code != "invalid_argument" || be.Outcome != outcomeNotSent {
			t.Fatalf("args %v: err = %v, want not_sent invalid_argument", args, err)
		}
		if ops3.writes != 0 {
			t.Fatalf("clipboard written despite invalid args")
		}
	}
}

func TestClipboardErrorPropagation(t *testing.T) {
	busy := notSent("clipboard_busy", "held by another application")
	ops := &fakeClipboardOps{readErr: busy}
	if _, err := callClipboardGet(t, ops, map[string]any{}); err != busy {
		t.Fatalf("read error = %v", err)
	}

	ops2 := &fakeClipboardOps{writeErr: busy}
	if _, _, err := backendClipboardSet(context.Background(), map[string]any{"text": "x"}, ops2); err != busy {
		t.Fatalf("write error = %v", err)
	}
}

func TestClipboardToolClassification(t *testing.T) {
	get, ok := toolActions["pc_clipboard_get"]
	if !ok || get.capability != scopeClipboard || get.mutating || get.screen != screenNone {
		t.Fatalf("pc_clipboard_get spec = %+v", get)
	}
	set, ok := toolActions["pc_clipboard_set"]
	if !ok || set.capability != scopeClipboard || !set.mutating || set.screen != screenControl {
		t.Fatalf("pc_clipboard_set spec = %+v", set)
	}
}

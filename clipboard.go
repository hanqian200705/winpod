package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// Clipboard text crosses the MCP channel as ordinary JSON, so the caps are
// about response size and memory rather than transport framing. The read cap
// is a hard bound on what the platform layer copies out of the clipboard at
// all: clipboard data is shared memory any application controls, and a
// pathological or buggy owner must not be able to exhaust the PC's memory.
const (
	defaultClipboardMaxBytes = 256 << 10 // returned text default, 256 KiB
	maxClipboardMaxBytes     = 4 << 20   // returned text hard cap, 4 MiB
	maxClipboardReadBytes    = 32 << 20  // platform read hard cap, 32 MiB UTF-16 bytes
	maxClipboardWriteBytes   = 4 << 20   // clipboard_set text hard cap, 4 MiB UTF-8
)

// clipboardData is what the platform backend read out of the clipboard in
// one open/close cycle.
type clipboardData struct {
	HasText bool
	Text    string // full Unicode text as read, already hard-capped by the platform
	// TextUnavailable reports a clipboard that advertises text but whose
	// owner failed to render it (delayed rendering). Text is empty then not
	// because the clipboard text is empty but because there is nothing to read.
	TextUnavailable bool
	// ReadCapped reports that the platform hit the hard read cap: Text,
	// and therefore the length and hash metadata, cover only a prefix.
	ReadCapped bool
	Formats    []string
	Sequence   uint32
}

// clipboardOps abstracts the platform clipboard so the result shaping and
// argument validation can be tested without a Windows desktop.
type clipboardOps interface {
	Read() (clipboardData, error)
	Write(text string) (sequence uint32, err error)
}

type liveClipboardOps struct{}

func (liveClipboardOps) Read() (clipboardData, error) { return platformClipboardRead() }
func (liveClipboardOps) Write(text string) (uint32, error) {
	return platformClipboardWrite(text)
}

func clipboardMaxBytes(args map[string]any) (int64, error) {
	limit := int64(argInt(args, "max_bytes", defaultClipboardMaxBytes))
	if limit <= 0 {
		return 0, notSent("invalid_argument", "max_bytes must be positive")
	}
	if limit > maxClipboardMaxBytes {
		return 0, notSent("clipboard_too_large", "max_bytes is capped at %d bytes for clipboard text", maxClipboardMaxBytes)
	}
	return limit, nil
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum[:])
}

// truncateUTF8 cuts s to at most limit bytes without splitting a rune.
func truncateUTF8(s string, limit int64) (string, bool) {
	if int64(len(s)) <= limit {
		return s, false
	}
	cut := int(limit)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

func clipboardFormatsList(formats []string) []string {
	if formats == nil {
		return []string{}
	}
	return formats
}

func backendClipboardGet(ctx context.Context, args map[string]any, ops clipboardOps) (json.RawMessage, error) {
	limit, err := clipboardMaxBytes(args)
	if err != nil {
		return nil, err
	}
	includeContent := true
	if _, present := args["include_content"]; present {
		includeContent = argBool(args, "include_content")
	}
	data, err := ops.Read()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, notSent("request_cancelled", "request cancelled while reading the clipboard")
	}
	result := map[string]any{
		"operation": "clipboard_get",
		"has_text":  data.HasText,
		"formats":   clipboardFormatsList(data.Formats),
		"sequence":  data.Sequence,
	}
	if data.ReadCapped {
		result["read_capped"] = true
	}
	if data.HasText {
		if data.TextUnavailable {
			result["warning"] = "The clipboard advertises text, but the owning application did not render it (the copy source may be busy or have exited); retry shortly."
		} else {
			result["chars"] = len([]rune(data.Text))
			result["bytes"] = len(data.Text)
			result["sha256"] = sha256HexString(data.Text)
			if data.ReadCapped {
				result["warning"] = "The clipboard text exceeds the hard read cap; text, lengths and sha256 cover only the readable prefix."
			}
			if includeContent {
				text, truncated := truncateUTF8(data.Text, limit)
				result["text"] = text
				result["truncated"] = truncated
			}
		}
	}
	return marshalMap(result)
}

func backendClipboardSet(ctx context.Context, args map[string]any, ops clipboardOps) (json.RawMessage, string, error) {
	raw, present := args["text"]
	if !present {
		return nil, "clipboard_set", notSent("invalid_argument", "pc_clipboard_set needs text; pass an empty string to set empty clipboard text")
	}
	text, ok := raw.(string)
	if !ok {
		return nil, "clipboard_set", notSent("invalid_argument", "text must be a string")
	}
	summary := fmt.Sprintf("clipboard_set %d chars", len([]rune(text)))
	if int64(len(text)) > maxClipboardWriteBytes {
		return nil, summary, notSent("clipboard_too_large", "text is %d bytes, over the %d byte clipboard write cap", len(text), maxClipboardWriteBytes)
	}
	if err := ctx.Err(); err != nil {
		return nil, summary, notSent("request_cancelled", "request cancelled before changing the clipboard")
	}
	sequence, err := ops.Write(text)
	if err != nil {
		return nil, summary, err
	}
	res, err := marshalMap(map[string]any{
		"outcome":   outcomeSent,
		"operation": "clipboard_set",
		"chars":     len([]rune(text)),
		"bytes":     len(text),
		"sha256":    sha256HexString(text),
		"sequence":  sequence,
	})
	return res, summary, err
}

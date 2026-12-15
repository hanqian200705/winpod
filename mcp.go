package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
)

const (
	serverVersion      = "0.1.0"
	mcpProtocolVersion = "2025-03-26"
)

func rpcError(id any, code int, message string) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": code, "message": message},
	}
}

func invalidRPCRequest(id any) map[string]any {
	return rpcError(id, -32600, "Invalid Request")
}

func textResult(id any, text string, isError bool) map[string]any {
	result := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
	if isError {
		result["isError"] = true
	}
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
}

// errorResult reports a tool call that failed before the PC produced a result.
func errorResult(id any, mutating bool, err error) map[string]any {
	var pe *backendError
	if !errors.As(err, &pe) {
		pe = &backendError{Outcome: outcomeUnknown, Code: "backend_error", Msg: err.Error()}
	}
	m := map[string]any{"error_code": pe.Code, "error": pe.Msg}
	for k, v := range pe.Details {
		if k != "error_code" && k != "error" && k != "outcome" && k != "hint" {
			m[k] = v
		}
	}
	if mutating {
		m["outcome"] = pe.Outcome
	}
	addHint(m, pe.Code)
	return textResult(id, marshalResult(m), true)
}

func leaseBusyResult(id any, mutating bool, c *leaseConflict) map[string]any {
	m := map[string]any{
		"error_code":     "busy",
		"error":          formatConflictMessage(c),
		"busy_by":        c.OwnerName,
		"retry_after_ms": c.RetryAfterMs,
	}
	if mutating {
		m["outcome"] = outcomeNotSent
	}
	if c.InFlight {
		m["in_flight"] = true
	}
	addHint(m, "busy")
	return textResult(id, marshalResult(m), true)
}

func injectScreenLease(raw json.RawMessage, snap *leaseSnapshot) json.RawMessage {
	if snap == nil {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return raw
	}
	m["screen_lease"] = snap
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

func (a *App) handleRPC(ctx context.Context, msg map[string]any) map[string]any {
	id, hasID := msg["id"]
	if !hasID {
		id = nil
	}
	method, methodOK := msg["method"].(string)
	if msg["jsonrpc"] != "2.0" || !methodOK || method == "" {
		return invalidRPCRequest(id)
	}
	// A valid JSON-RPC notification never receives a response. MCP requests
	// with side effects, including tools/call, are not notifications and must
	// carry an id.
	if !hasID {
		return nil
	}
	params, _ := msg["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	if method == "notifications/initialized" || method == "notifications/cancelled" {
		// These are MCP notifications, not requests. Once they carry an id they
		// are malformed rather than something that should receive a result.
		return invalidRPCRequest(id)
	}

	switch method {
	case "ping":
		return map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}}
	case "initialize":
		// WinPod implements the 2025-03-26 behavior. Echo that version when
		// asked for it; otherwise counteroffer it instead of claiming support
		// for whatever version the client sent.
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result": map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo":      map[string]any{"name": "winpod", "version": serverVersion},
				"instructions":    mcpInstructions,
			},
		}
	case "tools/list":
		tools := mcpTools
		if caller, ok := callerFromContext(ctx); ok {
			tools = toolsForScope(caller.Scope)
		}
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  map[string]any{"tools": tools},
		}
	case "tools/call":
		name, _ := params["name"].(string)
		args, _ := params["arguments"].(map[string]any)
		spec, ok := toolActions[name]
		if !ok {
			return map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"error":   map[string]any{"code": -32601, "message": "Unknown tool: " + name},
			}
		}
		caller, hasCaller := callerFromContext(ctx)
		if hasCaller {
			log.Printf("[MCP] tools/call %s (client=%s)", name, caller.ClientID)
		} else {
			log.Printf("[MCP] tools/call %s", name)
		}
		// A token never reaches a tool outside its approved capability
		// families, whatever the client lists or calls.
		if hasCaller && !capabilityAllowed(caller.Scope, spec.capability) {
			log.Printf("[MCP] tools/call %s rejected: missing %s scope (client=%s)", name, spec.capability, caller.ClientID)
			return errorResult(id, spec.mutating, &backendError{outcomeNotSent, "insufficient_scope",
				"this connection was not approved for the " + spec.capability + " scope, so it cannot use " + name, nil})
		}
		if !hasCaller {
			caller = rpcCaller{}
		}
		if a.lease != nil && hasCaller && spec.screen != screenNone {
			release, _, conflict := a.lease.acquire(caller, name, spec.screen)
			if conflict != nil {
				log.Printf("[MCP] tools/call %s rejected: busy (client=%s, owner=%s)", name, caller.ClientID, conflict.OwnerID)
				return leaseBusyResult(id, spec.mutating, conflict)
			}
			defer release()
		}
		res, err := a.callBackend(ctx, spec.action, args, caller)
		if err != nil {
			return errorResult(id, spec.mutating, err)
		}
		if name == "pc_status" && a.lease != nil {
			if snap := a.lease.snapshot(caller.ClientID); snap != nil {
				res = injectScreenLease(res, snap)
			}
		}
		if name == "pc_screenshot" {
			var shot struct {
				MimeType     string `json:"mime_type"`
				Base64       string `json:"base64"`
				ScreenWidth  int    `json:"screen_width"`
				ScreenHeight int    `json:"screen_height"`
				ImageWidth   int    `json:"image_width"`
				ImageHeight  int    `json:"image_height"`
			}
			if err := json.Unmarshal(res, &shot); err == nil && shot.Base64 != "" {
				if shot.MimeType == "" {
					shot.MimeType = "image/jpeg"
				}
				meta := compactJSON(map[string]any{
					"screen_width":  shot.ScreenWidth,
					"screen_height": shot.ScreenHeight,
					"image_width":   shot.ImageWidth,
					"image_height":  shot.ImageHeight,
					"note":          "pc_click x/y are screen pixels: scale image points by screen_width/image_width.",
				})
				return map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result": map[string]any{
						"content": []map[string]any{
							{"type": "image", "data": shot.Base64, "mimeType": shot.MimeType},
							{"type": "text", "text": string(meta)},
						},
					},
				}
			}
		}
		text, isError := renderToolResult(res)
		return textResult(id, text, isError)
	default:
		return map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"error":   map[string]any{"code": -32601, "message": "Method not found: " + method},
		}
	}
}

func parseError() map[string]any {
	return rpcError(nil, -32700, "Parse error")
}

// handleRPCBatch decodes and handles a JSON-RPC batch. The boolean is true
// when the input was a valid nonempty batch and responses must therefore be
// encoded as one array. Parse errors and the empty batch produce a single
// response object instead, as JSON-RPC requires. Entries that are valid JSON
// but not request objects receive their own invalid-request errors.
func handleRPCBatch(ctx context.Context, data []byte, handle func(context.Context, map[string]any) map[string]any) ([]any, bool) {
	var rawMessages []json.RawMessage
	if err := json.Unmarshal(data, &rawMessages); err != nil {
		return []any{parseError()}, false
	}
	if len(rawMessages) == 0 {
		return []any{invalidRPCRequest(nil)}, false
	}
	out := make([]any, 0, len(rawMessages))
	for _, raw := range rawMessages {
		var msg map[string]any
		if err := json.Unmarshal(raw, &msg); err != nil || msg == nil {
			out = append(out, invalidRPCRequest(nil))
			continue
		}
		if resp := handle(ctx, msg); resp != nil {
			out = append(out, resp)
		}
	}
	return out, true
}

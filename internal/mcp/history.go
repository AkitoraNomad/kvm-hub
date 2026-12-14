package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const detailLimit = 128 << 10

func previewJSON(value any) string {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return "无法显示 JSON"
	}
	if len(b) <= detailLimit {
		return string(b)
	}
	n := detailLimit
	for !utf8.RuneStart(b[n]) {
		n--
	}
	return string(b[:n]) + "\n… 仅显示前 128 KiB"
}

func argumentPreview(p *sdk.CallToolParamsRaw) string {
	if p.Name == "kvm_type_text" {
		var in textInput
		_ = json.Unmarshal(p.Arguments, &in)
		in.Text = fmt.Sprintf("[已隐藏 %d 个字符]", utf8.RuneCountInString(in.Text))
		return previewJSON(in)
	}
	if len(p.Arguments) == 0 {
		return "{}"
	}
	return previewJSON(p.Arguments)
}

func resultPreview(tool string, r *sdk.CallToolResult, err error) string {
	if err != nil {
		// Schema validation can echo the entire input.
		if tool == "kvm_type_text" {
			return "输入请求被拒绝，已隐藏原文"
		}
		return previewJSON(map[string]string{"error": err.Error()})
	}
	if r == nil {
		return "无返回值"
	}
	if r.IsError {
		for _, part := range r.Content {
			if t, ok := part.(*sdk.TextContent); ok {
				return previewJSON(map[string]string{"error": t.Text})
			}
		}
		return "工具调用失败"
	}
	// Never marshal the image content or the redundant JSON text copy.
	if tool == "kvm_screenshot" {
		for _, part := range r.Content {
			if img, ok := part.(*sdk.ImageContent); ok {
				return previewJSON(map[string]any{"metadata": r.StructuredContent, "mime_type": img.MIMEType, "bytes": len(img.Data)})
			}
		}
	}
	return previewJSON(r.StructuredContent)
}

func (g *Gateway) recordCalls(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		call, ok := req.(*sdk.CallToolRequest)
		if !ok || call.Params == nil {
			return next(ctx, method, req)
		}
		start := time.Now()
		res, err := next(ctx, method, req)
		r, _ := res.(*sdk.CallToolResult)
		event := Event{Time: start, Tool: call.Params.Name, Millis: time.Since(start).Milliseconds(), OK: err == nil && r != nil && !r.IsError}
		if g.options.CallDetails {
			event.Arguments = argumentPreview(call.Params)
			event.Result = resultPreview(event.Tool, r, err)
		}
		g.mu.Lock()
		m := &g.metrics
		m.Calls++
		if !event.OK {
			m.Failures++
		}
		m.Recent = append([]Event{event}, m.Recent[:min(len(m.Recent), 5)]...)
		g.mu.Unlock()
		return res, err
	}
}

func (g *Gateway) ClearRecent() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.metrics.Recent = nil
}

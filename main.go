package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "embed"

	"golang.org/x/net/proxy"
)

//go:embed web/index.html
var indexHTML string

var (
	apiKey    = getEnv("XAI_API_KEY", getEnv("OPENAI_API_KEY", ""))
	baseURL   = getEnv("OPENAI_BASE_URL", "https://api.x.ai/v1")
	model     = getEnv("MODEL", "grok-4.6")
	port      = getEnv("PORT", "8080")
	sysPrompt   = getEnv("SYSTEM_PROMPT", "Ты полезный, умный и дружелюбный AI-ассистент. Отвечай на языке пользователя. Будь кратким, когда это уместно, и подробным, когда нужно. Используй markdown для форматирования.")
	httpClient       = &http.Client{Timeout: 0}
	socksDisplay     string
	envExtraHeaders  map[string]string
)

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func apiURL(path string) string {
	return strings.TrimRight(baseURL, "/") + path
}

func main() {
	if apiKey == "" {
		log.Println("⚠️  ВНИМАНИЕ: XAI_API_KEY или OPENAI_API_KEY не задан. Установите переменную окружения.")
	}

	client, display, err := newHTTPClient()
	if err != nil {
		log.Fatalf("SOCKS5_PROXY: %v", err)
	}
	httpClient = client
	socksDisplay = display
	envExtraHeaders = loadEnvExtraHeaders()
	if n := len(envExtraHeaders); n > 0 {
		names := make([]string, 0, n)
		for k := range envExtraHeaders {
			names = append(names, k)
		}
		sort.Strings(names)
		log.Printf("   Заголовки: %s", strings.Join(names, ", "))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", handleIndex)
	mux.HandleFunc("/api/chat", handleChat)
	mux.HandleFunc("/api/models", handleModels)
	mux.HandleFunc("/api/health", handleHealth)
	mux.HandleFunc("/api/dbg", handleDbg)

	addr := ":" + port
	log.Printf("🚀 LLM Lab на http://localhost%s", addr)
	log.Printf("   Модель: %s", model)
	log.Printf("   Base URL: %s", baseURL)
	log.Printf("   Отладчик на диске: %s", dbgStoreFile())
	if socksDisplay != "" {
		log.Printf("   SOCKS5: %s", socksDisplay)
	} else {
		log.Printf("   SOCKS5: выключен")
	}
	log.Fatal(http.ListenAndServe(addr, withCORS(mux)))
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(indexHTML))
}

func dbgStoreFile() string {
	return filepath.Join("data", "debugger.json")
}

func handleDbg(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		handleDbgGet(w, r)
	case http.MethodPut, http.MethodPost:
		handleDbgPut(w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func handleDbgGet(w http.ResponseWriter, r *http.Request) {
	path := dbgStoreFile()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]any{"currentId": "", "sessions": map[string]any{}})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !json.Valid(raw) {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "debugger store is not valid JSON"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(raw)
}

func handleDbgPut(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "read body: " + err.Error()})
		return
	}
	if len(raw) == 0 || !json.Valid(raw) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	var probe map[string]any
	if err := json.Unmarshal(raw, &probe); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json object"})
		return
	}
	if _, ok := probe["sessions"]; !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "sessions required"})
		return
	}
	if err := os.MkdirAll("data", 0o755); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	dest := dbgStoreFile()
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(dest)
		if err2 := os.Rename(tmp, dest); err2 != nil {
			_ = os.Remove(tmp)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err2.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bytes": len(raw)})
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":              "ok",
		"model":               model,
		"baseURL":             baseURL,
		"hasKey":              hasProviderCreds(),
		"defaultSystemPrompt": sysPrompt,
		"proxy":               socksDisplay,
		"proxyEnabled":        socksDisplay != "",
	})
}

type ChatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  json.RawMessage `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
}

type ChatRequest struct {
	Messages         []ChatMessage   `json:"messages"`
	Stream           bool            `json:"stream"`
	Model            string          `json:"model"`
	Temperature      *float64        `json:"temperature"`
	TopP             *float64        `json:"top_p"`
	MaxTokens        *int            `json:"max_tokens"`
	FrequencyPenalty *float64        `json:"frequency_penalty"`
	PresencePenalty  *float64        `json:"presence_penalty"`
	Seed             *int            `json:"seed"`
	Stop             []string            `json:"stop"`
	Extra            json.RawMessage     `json:"extra"`
	Headers          map[string]string   `json:"headers"`
	ReasoningEffort  string              `json:"reasoning_effort"`
}

func handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !hasProviderCreds() {
		writeJSON(w, http.StatusOK, map[string]any{
			"models": []map[string]any{{"id": model, "owned_by": "env"}},
			"error":  "API key not configured",
			"source": "fallback",
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL("/models"), nil)
	if err != nil {
		http.Error(w, fmt.Sprintf(`{"error":%q}`, err.Error()), http.StatusInternalServerError)
		return
	}
	applyAuth(req, nil)

	resp, err := httpClient.Do(req)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"models": []map[string]any{{"id": model, "owned_by": "env"}},
			"error":  err.Error(),
			"source": "fallback",
		})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		writeJSON(w, http.StatusOK, map[string]any{
			"models":      []map[string]any{{"id": model, "owned_by": "env"}},
			"error":       fmt.Sprintf("provider %s: %s", resp.Status, trimForErr(body)),
			"source":      "fallback",
			"status":      resp.StatusCode,
			"raw":         json.RawMessage(fallbackRaw(body)),
			"headers":     interestingHeaders(resp.Header),
		})
		return
	}

	models, raw, parseErr := parseModels(body)
	if parseErr != nil || len(models) == 0 {
		models = []map[string]any{{"id": model, "owned_by": "env"}}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"models":  models,
		"source":  "provider",
		"error":   errString(parseErr),
		"raw":     raw,
		"headers": interestingHeaders(resp.Header),
	})
}

func parseModels(body []byte) ([]map[string]any, json.RawMessage, error) {
	raw := json.RawMessage(fallbackRaw(body))
	var asMap map[string]any
	if err := json.Unmarshal(body, &asMap); err != nil {
		return nil, raw, err
	}
	var list []any
	switch v := asMap["data"].(type) {
	case []any:
		list = v
	default:
		if m, ok := asMap["models"].([]any); ok {
			list = m
		}
	}
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		switch m := item.(type) {
		case map[string]any:
			if id, ok := m["id"].(string); ok && id != "" {
				out = append(out, m)
			} else if id, ok := m["name"].(string); ok && id != "" {
				m["id"] = id
				out = append(out, m)
			}
		case string:
			if m != "" {
				out = append(out, map[string]any{"id": m})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		id1, _ := out[i]["id"].(string)
		id2, _ := out[j]["id"].(string)
		return id1 < id2
	})
	return out, raw, nil
}

func handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req ChatRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 24<<20)).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
		return
	}
	if !hasProviderCreds() && len(req.Headers) == 0 {
		http.Error(w, `{"error":"API key not configured. Set XAI_API_KEY, OPENAI_API_KEY, OPENCODEX_API_KEY or OPENAI_EXTRA_HEADERS"}`, http.StatusInternalServerError)
		return
	}
	if len(req.Messages) == 0 {
		http.Error(w, `{"error":"messages required"}`, http.StatusBadRequest)
		return
	}

	messages := req.Messages

	useModel := req.Model
	if useModel == "" {
		useModel = model
	}

	body := map[string]any{
		"model":    useModel,
		"messages": messages,
		"stream":   req.Stream,
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
	if req.MaxTokens != nil {
		body["max_tokens"] = *req.MaxTokens
	}
	if req.FrequencyPenalty != nil {
		body["frequency_penalty"] = *req.FrequencyPenalty
	}
	if req.PresencePenalty != nil {
		body["presence_penalty"] = *req.PresencePenalty
	}
	if req.Seed != nil {
		body["seed"] = *req.Seed
	}
	if len(req.Stop) > 0 {
		body["stop"] = req.Stop
	}
	if req.Stream {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if s := strings.TrimSpace(req.ReasoningEffort); s != "" {
		body["reasoning_effort"] = s
	}
	if len(req.Extra) > 0 && string(req.Extra) != "null" {
		var extra map[string]any
		if err := json.Unmarshal(req.Extra, &extra); err != nil {
			http.Error(w, `{"error":"extra must be a JSON object"}`, http.StatusBadRequest)
			return
		}
		for k, v := range extra {
			if k == "messages" {
				continue
			}
			body[k] = v
		}
	}
	reasonNotes := applyReasoningForProvider(body)

	ctx, cancel := context.WithTimeout(r.Context(), 180*time.Second)
	defer cancel()

	if req.Stream {
		streamChat(w, ctx, body, req.Headers, reasonNotes)
		return
	}

	started := time.Now()
	resp, raw, hdrs, status, err := providerJSON(ctx, body, req.Headers)
	meta := map[string]any{
		"status":     status,
		"latency_ms": time.Since(started).Milliseconds(),
		"headers":    hdrs,
		"request":    sanitizeRequest(body),
		"raw":        raw,
		"notes":      reasonNotes,
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "meta": meta})
		return
	}
	content, usage, finish, respModel, respID := extractCompletion(resp)
	meta["usage"] = usage
	meta["finish_reason"] = finish
	meta["model"] = respModel
	meta["id"] = respID
	meta["provider"] = extraProviderFields(resp)
	if ch := firstChoice(resp); ch != nil {
		meta["choice"] = choiceWithoutText(ch)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"content": content,
		"model":   respModel,
		"usage":   usage,
		"meta":    meta,
	})
}

func streamChat(w http.ResponseWriter, ctx context.Context, body map[string]any, extraHdr map[string]string, extraNotes []string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}

	writeEvent := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}

	started := time.Now()
	resp, usedStreamOptions, err := providerStream(ctx, body, true, extraHdr)
	if err != nil {
		log.Printf("Stream error: %v", err)
		writeEvent(map[string]any{"error": err.Error()})
		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
		return
	}
	defer resp.Body.Close()

	notes := append([]string{}, extraNotes...)
	if !usedStreamOptions {
		notes = append(notes, "Провайдер не принял stream_options.include_usage — повторили запрос без него. Счётчики токенов могут прийти неполными.")
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		writeEvent(map[string]any{
			"error": fmt.Sprintf("provider %s: %s", resp.Status, trimForErr(errBody)),
			"meta": map[string]any{
				"status":  resp.StatusCode,
				"headers": interestingHeaders(resp.Header),
				"raw":     json.RawMessage(fallbackRaw(errBody)),
				"request": sanitizeRequest(body),
				"notes":   notes,
			},
		})
		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
		return
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2<<20)

	var (
		rawEvents      []json.RawMessage
		usage          any
		finishReason   any
		respModel      any
		respID         any
		ttftMs         int64
		gotFirst       bool
		providerFields = map[string]any{}
		choiceFields   = map[string]any{}
		toolAcc        = map[int]*toolCallAcc{}
	)

	for scanner.Scan() {
		if ctx.Err() != nil {
			break
		}
		line := scanner.Text()
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}

		rawEvents = append(rawEvents, json.RawMessage(append([]byte(nil), data...)))

		var ev map[string]any
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		if !gotFirst {
			gotFirst = true
			ttftMs = time.Since(started).Milliseconds()
		}
		mergeProviderFields(providerFields, ev)
		if id, ok := ev["id"]; ok && respID == nil {
			respID = id
		}
		if m, ok := ev["model"]; ok && respModel == nil {
			respModel = m
		}
		if u, ok := ev["usage"]; ok && u != nil {
			usage = u
		}
		if choices, ok := ev["choices"].([]any); ok {
			for _, ch := range choices {
				cm, _ := ch.(map[string]any)
				if cm == nil {
					continue
				}
				mergeChoiceFields(choiceFields, cm)
				if fr, ok := cm["finish_reason"]; ok && fr != nil {
					finishReason = fr
				}
				delta, _ := cm["delta"].(map[string]any)
				if delta == nil {
					continue
				}
				if c, ok := delta["content"].(string); ok && c != "" {
					writeEvent(map[string]any{"type": "delta", "content": c})
				}
				for _, piece := range reasoningPieces(delta) {
					writeEvent(map[string]any{"type": "reasoning", "content": piece})
				}
				if accToolCallDeltas(toolAcc, delta) {
					writeEvent(map[string]any{"type": "tool_calls", "tool_calls": toolCallsSnapshot(toolAcc)})
				}
			}
		}
		if errMsg := extractError(ev); errMsg != "" {
			writeEvent(map[string]any{"error": errMsg})
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		writeEvent(map[string]any{"error": err.Error()})
	}
	if ctx.Err() != nil {
		notes = append(notes, "Поток остановлен: клиент закрыл соединение, запрос к провайдеру отменён.")
		if finishReason == nil {
			finishReason = "cancelled"
		}
	}

	if tcs := toolCallsSnapshot(toolAcc); len(tcs) > 0 {
		choiceFields["tool_calls"] = tcs
		if finishReason == nil {
			finishReason = "tool_calls"
		}
	}

	writeEvent(map[string]any{
		"type": "meta",
		"meta": map[string]any{
			"status":      resp.StatusCode,
			"latency_ms":  time.Since(started).Milliseconds(),
			"ttft_ms":     ttftMs,
			"headers":        allHeaders(resp.Header),
			"request":        sanitizeRequest(body),
			"usage":          usage,
			"finish_reason":  finishReason,
			"model":          respModel,
			"id":             respID,
			"notes":          notes,
			"raw_events":     rawEvents,
			"event_count":    len(rawEvents),
			"provider":       providerFields,
			"choice":         choiceFields,
			"tool_calls":     toolCallsSnapshot(toolAcc),
			"aborted":        ctx.Err() != nil,
		},
	})
	fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()
}

func providerStream(ctx context.Context, body map[string]any, tryUsage bool, extraHdr map[string]string) (*http.Response, bool, error) {
	payload := cloneMap(body)
	if tryUsage {
		payload["stream_options"] = map[string]any{"include_usage": true}
	} else {
		delete(payload, "stream_options")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, tryUsage, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL("/chat/completions"), bytes.NewReader(raw))
	if err != nil {
		return nil, tryUsage, err
	}
	applyAuth(req, extraHdr)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, tryUsage, err
	}
	if tryUsage && resp.StatusCode == http.StatusBadRequest {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return providerStream(ctx, body, false, extraHdr)
	}
	return resp, tryUsage, nil
}

func providerJSON(ctx context.Context, body map[string]any, extraHdr map[string]string) (map[string]any, json.RawMessage, map[string]string, int, error) {
	rawReq, err := json.Marshal(body)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL("/chat/completions"), bytes.NewReader(rawReq))
	if err != nil {
		return nil, nil, nil, 0, err
	}
	applyAuth(req, extraHdr)
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	hdrs := allHeaders(resp.Header)
	var asMap map[string]any
	_ = json.Unmarshal(raw, &asMap)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := trimForErr(raw)
		if asMap != nil {
			if e := extractError(asMap); e != "" {
				msg = e
			}
		}
		return asMap, json.RawMessage(fallbackRaw(raw)), hdrs, resp.StatusCode, fmt.Errorf("provider %s: %s", resp.Status, msg)
	}
	if asMap == nil {
		return nil, json.RawMessage(fallbackRaw(raw)), hdrs, resp.StatusCode, fmt.Errorf("provider returned non-JSON")
	}
	return asMap, json.RawMessage(fallbackRaw(raw)), hdrs, resp.StatusCode, nil
}

func extractCompletion(resp map[string]any) (content string, usage any, finish any, model any, id any) {
	usage = resp["usage"]
	model = resp["model"]
	id = resp["id"]
	choices, _ := resp["choices"].([]any)
	if len(choices) == 0 {
		return
	}
	ch, _ := choices[0].(map[string]any)
	if ch == nil {
		return
	}
	finish = ch["finish_reason"]
	if msg, ok := ch["message"].(map[string]any); ok {
		if c, ok := msg["content"].(string); ok {
			content = c
		}
	}
	return
}

func extractError(ev map[string]any) string {
	switch e := ev["error"].(type) {
	case string:
		return e
	case map[string]any:
		if m, ok := e["message"].(string); ok {
			return m
		}
		b, _ := json.Marshal(e)
		return string(b)
	}
	return ""
}

func applyAuth(req *http.Request, extra map[string]string) {
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("User-Agent", "go-web-ai-chat/research")
	if v := os.Getenv("OPENAI_HTTP_REFERER"); v != "" {
		req.Header.Set("HTTP-Referer", v)
	}
	if v := os.Getenv("OPENAI_X_TITLE"); v != "" {
		req.Header.Set("X-Title", v)
	}
	if v := getEnv("OPENCODEX_API_KEY", getEnv("OCX_API_KEY", "")); v != "" {
		req.Header.Set("x-opencodex-api-key", v)
	}
	for k, v := range envExtraHeaders {
		if !allowedOutgoingHeader(k) {
			continue
		}
		req.Header.Set(k, v)
	}
	for k, v := range extra {
		if !allowedOutgoingHeader(k) {
			continue
		}
		req.Header.Set(k, v)
	}
}

func hasProviderCreds() bool {
	if apiKey != "" {
		return true
	}
	if getEnv("OPENCODEX_API_KEY", getEnv("OCX_API_KEY", "")) != "" {
		return true
	}
	return len(envExtraHeaders) > 0
}

func allowedOutgoingHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "host", "content-length", "connection", "transfer-encoding", "upgrade", "trailer":
		return false
	default:
		return true
	}
}

func loadEnvExtraHeaders() map[string]string {
	out := map[string]string{}
	raw := strings.TrimSpace(os.Getenv("OPENAI_EXTRA_HEADERS"))
	if raw == "" {
		return out
	}
	var asMap map[string]string
	if err := json.Unmarshal([]byte(raw), &asMap); err == nil {
		for k, v := range asMap {
			if allowedOutgoingHeader(k) && strings.TrimSpace(v) != "" {
				out[http.CanonicalHeaderKey(k)] = v
			}
		}
		return out
	}
	// "Name: value; Other: value"
	chunks := strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == '\n' })
	for _, chunk := range chunks {
		k, v, ok := strings.Cut(chunk, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if allowedOutgoingHeader(k) && v != "" {
			out[http.CanonicalHeaderKey(k)] = v
		}
	}
	return out
}

func summarizeContent(raw json.RawMessage) (chars int, preview string, content any) {
	if len(raw) == 0 {
		return 0, "", ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return len(s), trimPreview(s, 240), s
	}
	var parts []map[string]any
	if json.Unmarshal(raw, &parts) != nil {
		return len(raw), trimPreview(string(raw), 240), json.RawMessage(raw)
	}
	var text strings.Builder
	var images int
	slim := make([]map[string]any, 0, len(parts))
	for _, p := range parts {
		typ, _ := p["type"].(string)
		switch typ {
		case "text":
			t, _ := p["text"].(string)
			text.WriteString(t)
			slim = append(slim, map[string]any{"type": "text", "chars": len(t), "text": t})
		case "image_url":
			images++
			url := ""
			if iu, ok := p["image_url"].(map[string]any); ok {
				url, _ = iu["url"].(string)
			}
			slim = append(slim, map[string]any{
				"type":        "image_url",
				"mime":        dataURLMime(url),
				"approx_bytes": dataURLBytes(url),
				"url_head":    trimDataURL(url),
			})
		default:
			slim = append(slim, map[string]any{"type": typ})
		}
	}
	preview = trimPreview(text.String(), 200)
	if images > 0 {
		if preview != "" {
			preview += " "
		}
		preview += fmt.Sprintf("[%d img]", images)
	}
	return text.Len(), preview, slim
}

func dataURLMime(u string) string {
	if !strings.HasPrefix(u, "data:") {
		return "url"
	}
	rest := strings.TrimPrefix(u, "data:")
	mime, _, ok := strings.Cut(rest, ";")
	if !ok {
		mime, _, _ = strings.Cut(rest, ",")
	}
	return mime
}

func dataURLBytes(u string) int {
	i := strings.Index(u, ",")
	if i < 0 {
		return len(u)
	}
	// base64 expands ~4/3
	return len(u[i+1:]) * 3 / 4
}

func trimDataURL(u string) string {
	if len(u) <= 72 {
		return u
	}
	return u[:48] + "…" + fmt.Sprintf("(%d chars)", len(u))
}

func sanitizeRequest(body map[string]any) map[string]any {
	out := cloneMap(body)
	if msgs, ok := out["messages"].([]ChatMessage); ok {
		slim := make([]map[string]any, 0, len(msgs))
		for _, m := range msgs {
			chars, preview, content := summarizeContent(m.Content)
			item := map[string]any{
				"role":    m.Role,
				"chars":   chars,
				"preview": preview,
				"content": content,
			}
			if len(m.ToolCalls) > 0 && string(m.ToolCalls) != "null" {
				item["tool_calls"] = json.RawMessage(m.ToolCalls)
			}
			if m.ToolCallID != "" {
				item["tool_call_id"] = m.ToolCallID
			}
			if m.Name != "" {
				item["name"] = m.Name
			}
			slim = append(slim, item)
		}
		out["messages"] = slim
	}
	return out
}

func interestingHeaders(h http.Header) map[string]string {
	return allHeaders(h)
}

func allHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for k, vals := range h {
		if len(vals) == 0 {
			continue
		}
		out[k] = strings.Join(vals, ", ")
	}
	return out
}

func mergeProviderFields(dst, ev map[string]any) {
	for k, v := range ev {
		if k == "choices" || k == "usage" || k == "error" {
			continue
		}
		if v == nil {
			continue
		}
		dst[k] = v
	}
}

func mergeChoiceFields(dst, ch map[string]any) {
	for k, v := range ch {
		if k == "delta" || k == "message" {
			continue
		}
		if v == nil {
			continue
		}
		dst[k] = v
	}
}

func reasoningEffortOf(body map[string]any) string {
	if s, ok := body["reasoning_effort"].(string); ok && strings.TrimSpace(s) != "" {
		return normalizeEffort(strings.TrimSpace(s))
	}
	if m, ok := body["reasoning"].(map[string]any); ok {
		if s, ok := m["effort"].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func isClaudeModel(model string) bool {
	m := strings.ToLower(model)
	return strings.Contains(m, "claude") || strings.Contains(m, "anthropic") || strings.Contains(m, "fable") || strings.Contains(m, "mythos")
}

func isClaudeAdaptiveHiddenCoT(model string) bool {
	m := strings.ToLower(model)
	m = strings.ReplaceAll(m, ".", "-")
	if strings.Contains(m, "fable") || strings.Contains(m, "mythos") {
		return true
	}
	for _, p := range []string{
		"opus-4-6", "opus-4-7", "opus-4-8", "opus-5",
		"sonnet-4-6", "sonnet-5",
	} {
		if strings.Contains(m, p) {
			return true
		}
	}
	return false
}

func normalizeEffort(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "extra", "x-high":
		return "xhigh"
	default:
		return strings.ToLower(strings.TrimSpace(s))
	}
}

func effortBudget(effort string) int {
	switch strings.ToLower(effort) {
	case "none", "off", "minimal", "min":
		return 1024
	case "low":
		return 2048
	case "medium":
		return 8192
	case "high":
		return 16384
	case "max", "xhigh", "x-high":
		return 32768
	default:
		return 8192
	}
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

// Claude / OpenRouter ignore top-level reasoning_effort. Send their shapes too.
func applyReasoningForProvider(body map[string]any) []string {
	effort := reasoningEffortOf(body)
	if effort == "" {
		return nil
	}
	body["reasoning_effort"] = effort

	reasoning, _ := body["reasoning"].(map[string]any)
	if reasoning == nil {
		reasoning = map[string]any{}
		body["reasoning"] = reasoning
	}
	if _, ok := reasoning["effort"]; !ok {
		reasoning["effort"] = effort
	}
	off := effort == "none" || effort == "off"
	if !off {
		if _, ok := reasoning["enabled"]; !ok {
			reasoning["enabled"] = true
		}
	}

	model, _ := body["model"].(string)
	if !isClaudeModel(model) {
		return nil
	}

	oc, _ := body["output_config"].(map[string]any)
	if oc == nil {
		oc = map[string]any{}
		body["output_config"] = oc
	}
	if _, ok := oc["effort"]; !ok {
		oc["effort"] = effort
	}

	// Fable/Mythos: thinking is always-on adaptive. budget_tokens / type=enabled
	// is a 400 on Anthropic; raw CoT is never returned. Effort is the dial.
	if isClaudeAdaptiveHiddenCoT(model) {
		delete(body, "thinking")
		if !off {
			body["thinking"] = map[string]any{"type": "adaptive"}
		}
		return []string{"Эта Claude (Opus 4.6+/4.8, Fable, Mythos…): thinking adaptive, сырую цепочку API обычно не отдаёт. Уровень из списка = output_config.effort (глубина ответа), не блок «Рассуждение». У Sonnet/Opus 4.5 и старше thinking с budget ещё бывает виден."}
	}

	if _, hasThinking := body["thinking"]; hasThinking || off {
		return nil
	}
	budget := effortBudget(effort)
	body["thinking"] = map[string]any{
		"type":          "enabled",
		"budget_tokens": budget,
	}
	if cur, ok := asInt(body["max_tokens"]); !ok || cur <= budget {
		body["max_tokens"] = budget + 4096
	}
	return nil
}

func reasoningPieces(delta map[string]any) []string {
	var out []string
	add := func(s string) {
		if s != "" {
			out = append(out, s)
		}
	}
	if c, ok := delta["reasoning_content"].(string); ok {
		add(c)
	}
	switch r := delta["reasoning"].(type) {
	case string:
		add(r)
	case map[string]any:
		if c, ok := r["content"].(string); ok {
			add(c)
		}
		if c, ok := r["text"].(string); ok {
			add(c)
		}
	}
	if c, ok := delta["thinking"].(string); ok {
		add(c)
	}
	if c, ok := delta["reasoning_text"].(string); ok {
		add(c)
	}
	collectReasoningDetails(delta["reasoning_details"], &out)
	// Anthropic / some gateways stream content as typed parts.
	if parts, ok := delta["content"].([]any); ok {
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			if pm == nil {
				continue
			}
			typ, _ := pm["type"].(string)
			if typ == "thinking" || typ == "reasoning" || strings.Contains(typ, "thinking") {
				if t, ok := pm["thinking"].(string); ok {
					add(t)
				}
				if t, ok := pm["text"].(string); ok {
					add(t)
				}
			}
		}
	}
	return out
}

func collectReasoningDetails(v any, out *[]string) {
	arr, ok := v.([]any)
	if !ok {
		return
	}
	for _, item := range arr {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		for _, k := range []string{"text", "content", "thinking", "summary"} {
			if s, ok := m[k].(string); ok && s != "" {
				*out = append(*out, s)
			}
		}
	}
}

type toolCallAcc struct {
	Index int
	ID    string
	Name  string
	Args  string
}

func accToolCallDeltas(acc map[int]*toolCallAcc, delta map[string]any) bool {
	raw, ok := delta["tool_calls"].([]any)
	if !ok || len(raw) == 0 {
		return false
	}
	for _, item := range raw {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		idx := 0
		if n, ok := asInt(m["index"]); ok {
			idx = n
		}
		a := acc[idx]
		if a == nil {
			a = &toolCallAcc{Index: idx}
			acc[idx] = a
		}
		if id, ok := m["id"].(string); ok && id != "" {
			a.ID = id
		}
		if fn, ok := m["function"].(map[string]any); ok {
			if n, ok := fn["name"].(string); ok && n != "" {
				a.Name = n
			}
			if arg, ok := fn["arguments"].(string); ok {
				a.Args += arg
			}
		}
	}
	return true
}

func toolCallsSnapshot(acc map[int]*toolCallAcc) []map[string]any {
	if len(acc) == 0 {
		return nil
	}
	idxs := make([]int, 0, len(acc))
	for i := range acc {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	out := make([]map[string]any, 0, len(idxs))
	for _, i := range idxs {
		a := acc[i]
		out = append(out, map[string]any{
			"id":   a.ID,
			"type": "function",
			"function": map[string]any{
				"name":      a.Name,
				"arguments": a.Args,
			},
		})
	}
	return out
}

func extraProviderFields(resp map[string]any) map[string]any {
	out := map[string]any{}
	mergeProviderFields(out, resp)
	return out
}

func firstChoice(resp map[string]any) map[string]any {
	choices, _ := resp["choices"].([]any)
	if len(choices) == 0 {
		return nil
	}
	ch, _ := choices[0].(map[string]any)
	return ch
}

func choiceWithoutText(ch map[string]any) map[string]any {
	out := map[string]any{}
	mergeChoiceFields(out, ch)
	return out
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func fallbackRaw(b []byte) []byte {
	if json.Valid(b) {
		return b
	}
	enc, _ := json.Marshal(string(b))
	return enc
}

func trimForErr(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 800 {
		return s[:800] + "…"
	}
	return s
}

func trimPreview(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func isProxyOff(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off", "none", "false", "0", "no", "disable", "disabled", "-":
		return true
	default:
		return false
	}
}

func parseSocks5Proxy(raw string) (addr string, auth *proxy.Auth, display string, err error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "socks5://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", nil, "", fmt.Errorf("некорректный URL: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "socks5", "socks5h", "socks":
	default:
		return "", nil, "", fmt.Errorf("ожидался socks5://, получено %q", u.Scheme)
	}
	host := u.Host
	if host == "" {
		return "", nil, "", fmt.Errorf("нет адреса хоста, пример: socks5://127.0.0.1:1080")
	}
	if !strings.Contains(host, ":") {
		host += ":1080"
	}
	if u.User != nil {
		user := u.User.Username()
		pass, _ := u.User.Password()
		auth = &proxy.Auth{User: user, Password: pass}
		display = fmt.Sprintf("socks5://%s@%s", user, host)
	} else {
		display = "socks5://" + host
	}
	return host, auth, display, nil
}

func newHTTPClient() (*http.Client, string, error) {
	raw := strings.TrimSpace(os.Getenv("SOCKS5_PROXY"))
	if isProxyOff(raw) {
		return &http.Client{Timeout: 0}, "", nil
	}
	addr, auth, display, err := parseSocks5Proxy(raw)
	if err != nil {
		return nil, "", err
	}
	dialer, err := proxy.SOCKS5("tcp", addr, auth, proxy.Direct)
	if err != nil {
		return nil, "", err
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if cd, ok := dialer.(proxy.ContextDialer); ok {
				return cd.DialContext(ctx, network, address)
			}
			return dialer.Dial(network, address)
		},
	}
	return &http.Client{Timeout: 0, Transport: transport}, display, nil
}

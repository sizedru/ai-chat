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
	httpClient  = &http.Client{Timeout: 0}
	socksDisplay string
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

	mux := http.NewServeMux()
	mux.HandleFunc("/", handleIndex)
	mux.HandleFunc("/api/chat", handleChat)
	mux.HandleFunc("/api/models", handleModels)
	mux.HandleFunc("/api/health", handleHealth)

	addr := ":" + port
	log.Printf("🚀 LLM Lab на http://localhost%s", addr)
	log.Printf("   Модель: %s", model)
	log.Printf("   Base URL: %s", baseURL)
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

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":              "ok",
		"model":               model,
		"baseURL":             baseURL,
		"hasKey":              apiKey != "",
		"defaultSystemPrompt": sysPrompt,
		"proxy":               socksDisplay,
		"proxyEnabled":        socksDisplay != "",
	})
}

type ChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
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
	Stop             []string        `json:"stop"`
	Extra            json.RawMessage `json:"extra"`
}

func handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if apiKey == "" {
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
	applyAuth(req)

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
	if apiKey == "" {
		http.Error(w, `{"error":"API key not configured. Set XAI_API_KEY or OPENAI_API_KEY"}`, http.StatusInternalServerError)
		return
	}

	var req ChatRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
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

	ctx, cancel := context.WithTimeout(r.Context(), 180*time.Second)
	defer cancel()

	if req.Stream {
		streamChat(w, ctx, body)
		return
	}

	started := time.Now()
	resp, raw, hdrs, status, err := providerJSON(ctx, body)
	meta := map[string]any{
		"status":     status,
		"latency_ms": time.Since(started).Milliseconds(),
		"headers":    hdrs,
		"request":    sanitizeRequest(body),
		"raw":        raw,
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

func streamChat(w http.ResponseWriter, ctx context.Context, body map[string]any) {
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
	resp, usedStreamOptions, err := providerStream(ctx, body, true)
	if err != nil {
		log.Printf("Stream error: %v", err)
		writeEvent(map[string]any{"error": err.Error()})
		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
		return
	}
	defer resp.Body.Close()

	notes := []string{}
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
	)

	for scanner.Scan() {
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
				// Some providers put reasoning in a separate field.
				if c, ok := delta["reasoning_content"].(string); ok && c != "" {
					writeEvent(map[string]any{"type": "reasoning", "content": c})
				}
				if c, ok := delta["reasoning"].(string); ok && c != "" {
					writeEvent(map[string]any{"type": "reasoning", "content": c})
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
		},
	})
	fmt.Fprintf(w, "data: [DONE]\n\n")
	flusher.Flush()
}

func providerStream(ctx context.Context, body map[string]any, tryUsage bool) (*http.Response, bool, error) {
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
	applyAuth(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, tryUsage, err
	}
	if tryUsage && resp.StatusCode == http.StatusBadRequest {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return providerStream(ctx, body, false)
	}
	return resp, tryUsage, nil
}

func providerJSON(ctx context.Context, body map[string]any) (map[string]any, json.RawMessage, map[string]string, int, error) {
	rawReq, err := json.Marshal(body)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL("/chat/completions"), bytes.NewReader(rawReq))
	if err != nil {
		return nil, nil, nil, 0, err
	}
	applyAuth(req)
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

func applyAuth(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("User-Agent", "go-web-ai-chat/research")
	if v := os.Getenv("OPENAI_HTTP_REFERER"); v != "" {
		req.Header.Set("HTTP-Referer", v)
	}
	if v := os.Getenv("OPENAI_X_TITLE"); v != "" {
		req.Header.Set("X-Title", v)
	}
}

func sanitizeRequest(body map[string]any) map[string]any {
	out := cloneMap(body)
	if msgs, ok := out["messages"].([]ChatMessage); ok {
		slim := make([]map[string]any, 0, len(msgs))
		for _, m := range msgs {
			slim = append(slim, map[string]any{
				"role":        m.Role,
				"chars":       len(m.Content),
				"preview":     trimPreview(m.Content, 240),
				"content":     m.Content,
			})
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

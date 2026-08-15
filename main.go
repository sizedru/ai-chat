package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	openai "github.com/sashabaranov/go-openai"
)

// Config from environment
var (
	apiKey   = getEnv("XAI_API_KEY", getEnv("OPENAI_API_KEY", ""))
	baseURL  = getEnv("OPENAI_BASE_URL", "https://api.x.ai/v1")
	model    = getEnv("MODEL", "grok-4.6")
	port     = getEnv("PORT", "8080")
	sysPrompt = getEnv("SYSTEM_PROMPT", "Ты полезный, умный и дружелюбный AI-ассистент. Отвечай на языке пользователя. Будь кратким, когда это уместно, и подробным, когда нужно. Используй markdown для форматирования.")
)

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	if apiKey == "" {
		log.Println("⚠️  ВНИМАНИЕ: XAI_API_KEY или OPENAI_API_KEY не задан. Установите переменную окружения.")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", handleIndex)
	mux.HandleFunc("/api/chat", handleChat)
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"status":  "ok",
			"model":   model,
			"baseURL": baseURL,
			"hasKey":  apiKey != "",
		})
	})

	addr := ":" + port
	log.Printf("🚀 Web AI Chat запущен на http://localhost%s", addr)
	log.Printf("   Модель: %s", model)
	log.Printf("   Base URL: %s", baseURL)
	log.Fatal(http.ListenAndServe(addr, withCORS(mux)))
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(indexHTML))
}

type ChatRequest struct {
	Messages []openai.ChatCompletionMessage `json:"messages"`
	Stream   bool                           `json:"stream"`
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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid json"}`, http.StatusBadRequest)
		return
	}

	if len(req.Messages) == 0 {
		http.Error(w, `{"error":"messages required"}`, http.StatusBadRequest)
		return
	}

	// Prepend system prompt if not present
	messages := make([]openai.ChatCompletionMessage, 0, len(req.Messages)+1)
	hasSystem := false
	for _, m := range req.Messages {
		if m.Role == openai.ChatMessageRoleSystem {
			hasSystem = true
			break
		}
	}
	if !hasSystem && sysPrompt != "" {
		messages = append(messages, openai.ChatCompletionMessage{
			Role:    openai.ChatMessageRoleSystem,
			Content: sysPrompt,
		})
	}
	messages = append(messages, req.Messages...)

	config := openai.DefaultConfig(apiKey)
	config.BaseURL = baseURL
	client := openai.NewClientWithConfig(config)

	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()

	if req.Stream {
		streamChat(w, ctx, client, messages)
		return
	}

	// Non-streaming
	resp, err := client.CreateChatCompletion(ctx, openai.ChatCompletionRequest{
		Model:    model,
		Messages: messages,
	})
	if err != nil {
		log.Printf("OpenAI error: %v", err)
		http.Error(w, fmt.Sprintf(`{"error":"%s"}`, escapeJSON(err.Error())), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"content": resp.Choices[0].Message.Content,
		"model":   resp.Model,
		"usage":   resp.Usage,
	})
}

func streamChat(w http.ResponseWriter, ctx context.Context, client *openai.Client, messages []openai.ChatCompletionMessage) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}

	stream, err := client.CreateChatCompletionStream(ctx, openai.ChatCompletionRequest{
		Model:    model,
		Messages: messages,
		Stream:   true,
	})
	if err != nil {
		log.Printf("Stream error: %v", err)
		fmt.Fprintf(w, "data: {\"error\":%q}\n\n", err.Error())
		flusher.Flush()
		return
	}
	defer stream.Close()

	for {
		response, err := stream.Recv()
		if err == io.EOF {
			fmt.Fprintf(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}
		if err != nil {
			log.Printf("Stream recv error: %v", err)
			fmt.Fprintf(w, "data: {\"error\":%q}\n\n", err.Error())
			flusher.Flush()
			return
		}

		if len(response.Choices) > 0 {
			delta := response.Choices[0].Delta.Content
			if delta != "" {
				payload, _ := json.Marshal(map[string]string{"content": delta})
				fmt.Fprintf(w, "data: %s\n\n", payload)
				flusher.Flush()
			}
		}
	}
}

func escapeJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

const indexHTML = `<!DOCTYPE html>
<html lang="ru">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>AI Chat — Golang + Grok</title>
  <script src="https://cdn.jsdelivr.net/npm/marked/marked.min.js"></script>
  <script src="https://cdn.jsdelivr.net/npm/dompurify@3.1.6/dist/purify.min.js"></script>
  <style>
    :root {
      --bg: #0f0f12;
      --surface: #1a1a1f;
      --surface2: #242429;
      --border: #2e2e35;
      --text: #e8e8ed;
      --text-muted: #9898a6;
      --accent: #7c5cff;
      --accent-hover: #9478ff;
      --user-bg: #2a2150;
      --assistant-bg: #1e1e24;
      --danger: #ff5c5c;
      --success: #3dd68c;
    }
    * { box-sizing: border-box; margin: 0; padding: 0; }
    body {
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Helvetica Neue", Arial, sans-serif;
      background: var(--bg);
      color: var(--text);
      height: 100vh;
      display: flex;
      flex-direction: column;
    }
    header {
      padding: 12px 20px;
      background: var(--surface);
      border-bottom: 1px solid var(--border);
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
    }
    header h1 {
      font-size: 1.15rem;
      font-weight: 600;
      display: flex;
      align-items: center;
      gap: 8px;
    }
    header h1 span.logo {
      background: linear-gradient(135deg, #7c5cff, #00d4ff);
      -webkit-background-clip: text;
      -webkit-text-fill-color: transparent;
      font-weight: 700;
    }
    .status {
      font-size: 0.8rem;
      color: var(--text-muted);
      display: flex;
      align-items: center;
      gap: 6px;
    }
    .status .dot {
      width: 8px; height: 8px; border-radius: 50%;
      background: var(--danger);
    }
    .status.ok .dot { background: var(--success); }
    #chat {
      flex: 1;
      overflow-y: auto;
      padding: 20px;
      display: flex;
      flex-direction: column;
      gap: 16px;
      scroll-behavior: smooth;
    }
    .msg {
      max-width: 780px;
      width: 100%;
      margin: 0 auto;
      display: flex;
      gap: 12px;
      animation: fadeIn 0.25s ease;
    }
    @keyframes fadeIn {
      from { opacity: 0; transform: translateY(6px); }
      to { opacity: 1; transform: translateY(0); }
    }
    .msg.user { flex-direction: row-reverse; }
    .avatar {
      width: 36px; height: 36px; border-radius: 10px;
      display: flex; align-items: center; justify-content: center;
      font-size: 1.1rem; flex-shrink: 0;
      background: var(--surface2);
    }
    .msg.user .avatar { background: var(--accent); }
    .bubble {
      padding: 12px 16px;
      border-radius: 16px;
      line-height: 1.55;
      font-size: 0.95rem;
      word-wrap: break-word;
      overflow-x: auto;
    }
    .msg.user .bubble {
      background: var(--user-bg);
      border-bottom-right-radius: 4px;
    }
    .msg.assistant .bubble {
      background: var(--assistant-bg);
      border: 1px solid var(--border);
      border-bottom-left-radius: 4px;
    }
    .bubble pre {
      background: #0d0d10;
      padding: 12px;
      border-radius: 8px;
      overflow-x: auto;
      margin: 8px 0;
      font-size: 0.85rem;
    }
    .bubble code {
      font-family: "SF Mono", "Fira Code", Consolas, monospace;
      font-size: 0.88em;
    }
    .bubble p { margin: 0.4em 0; }
    .bubble p:first-child { margin-top: 0; }
    .bubble p:last-child { margin-bottom: 0; }
    .bubble ul, .bubble ol { margin: 0.5em 0; padding-left: 1.4em; }
    .bubble a { color: var(--accent-hover); }
    .typing {
      display: flex; gap: 4px; padding: 4px 0;
    }
    .typing span {
      width: 7px; height: 7px; background: var(--text-muted);
      border-radius: 50%; animation: bounce 1.2s infinite;
    }
    .typing span:nth-child(2) { animation-delay: 0.15s; }
    .typing span:nth-child(3) { animation-delay: 0.3s; }
    @keyframes bounce {
      0%, 60%, 100% { transform: translateY(0); }
      30% { transform: translateY(-5px); }
    }
    footer {
      padding: 12px 20px 20px;
      background: var(--surface);
      border-top: 1px solid var(--border);
    }
    .input-row {
      max-width: 780px;
      margin: 0 auto;
      display: flex;
      gap: 10px;
      align-items: flex-end;
    }
    textarea {
      flex: 1;
      background: var(--surface2);
      border: 1px solid var(--border);
      border-radius: 14px;
      padding: 12px 16px;
      color: var(--text);
      font-size: 0.95rem;
      font-family: inherit;
      resize: none;
      min-height: 48px;
      max-height: 160px;
      line-height: 1.4;
      outline: none;
      transition: border-color 0.2s;
    }
    textarea:focus { border-color: var(--accent); }
    textarea::placeholder { color: var(--text-muted); }
    button#send {
      width: 48px; height: 48px;
      border: none; border-radius: 14px;
      background: var(--accent);
      color: white;
      cursor: pointer;
      display: flex; align-items: center; justify-content: center;
      transition: background 0.2s, transform 0.1s;
      flex-shrink: 0;
    }
    button#send:hover:not(:disabled) { background: var(--accent-hover); }
    button#send:active:not(:disabled) { transform: scale(0.96); }
    button#send:disabled { opacity: 0.5; cursor: not-allowed; }
    .hint {
      max-width: 780px;
      margin: 8px auto 0;
      font-size: 0.75rem;
      color: var(--text-muted);
      text-align: center;
    }
    .empty {
      flex: 1;
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      gap: 12px;
      color: var(--text-muted);
      text-align: center;
      padding: 40px 20px;
    }
    .empty h2 {
      font-size: 1.4rem;
      color: var(--text);
      font-weight: 600;
    }
    .empty p { max-width: 360px; line-height: 1.5; }
    .examples {
      display: flex;
      flex-wrap: wrap;
      gap: 8px;
      justify-content: center;
      margin-top: 16px;
    }
    .examples button {
      background: var(--surface2);
      border: 1px solid var(--border);
      color: var(--text);
      padding: 8px 14px;
      border-radius: 20px;
      font-size: 0.85rem;
      cursor: pointer;
      transition: border-color 0.2s, background 0.2s;
    }
    .examples button:hover {
      border-color: var(--accent);
      background: var(--user-bg);
    }
  </style>
</head>
<body>
  <header>
    <h1><span class="logo">✦</span> AI Chat <small style="font-weight:400;color:var(--text-muted);font-size:0.85rem">· Golang + Grok</small></h1>
    <div class="status" id="status"><span class="dot"></span> <span id="statusText">проверка…</span></div>
  </header>

  <div id="chat">
    <div class="empty" id="empty">
      <h2>Привет! 👋</h2>
      <p>Это веб-чат на Go с моделью Grok (xAI). Задайте любой вопрос.</p>
      <div class="examples">
        <button onclick="ask('Объясни квантовые вычисления простыми словами')">Квантовые вычисления</button>
        <button onclick="ask('Напиши функцию на Go для быстрой сортировки')">Код на Go</button>
        <button onclick="ask('Придумай короткий рассказ про робота-повара')">Рассказ</button>
      </div>
    </div>
  </div>

  <footer>
    <div class="input-row">
      <textarea id="input" rows="1" placeholder="Напишите сообщение… (Enter — отправить, Shift+Enter — новая строка)" autofocus></textarea>
      <button id="send" title="Отправить">
        <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round">
          <line x1="22" y1="2" x2="11" y2="13"></line>
          <polygon points="22 2 15 22 11 13 2 9 22 2"></polygon>
        </svg>
      </button>
    </div>
    <div class="hint">Powered by xAI Grok · OpenAI-compatible API · streaming</div>
  </footer>

  <script>
    const chatEl = document.getElementById('chat');
    const inputEl = document.getElementById('input');
    const sendBtn = document.getElementById('send');
    const emptyEl = document.getElementById('empty');
    const statusEl = document.getElementById('status');
    const statusText = document.getElementById('statusText');

    let messages = []; // {role, content}
    let isGenerating = false;

    // Auto-resize textarea
    inputEl.addEventListener('input', () => {
      inputEl.style.height = 'auto';
      inputEl.style.height = Math.min(inputEl.scrollHeight, 160) + 'px';
    });

    inputEl.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault();
        send();
      }
    });

    sendBtn.addEventListener('click', send);

    function ask(text) {
      inputEl.value = text;
      send();
    }

    async function checkHealth() {
      try {
        const r = await fetch('/api/health');
        const d = await r.json();
        if (d.hasKey) {
          statusEl.classList.add('ok');
          statusText.textContent = d.model || 'ready';
        } else {
          statusText.textContent = 'нет API-ключа';
        }
      } catch {
        statusText.textContent = 'offline';
      }
    }
    checkHealth();

    function addMessage(role, content, isStreaming = false) {
      if (emptyEl) emptyEl.remove();

      const msg = document.createElement('div');
      msg.className = 'msg ' + role;
      const avatar = role === 'user' ? '👤' : '✦';
      msg.innerHTML = '<div class="avatar">' + avatar + '</div><div class="bubble"></div>';
      const bubble = msg.querySelector('.bubble');
      if (isStreaming) {
        bubble.innerHTML = '<div class="typing"><span></span><span></span><span></span></div>';
      } else {
        bubble.innerHTML = renderMarkdown(content);
      }
      chatEl.appendChild(msg);
      chatEl.scrollTop = chatEl.scrollHeight;
      return bubble;
    }

    function renderMarkdown(text) {
      try {
        const raw = marked.parse(text || '');
        return DOMPurify.sanitize(raw);
      } catch {
        return (text || '').replace(/</g, '&lt;').replace(/>/g, '&gt;');
      }
    }

    async function send() {
      const text = inputEl.value.trim();
      if (!text || isGenerating) return;

      isGenerating = true;
      sendBtn.disabled = true;
      inputEl.value = '';
      inputEl.style.height = 'auto';

      messages.push({ role: 'user', content: text });
      addMessage('user', text);

      const bubble = addMessage('assistant', '', true);
      let fullContent = '';

      try {
        const res = await fetch('/api/chat', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ messages, stream: true })
        });

        if (!res.ok) {
          const err = await res.json().catch(() => ({ error: res.statusText }));
          throw new Error(err.error || 'Ошибка сервера');
        }

        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        let buffer = '';

        bubble.innerHTML = '';

        const applyDelta = (text) => {
          if (!text) return;
          fullContent += text;
          bubble.innerHTML = renderMarkdown(fullContent);
          chatEl.scrollTop = chatEl.scrollHeight;
        };

        const consumeSSE = (chunk, flush) => {
          buffer += chunk;
          const lines = buffer.split(/\r?\n/);
          buffer = flush ? '' : (lines.pop() || '');
          for (const line of lines) {
            if (!line.startsWith('data:')) continue;
            const data = line.slice(5).trim();
            if (!data || data === '[DONE]') continue;
            let parsed;
            try {
              parsed = JSON.parse(data);
            } catch {
              continue;
            }
            if (parsed.error) throw new Error(parsed.error);
            if (typeof parsed.content === 'string') applyDelta(parsed.content);
          }
        };

        while (true) {
          const { done, value } = await reader.read();
          if (done) {
            consumeSSE(decoder.decode(), true);
            break;
          }
          consumeSSE(decoder.decode(value, { stream: true }), false);
        }

        if (!fullContent) {
          fullContent = '(пустой ответ)';
          bubble.innerHTML = renderMarkdown(fullContent);
        }
        messages.push({ role: 'assistant', content: fullContent });
      } catch (err) {
        bubble.innerHTML = '<span style="color:var(--danger)">Ошибка: ' + err.message + '</span>';
      } finally {
        isGenerating = false;
        sendBtn.disabled = false;
        inputEl.focus();
      }
    }
  </script>
</body>
</html>
`
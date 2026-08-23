# Web AI Chat на Golang

> **Актуально для разработки:** см. [DEVELOPMENT.md](DEVELOPMENT.md)  
> Рабочая ветка отладчика: `agent-debugger`. Этот README описывает ранний чат и частично устарел.

Простой и красивый веб-чат с моделью ИИ (Grok / любая OpenAI-compatible) на чистом Go.

## Возможности

- Современный тёмный UI
- Стриминг ответов (SSE)
- Поддержка истории диалога
- Markdown + подсветка кода
- Работает с **xAI Grok**, OpenAI, OpenRouter, Ollama и любым OpenAI-compatible API
- Один файл `main.go` + embed HTML

## Быстрый старт

### 1. Получите API-ключ

- **xAI Grok**: https://console.x.ai → API Keys  
  (рекомендуется, т.к. Grok отлично понимает русский)

### 2. Запуск

```bash
# Установите ключ
export XAI_API_KEY="xai-ваш-ключ"

# Опционально
export MODEL="grok-4.6"                    # или grok-4.5, grok-4-1-fast-reasoning и т.д.
export OPENAI_BASE_URL="https://api.x.ai/v1"
export PORT=8080
export SYSTEM_PROMPT="Ты полезный AI-ассистент..."

# Запуск
go run .
```

Откройте http://localhost:8080

### Альтернативные провайдеры

**OpenAI:**
```bash
export OPENAI_API_KEY="sk-..."
export OPENAI_BASE_URL="https://api.openai.com/v1"
export MODEL="gpt-4o-mini"
```

**OpenRouter:**
```bash
export OPENAI_API_KEY="sk-or-..."
export OPENAI_BASE_URL="https://openrouter.ai/api/v1"
export MODEL="x-ai/grok-4.6"
```

**Ollama (локально):**
```bash
export OPENAI_API_KEY="ollama"
export OPENAI_BASE_URL="http://localhost:11434/v1"
export MODEL="llama3.2"
```

## Структура

```
go-web-ai-chat/
├── main.go       # весь бэкенд + HTML
├── go.mod
├── go.sum
└── README.md
```

## API

| Метод | Путь         | Описание                  |
|-------|--------------|---------------------------|
| GET   | `/`          | HTML-интерфейс            |
| GET   | `/api/health`| Статус + модель           |
| POST  | `/api/chat`  | Чат (stream=true/false)   |

Пример запроса:

```json
{
  "messages": [
    {"role": "user", "content": "Привет!"}
  ],
  "stream": true
}
```

## Сборка бинарника

```bash
go build -o ai-chat .
./ai-chat
```

## Лицензия

MIT — используйте как хотите.

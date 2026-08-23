# Разработка LLM Lab / Agent Debugger

Документ для продолжения работы на другом компьютере и в **новой сессии агента**.  
Перед правками прочитай этот файл целиком. README.md устарел (описывает старый простой чат).

**Репозиторий:** `git@github.com:sizedru/ai-chat.git`  
**Текущая рабочая ветка:** `agent-debugger` (не `main`)  
**Сегодняшняя точка:** коммит с этим файлом на `origin/agent-debugger`

---

## 1. Что сказать агенту в новой сессии

Скопируй примерно так:

> Открой `DEVELOPMENT.md` в корне репозитория `ai-chat` / `go-web-ai-chat`. Работаем на ветке `agent-debugger`. Это исследовательская лаборатория чата + отдельный Agent Debugger. Большие фичи сначала обсуждаем, потом пишем. Не коммить `run.bat`, `.env`, `data/`, `*.exe`. После правок `web/index.html` нужна пересборка: HTML вшит в бинарник через `//go:embed`.

---

## 2. Что это за проект

Не «ещё один ChatGPT-клон», а **лаборатория для исследования LLM**:

- полный человекочитаемый лог запроса/ответа;
- сырые SSE-чанки + собранный `chat.completion`;
- usage / кэш / cost / effort;
- лампочки: что из истории уйдёт в следующий запрос;
- скриншоты как `image_url`;
- retry с версиями ответа 1, 2, 3 (в контекст идёт активная);
- отдельно — **Agent Debugger**: модель с tool `bash`, виртуальная оболочка (не реальный shell), breakpoints, interrupt.

Стек: **один Go-процесс** (`main.go`) + один HTML (`web/index.html`), без БД, без npm.

Провайдер — любой **OpenAI-compatible** `/v1/chat/completions`. Автор ходит через **OpenCodex** (локальный шлюз), не напрямую в xAI. Имена переменных по умолчанию как у SpaceXAI/xAI (`XAI_API_KEY`), но ключ часто `OPENCODEX_API_KEY`.

---

## 3. Git

```text
main            77f64a5   чат-лаборатория (без отладчика), совпадает с origin/main
agent-debugger  текущая   отладчик + виртуальный bash + диск; не сливать в main без спроса
```

```bash
git clone git@github.com:sizedru/ai-chat.git
cd ai-chat
git checkout agent-debugger
```

Коммиты и push — часто, по просьбе автора. PR в `main` не открывать, пока не попросили.

**Никогда не коммитить:**

| Путь | Почему |
|------|--------|
| `run.bat` | локальные ключи и URL |
| `.env`, `.env.*` | то же |
| `*.exe`, `ai-chat` | сборка |
| `data/` | сессии отладчика, сырые логи, могут быть огромными |

`.gitignore` это уже закрывает.

---

## 4. Запуск (Windows)

Нужен **Go 1.22+** (модуль `go 1.22.2`). `golang.org/x/net` запинен на **v0.33.0** — более новый x/net требовал Go 1.25.

Локальный запуск — `run.bat` (файл **не в git**, создать на новой машине):

```bat
@echo off
set OPENCODEX_API_KEY=ваш-ключ
set MODEL=имя-модели-у-шлюза
set OPENAI_BASE_URL=http://127.0.0.1:10100/v1
set SOCKS5_PROXY=off
go build -o ai-chat.exe .
if errorlevel 1 (
  echo Build failed
  pause
  exit /b 1
)
.\ai-chat.exe
```

Открыть http://localhost:8080

На предыдущей машине шлюз был `http://192.168.2.135:10100/v1` — на новой сети адрес другой.

**Важно:** HTML вшивается в exe. Поменяли `web/index.html` — снова `go build -o ai-chat.exe .` и перезапуск. F5 без пересборки покажет старый UI.

Linux/mac:

```bash
export OPENCODEX_API_KEY=...
export OPENAI_BASE_URL=http://127.0.0.1:10100/v1
export MODEL=...
go build -o ai-chat .
./ai-chat
```

---

## 5. Переменные окружения

| Переменная | Смысл |
|------------|--------|
| `XAI_API_KEY` / `OPENAI_API_KEY` | Bearer Authorization |
| `OPENCODEX_API_KEY` / `OCX_API_KEY` | заголовок `x-opencodex-api-key` (достаточно вместо Bearer) |
| `OPENAI_BASE_URL` | база, по умолчанию `https://api.x.ai/v1` |
| `MODEL` | дефолт из env; в UI выбирается из `/v1/models` |
| `PORT` | `8080` |
| `SYSTEM_PROMPT` | дефолт системного промпта чата |
| `SOCKS5_PROXY` | `socks5://host:port`; `off` / пусто — напрямую |
| `OPENAI_EXTRA_HEADERS` | JSON `{"Header":"value"}` или `Name: value; Other: value` |
| `OPENAI_HTTP_REFERER`, `OPENAI_X_TITLE` | для OpenRouter-подобных шлюзов |

Зелёная точка в шапке = health + есть креды (ключ или extra headers). Текст статуса — хост прокси, не имя выбранной модели.

---

## 6. Архитектура

```text
браузер  --SSE-->  Go :8080  --HTTP stream-->  OpenAI-compatible /v1
                      |
                      +-- GET/PUT /api/dbg --> data/debugger.json
                      +-- //go:embed web/index.html
```

| Метод | Путь | |
|-------|------|--|
| GET | `/` | UI |
| GET | `/api/health` | статус |
| GET | `/api/models` | список моделей провайдера |
| POST | `/api/chat` | стрим чата/агента, лимит тела 24 МБ (картинки) |
| GET/PUT | `/api/dbg` | сессии отладчика, лимит PUT 64 МБ |

Поток `/api/chat`: прокси читает SSE провайдера, наружу отдаёт свои события:

- `delta` — кусок текста
- `reasoning` — скрытое/видимое рассуждение
- `tool_calls` — снимок накопленных вызовов
- `meta` — usage, headers, `raw_events`, `request` (санитизированный), `tool_calls`, finish_reason
- `error`

`finish_reason=cancelled`, если клиент оборвал AbortController (`r.Context()`).

Claude Fable / Opus 4.6+ / Sonnet 4.6+ / Opus 5: effort мапится в `output_config.effort` + adaptive thinking, **без** `thinking.budget_tokens`. Fable часто не возвращает CoT (`reasoning_tokens: 0`), но effort влияет на длину и latency.

Картинки: OpenAI `content[]` + `image_url` data URL. Документы/PDF — **ещё не делали**. 404 `No endpoints found that support image input` у OpenRouter = у **этой модели** нет vision-эндпоинта, не «у OpenRouter нет картинок».

---

## 7. Режим «Чат»

Хранение: `localStorage` ключ `llm-lab-v1` (квота браузера ~5 МБ, картинки раздувают).

Смысл лампочек:

- лампа — пара вопрос+ответ в следующем запросе;
- Q — только текст вопроса (картинки не трогает);
- A — ответ ассистента;
- кадр — вложения.

Новый чат **не копирует** sampling с предыдущего (раньше наследовались `max_tokens: 2` и пустые ответы).

Retry: переотправка вопроса с историей *до него*, версии 1,2,3, в контекст идёт активная.

Тема: светлая по умолчанию, шрифты Inter + JetBrains Mono.

---

## 8. Режим «Отладчик»

Переключатель в шапке: Чат | Отладчик.  
Хранение: **диск** `data/debugger.json` (не localStorage). Старые сессии из `llm-lab-dbg-v1` при первом запуске мигрируют на диск.

Это **не замена чата**. Отдельный продукт внутри той же страницы.

### Поток агента

1. Внизу — **цель агента**, не чат. Enter = новый `role: user` и вызов модели.
2. Модели всегда передаётся tool `bash` (схема: `{ command }`) и системный промпт отладчика (`DBG_SYS` в `web/index.html`).
3. Модель может вернуть несколько `tool_calls` в одном ходе — это нормально, карточки раздельные.
4. Режим стопа:
   - `step` (дефолт) — пауза перед каждой командой;
   - `run` — выполнять, пока не совпадёт regex breakpoint; пустой regex = не останавливаться;
   - `вручную` — как step по tool.
5. На паузе: **Выполнить** (виртуальный bash) / **Подменить stdout** / **Пропустить**.
6. После закрытия всех *включённых* вызовов — **Отправить модели** (`role: tool` с `tool_call_id`). Само не уходит в `step`.
7. **Прервать поток** — как stop у агента: `role: tool` не шлётся, висящие `tool_calls` вычёркиваются из следующего запроса, можно писать новую цель. «Вернуть паузу» этого не заменяет (протокол всё равно требует tool-ответы).
8. Пока висит tool-loop, Enter внизу **заблокирован** (иначе новая цель ломает историю).

### Лампочки в отладчике

На шагах user / model / tool_call / tool_result. Выключенное не попадает в следующий запрос.

Если выключить часть параллельных tool: из запроса уходит **пара** (вызов + результат) с тем же `id`. Оставшиеся id стыкуются. Выключить все текущие tool = слать tool уже нечего, кнопка «Отправить модели» пропадает, можно новую цель.

### Виртуальный bash

Не настоящий OS. In-memory FS на сессию: `/home/agent`, `/tmp`.  
Команды: pwd cd ls cat echo printf mkdir touch rm rmdir mv cp head tail wc grep find whoami date uname env export unset test which basename dirname seq help, плюс простой `|` `>` `>>` `&&` `||` `;`.  
Нет сети, python, git, curl, реальных процессов. `yes` запрещён. Квоты: файл 64 КБ, FS 256 КБ, вывод 200 КБ.

### Логи

Один рендерер `renderLogs` для чата и отладчика:

1. таблицы (расшифровка, effort, токены, заголовки);
2. **собранный** `object: chat.completion` (склейка, не второй запрос к API);
3. **сырой SSE** — массив `chat.completion.chunk`.

В сыром потоке `"id": "1ed38d7b…"` у каждого чанка — id **всего completion**.  
Связка tool: `tool_calls[].id` = `call_…` в **первом** чанке вызова; дальше `"id": null` и куски `arguments`.  
В следующем запросе: у assistant — `tool_calls[].id`, у tool — **`tool_call_id`** (не `id`).  
Санитайзер лога запроса **должен** копировать `tool_calls` и `tool_call_id` (`sanitizeRequest` в `main.go`). Старые сохранённые снимки до этого фикса — без полей.

### Replay

Кнопка есть, логика **не реализована** — toast «следующим этапом». Это следующий крупный кусок: с шага N другая модель продолжает цепочку (слабая vs сильная).

---

## 9. Протокол tools vs «модель сама пишет JSON»

Два слоя:

1. **Сеть** генерирует имя функции из списка и аргументы (как локальная модель, которая просто печатала JSON без id).
2. **Chat Completions / шлюз** заворачивает это в `tool_calls[{id, type, function}]` и требует ответ `{role: tool, tool_call_id, content}`.

`call_…` почти всегда ставит **рантайм**, не «мысль модели». Id в первом дельте приходит целиком, аргументы стримятся. Локальный «просто JSON имени» — другой, более сырой режим (парсишь сам, id не нужны).

---

## 10. Соглашения с автором

- Большие фичи: **сначала обсуждение**, потом код.
- UI проверять по возможности в браузере (клики, не один скриншот). Если браузерных тулов нет — сказать, что не кликал.
- Не выдумывать биллинг OpenCodex.
- Не подключать реальный shell к bash-tool.
- Не тащить отладчик в `main`, пока не попросили merge.
- Частые commit + push на GitHub, ветка `agent-debugger`.
- Комментарии в коде короткие, без повествования «что я сейчас сделал».
- Ключи в чат агенту и в git не класть; пример `run.bat` без секретов.

---

## 11. Что уже сделано (ветка agent-debugger)

- Скелет отладчика, отдельный UI-режим.
- Живой вызов модели + pause на `tool_calls`.
- Виртуальный bash: выполнить / mock stdout / skip / править результат / вернуть паузу.
- Прервать поток; лампочки контекста.
- Собранный `chat.completion` в логах; ширина ленты отладчика как у чата.
- Сессии отладчика на диск `data/debugger.json`.
- `tool_calls` / `tool_call_id` в снимке запроса.

Чат на `main` (и в этой ветке тоже жив): лабораторные логи, effort, скриншоты, stop, retry+версии, SOCKS5, OpenCodex-заголовок.

---

## 12. Что делать дальше (приоритет)

1. **Replay с шага N другой моделью** — единственный явный «следующий этап» по отладчику. Обсудить контракт (что копируется, diff, с какого шага, лампы), потом кодить.
2. По желанию автора: чат тоже на диск (сейчас localStorage).
3. Документы/PDF вложения — позже, не vision-скрины.
4. Merge отладчика в `main` — только по явной просьбе.

---

## 13. Ловушки, которые уже ловили

- SSE в JS: реальные переводы строк, не `split('\\n')`.
- `go build -o ai-chat.exe .` — порядок флагов такой.
- Пустой ответ: `max_tokens: 2` / `finish_reason=length`; новый чат не копирует sampling.
- Fable: `reasoning_effort` без маппинга в `output_config` ничего не делает; CoT всё равно часто пустой.
- HTTP `Cache-Control: no-cache` ≠ prompt cache.
- OpenRouter image 404 — модель без vision endpoints.
- x/net новее v0.33 требует слишком новый Go.
- `go:embed` — забыл пересобрать exe = «правки HTML не видны».
- localStorage отладчика кончался на длинных SSE — поэтому диск.
- Пустой `role: assistant` в следующем запросе после tool — нормально, если модель не писала текст, только `tool_calls` (в логе должны быть `tool_calls`, не голый assistant).

---

## 14. Карта файлов

```text
main.go            прокси, SSE, Claude-effort, /api/dbg, embed
web/index.html     весь UI и логика чата + отладчик + vbash
go.mod / go.sum    Go 1.22.2, x/net v0.33.0
DEVELOPMENT.md     этот файл
README.md          устаревший обзор
run.bat            локальный, gitignore
data/debugger.json сессии отладчика, gitignore
```

Ключевой JS отладчика в `web/index.html`: `dbgCallModel`, `dbgMessages`, `dbgHasOpenToolRound`, `vbashExec`, `assembleCompletion`, `saveDbg` / `loadDbg`.

Ключевой Go: `handleChat`, `sanitizeRequest`, `accToolCallDeltas`, `applyReasoningForProvider`, `handleDbg`.

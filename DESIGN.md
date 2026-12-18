# wpass — design

A personal WhatsApp digest agent that runs **on an Android phone**. It reads your messages as a linked device, keeps them locally, and uses an LLM API to:

1. Summarize unread messages, or messages in a time range, in chronological order, and answer questions about them.
2. Write a daily brief.
3. Show both in a small, clear UI.

**What it's optimized for, in order:** battery, then memory, then simplicity. It keeps all three features.

---

## 0. The core decision: run only when needed

Usual bot design keeps a process running all day with a WhatsApp socket open. On a phone that means regular keep-alive pings that wake the radio, which is the main battery cost. It also means memory held all day. wpass doesn't do that.

**Why it can stop:** WhatsApp's server holds messages for a linked device while that device is offline, and delivers them when it reconnects. The same happens for read receipts and app-state changes such as "chat marked read". So a short connection that catches up and then disconnects loses nothing.

| When | Mode | What runs | How long |
|---|---|---|---|
| On battery, not in use (most of the day) | **Off** | **Nothing.** No process, socket, timer or wakelock. | — |
| On battery, you open wpass | **Session** | Connect → catch up on queued messages → show the app → disconnect 3 min after the app leaves the screen | while in use |
| Charging + online | **Docked** | Always connected: messages arrive live, the UI is ready instantly, the brief is written at `brief_at`, maintenance runs. Exits within a minute of unplugging. | while plugged in |

- **The rule:** stay connected only when the charger pays for it. On battery, run only while you're looking at it.
- **Idle cost on battery: zero.** Overnight charging empties the server-side queue every day, and opening wpass also catches up, so there is no need for any other background sync.
- **Heavy work happens on the charger.** The brief's LLM calls, which also fill the per-chat summary cache that daytime summaries reuse, plus deleting old messages and `VACUUM`, all run while docked. Daytime sessions mostly read results that are already there.
- **Cost:** the first open after a long gap takes a few seconds to catch up. The UI shows what's already stored straight away and updates as new messages arrive.
- **To check during P0 (§10):** how long WhatsApp keeps the offline queue for a linked device. Messages are expected to be kept for days. Daily catch-up is well inside that.
- **Side benefits of short, passive sessions:**
  - wpass **never** announces itself as "online", so your phone keeps showing its normal notifications.
  - It **never** sends read receipts, so senders see no blue ticks and the phone's unread counts are untouched.

---

## 1. Platform and stack

| Choice | Why |
|---|---|
| **Android app** | iOS suspends background apps and has no way to run user jobs like this. On iOS, wpass would need a server you host, with the phone only as a viewer. |
| **Go + whatsmeow core** | whatsmeow is the WhatsApp library itself, with no wrapper layer. The core is built into the app as a library with `gomobile bind` (arm64 only). |
| **Kotlin shell, Android framework only** | No AndroidX, Compose, WorkManager, coroutines or Play services. Each of those adds megabytes of APK and startup work for features this app doesn't use. |
| **`modernc.org/sqlite`** | Pure Go, so it cross-compiles with `CGO_ENABLED=0` and needs no Android NDK. |
| **The rest is Go's standard library** | `net/http` for the LLM client, `encoding/json`, `log/slog`. |

**Dependencies:** only whatsmeow (and what it pulls in) and modernc sqlite. Each extra library adds binary size, startup work and long-term upkeep, so any new one needs a written reason.

---

## 2. Delivery: a native Android app

**Short answer: an app is not heavier, if it's built this way.** Compared with Termux it's lighter, because it removes things: Termux, the local web server, the token auth and the browser tab.

| | Termux + browser | App + WebView | **App, native views (chosen)** |
|---|---|---|---|
| Install size | Termux + packages, 100 MB+ | ~10–12 MB | **~8–10 MB** (almost all of it the Go core) |
| RAM when active (estimate, measure) | Termux process + shell + binary + browser tab | + a WebView renderer process, ~50 MB+ | **one process: ART baseline (~15–25 MB, partly shared with the system) + Go heap (≤ 32 MB)** |
| RAM / battery when off | 0 | 0 | **0** (Android only starts the process for the launcher, the job or the service) |
| Local network listener | yes, needs token auth | yes | **none**: Kotlin calls Go directly |
| Detecting unplug | polls `termux-battery-status` | broadcast | **broadcast, no polling** |

**What would make it heavy, so it's banned:** Jetpack Compose, AndroidX and WorkManager, Kotlin coroutines and Flow, WebView, Firebase and Play services, image libraries.

**App components** (Android framework classes only):

| Component | Role |
|---|---|
| `MainActivity` | The UI (§11). Tells the core when the screen is visible or not (`ui` reason). |
| `DockJob` (`JobService`) | Periodic job with **requires charging + network** constraints. It starts `DockService` and returns. |
| `DockService` (foreground service) | Holds the `power` reason while charging. It registers a runtime receiver for `ACTION_POWER_DISCONNECTED` and stops itself on unplug. It shows the one notification Android requires: "wpass · syncing while charging". |
| Brief notification | Posted by `DockService` when the brief is ready. |

**Android rules to plan for:**
- **Foreground service type.** Android 14+ requires one. `dataSync` is capped at about 6 h per 24 h on Android 15+, which is too short for overnight. Use `specialUse`, which is fine for a sideloaded app, or `remoteMessaging`. **Check this in P0.**
- **Starting a foreground service from the background** (from the job) is blocked on Android 12+ unless the app is **exempt from battery optimization**. Setup asks for that exemption once. It costs nothing, because wpass doesn't run on battery anyway.
- **Install by sideloading the APK.** Play Store policy is hostile to unofficial WhatsApp clients.

**Development:** `cmd/wpass` is a small Mac CLI on the same Go core (`pair`, `sync`, `summarize`, `ask`, `brief`). It's for building and debugging the core without a phone, and it isn't shipped.

---

## 3. Process model

Android owns the process. The Go core owns the WhatsApp connection, based on a small set of **reasons to stay connected**:

| Reason | Added when | Removed when |
|---|---|---|
| `ui` | `MainActivity` becomes visible | 3 min after it's no longer visible |
| `power` | `DockService` starts | unplug broadcast → `DockService` stops |
| `work` | a brief or LLM call is in progress | it finishes (so unplugging never cuts off a brief halfway) |

**When the set becomes empty:**
1. The core flushes, disconnects and closes the database.
2. It calls `debug.FreeOSMemory()` to hand the Go heap back to the system.
3. Android reclaims the idle process whenever it wants to.

- Plugging in while the app is open just adds `power`.
- Unplugging while the app is open drops back to a session.
- There's one process, so there's exactly one core and no lock files.

**The catch-up step**, done on every connect:

```
connect → wait for OfflineSyncCompleted (cap: 30 s) → app-state patches applied → ready
```

- **Session mode** (on battery): whatsmeow's automatic reconnect is **off**.
- **Docked mode:** auto-reconnect is **on**.

**The brief while docked.** It's written once a day at `brief_at` (default 06:00) and covers everything since the last brief. If the phone isn't charging at `brief_at`, it's written at the next dock after that time. It uses one `time.Timer` and doesn't poll.

---

## 4. Architecture

Five Go packages and a Kotlin shell of about 6 files. Every package earns its place by owning a dependency or a decision.

```
internal/store/       SQLite + the types Message, Chat, Scope; whatsmeow's tables share the file;
                      the slog handler that writes events (§13)
internal/wa/          connect, catch-up, pair, event → store.Message, read-state
internal/llm/         Provider interface, openaicompat (net/http), fake (tests)
internal/digest/      Summarize, Ask, Brief; transcript; chunking; prompts (embedded)
mobile/               the gomobile API: Core (reasons, wiring) + JSON-string methods (§11)
cmd/wpass/            Mac dev CLI on the same core (not shipped)
android/              Kotlin shell: MainActivity, DockJob, DockService, 3 views, Markdown → Spannable
```

**Import rules** (one test enforces them):

- `store` imports nothing from this repo.
- `wa` imports only `store`. whatsmeow types never leave `wa`.
- `digest` imports only `store` and `llm`.
- `mobile` and `cmd/wpass` connect the pieces. They're the only places that import everything.
- Kotlin sees only the `mobile` API. It never sees a Go type beyond strings and the listener.

**Interfaces only where something actually varies.**
- `llm.Provider`: the provider isn't chosen, and tests need a fake.
- `mobile.Listener`: implemented in Kotlin, because Go has to call back into the app (§11).

Everything else is concrete. A second message source would be a sibling package of `wa` that writes `store.Message`.

**How to add a feature:**
- Write a function in `digest/`, or in a new `internal/<feature>/` under the same rules.
- Add one `mobile` method and one view.
- Add one migration if it needs storage.
- State which mode runs it. Expensive work goes in **Docked**. New long-running processes, timers or polling aren't allowed.

---

## 5. Memory budget

**Targets (measure them, §12):**
- Go heap ≤ 32 MB, enforced by `GOMEMLIMIT`
- whole app process under ~50 MB PSS in a session, and under ~60 MB while docked and writing the brief (Android's ART runtime adds ~15–25 MB, partly shared with the system; measure with `dumpsys meminfo`)
- 0 when off

| Lever | Setting |
|---|---|
| Go runtime | `GOMEMLIMIT=32MiB`. Leave `GOGC` at its default, because a lower value burns CPU, which costs battery. `GOMAXPROCS=2`, so fewer threads and fewer cores woken. |
| SQLite | One file and one connection for both our tables and whatsmeow's. `cache_size=-1024` (1 MB), `mmap_size=0`, `temp_store=FILE`. |
| History sync | Ask WhatsApp for little history at pairing (`HistorySyncConfig`: 7 days, no full sync). Decode → insert → release **one chunk at a time**. |
| Media | Never downloaded. Captions only, e.g. `[image: caption]`. |
| Events | Handlers only for message, receipt, mark-read, history sync and connection state. Everything else is dropped. |
| Transcripts | Streamed from database rows into one reused buffer, one chunk at a time. |
| Binary | `-trimpath -ldflags="-s -w"`, loaded into memory only as needed. **No UPX**, which unpacks the whole binary into RAM. |

---

## 6. Power budget

| Lever | Setting |
|---|---|
| Radio, on battery | No socket when off. One catch-up per session and no auto-reconnect. LLM calls reuse one connection. |
| Radio, docked | Socket open with auto-reconnect, paid for by the charger. |
| Scheduling | The only scheduled thing is the charging + network job. Android never starts it on battery or without a connection, so no wake-up is wasted. |
| Expensive work | LLM work for the brief, the per-chat summary cache, retention and `VACUUM` run **only while docked** (§0). |
| Flash writes | Each catch-up and each history chunk goes in **one transaction**. WAL with `synchronous=NORMAL`. |
| CPU | Nothing polls: the UI updates through `ChatsChanged()` and after each action, and unplugging arrives as a broadcast. The `ui` timer is one `time.AfterFunc`, and the brief is one `time.Timer`. |
| Tokens = data = radio time | Compact transcripts and a result cache (§8). Nothing already summarized is sent again. |
| UI | Native views. No WebView renderer process and no browser tab. Refresh happens on `ChatsChanged()` only while visible; nothing polls. |

---

## 7. WhatsApp adapter (`internal/wa`)

- **Pairing:** `wpass pair` uses whatsmeow's pair-with-phone-number. A QR can't be scanned from the same phone that shows it.
- **Ingest:** messages are buffered and written in one transaction when the catch-up finishes, every 200 messages, or every 5 s while live. History sync is written one chunk per transaction.
- **Read state** (this defines "unread"). Each chat stores a `read_at` time:
  - It moves forward with your own outgoing message.
  - It moves forward with a `read-self` receipt, meaning you read the chat on the phone.
  - It moves forward when app-state sync reports `MarkChatAsRead`; marking a chat unread clears it.
  - The history-sync `unreadCount = n` sets it to the (n+1)-th newest incoming message.
  - Messages from others after `read_at` are unread.
- **Identity:** each person has two IDs, a phone-number JID and a LID (a private per-account ID). The adapter maps LIDs to phone JIDs with whatsmeow's own LID store and always writes the phone JID, so there's one chat per person.
- **Edits and deletes:** an edit overwrites the text. A delete-for-everyone deletes the row.
- **Never sent:** presence, read receipts, typing indicators.

---

## 8. Digest engine (`internal/digest`)

```
Scope → rows → compact transcript (streamed, chunked) → one "list" request per chunk
      → parse into a structured Summary → dates fixed from the transcript → merged in code
```

- **Compact transcript:** `## Chat`, then `-- Wed 16 Dec --` once per day, then `[14:05] Asha: …` (about 43 characters, ~11 tokens per message). Consecutive messages from one sender are merged, first names only.
- **Structured summary** (`Summary{Needs, Chats[{Chat, Items[{At, Who, Text}]}]}`):
  - The model writes `- HH:MM Name: event` lines under `## Chat` headings, plus `## Needs you`.
  - The app parses them, then **takes each item's date from the transcript** by matching chat + HH:MM. Models mis-copy dates; times they copy reliably.
  - Parts of a long range are **merged in code**: no merge request, so length costs no extra requests and the merge can never overflow.
  - The UI pins "Needs you", then shows By chat (collapsible timelines) or one Timeline across chats under date chips. Partial results stream in through `Listener.Progress`.
- **Free-tier sizing (Groq: 8k tokens per request-minute, 100 requests/day):**
  - The request budget is `ContextTokens × 1.2` characters (~9.6k for 8000).
  - A "too large" (413) answer halves what was actually sent and **remembers** the size that worked.
  - The adapter reads `x-ratelimit-*` headers and waits for the token window instead of being refused, and fails fast on the daily cap.
  - Measured: 1,500 messages ≈ 65k characters, which comes to one request per ~9k-character chunk.
- **Cache:** each chunk's list is cached by its content, and shared by summaries, questions about large ranges and the brief.
- **Ask:** small scopes send the transcript; large ones send the cached structured summary (newest items kept if it must be trimmed).
- **Brief:** one request when the period fits in one chunk; otherwise the cached lists plus one request.

---

## 9. LLM port (`internal/llm`)

```go
type Provider interface {
    Complete(ctx context.Context, system string, turns []Turn) (Response, error) // Response{Text, InTok, OutTok}
}
```

- **`openaicompat`** is one file that calls `POST {base_url}/chat/completions` with `net/http` and `encoding/json`. It covers OpenAI, Mistral, Gemini (its compatible endpoint), Groq, OpenRouter, DeepSeek and Ollama.
- **Other providers** are another file implementing the same one-method interface. Hints and options get added only when a second provider needs them.
- **Errors:** `ErrContextTooLong` makes `digest` split the input into smaller chunks. A 429 or 5xx error is retried twice with backoff. Everything else goes to the UI as a short message.
- **No streaming and no SDK.** Token counts appear in the log line.

---

## 10. Storage (`internal/store`)

One SQLite file holds whatsmeow's `whatsmeow_*` tables plus these four:

| Table | Columns |
|---|---|
| `chats` | id PK, name, read_at (a group is any id ending `@g.us`, so no column for it) |
| `messages` | (chat, id) PK, at, sender, name, from_me, text; `WITHOUT ROWID`; index (chat, at) |
| `results` | key PK, text, at (briefs are results with key `brief:<date>`) |
| `events` | id PK, run, at, level, name, attrs (JSON). Capped; see §13 |

- **Migrations:** a Go slice of SQL strings, with `PRAGMA user_version` tracking which have run. No migration table and no migration files.
- **Retention**, run while docked: messages older than 30 days, and results older than 7 days except briefs, are deleted. `VACUUM` runs monthly.
- **Encryption at rest:** handled by Android file encryption and the app-private folder.

---

## 11. Core API and UI

**There's no HTTP server.** Kotlin calls the Go core in the same process through `gomobile bind`. Data crosses the boundary as JSON strings, which keeps the exported surface to the simple types gomobile supports.

```go
// package mobile
func Start(dataDir string, l Listener) error
func SetReason(name string, on bool)            // "ui", "power"
func Pair(phone string) (code string, err error)
func Chats() string                             // [{id,name,unread,last_at}]
func Digest(scopeJSON string) (string, error)   // {text,count}
func Ask(reqJSON string) (string, error)        // {scope,question,history} -> {text}
func Briefs() string
func Debug() string                             // §13.4
func GetSettings() string
func SaveSettings(json string) error

type Listener interface {                       // implemented in Kotlin
    ChatsChanged()                              // refresh the list if it's visible
    BriefReady(text string)                     // post the notification
    WantStop()                                  // reasons empty: stop DockService if running
}
```

Calls that can block (`Digest`, `Ask`, `Pair`) run on a single background `Thread` in Kotlin. That's an Android framework thread, not coroutines.

**Settings:** one small screen with provider URL, model, API key and brief time. They're stored in the app-private folder. The key is written in but never shown again.

**Security, and what being an app removes:**
- There's no listening socket, so there's no token, no CORS and no port for other apps to reach.
- Data lives in the app-private folder, protected by Android's file encryption.

**UI:** native framework views (`ListView`, `TextView`, `EditText`), with no WebView or Compose. Three screens:
1. **Chats:** unread badges and a filter. Tapping a chat opens it with scope chips (Unread · 24h · 7d · custom), a Summarize button, and a question box under the result.
2. **Briefs.**
3. **Settings,** with a **Debug** tab (§13.4).

Markdown (headings, bullets, bold) is rendered to a `SpannableString` in about 40 lines. It follows the system's light or dark mode and works offline from stored data.

---

## 12. Engineering basics

- **Config:** validated at startup. The app fails fast with a clear message.
- **Logging and debugging:** see §13.
- **Errors:** wrapped with `%w`. `mobile` turns them into short user-facing messages.
- **Context:** everything that does I/O takes a `context.Context`. The catch-up has a 30 s timeout and LLM calls 90 s. When the reasons become empty, or the service is destroyed, it finishes or abandons current work, flushes and disconnects.
- **Tests:** one test file per package.
  - `store`: unread logic and retention.
  - `wa`: recorded event fixtures.
  - `digest`: uses the fake LLM and a temporary database.
  - One more test checks the import rules.
- **Build:** `GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w"`.
- **Measure on the device:** peak memory, catch-up time and LLM usage come from the `run.end` and `llm.call` events (§13). Battery use comes from `dumpsys batterystats` over 24 h. Any change that misses the §5 targets needs a written reason.

---

## 13. Observability

It runs on a phone, not on a Mac, so problems have to be visible **after the fact**, on the device, with nothing sent anywhere. It adds no new package, no new library and no background work.

### 13.1 One event log, in the database that already exists

- **One `slog.Handler`** (~50 lines, in `store`) writes to two places:
  - **logcat** (gomobile sends Go's stderr there, tag `GoLog`)
  - the **`events` table**: `INFO` and above only
- **No log file and no rotation code.**
  - The cap is applied at `run.start`: keep the last 2,000 rows and 14 days. That's one `DELETE`.
  - Each session writes about 10 rows. Writes are batched with the message writes, so they add no extra flushes to storage.
- **Every row carries `run`,** the run's start time, so one session's events read as a single story.
- **`DEBUG`** goes to logcat only, and only when `config.json` has `"debug": true`. That also turns on whatsmeow's own log, which is noisy, so it stays off normally.

### 13.2 A fixed event catalogue

There's no free-form logging. New events get added here.

| Event | Attributes |
|---|---|
| `run.start` | mode, version, reasons |
| `run.end` | exit reason, duration, **peak RSS** (`VmHWM`), messages in, LLM calls, errors |
| `wa.connect` / `wa.disconnect` | cause, reconnect count |
| `wa.catchup` | messages, ms, timed out? |
| `wa.history` | chunk, messages |
| `power` | plugged / unplugged |
| `llm.call` | kind, input chars, output chars, tokens (if the provider reports them), ms, status |
| `brief` | chats, messages, from_cache, ms |
| `error` | where, error text |
| `crash` | stack trace (see 13.3) |

- **Privacy rule:** message text, names and phone numbers are **never** written to events.
- Chats appear only as a short hash, so a debug report is safe to paste anywhere.
- `run.end` and `llm.call` double as the measurements for the §5 and §6 targets. There are no separate metrics.

### 13.3 Crashes

- A panic in a goroutine can't safely write to SQLite. So at startup, `debug.SetCrashOutput` (in Go's standard library) points crash output at `crash.txt`.
- On the next start, if `crash.txt` exists, it's stored as a `crash` event and the file is deleted.
- Every goroutine wpass starts recovers its panics into an `error` event, then shuts down cleanly.

### 13.4 Looking at it

- **Debug tab** (under Settings) reads `Debug()`, which returns:
  - **Status:** mode, reasons to stay connected, connected?, last catch-up, last brief, database size, version, settings with the key hidden
  - **Recent runs:** one line per `run.end`, showing mode, duration, peak RSS, messages in, LLM calls and errors
  - **Events:** the last 200, filterable by level and run
  - **Copy report:** puts status + the last 3 runs' events on the clipboard as text
- **From the Mac,** with no extra code:
  - **Live stream:** `adb logcat -s GoLog wpass`
  - **Database:** `adb shell run-as <pkg> cat files/wpass.db > wpass.db` on a debug build, then open it with `sqlite3` on the Mac
  - **Reproduce without the phone:** the `cmd/wpass` dev CLI runs the same core on the Mac
- **Profiles:** heap and goroutine profiles need a **debug APK** (`-tags debug`). It starts `net/http/pprof` on `127.0.0.1` inside the app, reached from the Mac with `adb forward` plus `go tool pprof`. Release builds have no pprof and no listener.

### 13.5 Cut on purpose

- **Remote telemetry and crash-reporting SDKs** (Sentry, Firebase): they send data off the phone, add size, and wake the radio.
- **Metrics backends and Prometheus endpoints:** `run.end` already summarizes each run.
- **Tracing:** with one process and one user, `run` is enough to group events.
- **Log files and rotation:** the capped table does the same job.

---

## 14. Roadmap

| Phase | Scope |
|---|---|
| **P0** | Go core + `cmd/wpass` dev CLI. Android app: `MainActivity` (Chats, Briefs, Settings/Debug), `DockJob`, `DockService`, pairing code, catch-up + 7-day history, read-state, summarize, ask, brief + notification, `openaicompat`, retention, events + crash capture. **Check:** how long the offline queue lasts, the foreground service type and starting it from the background on Android 14/15, and the memory and battery targets. |
| **P1** | Brief order puts chats where you were mentioned or asked something first, plus whatever the measurements show is needed |

### Cut on purpose

These would cost memory, battery or complexity without adding a capability:

- **Runtime:** a connection open on battery, polling, a resident scheduler, an event bus, Termux
- **App:** HTTP server + token auth, WebView, Compose, AndroidX/WorkManager, coroutines, Play services/Firebase, an x86/armv7 build
- **Data:** a separate types package, a search index, a usage table, a migration table, extra columns that can be derived
- **Dependencies:** an LLM SDK, config, routing or logging libraries, SQLCipher, UPX
- **Other:** a log file, downloading media, streaming answers

---

## 15. Decisions (settled)

| Question | Decision | Effect on the design |
|---|---|---|
| Platform | **Android only** | No iOS viewer and no hosted server. |
| LLM | **OpenAI-compatible adapter first** | `base_url`, `model`, `api_key` in `config.json`. |
| Brief timing | **Only while charging** | Written while docked at `brief_at` (default 06:00), or at the next dock after it. It covers everything since the last brief. |
| Charging behaviour | **Always connected while charging** | Docked mode (§0, §3): live messages, an instant UI, and all heavy work moved onto charger power. Exits on unplug. |
| Retention | **30 days** | Deleted while docked. |
| Scope | **Barebones** | Five Go packages, two Go dependencies, four tables, a framework-only Kotlin shell (§4, §14 "Cut on purpose"). |
| Delivery | **Native Android app** | A Go core built into the app with gomobile, native views, `JobService` + foreground service while charging, sideloaded APK, no local server (§2, §11). |
| Observability | **On-device, minimal** | One capped `events` table, a fixed event catalogue, crash capture, a Debug tab and adb for access from the Mac. Nothing leaves the phone (§13). |

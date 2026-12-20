# whiplash
personal whatsapp agent: Whiplash

An Android app that reads your WhatsApp as a linked device and keeps everything on the phone. It
summarizes unread messages or a date range in chronological order, answers questions about them,
and writes a daily brief while the phone charges. Design: [DESIGN.md](DESIGN.md).

**Stack:** Go core (whatsmeow, pure-Go SQLite, any OpenAI-compatible LLM; Groq's free tier by default),
built into a framework-only Kotlin app with gomobile. No AndroidX, no WebView, nothing runs on battery while idle.

## Build

Needs Go, JDK 17, Gradle, and the Android SDK + NDK.

```sh
export ANDROID_HOME=... ANDROID_NDK_HOME=$ANDROID_HOME/ndk/<version>
./build.sh                                  # tests, then the Go core -> android/app/libs/wpass.aar
cd android && gradle assembleRelease        # -> app/build/outputs/apk/release/app-release.apk
```

Mac dev CLI on the same core: `go run ./cmd/wpass -data ./data help`.

## Tests

`go test ./...` runs offline. Live checks against a real provider are skipped unless you set a key:

```sh
WPASS_LLM_KEY=... WPASS_LLM_URL=https://api.groq.com/openai/v1 \
WPASS_LLM_MODEL=openai/gpt-oss-120b WPASS_LLM_REASONING=low go test -run Live -v ./internal/digest
```

The API key is entered in the app's Settings and never stored in the repo.

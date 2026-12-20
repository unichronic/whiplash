package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOpenAICompat(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("bad request %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var req chatReq
		json.NewDecoder(r.Body).Decode(&req)
		switch req.Messages[1].Content {
		case "flaky":
			if calls == 1 {
				w.WriteHeader(503)
				return
			}
		case "huge":
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"This model's maximum context length is 8192 tokens"}}`))
			return
		case "tpm":
			w.WriteHeader(413)
			w.Write([]byte(`{"error":{"message":"Request too large for model on tokens per minute (TPM): Limit 8000, Requested 24452"}}`))
			return
		case "empty":
			w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"length"}]}`))
			return
		case "daily":
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(429)
			return
		case "cutoff":
			w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"- 10:00 Asha: half a li"},"finish_reason":"length"}]}`))
			return
		case "bad":
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"invalid key"}`))
			return
		}
		w.Header().Set("X-Ratelimit-Remaining-Requests", "42")
		w.Header().Set("X-Ratelimit-Remaining-Tokens", "100")
		w.Header().Set("X-Ratelimit-Reset-Tokens", "150ms")
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":" hi "},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":12,"completion_tokens":3}}`))
	}))
	defer srv.Close()
	p := &OpenAICompat{BaseURL: srv.URL + "/v1/", Model: "m", Key: "k", Backoff: time.Millisecond}
	ctx := context.Background()

	r, err := p.Complete(ctx, "sys", []Turn{{Role: "user", Text: "hello"}})
	if err != nil || r.Text != "hi" || r.InTok != 12 || r.OutTok != 3 || r.RequestsLeft != 42 {
		t.Fatalf("%+v %v", r, err)
	}
	// Only 100 tokens left in this minute: the next request waits for the window (150ms) instead of failing.
	t0 := time.Now()
	if _, err := p.Complete(ctx, "sys", []Turn{{Role: "user", Text: "hello"}}); err != nil || time.Since(t0) < 150*time.Millisecond {
		t.Fatalf("pacing: %v after %v", err, time.Since(t0))
	}
	if _, err := p.Complete(ctx, "sys", []Turn{{Role: "user", Text: "daily"}}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("daily cap must fail fast, got %v", err)
	}
	calls = 0
	if r, err := p.Complete(ctx, "sys", []Turn{{Role: "user", Text: "flaky"}}); err != nil || calls != 2 || r.Text != "hi" {
		t.Fatalf("retry: %+v %v calls=%d", r, err, calls)
	}
	if _, err := p.Complete(ctx, "sys", []Turn{{Role: "user", Text: "huge"}}); !errors.Is(err, ErrContextTooLong) {
		t.Fatalf("want ErrContextTooLong, got %v", err)
	}
	if _, err := p.Complete(ctx, "sys", []Turn{{Role: "user", Text: "tpm"}}); !errors.Is(err, ErrContextTooLong) {
		t.Fatalf("413 must mean 'send less', got %v", err)
	}
	if _, err := p.Complete(ctx, "sys", []Turn{{Role: "user", Text: "empty"}}); !errors.Is(err, ErrEmpty) {
		t.Fatalf("empty output must be an error (never cached as a summary), got %v", err)
	}
	if _, err := p.Complete(ctx, "sys", []Turn{{Role: "user", Text: "cutoff"}}); !errors.Is(err, ErrContextTooLong) {
		t.Fatalf("a cut-off answer must mean 'send less', got %v", err)
	}
	calls = 0
	if _, err := p.Complete(ctx, "sys", []Turn{{Role: "user", Text: "bad"}}); err == nil || calls != 1 {
		t.Fatalf("auth errors must not retry: %v calls=%d", err, calls)
	}
	if _, err := (&OpenAICompat{}).Complete(ctx, "s", []Turn{{Role: "user", Text: "x"}}); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
}

func TestImagesAndTranscribe(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chat/completions":
			json.NewDecoder(r.Body).Decode(&got)
			w.Write([]byte(`{"choices":[{"message":{"content":"1. a cat"},"finish_reason":"stop"}]}`))
		case "/audio/transcriptions":
			if r.FormValue("model") != "whisper" {
				t.Errorf("model %q", r.FormValue("model"))
			}
			f, h, err := r.FormFile("file")
			if err != nil || h.Filename != "v.ogg" {
				t.Errorf("file: %v", err)
				return
			}
			b, _ := io.ReadAll(f)
			if string(b) != "OGG" {
				t.Errorf("audio %q", b)
			}
			w.Write([]byte(`{"text":" hello there "}`))
		}
	}))
	defer srv.Close()
	o := &OpenAICompat{BaseURL: srv.URL, Model: "vision"}
	if _, err := o.Complete(context.Background(), "sys", []Turn{{Role: "user", Text: "describe", Images: []string{"data:image/jpeg;base64,AAA"}}}); err != nil {
		t.Fatal(err)
	}
	parts := got["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if len(parts) != 2 || parts[1].(map[string]any)["image_url"].(map[string]any)["url"] != "data:image/jpeg;base64,AAA" {
		t.Fatalf("image parts: %v", parts)
	}
	w := &OpenAICompat{BaseURL: srv.URL, Model: "whisper"}
	if text, err := w.Transcribe(context.Background(), []byte("OGG"), "v.ogg"); err != nil || text != "hello there" {
		t.Fatalf("%q %v", text, err)
	}
}

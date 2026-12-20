// Package llm is the one seam with a real choice behind it: the provider.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Turn struct {
	Role   string // "user" or "assistant"
	Text   string
	Images []string // data: URLs, for vision models; sent after Text
}

type Response struct {
	Text          string
	InTok, OutTok int // 0 when the provider doesn't report them
	RequestsLeft  int // from x-ratelimit-remaining-requests; -1 when not reported
}

type Provider interface {
	Complete(ctx context.Context, system string, turns []Turn) (Response, error)
}

var (
	ErrContextTooLong = errors.New("input too long for the model")
	ErrRefused        = errors.New("the model declined this request")
	ErrNotConfigured  = errors.New("LLM provider not configured: set base URL, model and key in Settings")
	ErrEmpty          = errors.New("the model returned no text; for reasoning models set reasoning effort to low")
	ErrRateLimited    = errors.New("AI provider limit reached")
	// ErrTruncated is a kind of ErrContextTooLong: the answer, not the input, hit a limit.
	ErrTruncated = fmt.Errorf("%w: answer cut off at the output limit", ErrContextTooLong)
)

// OpenAICompat speaks POST {BaseURL}/chat/completions, which OpenAI, Mistral,
// Gemini (compat endpoint), Groq, OpenRouter, DeepSeek and Ollama all accept.
type OpenAICompat struct {
	TranslateAudio      bool // Transcribe returns English whatever was spoken
	BaseURL, Model, Key string
	// ReasoningEffort ("low", "medium", "high") is sent only when set. Reasoning
	// models (gpt-oss, o-series, Qwen3) otherwise spend the output budget thinking.
	ReasoningEffort string
	HTTP            *http.Client
	Backoff         time.Duration // base retry delay; 0 means 2s

	// Free tiers limit tokens per minute. The x-ratelimit-* headers say what's
	// left, so the next request waits for the window instead of being refused.
	mu       sync.Mutex
	tokLeft  int // 0: unknown
	tokReset time.Time
	reqLeft  int // 0: unknown, else requests left + 1
}

// RequestsLeft is what the provider last said remains of its request quota
// (per day on Groq's free tier), or -1 if it hasn't said.
func (o *OpenAICompat) RequestsLeft() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.reqLeft - 1
}

type chatReq struct {
	Model           string   `json:"model"`
	Messages        []reqMsg `json:"messages"`
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	// ponytail: no max_tokens. Providers disagree on the field name
	// (max_tokens vs max_completion_tokens); length is set in the prompt.
}

// reqMsg's Content is a string, or a list of text and image parts.
type reqMsg struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type part struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type chatMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResp struct {
	Choices []struct {
		Message      chatMsg `json:"message"`
		FinishReason string  `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
	} `json:"usage"`
}

var bufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func (o *OpenAICompat) Complete(ctx context.Context, system string, turns []Turn) (Response, error) {
	if o.BaseURL == "" || o.Model == "" {
		return Response{}, ErrNotConfigured
	}
	req := chatReq{Model: o.Model, ReasoningEffort: o.ReasoningEffort, Messages: make([]reqMsg, 0, len(turns)+1)}
	req.Messages = append(req.Messages, reqMsg{"system", system})
	for _, t := range turns {
		if len(t.Images) == 0 {
			req.Messages = append(req.Messages, reqMsg{t.Role, t.Text})
			continue
		}
		parts := []part{{Type: "text", Text: t.Text}}
		for _, u := range t.Images {
			parts = append(parts, part{Type: "image_url", ImageURL: &imageURL{URL: u}})
		}
		req.Messages = append(req.Messages, reqMsg{t.Role, parts})
	}
	body := bufPool.Get().(*bytes.Buffer)
	defer bufPool.Put(body)
	body.Reset()
	if err := json.NewEncoder(body).Encode(req); err != nil {
		return Response{}, err
	}
	payload := body.Bytes()
	if err := o.pace(ctx, len(payload)); err != nil {
		return Response{}, err
	}

	backoff := o.Backoff
	if backoff == 0 {
		backoff = 2 * time.Second
	}
	var lastErr error
	// 4 attempts: per-minute token limits make a big multi-part summary wait
	// roughly a minute per part, and the server's Retry-After says how long.
	for attempt := 0; attempt < 4; attempt++ {
		resp, retryAfter, err := o.do(ctx, payload)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if retryAfter < 0 { // not retryable
			return Response{}, err
		}
		wait := backoff << attempt
		if retryAfter > 0 {
			wait = retryAfter + time.Second
		}
		if wait > 90*time.Second { // a daily cap, not a per-minute one: don't hold the app hostage
			return Response{}, fmt.Errorf("%w: try again in %s", ErrRateLimited, retryAfter.Round(time.Minute))
		}
		select {
		case <-ctx.Done():
			return Response{}, ctx.Err()
		case <-time.After(wait):
		}
	}
	return Response{}, lastErr
}

// Transcribe turns speech into text with an OpenAI-compatible Whisper
// endpoint. With TranslateAudio it uses /audio/translations, which always
// returns English: Hindi, for one, otherwise often comes back in Urdu script.
// name's extension tells the provider the format, e.g. "voice.ogg".
func (o *OpenAICompat) Transcribe(ctx context.Context, audio []byte, name string) (string, error) {
	if o.BaseURL == "" || o.Model == "" {
		return "", ErrNotConfigured
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	w.WriteField("model", o.Model)
	w.WriteField("response_format", "json")
	f, err := w.CreateFormFile("file", name)
	if err != nil {
		return "", err
	}
	f.Write(audio)
	w.Close()
	hc := o.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	r, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(o.BaseURL, "/")+"/audio/"+map[bool]string{false: "transcriptions", true: "translations"}[o.TranslateAudio], &body)
	if err != nil {
		return "", err
	}
	r.Header.Set("Content-Type", w.FormDataContentType())
	if o.Key != "" {
		r.Header.Set("Authorization", "Bearer "+o.Key)
	}
	res, err := hc.Do(r)
	if err != nil {
		return "", fmt.Errorf("network: %w", err)
	}
	defer res.Body.Close()
	o.observe(res.Header)
	switch {
	case res.StatusCode == 429:
		return "", ErrRateLimited
	case res.StatusCode == 413:
		return "", ErrContextTooLong
	case res.StatusCode != http.StatusOK:
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		return "", fmt.Errorf("provider HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	var out struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("bad provider response: %w", err)
	}
	return strings.TrimSpace(out.Text), nil
}

// do returns retryAfter >= 0 for retryable failures and -1 otherwise.
func (o *OpenAICompat) do(ctx context.Context, payload []byte) (Response, time.Duration, error) {
	hc := o.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	r, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(o.BaseURL, "/")+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return Response{}, -1, err
	}
	r.Header.Set("Content-Type", "application/json")
	if o.Key != "" {
		r.Header.Set("Authorization", "Bearer "+o.Key)
	}
	res, err := hc.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, -1, ctx.Err()
		}
		return Response{}, 0, fmt.Errorf("network: %w", err)
	}
	defer res.Body.Close()
	reqLeft := o.observe(res.Header)
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
		msg := strings.ToLower(string(b))
		switch {
		// 413 = this request alone is over a limit (context window, or tokens-per-minute on
		// small tiers, e.g. Groq free). Retrying can't help; a smaller request can.
		case res.StatusCode == 413 || strings.Contains(msg, "context") || strings.Contains(msg, "too long") ||
			strings.Contains(msg, "too many tokens") || strings.Contains(msg, "too large"):
			return Response{}, -1, ErrContextTooLong
		case res.StatusCode == 429 || res.StatusCode >= 500:
			ra, _ := strconv.Atoi(res.Header.Get("Retry-After"))
			return Response{}, time.Duration(ra) * time.Second, fmt.Errorf("provider HTTP %d", res.StatusCode)
		default:
			return Response{}, -1, fmt.Errorf("provider HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(b)))
		}
	}
	var cr chatResp
	if err := json.NewDecoder(res.Body).Decode(&cr); err != nil {
		return Response{}, -1, fmt.Errorf("bad provider response: %w", err)
	}
	if len(cr.Choices) == 0 {
		return Response{}, -1, errors.New("provider returned no choices")
	}
	ch := cr.Choices[0]
	if ch.FinishReason == "content_filter" {
		return Response{}, -1, ErrRefused
	}
	text := strings.TrimSpace(ch.Message.Content)
	if text == "" { // e.g. a reasoning model spent every output token thinking
		return Response{}, -1, fmt.Errorf("%w (finish_reason %q)", ErrEmpty, ch.FinishReason)
	}
	if ch.FinishReason == "length" { // the answer was cut off: ask for less at once, don't keep half
		return Response{}, -1, ErrTruncated
	}
	return Response{Text: text, InTok: cr.Usage.Prompt, OutTok: cr.Usage.Completion, RequestsLeft: reqLeft}, -1, nil
}

// observe records the rate-limit headers (OpenAI, Groq and others use these
// names) and returns the requests left, or -1.
func (o *OpenAICompat) observe(h http.Header) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	if v, err := strconv.Atoi(h.Get("X-Ratelimit-Remaining-Tokens")); err == nil {
		o.tokLeft = v
		if d, err := time.ParseDuration(h.Get("X-Ratelimit-Reset-Tokens")); err == nil {
			o.tokReset = time.Now().Add(d)
		}
	}
	if v, err := strconv.Atoi(h.Get("X-Ratelimit-Remaining-Requests")); err == nil {
		o.reqLeft = v + 1
		return v
	}
	return -1
}

// pace waits for the per-minute token window when this request (estimated at
// ~3 chars/token plus room for the answer) won't fit in what's left of it.
// Waiting costs nothing; a refused request costs one of the day's requests.
func (o *OpenAICompat) pace(ctx context.Context, payloadBytes int) error {
	o.mu.Lock()
	need := payloadBytes/3 + 1500
	wait := time.Until(o.tokReset)
	short := o.tokLeft > 0 && need > o.tokLeft && wait > 0
	o.mu.Unlock()
	if !short || wait > 90*time.Second {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait + 500*time.Millisecond):
		return nil
	}
}

// Fake is a scripted provider for tests.
type Fake struct {
	mu    sync.Mutex
	Calls []string // the last user turn of each call
	Reply func(system string, turns []Turn) (string, error)
}

func (f *Fake) Complete(_ context.Context, system string, turns []Turn) (Response, error) {
	f.mu.Lock()
	f.Calls = append(f.Calls, turns[len(turns)-1].Text)
	f.mu.Unlock()
	if f.Reply == nil {
		return Response{Text: "ok"}, nil
	}
	text, err := f.Reply(system, turns)
	return Response{Text: text}, err
}

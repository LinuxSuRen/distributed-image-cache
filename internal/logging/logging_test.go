package logging

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseLevel(t *testing.T) {
	tests := []struct {
		value string
		want  slog.Level
	}{
		{value: "", want: slog.LevelInfo},
		{value: "info", want: slog.LevelInfo},
		{value: " INFO ", want: slog.LevelInfo},
		{value: "debug", want: slog.LevelDebug},
		{value: "warn", want: slog.LevelWarn},
		{value: "error", want: slog.LevelError},
	}
	for _, test := range tests {
		got, err := ParseLevel(test.value)
		if err != nil {
			t.Fatalf("ParseLevel(%q): %v", test.value, err)
		}
		if got != test.want {
			t.Fatalf("ParseLevel(%q)=%s, want %s", test.value, got, test.want)
		}
	}
	if _, err := ParseLevel("verbose"); err == nil {
		t.Fatal("expected invalid level to be rejected")
	}
}

func TestRequestLoggerAtInfoOmitsDebugDetails(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	handler := RequestLogger(logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), DetailRoute, "default")
		Note(r.Context(), DetailCache, "hit")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("ok"))
	}))

	request := httptest.NewRequest(http.MethodGet, "http://cache.example/v2/app/manifests/v1", nil)
	request.Header.Set("Authorization", "Bearer secret-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	output := logs.String()
	for _, want := range []string{
		"level=INFO",
		`msg="http request"`,
		"method=GET",
		"host=cache.example",
		"path=/v2/app/manifests/v1",
		"status=201",
		"duration=",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("log missing %q:\n%s", want, output)
		}
	}
	for _, unwanted := range []string{DetailRoute + "=", DetailCache + "=", "Authorization", "secret-token"} {
		if strings.Contains(output, unwanted) {
			t.Fatalf("log must not contain %q at info: %s", unwanted, output)
		}
	}
}

func TestRequestLoggerAtDebugIncludesHandlerDetails(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	handler := RequestLogger(logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Note(r.Context(), DetailRoute, "alias-b")
		Note(r.Context(), DetailUpstream, "https://registry.example")
		Note(r.Context(), DetailCache, "hit")
		Note(r.Context(), DetailSource, "peer:http://peer.example:7947")
		w.WriteHeader(http.StatusOK)
	}))

	request := httptest.NewRequest(http.MethodGet, "http://alias-b/v2/app/manifests/v1", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	output := logs.String()
	for _, want := range []string{
		"route=alias-b",
		"upstream=https://registry.example",
		"cache=hit",
		"source=peer:http://peer.example:7947",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("debug log missing %q:\n%s", want, output)
		}
	}
}

func TestRequestLoggerFiltersByLevelAndClassifiesFailures(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))

	for _, status := range []int{http.StatusOK, http.StatusNotFound, http.StatusInternalServerError} {
		handler := RequestLogger(logger, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://cache.example/test", nil))
	}
	output := logs.String()
	if strings.Contains(output, "status=200") {
		t.Fatalf("info request should be filtered at warn:\n%s", output)
	}
	if !strings.Contains(output, "level=WARN") || !strings.Contains(output, "status=404") {
		t.Fatalf("404 should be logged as warn:\n%s", output)
	}
	if !strings.Contains(output, "level=ERROR") || !strings.Contains(output, "status=500") {
		t.Fatalf("500 should be logged as error:\n%s", output)
	}
}

func TestRequestLoggerUsesImplicitOKStatus(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	handler := RequestLogger(logger, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://cache.example/test", nil))
	if !strings.Contains(logs.String(), "status=200") {
		t.Fatalf("implicit status should be 200:\n%s", logs.String())
	}
}

func TestRedactURL(t *testing.T) {
	got := RedactURL("https://user:password@registry.example:5443/v2?token=secret#fragment")
	if got != "https://registry.example:5443/v2" {
		t.Fatalf("redacted URL=%q", got)
	}
	if got := RedactURL("://not-a-url"); got != "" {
		t.Fatalf("invalid URL should produce an empty value, got %q", got)
	}
}

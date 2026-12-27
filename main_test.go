package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func decode(t *testing.T, data []byte) result {
	t.Helper()
	var got result
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("invalid result: %v", err)
	}
	return got
}

func TestHTTPStatusesAndRedaction(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/private-token":
			w.WriteHeader(http.StatusNoContent)
		case "/bad":
			w.WriteHeader(http.StatusInternalServerError)
		case "/redirect":
			w.Header().Set("Location", "/bad")
			w.WriteHeader(http.StatusFound)
		}
	}))
	defer s.Close()
	for _, tc := range []struct {
		path         string
		status, code int
		healthy      bool
	}{
		{"/private-token?password=secret", 204, 0, true},
		{"/bad", 500, 1, false},
		{"/redirect", 302, 1, false},
	} {
		var out, errOut bytes.Buffer
		if code := run([]string{s.URL + tc.path}, &out, &errOut); code != tc.code {
			t.Fatalf("exit %d, want %d", code, tc.code)
		}
		got := decode(t, out.Bytes())
		if !got.Reachable || got.Healthy != tc.healthy || got.Status != tc.status || got.Origin != s.URL {
			t.Fatalf("unexpected result %+v", got)
		}
		if strings.Contains(out.String(), "private-token") || strings.Contains(out.String(), "secret") {
			t.Fatal("sensitive path/query exposed")
		}
		if _, err := time.Parse(time.RFC3339Nano, got.Timestamp); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTimeout(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer s.Close()
	var out, errOut bytes.Buffer
	if code := run([]string{"-timeout", "20ms", s.URL}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d", code)
	}
	got := decode(t, out.Bytes())
	if got.Reachable || got.Healthy || got.Error != "timeout" {
		t.Fatalf("unexpected timeout result %+v", got)
	}
}

func TestParseArgsAndFile(t *testing.T) {
	d := t.TempDir()
	path := filepath.Join(d, "urls.txt")
	if err := os.WriteFile(path, []byte("# comment\n\nhttp://127.0.0.1:8080/a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := parseArgs([]string{"-timeout", "2s", "-file", path, "http://127.0.0.1:8081"})
	if err != nil || len(c.targets) != 2 || c.timeout != 2*time.Second || c.targets[1].Path != "/a" {
		t.Fatalf("wrong config: %+v, %v", c, err)
	}
	for _, args := range [][]string{
		{}, {"-timeout", "0s", "http://127.0.0.1"}, {"ftp://127.0.0.1"},
		{"http://user:secret@127.0.0.1"}, {"http://127.0.0.1/#fragment"}, {"malformed"},
	} {
		if _, err := parseArgs(args); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("expected sanitized validation error")
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("fixture write failure") }

func TestLogsAndIOErrors(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer s.Close()
	d := t.TempDir()
	log := filepath.Join(d, "checks.jsonl")
	var out, errOut bytes.Buffer
	for i := 0; i < 2; i++ {
		if code := run([]string{"-log", log, s.URL}, &out, &errOut); code != 0 {
			t.Fatalf("exit %d: %s", code, errOut.String())
		}
	}
	st, err := os.Stat(log)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("log permissions: %v", err)
	}
	content, err := os.ReadFile(log)
	if err != nil || len(bytes.Split(bytes.TrimSpace(content), []byte("\n"))) != 2 {
		t.Fatal("log not appended")
	}
	for _, path := range []string{d, filepath.Join(d, "missing", "log")} {
		if code := run([]string{"-log", path, s.URL}, io.Discard, &errOut); code != 2 {
			t.Fatalf("expected log open failure, exit %d", code)
		}
	}
	if code := run([]string{s.URL}, failingWriter{}, &errOut); code != 2 {
		t.Fatalf("expected write error, exit %d", code)
	}
}

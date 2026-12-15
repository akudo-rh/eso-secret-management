package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

const testAuthToken = "0123456789abcdef0123456789abcdef"

type fakeFetcher struct {
	namespace string
	values    map[string]string
	err       error
}

func (f *fakeFetcher) GetSecret(_ context.Context, name string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	v, ok := f.values[name]
	if !ok {
		return "", errSecretNotFound
	}
	return v, nil
}

func testConfig() *Config {
	return &Config{
		AuthToken:           testAuthToken,
		NamespaceAllowRegex: defaultNamespaceAllowRegex,
		NamespaceDenyRegex:  defaultNamespaceDenyRegex,
	}
}

func newTestBroker(t *testing.T, factory FetcherFactory) *broker {
	t.Helper()
	b, err := newBroker(testConfig(), factory, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func get(t *testing.T, h http.Handler, method, ns, name, token string) (*httptest.ResponseRecorder, map[string]string) {
	t.Helper()
	q := url.Values{}
	q.Set("namespace", ns)
	q.Set("name", name)
	req := httptest.NewRequest(method, "/v1/secrets?"+q.Encode(), nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec, body
}

func TestHandleGetSecret(t *testing.T) {
	factory := func(ns string) (SecretFetcher, error) {
		switch ns {
		case "app-a":
			return &fakeFetcher{namespace: ns, values: map[string]string{"app-a-db": "s3cr3t"}}, nil
		case "broken":
			return &fakeFetcher{namespace: ns, err: errors.New("exchange failed")}, nil
		case "nofactory":
			return nil, errors.New("boom")
		}
		return &fakeFetcher{namespace: ns, values: map[string]string{}}, nil
	}
	h := newTestBroker(t, factory).routes()

	tests := []struct {
		desc       string
		method     string
		ns, name   string
		token      string
		wantStatus int
		wantValue  string
	}{
		{"ok", http.MethodGet, "app-a", "app-a-db", testAuthToken, 200, "s3cr3t"},
		{"no token", http.MethodGet, "app-a", "app-a-db", "", 401, ""},
		{"wrong token", http.MethodGet, "app-a", "app-a-db", "x" + testAuthToken[1:], 401, ""},
		{"wrong method", http.MethodPost, "app-a", "app-a-db", testAuthToken, 405, ""},
		{"invalid namespace", http.MethodGet, "App_A", "app-a-db", testAuthToken, 400, ""},
		{"path traversal namespace", http.MethodGet, "../kube-system", "x", testAuthToken, 400, ""},
		{"invalid secret name", http.MethodGet, "app-a", "a/b", testAuthToken, 400, ""},
		{"empty secret name", http.MethodGet, "app-a", "", testAuthToken, 400, ""},
		{"denied openshift-*", http.MethodGet, "openshift-config", "x", testAuthToken, 403, ""},
		{"denied kube-*", http.MethodGet, "kube-system", "x", testAuthToken, 403, ""},
		{"denied default", http.MethodGet, "default", "x", testAuthToken, 403, ""},
		{"not found or not authorized", http.MethodGet, "app-b", "app-a-db", testAuthToken, 404, ""},
		{"upstream error", http.MethodGet, "broken", "x", testAuthToken, 502, ""},
		{"factory error", http.MethodGet, "nofactory", "x", testAuthToken, 502, ""},
	}
	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			rec, body := get(t, h, tc.method, tc.ns, tc.name, tc.token)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if body["value"] != tc.wantValue {
				t.Fatalf("value = %q, want %q", body["value"], tc.wantValue)
			}
			if tc.wantStatus == 200 && rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("missing Cache-Control: no-store")
			}
		})
	}
}

func TestFetcherIsCachedPerNamespace(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	factory := func(ns string) (SecretFetcher, error) {
		mu.Lock()
		calls[ns]++
		mu.Unlock()
		return &fakeFetcher{namespace: ns, values: map[string]string{"k": ns}}, nil
	}
	h := newTestBroker(t, factory).routes()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		for _, ns := range []string{"app-a", "app-b"} {
			wg.Add(1)
			go func(ns string) {
				defer wg.Done()
				rec, body := get(t, h, http.MethodGet, ns, "k", testAuthToken)
				if rec.Code != 200 || body["value"] != ns {
					t.Errorf("ns %s: status %d value %q", ns, rec.Code, body["value"])
				}
			}(ns)
		}
	}
	wg.Wait()
	if calls["app-a"] != 1 || calls["app-b"] != 1 {
		t.Fatalf("factory calls = %v, want one per namespace", calls)
	}
}

func TestFactoryErrorIsNotCached(t *testing.T) {
	n := 0
	factory := func(ns string) (SecretFetcher, error) {
		n++
		if n == 1 {
			return nil, errors.New("temporary")
		}
		return &fakeFetcher{values: map[string]string{"k": "v"}}, nil
	}
	h := newTestBroker(t, factory).routes()
	if rec, _ := get(t, h, http.MethodGet, "app-a", "k", testAuthToken); rec.Code != 502 {
		t.Fatalf("first call status = %d, want 502", rec.Code)
	}
	if rec, body := get(t, h, http.MethodGet, "app-a", "k", testAuthToken); rec.Code != 200 || body["value"] != "v" {
		t.Fatalf("second call status = %d value %q, want 200 v", rec.Code, body["value"])
	}
}

func TestHealthz(t *testing.T) {
	h := newTestBroker(t, nil).routes()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ok") {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
}

package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// SecretFetcher reads secrets from OCI Vault with the identity of one namespace.
type SecretFetcher interface {
	GetSecret(ctx context.Context, name string) (string, error)
}

// FetcherFactory creates a SecretFetcher bound to the identity of a namespace.
type FetcherFactory func(namespace string) (SecretFetcher, error)

var (
	// errSecretNotFound means OCI answered 404: the secret does not exist or the
	// namespace's identity is not allowed to read it (OCI does not distinguish).
	errSecretNotFound = errors.New("secret not found or not authorized")

	// dnsLabel is a Kubernetes namespace / ServiceAccount name (RFC 1123 label).
	dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	// secretName is an OCI Vault secret name.
	secretName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,255}$`)
)

type broker struct {
	authToken []byte
	allow     *regexp.Regexp
	deny      *regexp.Regexp
	factory   FetcherFactory
	log       *slog.Logger

	mu       sync.Mutex
	fetchers map[string]SecretFetcher
}

func newBroker(cfg *Config, factory FetcherFactory, log *slog.Logger) (*broker, error) {
	allow, err := regexp.Compile(cfg.NamespaceAllowRegex)
	if err != nil {
		return nil, err
	}
	deny, err := regexp.Compile(cfg.NamespaceDenyRegex)
	if err != nil {
		return nil, err
	}
	return &broker{
		authToken: []byte(cfg.AuthToken),
		allow:     allow,
		deny:      deny,
		factory:   factory,
		log:       log,
		fetchers:  map[string]SecretFetcher{},
	}, nil
}

func (b *broker) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/v1/secrets", b.handleGetSecret)
	return mux
}

// fetcherFor returns the cached fetcher of a namespace, creating it on first use.
// The fetcher keeps its RPST and renews it before expiry, so caching it avoids a
// token exchange on every request.
func (b *broker) fetcherFor(namespace string) (SecretFetcher, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if f, ok := b.fetchers[namespace]; ok {
		return f, nil
	}
	f, err := b.factory(namespace)
	if err != nil {
		return nil, err
	}
	b.fetchers[namespace] = f
	return f, nil
}

func (b *broker) authorized(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(h, prefix)), b.authToken) == 1
}

// handleGetSecret serves GET /v1/secrets?namespace=<ns>&name=<oci secret name>
// and answers {"value": "<secret value>"}. ESO's webhook provider fills
// namespace with {{ .remoteRef.namespace }}, the namespace of the ExternalSecret.
func (b *broker) handleGetSecret(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	q := r.URL.Query()
	ns, name := q.Get("namespace"), q.Get("name")
	status := http.StatusOK
	defer func() {
		// Never log the secret value.
		b.log.Info("request", "namespace", ns, "name", name, "status", status,
			"durationMs", time.Since(start).Milliseconds(), "remote", r.RemoteAddr)
	}()

	fail := func(code int, msg string) {
		status = code
		writeJSON(w, code, map[string]string{"error": msg})
	}

	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !b.authorized(r) {
		fail(http.StatusUnauthorized, "unauthorized")
		return
	}
	if !dnsLabel.MatchString(ns) {
		fail(http.StatusBadRequest, "invalid namespace")
		return
	}
	if !secretName.MatchString(name) {
		fail(http.StatusBadRequest, "invalid secret name")
		return
	}
	if !b.allow.MatchString(ns) || b.deny.MatchString(ns) {
		fail(http.StatusForbidden, "namespace not allowed")
		return
	}

	f, err := b.fetcherFor(ns)
	if err != nil {
		b.log.Error("cannot create OCI client", "namespace", ns, "error", err)
		fail(http.StatusBadGateway, "cannot create OCI client")
		return
	}
	value, err := f.GetSecret(r.Context(), name)
	switch {
	case errors.Is(err, errSecretNotFound):
		fail(http.StatusNotFound, errSecretNotFound.Error())
		return
	case err != nil:
		b.log.Error("cannot read secret", "namespace", ns, "name", name, "error", err)
		fail(http.StatusBadGateway, "cannot read secret from OCI Vault")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"value": value})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

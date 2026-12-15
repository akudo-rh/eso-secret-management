package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	saTokenPath = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	saCAPath    = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
)

// tokenMinter creates ServiceAccount tokens with the TokenRequest API.
// It uses plain HTTP instead of client-go to keep the dependencies small.
type tokenMinter struct {
	apiServer      string // e.g. https://172.30.0.1:443
	http           *http.Client
	readOwnToken   func() (string, error)
	serviceAccount string
	audiences      []string
	expiration     int64
}

func newInClusterTokenMinter(serviceAccount string, audiences []string, expiration int64) (*tokenMinter, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("not running in a Kubernetes pod (KUBERNETES_SERVICE_HOST/PORT not set)")
	}
	ca, err := os.ReadFile(saCAPath)
	if err != nil {
		return nil, fmt.Errorf("cannot read the cluster CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("cannot parse the cluster CA")
	}
	return &tokenMinter{
		apiServer: "https://" + net.JoinHostPort(host, port),
		http: &http.Client{
			Timeout:   15 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		},
		readOwnToken: func() (string, error) {
			// Re-read every time: the projected token is rotated by the kubelet.
			b, err := os.ReadFile(saTokenPath)
			return strings.TrimSpace(string(b)), err
		},
		serviceAccount: serviceAccount,
		audiences:      audiences,
		expiration:     expiration,
	}, nil
}

type tokenRequest struct {
	APIVersion string           `json:"apiVersion"`
	Kind       string           `json:"kind"`
	Spec       tokenRequestSpec `json:"spec"`
}

type tokenRequestSpec struct {
	Audiences         []string `json:"audiences,omitempty"`
	ExpirationSeconds int64    `json:"expirationSeconds"`
}

type tokenRequestResult struct {
	Status struct {
		Token string `json:"token"`
	} `json:"status"`
}

// Token returns a new token of the configured ServiceAccount in namespace.
func (m *tokenMinter) Token(ctx context.Context, namespace string) (string, error) {
	own, err := m.readOwnToken()
	if err != nil {
		return "", fmt.Errorf("cannot read own ServiceAccount token: %w", err)
	}
	body, _ := json.Marshal(tokenRequest{
		APIVersion: "authentication.k8s.io/v1",
		Kind:       "TokenRequest",
		Spec:       tokenRequestSpec{Audiences: m.audiences, ExpirationSeconds: m.expiration},
	})
	u := fmt.Sprintf("%s/api/v1/namespaces/%s/serviceaccounts/%s/token",
		m.apiServer, url.PathEscape(namespace), url.PathEscape(m.serviceAccount))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+own)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := m.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("TokenRequest failed: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("TokenRequest for %s/%s returned %s: %s",
			namespace, m.serviceAccount, resp.Status, strings.TrimSpace(string(data)))
	}
	var res tokenRequestResult
	if err := json.Unmarshal(data, &res); err != nil {
		return "", fmt.Errorf("cannot parse TokenRequest response: %w", err)
	}
	if res.Status.Token == "" {
		return "", errors.New("TokenRequest returned an empty token")
	}
	return res.Status.Token, nil
}

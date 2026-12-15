package main

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/common/auth"
)

// fakeKubeAPI serves the TokenRequest API for any namespace.
func fakeKubeAPI(t *testing.T, ownToken string) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		// api/v1/namespaces/<ns>/serviceaccounts/<sa>/token
		if r.Method != http.MethodPost || len(parts) != 7 || parts[2] != "namespaces" || parts[4] != "serviceaccounts" || parts[6] != "token" {
			http.Error(w, "unexpected request "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+ownToken {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var req tokenRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Kind != "TokenRequest" || req.Spec.ExpirationSeconds != 600 {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"status":{"token":"sa-jwt-for-%s-%s"}}`, parts[3], parts[5])
	}))
}

func testMinter(srv *httptest.Server, ownToken string) *tokenMinter {
	return &tokenMinter{
		apiServer:      srv.URL,
		http:           srv.Client(),
		readOwnToken:   func() (string, error) { return ownToken, nil },
		serviceAccount: "default",
		expiration:     600,
	}
}

func TestTokenMinter(t *testing.T) {
	srv := fakeKubeAPI(t, "broker-token")
	defer srv.Close()

	got, err := testMinter(srv, "broker-token").Token(context.Background(), "app-a")
	if err != nil {
		t.Fatal(err)
	}
	if got != "sa-jwt-for-app-a-default" {
		t.Fatalf("token = %q", got)
	}
	if _, err := testMinter(srv, "wrong").Token(context.Background(), "app-a"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected a 403 error, got %v", err)
	}
}

// fakeRPST returns an unsigned JWT that the SDK accepts as a security token.
func fakeRPST(exp time.Time) string {
	enc := base64.RawURLEncoding
	h := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	p := enc.EncodeToString([]byte(fmt.Sprintf(
		`{"sub":"ocid1.identityfederateddomainapp.oc1..test","tenant":"ocid1.tenancy.oc1..test","res_tenant":"ocid1.tenancy.oc1..test","ptype":"resource","exp":%d,"iat":%d}`,
		exp.Unix(), time.Now().Unix())))
	return h + "." + p + "." + enc.EncodeToString([]byte("sig"))
}

// TestTokenExchangeRequest checks that the SDK, configured as the broker does,
// sends the same token exchange request that worked with curl in the
// verification (docs/oci-workload-identity.md 8.5).
func TestTokenExchangeRequest(t *testing.T) {
	var calls int32
	var form url.Values
	var path, authz string
	idcs := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		path = r.URL.Path
		authz = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(body))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"token":%q}`, fakeRPST(time.Now().Add(20*time.Minute)))
	}))
	defer idcs.Close()

	// Let the SDK trust the test server's certificate.
	common.GlobalAuthClientCircuitBreakerSetting = common.NoCircuitBreakerSetting()
	t.Setenv("OCI_SDK_AUTH_CLIENT_CIRCUIT_BREAKER_ENABLED", "false")
	t.Setenv("OCI_DEFAULT_CERTS_PATH", writeCert(t, idcs))

	kube := fakeKubeAPI(t, "broker-token")
	defer kube.Close()

	cfg := &Config{
		DomainURL:    idcs.URL,
		ClientID:     "client-id",
		ClientSecret: "client-secret",
		Region:       "ap-tokyo-1",
		ResType:      "k8sworkload",
	}
	issuer := namespaceTokenIssuer{minter: testMinter(kube, "broker-token"), namespace: "app-a"}
	provider, err := auth.TokenExchangeConfigurationProviderFromIssuer(issuer, tokenExchangeBuilder(cfg))
	if err != nil {
		t.Fatal(err)
	}

	keyID, err := provider.KeyID()
	if err != nil {
		t.Fatalf("token exchange failed: %v", err)
	}
	if !strings.HasPrefix(keyID, "ST$") {
		t.Fatalf("KeyID = %q, want ST$<rpst>", keyID)
	}

	if path != "/oauth2/v1/token" {
		t.Errorf("path = %q, want /oauth2/v1/token", path)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("client-id:client-secret"))
	if authz != wantAuth {
		t.Errorf("Authorization = %q, want client credentials", authz)
	}
	want := map[string]string{
		"grant_type":           "urn:ietf:params:oauth:grant-type:token-exchange",
		"requested_token_type": "urn:oci:token-type:oci-rpst",
		"res_type":             "k8sworkload",
		"subject_token_type":   "jwt",
		"subject_token":        "sa-jwt-for-app-a-default",
	}
	for k, v := range want {
		if got := form.Get(k); got != v {
			t.Errorf("form %s = %q, want %q", k, got, v)
		}
	}
	pub, err := base64.StdEncoding.DecodeString(form.Get("public_key"))
	if err != nil {
		t.Fatalf("public_key is not base64: %v", err)
	}
	pk, err := x509.ParsePKIXPublicKey(pub)
	if err != nil {
		t.Fatalf("public_key is not a DER public key: %v", err)
	}
	if _, ok := pk.(*rsa.PublicKey); !ok {
		t.Fatalf("public_key is %T, want RSA", pk)
	}

	// The RPST is cached until it expires: no second exchange.
	if _, err := provider.KeyID(); err != nil {
		t.Fatal(err)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Errorf("token endpoint called %d times, want 1", n)
	}
	if r, _ := provider.Region(); r != "ap-tokyo-1" {
		t.Errorf("Region = %q", r)
	}
}

// writeCert saves the test server's certificate as a PEM file for OCI_DEFAULT_CERTS_PATH.
func writeCert(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	f := t.TempDir() + "/ca.pem"
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(f, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestOCIFetcher checks the Vault read through the SDK: the request is signed
// with the RPST, the value is decoded, and a 404 becomes errSecretNotFound.
func TestOCIFetcher(t *testing.T) {
	idcs := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"token":%q}`, fakeRPST(time.Now().Add(20*time.Minute)))
	}))
	defer idcs.Close()
	var gotQuery url.Values
	var gotKeyID string
	vault := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		if a := r.Header.Get("Authorization"); strings.Contains(a, `keyId="ST$`) {
			gotKeyID = "ST$"
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("opc-request-id", "test")
		if r.URL.Path != "/20190301/secretbundles/actions/getByName" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"code":"BadPath","message":"`+r.URL.Path+`"}`)
			return
		}
		if gotQuery.Get("secretName") != "app-a-db" {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"code":"NotAuthorizedOrNotFound","message":"Authorization failed or requested resource not found."}`)
			return
		}
		fmt.Fprintf(w, `{"secretId":"ocid1.vaultsecret.oc1..x","versionNumber":1,"secretBundleContent":{"contentType":"BASE64","content":%q}}`,
			base64.StdEncoding.EncodeToString([]byte("s3cr3t-value")))
	}))
	defer vault.Close()

	common.GlobalAuthClientCircuitBreakerSetting = common.NoCircuitBreakerSetting()
	t.Setenv("OCI_SDK_AUTH_CLIENT_CIRCUIT_BREAKER_ENABLED", "false")
	t.Setenv("OCI_SDK_DEFAULT_CIRCUITBREAKER_ENABLED", "false")
	t.Setenv("OCI_DEFAULT_CERTS_PATH", writeCert(t, idcs))

	kube := fakeKubeAPI(t, "broker-token")
	defer kube.Close()
	cfg := &Config{DomainURL: idcs.URL, ClientID: "c", ClientSecret: "s", Region: "ap-tokyo-1", ResType: "k8sworkload", VaultID: "ocid1.vault.oc1..v"}
	f, err := newOCIFetcher(cfg, namespaceTokenIssuer{minter: testMinter(kube, "broker-token"), namespace: "app-a"})
	if err != nil {
		t.Fatal(err)
	}
	f.client.Host = vault.URL

	v, err := f.GetSecret(context.Background(), "app-a-db")
	if err != nil {
		t.Fatalf("GetSecret: %v", err)
	}
	if v != "s3cr3t-value" {
		t.Fatalf("value = %q", v)
	}
	if gotQuery.Get("vaultId") != "ocid1.vault.oc1..v" {
		t.Errorf("vaultId = %q", gotQuery.Get("vaultId"))
	}
	if gotKeyID != "ST$" {
		t.Errorf("request was not signed with the RPST (keyId ST$...)")
	}
	if _, err := f.GetSecret(context.Background(), "app-b-db"); err != errSecretNotFound {
		t.Fatalf("GetSecret for a denied secret = %v, want errSecretNotFound", err)
	}
}

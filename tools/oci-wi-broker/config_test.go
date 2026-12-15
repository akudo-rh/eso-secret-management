package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func envFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func validEnv(t *testing.T) map[string]string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(f, []byte(testAuthToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"AUTH_TOKEN_FILE":   f,
		"OCI_DOMAIN_URL":    "https://idcs-example.identity.oraclecloud.com/",
		"OCI_CLIENT_ID":     "client",
		"OCI_CLIENT_SECRET": "secret",
		"OCI_REGION":        "ap-tokyo-1",
		"OCI_VAULT_ID":      "ocid1.vault.oc1.ap-tokyo-1.example",
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := loadConfig(envFrom(validEnv(t)))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthToken != testAuthToken {
		t.Errorf("AuthToken not trimmed: %q", cfg.AuthToken)
	}
	if cfg.DomainURL != "https://idcs-example.identity.oraclecloud.com" {
		t.Errorf("DomainURL = %q", cfg.DomainURL)
	}
	if cfg.ResType != "k8sworkload" || cfg.ServiceAccountName != "default" || cfg.TokenExpirationSeconds != 600 || cfg.ListenAddr != ":8443" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	cases := map[string]func(m map[string]string){
		"missing client secret": func(m map[string]string) { delete(m, "OCI_CLIENT_SECRET") },
		"http domain":           func(m map[string]string) { m["OCI_DOMAIN_URL"] = "http://idcs-example" },
		"short expiration":      func(m map[string]string) { m["SA_TOKEN_EXPIRATION_SECONDS"] = "60" },
		"tls cert only":         func(m map[string]string) { m["TLS_CERT_FILE"] = "/tmp/cert" },
		"bad regex":             func(m map[string]string) { m["NAMESPACE_DENY_REGEX"] = "(" },
		"bad sa name":           func(m map[string]string) { m["SERVICE_ACCOUNT_NAME"] = "Bad_Name" },
		"short auth token": func(m map[string]string) {
			f := filepath.Join(filepath.Dir(m["AUTH_TOKEN_FILE"]), "short")
			_ = os.WriteFile(f, []byte("short"), 0o600)
			m["AUTH_TOKEN_FILE"] = f
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			m := validEnv(t)
			mutate(m)
			if _, err := loadConfig(envFrom(m)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestDefaultNamespaceRules(t *testing.T) {
	allow := regexp.MustCompile(defaultNamespaceAllowRegex)
	deny := regexp.MustCompile(defaultNamespaceDenyRegex)
	served := func(ns string) bool { return allow.MatchString(ns) && !deny.MatchString(ns) }
	for _, ns := range []string{"app-a", "wi-test", "defaults", "kube", "openshiftapp", "my-openshift-app"} {
		if !served(ns) {
			t.Errorf("%s should be served", ns)
		}
	}
	for _, ns := range []string{"default", "openshift", "openshift-config", "kube-system", "kube-public"} {
		if served(ns) {
			t.Errorf("%s should be denied", ns)
		}
	}
}

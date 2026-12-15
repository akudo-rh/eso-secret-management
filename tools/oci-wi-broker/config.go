package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Config holds the broker settings. Every value comes from an environment
// variable so that the Deployment manifest is the single source of truth.
type Config struct {
	// ListenAddr is the address the HTTP(S) server listens on (LISTEN_ADDR).
	ListenAddr string
	// TLSCertFile and TLSKeyFile enable HTTPS when both are set (TLS_CERT_FILE, TLS_KEY_FILE).
	TLSCertFile string
	TLSKeyFile  string

	// AuthToken is the shared bearer token ESO must send (read from AUTH_TOKEN_FILE).
	AuthToken string

	// DomainURL is the OCI identity domain URL, e.g. https://idcs-xxxx.identity.oraclecloud.com (OCI_DOMAIN_URL).
	DomainURL string
	// ClientID and ClientSecret are the OAuth client allowed by the Identity Propagation Trust
	// (OCI_CLIENT_ID, OCI_CLIENT_SECRET).
	ClientID     string
	ClientSecret string
	// Region is the OCI region of the vault, e.g. ap-tokyo-1 (OCI_REGION).
	Region string
	// VaultID is the OCID of the vault that secrets are read from (OCI_VAULT_ID).
	VaultID string
	// ResType is the res_type sent in the token exchange; it must match the
	// trust's impersonatingResource (OCI_RES_TYPE, default k8sworkload).
	ResType string

	// ServiceAccountName is the ServiceAccount, in the namespace of the
	// requesting ExternalSecret, whose identity is used (SERVICE_ACCOUNT_NAME, default "default").
	ServiceAccountName string
	// TokenAudiences are optional audiences for the ServiceAccount token (SA_TOKEN_AUDIENCES, comma separated).
	TokenAudiences []string
	// TokenExpirationSeconds is the lifetime of the ServiceAccount token (SA_TOKEN_EXPIRATION_SECONDS, default 600).
	TokenExpirationSeconds int64

	// A namespace is served only when it matches NamespaceAllowRegex and does
	// not match NamespaceDenyRegex (NAMESPACE_ALLOW_REGEX, NAMESPACE_DENY_REGEX).
	// By default every namespace is allowed except default, openshift, openshift-* and kube-*.
	NamespaceAllowRegex string
	NamespaceDenyRegex  string
}

const (
	defaultNamespaceAllowRegex = `^.*$`
	defaultNamespaceDenyRegex  = `^(default|openshift|openshift-.*|kube-.*)$`
)

func loadConfig(getenv func(string) string) (*Config, error) {
	get := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	cfg := &Config{
		ListenAddr:          get("LISTEN_ADDR", ":8443"),
		TLSCertFile:         get("TLS_CERT_FILE", ""),
		TLSKeyFile:          get("TLS_KEY_FILE", ""),
		DomainURL:           strings.TrimRight(get("OCI_DOMAIN_URL", ""), "/"),
		ClientID:            get("OCI_CLIENT_ID", ""),
		ClientSecret:        get("OCI_CLIENT_SECRET", ""),
		Region:              get("OCI_REGION", ""),
		VaultID:             get("OCI_VAULT_ID", ""),
		ResType:             get("OCI_RES_TYPE", "k8sworkload"),
		ServiceAccountName:  get("SERVICE_ACCOUNT_NAME", "default"),
		NamespaceAllowRegex: get("NAMESPACE_ALLOW_REGEX", defaultNamespaceAllowRegex),
		NamespaceDenyRegex:  get("NAMESPACE_DENY_REGEX", defaultNamespaceDenyRegex),
	}

	if a := get("SA_TOKEN_AUDIENCES", ""); a != "" {
		for _, s := range strings.Split(a, ",") {
			if s = strings.TrimSpace(s); s != "" {
				cfg.TokenAudiences = append(cfg.TokenAudiences, s)
			}
		}
	}
	exp, err := strconv.ParseInt(get("SA_TOKEN_EXPIRATION_SECONDS", "600"), 10, 64)
	if err != nil || exp < 600 {
		return nil, errors.New("SA_TOKEN_EXPIRATION_SECONDS must be an integer >= 600")
	}
	cfg.TokenExpirationSeconds = exp

	if f := get("AUTH_TOKEN_FILE", ""); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("cannot read AUTH_TOKEN_FILE: %w", err)
		}
		cfg.AuthToken = strings.TrimSpace(string(b))
	}

	var missing []string
	for k, v := range map[string]string{
		"AUTH_TOKEN_FILE":   cfg.AuthToken,
		"OCI_DOMAIN_URL":    cfg.DomainURL,
		"OCI_CLIENT_ID":     cfg.ClientID,
		"OCI_CLIENT_SECRET": cfg.ClientSecret,
		"OCI_REGION":        cfg.Region,
		"OCI_VAULT_ID":      cfg.VaultID,
	} {
		if v == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required settings: %s", strings.Join(sorted(missing), ", "))
	}
	if len(cfg.AuthToken) < 32 {
		return nil, errors.New("the auth token must be at least 32 characters")
	}
	if !strings.HasPrefix(cfg.DomainURL, "https://") {
		return nil, errors.New("OCI_DOMAIN_URL must start with https://")
	}
	if (cfg.TLSCertFile == "") != (cfg.TLSKeyFile == "") {
		return nil, errors.New("TLS_CERT_FILE and TLS_KEY_FILE must be set together")
	}
	if _, err := regexp.Compile(cfg.NamespaceAllowRegex); err != nil {
		return nil, fmt.Errorf("invalid NAMESPACE_ALLOW_REGEX: %w", err)
	}
	if _, err := regexp.Compile(cfg.NamespaceDenyRegex); err != nil {
		return nil, fmt.Errorf("invalid NAMESPACE_DENY_REGEX: %w", err)
	}
	if !dnsLabel.MatchString(cfg.ServiceAccountName) {
		return nil, errors.New("SERVICE_ACCOUNT_NAME is not a valid name")
	}
	return cfg, nil
}

func sorted(s []string) []string {
	sort.Strings(s)
	return s
}

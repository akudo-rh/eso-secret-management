package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/common/auth"
	"github.com/oracle/oci-go-sdk/v65/secrets"
)

// namespaceTokenIssuer gives the OCI SDK a fresh ServiceAccount token of one
// namespace whenever it needs to exchange (or re-exchange) it for an RPST.
type namespaceTokenIssuer struct {
	minter    *tokenMinter
	namespace string
}

func (i namespaceTokenIssuer) GetToken() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return i.minter.Token(ctx, i.namespace)
}

// tokenExchangeBuilder returns the settings of the identity domain token
// exchange described in Oracle's "Workload Identity for self-managed
// Kubernetes" (RPST with res_type, OAuth client credentials).
func tokenExchangeBuilder(cfg *Config) auth.TokenExchangeBuilder {
	return auth.TokenExchangeBuilder{
		DomainUrl:          cfg.DomainURL,
		ClientId:           cfg.ClientID,
		ClientSecret:       cfg.ClientSecret,
		Region:             cfg.Region,
		RequestedTokenType: "urn:oci:token-type:oci-rpst",
		ResType:            cfg.ResType,
		SubjectTokenType:   "jwt",
	}
}

func newOCIFetcherFactory(cfg *Config, minter *tokenMinter) FetcherFactory {
	return func(namespace string) (SecretFetcher, error) {
		return newOCIFetcher(cfg, namespaceTokenIssuer{minter: minter, namespace: namespace})
	}
}

func newOCIFetcher(cfg *Config, issuer auth.TokenIssuer) (*ociFetcher, error) {
	provider, err := auth.TokenExchangeConfigurationProviderFromIssuer(issuer, tokenExchangeBuilder(cfg))
	if err != nil {
		return nil, fmt.Errorf("cannot create token exchange provider: %w", err)
	}
	client, err := secrets.NewSecretsClientWithConfigurationProvider(provider)
	if err != nil {
		return nil, fmt.Errorf("cannot create secrets client: %w", err)
	}
	client.SetRegion(cfg.Region)
	return &ociFetcher{client: client, vaultID: cfg.VaultID}, nil
}

type ociFetcher struct {
	client  secrets.SecretsClient
	vaultID string
}

// GetSecret reads the current version of a secret by name and returns its
// decoded value.
func (f *ociFetcher) GetSecret(ctx context.Context, name string) (string, error) {
	resp, err := f.client.GetSecretBundleByName(ctx, secrets.GetSecretBundleByNameRequest{
		SecretName: common.String(name),
		VaultId:    common.String(f.vaultID),
	})
	if err != nil {
		var se common.ServiceError
		if errors.As(err, &se) && se.GetHTTPStatusCode() == http.StatusNotFound {
			return "", errSecretNotFound
		}
		return "", err
	}
	content, ok := resp.SecretBundleContent.(secrets.Base64SecretBundleContentDetails)
	if !ok || content.Content == nil {
		return "", fmt.Errorf("unsupported secret bundle content type %T", resp.SecretBundleContent)
	}
	b, err := base64.StdEncoding.DecodeString(*content.Content)
	if err != nil {
		return "", fmt.Errorf("cannot decode secret content: %w", err)
	}
	return string(b), nil
}

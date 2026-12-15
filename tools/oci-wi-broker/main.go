// Command oci-wi-broker is a small HTTP service that lets the External Secrets
// Operator (ESO) read OCI Vault secrets with Workload Identity on a
// self-managed Kubernetes cluster such as OpenShift.
//
// ESO's oracle provider only supports the OKE-specific workload identity path,
// so it cannot be used outside OKE. This broker is called by ESO's webhook
// provider instead. For each request it:
//
//  1. creates a short-lived token for a ServiceAccount in the namespace of the
//     requesting ExternalSecret (TokenRequest API),
//  2. exchanges that token for an OCI resource principal session token (RPST)
//     at the OCI identity domain (Identity Propagation Trust), and
//  3. reads the secret from OCI Vault with the RPST.
//
// Authorization is done by OCI IAM policies on the ServiceAccount name, so one
// broker can serve many namespaces while keeping per-namespace isolation.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		logger.Error("invalid configuration", "error", err)
		os.Exit(1)
	}

	minter, err := newInClusterTokenMinter(cfg.ServiceAccountName, cfg.TokenAudiences, cfg.TokenExpirationSeconds)
	if err != nil {
		logger.Error("cannot create Kubernetes token minter", "error", err)
		os.Exit(1)
	}

	b, err := newBroker(cfg, newOCIFetcherFactory(cfg, minter), logger)
	if err != nil {
		logger.Error("cannot create broker", "error", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           b.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		logger.Info("starting oci-wi-broker",
			"listen", cfg.ListenAddr,
			"tls", cfg.TLSCertFile != "",
			"region", cfg.Region,
			"serviceAccount", cfg.ServiceAccountName,
			"namespaceAllowRegex", cfg.NamespaceAllowRegex,
			"namespaceDenyRegex", cfg.NamespaceDenyRegex)
		var err error
		if cfg.TLSCertFile != "" {
			err = srv.ListenAndServeTLS(cfg.TLSCertFile, cfg.TLSKeyFile)
		} else {
			err = srv.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server stopped", "error", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	logger.Info("stopped")
}

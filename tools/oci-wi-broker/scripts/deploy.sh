#!/usr/bin/env bash
# Builds and deploys oci-wi-broker and the shared ClusterSecretStore.
# Run from the repository root, logged in with `oc` as a cluster admin:
#
#   export OCI_REGION=ap-tokyo-1
#   export OCI_DOMAIN_URL=https://idcs-xxxx.identity.oraclecloud.com
#   export OCI_VAULT_ID=ocid1.vault.oc1...
#   tools/oci-wi-broker/scripts/deploy.sh
#
# It asks for the OAuth client ID and secret (the secret is not echoed) only
# when the Secret oci-wi-broker-oauth does not exist yet. Running it again is
# safe: existing Secrets are kept, the rest is applied again.
set -euo pipefail

: "${OCI_REGION:?set OCI_REGION}"
: "${OCI_DOMAIN_URL:?set OCI_DOMAIN_URL}"
: "${OCI_VAULT_ID:?set OCI_VAULT_ID}"
OCI_DOMAIN_URL=${OCI_DOMAIN_URL%/}
OCI_DOMAIN_URL=${OCI_DOMAIN_URL%:443}

Y=yaml/eso/oci-wi-broker
NS=oci-wi-broker
ESC=externalsecretsconfigs/cluster
EGRESS_NAME=allow-oci-wi-broker-egress
[[ -f $Y/04-deployment.yaml && -d tools/oci-wi-broker ]] || { echo "run this from the repository root" >&2; exit 1; }
[[ $OCI_DOMAIN_URL == https://* ]] || { echo "OCI_DOMAIN_URL must start with https://" >&2; exit 1; }

cat <<EOF
This changes the cluster ($(oc whoami --show-server)):
  - Namespace $NS, ServiceAccount, ClusterRole/ClusterRoleBinding oci-wi-broker-token-creator
  - Secrets oci-wi-broker-oauth and oci-wi-broker-auth (only if missing)
  - Build, Deployment, Service, ConfigMap, NetworkPolicy in $NS
  - $ESC: adds egress "$EGRESS_NAME" (ESO controller -> $NS TCP 8443)
  - ClusterSecretStore oci-wi-broker
  region=$OCI_REGION domain=$OCI_DOMAIN_URL
  vault=$OCI_VAULT_ID
EOF
read -rp "Proceed? [y/N] " ok
[[ $ok == y || $ok == Y ]] || exit 1

echo "== 1/6 namespace and RBAC"
oc apply -f $Y/01-namespace-rbac.yaml

echo "== 2/6 secrets"
if ! oc -n $NS get secret oci-wi-broker-oauth >/dev/null 2>&1; then
  read -rp 'OAuth client ID: ' CID
  read -rsp 'OAuth client secret: ' CSEC; echo
  oc -n $NS create secret generic oci-wi-broker-oauth \
    --from-file=client-id=<(printf %s "$CID") --from-file=client-secret=<(printf %s "$CSEC")
  unset CID CSEC
else
  echo "oci-wi-broker-oauth exists, kept"
fi
if ! oc -n $NS get secret oci-wi-broker-auth >/dev/null 2>&1; then
  # No trailing newline: ESO puts the value into the Authorization header as is.
  oc -n $NS create secret generic oci-wi-broker-auth --from-file=token=<(openssl rand -hex 32 | tr -d '\n')
else
  echo "oci-wi-broker-auth exists, kept"
fi
oc -n $NS label secret oci-wi-broker-auth external-secrets.io/type=webhook --overwrite

echo "== 3/6 build"
oc apply -f $Y/03-build.yaml
oc -n $NS start-build oci-wi-broker --from-dir=tools/oci-wi-broker --follow --wait

echo "== 4/6 deployment, service, network policy"
oc apply -f $Y/05-service-networkpolicy.yaml
sed -e "s|<REGION>|$OCI_REGION|" -e "s|<DOMAIN_URL>|$OCI_DOMAIN_URL|" -e "s|<VAULT_OCID>|$OCI_VAULT_ID|" \
  $Y/04-deployment.yaml | oc apply -f -
oc -n $NS rollout status deploy/oci-wi-broker --timeout=180s

echo "== 5/6 ESO egress to the broker"
names=$(oc get $ESC -o jsonpath='{range .spec.controllerConfig.networkPolicies[*]}{.name}{"\n"}{end}')
entry='{"name":"'$EGRESS_NAME'","componentName":"ExternalSecretsCoreController","egress":[{"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"'$NS'"}}}],"ports":[{"protocol":"TCP","port":8443}]}]}'
if grep -qx "$EGRESS_NAME" <<<"$names"; then
  echo "$EGRESS_NAME exists, kept"
elif [[ -z $names ]]; then
  oc patch $ESC --type=merge -p '{"spec":{"controllerConfig":{"networkPolicies":['"$entry"']}}}'
else
  oc patch $ESC --type=json -p '[{"op":"add","path":"/spec/controllerConfig/networkPolicies/-","value":'"$entry"'}]'
fi

echo "== 6/6 ClusterSecretStore"
oc apply -f $Y/06-clustersecretstore.yaml
for _ in $(seq 1 12); do
  ready=$(oc get clustersecretstore oci-wi-broker -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')
  [[ $ready == True ]] && break
  oc annotate clustersecretstore oci-wi-broker force-sync="$(date +%s)" --overwrite >/dev/null
  sleep 10
done
oc get clustersecretstore oci-wi-broker
[[ $ready == True ]] || { echo "ClusterSecretStore is not Ready; see the troubleshooting section of docs/oci-wi-broker-rebuild.md" >&2; exit 1; }
echo "done"

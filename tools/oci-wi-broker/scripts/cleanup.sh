#!/usr/bin/env bash
# Removes what deploy.sh created from the cluster, in reverse order.
# Namespaces given as arguments (for example test namespaces with
# ExternalSecrets) are deleted too:
#
#   tools/oci-wi-broker/scripts/cleanup.sh [NAMESPACE...]
#
# The OCI side (policy, trust, OAuth client) is not touched: see
# docs/oci-wi-broker-rebuild.md.
set -euo pipefail

NS=oci-wi-broker
ESC=externalsecretsconfigs/cluster
EGRESS_NAME=allow-oci-wi-broker-egress

for ns in "$@"; do
  case $ns in
    default|openshift|openshift-*|kube-*|external-secrets|"$NS")
      echo "refusing to delete namespace $ns" >&2; exit 1 ;;
  esac
done

cat <<EOF
This deletes from the cluster ($(oc whoami --show-server)):
  - namespaces: ${*:-(none)}
  - ClusterSecretStore oci-wi-broker
  - $ESC: egress "$EGRESS_NAME"
  - namespace $NS (broker, build, secrets)
  - ClusterRole/ClusterRoleBinding oci-wi-broker-token-creator
EOF
read -rp "Proceed? [y/N] " ok
[[ $ok == y || $ok == Y ]] || exit 1

for ns in "$@"; do
  oc delete namespace "$ns" --ignore-not-found --wait=false
done

oc delete clustersecretstore oci-wi-broker --ignore-not-found

names=$(oc get $ESC -o jsonpath='{range .spec.controllerConfig.networkPolicies[*]}{.name}{"\n"}{end}')
i=$(awk -v n="$EGRESS_NAME" '$0 == n { print NR - 1; exit }' <<<"$names")
if [[ -n $i ]]; then
  # "test" makes the patch fail instead of removing another entry if the list changed.
  oc patch $ESC --type=json -p '[{"op":"test","path":"/spec/controllerConfig/networkPolicies/'"$i"'/name","value":"'"$EGRESS_NAME"'"},{"op":"remove","path":"/spec/controllerConfig/networkPolicies/'"$i"'"}]'
else
  echo "$EGRESS_NAME not found in $ESC, skipped"
fi

oc delete namespace $NS --ignore-not-found
oc delete clusterrolebinding,clusterrole oci-wi-broker-token-creator --ignore-not-found

echo "== remaining NetworkPolicies in external-secrets (check that none allows $NS)"
oc -n external-secrets get networkpolicy
echo "done"
